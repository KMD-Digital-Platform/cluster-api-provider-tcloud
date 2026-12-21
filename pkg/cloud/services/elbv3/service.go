/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package elbv3 creates and keeps the API server load balancer of a cluster on T Cloud ELB v3.
package elbv3

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/go-logr/logr"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

// APIServerPort is the port every member serves the API on.
const APIServerPort = 6443

// ErrNoELBConfig is returned when backend is elbv3 but spec.apiServer.managedLoadBalancer.elb is unset.
var ErrNoELBConfig = errors.New("elbv3: spec.apiServer.managedLoadBalancer.elb is not set")

// ErrNoClusterUID is returned when the OpenStackCluster has no UID to mark its parts with.
var ErrNoClusterUID = errors.New("elbv3: OpenStackCluster has no UID")

// ErrPoolNotRecorded is returned when members are synced before the pool id is in status.
var ErrPoolNotRecorded = errors.New("elbv3: pool id is not recorded in status yet")

// ErrEIPMissing is returned when the recorded EIP no longer exists; the endpoint is immutable, so none is recreated.
var ErrEIPMissing = errors.New("elbv3: recorded EIP is gone")

// ErrAmbiguousAdoption is returned when more than one part carries this cluster's UID marker.
var ErrAmbiguousAdoption = errors.New("elbv3: more than one part carries this cluster's identity marker")

// ErrPartMismatch is returned when a recorded or found part does not match the expected shape; nothing is changed.
var ErrPartMismatch = errors.New("elbv3: part does not match the expected configuration")

// StatusPersister writes the cluster status after each create so a crash resumes from the recorded ids.
type StatusPersister func(ctx context.Context) error

// Service reconciles the ELB v3 API load balancer of one cluster.
type Service struct {
	client clients.ElbClient
	logger logr.Logger
}

// NewService builds a Service from the scope's ELB client.
func NewService(s scope.Scope, logger logr.Logger) (*Service, error) {
	c, err := s.NewElbClient()
	if err != nil {
		return nil, fmt.Errorf("create elb client: %w", err)
	}
	return NewServiceWithClient(c, logger), nil
}

// NewServiceWithClient builds a Service on an explicit client.
func NewServiceWithClient(c clients.ElbClient, logger logr.Logger) *Service {
	return &Service{client: c, logger: logger}
}

const (
	monitorDelay      = 5
	monitorTimeout    = 3
	monitorMaxRetries = 3
)

const (
	maxNameLen        = 64
	maxDescriptionLen = 255
)

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// boundName keeps a part name within the T Cloud 64 character name limit.
func boundName(name string) string { return truncate(name, maxNameLen) }

// marker is the exact description that identifies a part as created for the cluster with this UID;
// only the cluster name is cut to fit the description limit, the UID is always whole.
// The format is read back by adoption and was written by 1771cc40 onto live load balancers: keep it
// byte for byte (TestMarkerFormatIsPinned). A marker is only a claim anyone with ELB write rights in the
// project can make, so adoption also requires the name the fork gives the part, one single match, and
// for the load balancer the binding to the cluster's own EIP.
func marker(clusterResourceName, uid string) string {
	const format = "cluster %s (uid %s)"
	room := maxDescriptionLen - len(fmt.Sprintf(format, "", uid))
	return fmt.Sprintf(format, truncate(clusterResourceName, room), uid)
}

// partName is the name of parts that carry no description (EIP, bandwidth, monitor); it ends in the cluster UID.
func partName(uid string) string {
	return boundName("capo-" + uid)
}

// Reconcile creates the missing parts in order EIP, LB, listener, pool, monitor, records each id in
// openStackCluster.Status via persist, and fills Status.APIServerManagedLoadBalancer.
// A part created by an earlier pass that crashed before persisting is adopted: the EIP and LB by the
// cluster UID marker, listener, pool and monitor through the recorded parent. A part is treated as
// missing only when its GET returns not found; a mismatch is an error and nothing is changed.
func (s *Service) Reconcile(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, clusterResourceName string, persist StatusPersister) error {
	spec := openStackCluster.Spec.APIServer
	if spec == nil || spec.ManagedLoadBalancer == nil || spec.ManagedLoadBalancer.ELB == nil {
		return ErrNoELBConfig
	}
	if openStackCluster.UID == "" {
		return ErrNoClusterUID
	}
	cfg := spec.ManagedLoadBalancer.ELB
	if openStackCluster.Status.APIServerElb == nil {
		openStackCluster.Status.APIServerElb = &infrav1.APIServerElbStatus{}
	}
	st := openStackCluster.Status.APIServerElb
	id := ownerID{name: clusterResourceName, uid: string(openStackCluster.UID)}

	eip, err := s.reconcileEIP(ctx, st, id, cfg, persist)
	if err != nil {
		return err
	}
	lb, err := s.reconcileLB(ctx, openStackCluster, eip, id, persist)
	if err != nil {
		return err
	}
	listener, err := s.reconcileListener(ctx, st, lb, id, persist)
	if err != nil {
		return err
	}
	if err := s.reconcilePool(ctx, st, listener, id, persist); err != nil {
		return err
	}
	return s.reconcileMonitor(ctx, st, id, persist)
}

type ownerID struct {
	name string
	uid  string
}

func (o ownerID) marker() string { return marker(o.name, o.uid) }
func (o ownerID) part() string   { return partName(o.uid) }

func adoptOne[T any](kind string, matches []T) (*T, error) {
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return &matches[0], nil
	default:
		return nil, fmt.Errorf("%w: %d %s match", ErrAmbiguousAdoption, len(matches), kind)
	}
}

func (s *Service) reconcileEIP(ctx context.Context, st *infrav1.APIServerElbStatus, id ownerID, cfg *infrav1.APIServerLoadBalancerELB, persist StatusPersister) (*clients.ElbEIP, error) {
	if st.EIPID != "" {
		eip, err := s.client.GetEIP(ctx, st.EIPID)
		if errors.Is(err, clients.ErrElbNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrEIPMissing, st.EIPID)
		}
		if err != nil {
			return nil, fmt.Errorf("get eip %s: %w", st.EIPID, err)
		}
		return eip, nil
	}
	listed, err := s.client.ListEIPs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list eips: %w", err)
	}
	var marked []clients.ElbEIP
	for _, e := range listed {
		if e.Name == id.part() {
			marked = append(marked, e)
		}
	}
	eip, err := adoptOne("eips", marked)
	if err != nil {
		return nil, err
	}
	if eip == nil {
		eip, err = s.client.CreateEIP(ctx, clients.ElbEIPCreateOpts{
			Name:               id.part(),
			BandwidthName:      id.part(),
			BandwidthSize:      int(cfg.EIP.BandwidthSize),
			BandwidthShareType: cfg.EIP.BandwidthShareType,
		})
		if err != nil {
			return nil, fmt.Errorf("create eip: %w", err)
		}
	}
	st.EIPID = eip.ID
	if err := persist(ctx); err != nil {
		return nil, fmt.Errorf("persist eip id: %w", err)
	}
	return eip, nil
}

func (s *Service) reconcileLB(ctx context.Context, c *infrav1.OpenStackCluster, eip *clients.ElbEIP, id ownerID, persist StatusPersister) (*clients.ElbLoadBalancer, error) {
	cfg := c.Spec.APIServer.ManagedLoadBalancer.ELB
	if cur := c.Status.APIServerManagedLoadBalancer; cur != nil && cur.ID != "" {
		got, err := s.client.GetLoadBalancer(ctx, cur.ID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return nil, fmt.Errorf("get load balancer %s: %w", cur.ID, err)
		}
		if err == nil {
			c.Status.APIServerManagedLoadBalancer = &infrav1.LoadBalancer{Name: cur.Name, ID: got.ID, IP: eip.Address, InternalIP: got.VipAddress}
			return got, nil
		}
	}
	listed, err := s.client.ListLoadBalancers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list load balancers: %w", err)
	}
	var marked []clients.ElbLoadBalancer
	for _, lb := range listed {
		if lb.Description == id.marker() {
			marked = append(marked, lb)
		}
	}
	lb, err := adoptOne("load balancers", marked)
	if err != nil {
		return nil, err
	}
	if lb != nil && lb.Name != boundName(id.name) {
		return nil, fmt.Errorf("%w: load balancer %s carries this cluster's identity marker but is named %q, want %q", ErrPartMismatch, lb.ID, lb.Name, boundName(id.name))
	}
	switch {
	case lb != nil:
		if !slices.Contains(lb.PublicIPIDs, eip.ID) {
			return nil, fmt.Errorf("%w: load balancer %s is not bound to eip %s", ErrPartMismatch, lb.ID, eip.ID)
		}
	default:
		lb, err = s.client.CreateLoadBalancer(ctx, clients.ElbLoadBalancerCreateOpts{
			Name:              boundName(id.name),
			Description:       id.marker(),
			VipSubnetCidrID:   cfg.VIPSubnetCidrID,
			AvailabilityZones: cfg.AvailabilityZones,
			PublicIPIDs:       []string{eip.ID},
		})
		if err != nil {
			return nil, fmt.Errorf("create load balancer: %w", err)
		}
	}
	c.Status.APIServerManagedLoadBalancer = &infrav1.LoadBalancer{Name: id.name, ID: lb.ID, IP: eip.Address, InternalIP: lb.VipAddress}
	if err := persist(ctx); err != nil {
		return nil, fmt.Errorf("persist load balancer id: %w", err)
	}
	return lb, nil
}

func (s *Service) reconcileListener(ctx context.Context, st *infrav1.APIServerElbStatus, lb *clients.ElbLoadBalancer, id ownerID, persist StatusPersister) (*clients.ElbListener, error) {
	if st.ListenerID != "" {
		l, err := s.client.GetListener(ctx, st.ListenerID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return nil, fmt.Errorf("get listener %s: %w", st.ListenerID, err)
		}
		if err == nil {
			if l.LoadBalancerID != lb.ID {
				return nil, fmt.Errorf("%w: listener %s belongs to load balancer %q, want %s", ErrPartMismatch, l.ID, l.LoadBalancerID, lb.ID)
			}
			return l, nil
		}
	}
	listed, err := s.client.ListListeners(ctx, lb.ID)
	if err != nil {
		return nil, fmt.Errorf("list listeners of load balancer %s: %w", lb.ID, err)
	}
	var marked []clients.ElbListener
	for _, l := range listed {
		if l.Description == id.marker() && l.ProtocolPort == APIServerPort {
			marked = append(marked, l)
		}
	}
	l, err := adoptOne("listeners", marked)
	if err != nil {
		return nil, err
	}
	if l != nil && l.Name != boundName(id.name) {
		return nil, fmt.Errorf("%w: listener %s carries this cluster's identity marker but is named %q, want %q", ErrPartMismatch, l.ID, l.Name, boundName(id.name))
	}
	if l == nil {
		l, err = s.client.CreateListener(ctx, clients.ElbListenerCreateOpts{Name: boundName(id.name), Description: id.marker(), LoadBalancerID: lb.ID, ProtocolPort: APIServerPort})
		if err != nil {
			return nil, fmt.Errorf("create listener: %w", err)
		}
	}
	st.ListenerID = l.ID
	if err := persist(ctx); err != nil {
		return nil, fmt.Errorf("persist listener id: %w", err)
	}
	return l, nil
}

func (s *Service) reconcilePool(ctx context.Context, st *infrav1.APIServerElbStatus, listener *clients.ElbListener, id ownerID, persist StatusPersister) error {
	if st.PoolID != "" {
		p, err := s.client.GetPool(ctx, st.PoolID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get pool %s: %w", st.PoolID, err)
		}
		if err == nil {
			if listener.DefaultPoolID != p.ID {
				return fmt.Errorf("%w: pool %s is not the default pool %q of listener %s", ErrPartMismatch, p.ID, listener.DefaultPoolID, listener.ID)
			}
			return nil
		}
	}
	var pool *clients.ElbPool
	if listener.DefaultPoolID != "" {
		p, err := s.client.GetPool(ctx, listener.DefaultPoolID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get default pool %s of listener %s: %w", listener.DefaultPoolID, listener.ID, err)
		}
		if err == nil {
			if p.Description != id.marker() || p.Name != boundName(id.name) {
				return fmt.Errorf("%w: default pool %s of listener %s does not carry this cluster's identity", ErrPartMismatch, p.ID, listener.ID)
			}
			pool = p
		}
	}
	if pool == nil {
		p, err := s.client.CreatePool(ctx, clients.ElbPoolCreateOpts{Name: boundName(id.name), Description: id.marker(), ListenerID: listener.ID})
		if err != nil {
			return fmt.Errorf("create pool: %w", err)
		}
		pool = p
	}
	st.PoolID = pool.ID
	if err := persist(ctx); err != nil {
		return fmt.Errorf("persist pool id: %w", err)
	}
	return nil
}

func (s *Service) reconcileMonitor(ctx context.Context, st *infrav1.APIServerElbStatus, id ownerID, persist StatusPersister) error {
	if st.MonitorID != "" {
		m, err := s.client.GetMonitor(ctx, st.MonitorID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get monitor %s: %w", st.MonitorID, err)
		}
		if err == nil {
			if m.PoolID != st.PoolID {
				return fmt.Errorf("%w: monitor %s belongs to pool %q, want %s", ErrPartMismatch, m.ID, m.PoolID, st.PoolID)
			}
			return nil
		}
	}
	pool, err := s.client.GetPool(ctx, st.PoolID)
	if err != nil {
		return fmt.Errorf("get pool %s: %w", st.PoolID, err)
	}
	var mon *clients.ElbMonitor
	if pool.MonitorID != "" {
		m, err := s.client.GetMonitor(ctx, pool.MonitorID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get monitor %s of pool %s: %w", pool.MonitorID, pool.ID, err)
		}
		if err == nil {
			if m.Name != id.part() || m.PoolID != pool.ID {
				return fmt.Errorf("%w: monitor %s of pool %s does not carry this cluster's identity", ErrPartMismatch, m.ID, pool.ID)
			}
			mon = m
		}
	}
	if mon == nil {
		m, err := s.client.CreateMonitor(ctx, clients.ElbMonitorCreateOpts{
			Name:           id.part(),
			PoolID:         st.PoolID,
			Delay:          monitorDelay,
			Timeout:        monitorTimeout,
			MaxRetries:     monitorMaxRetries,
			MaxRetriesDown: monitorMaxRetries,
		})
		if err != nil {
			return fmt.Errorf("create monitor: %w", err)
		}
		mon = m
	}
	st.MonitorID = mon.ID
	if err := persist(ctx); err != nil {
		return fmt.Errorf("persist monitor id: %w", err)
	}
	return nil
}

func (s *Service) deleteLogged(what, id string, del func() error) error {
	err := del()
	if errors.Is(err, clients.ErrElbNotFound) {
		s.logger.Info("Already gone", "kind", what, "id", id)
		return nil
	}
	if err != nil {
		s.logger.Error(err, "Failed to delete", "kind", what, "id", id)
		return fmt.Errorf("delete %s %s: %w", what, id, err)
	}
	s.logger.Info("Deleted", "kind", what, "id", id)
	return nil
}

func (s *Service) persistThenFail(ctx context.Context, persist StatusPersister, err error) error {
	if perr := persist(ctx); perr != nil {
		return errors.Join(err, fmt.Errorf("persist after failed delete: %w", perr))
	}
	return err
}

// Delete removes members, monitor, pool, listener, LB, EIP, acting only on ids recorded in status,
// and clears each id from status after its delete.
func (s *Service) Delete(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, persist StatusPersister) error {
	st := openStackCluster.Status.APIServerElb
	if st == nil {
		st = &infrav1.APIServerElbStatus{}
	}
	if st.PoolID != "" {
		members, err := s.client.ListMembers(ctx, st.PoolID)
		if errors.Is(err, clients.ErrElbNotFound) {
			s.logger.Info("Already gone", "kind", "members", "id", st.PoolID)
		} else if err != nil {
			s.logger.Error(err, "Failed to list members", "kind", "members", "id", st.PoolID)
			return fmt.Errorf("list members of pool %s: %w", st.PoolID, err)
		}
		for _, m := range members {
			if err := s.deleteLogged("member", m.ID, func() error { return s.client.DeleteMember(ctx, st.PoolID, m.ID) }); err != nil {
				return s.persistThenFail(ctx, persist, err)
			}
		}
	}
	lbID := ""
	if lb := openStackCluster.Status.APIServerManagedLoadBalancer; lb != nil {
		lbID = lb.ID
	}
	steps := []struct {
		what  string
		id    *string
		del   func(context.Context, string) error
		clear func()
	}{
		{"monitor", &st.MonitorID, s.client.DeleteMonitor, nil},
		{"pool", &st.PoolID, s.client.DeletePool, nil},
		{"listener", &st.ListenerID, s.client.DeleteListener, nil},
		{"load balancer", &lbID, s.client.DeleteLoadBalancer, func() { openStackCluster.Status.APIServerManagedLoadBalancer = nil }},
		{"eip", &st.EIPID, s.client.DeleteEIP, nil},
	}
	for _, step := range steps {
		if *step.id == "" {
			continue
		}
		if err := s.deleteLogged(step.what, *step.id, func() error { return step.del(ctx, *step.id) }); err != nil {
			return s.persistThenFail(ctx, persist, err)
		}
		*step.id = ""
		if step.clear != nil {
			step.clear()
		}
		if err := persist(ctx); err != nil {
			return fmt.Errorf("persist after deleting %s: %w", step.what, err)
		}
	}
	return nil
}
