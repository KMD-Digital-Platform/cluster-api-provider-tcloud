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

	"github.com/go-logr/logr"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

// APIServerPort is the port every member serves the API on.
const APIServerPort = 6443

// ErrNoELBConfig is returned when backend is elbv3 but spec.apiServer.managedLoadBalancer.elb is unset.
var ErrNoELBConfig = errors.New("elbv3: spec.apiServer.managedLoadBalancer.elb is not set")

// ErrPoolNotRecorded is returned when members are synced before the pool id is in status.
var ErrPoolNotRecorded = errors.New("elbv3: pool id is not recorded in status yet")

// ErrEIPMissing is returned when the recorded EIP no longer exists; the endpoint is immutable, so none is recreated.
var ErrEIPMissing = errors.New("elbv3: recorded EIP is gone")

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

func identity(clusterResourceName string) string {
	return "kmd cluster-api-provider API server of cluster " + clusterResourceName
}

func ignoreNotFound(err error) error {
	if errors.Is(err, clients.ErrElbNotFound) {
		return nil
	}
	return err
}

// Reconcile creates the missing parts in order EIP, LB, listener, pool, monitor, records each id in
// openStackCluster.Status via persist, and fills Status.APIServerManagedLoadBalancer.
// It acts only on ids recorded in status and never searches by name.
func (s *Service) Reconcile(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, clusterResourceName string, persist StatusPersister) error {
	spec := openStackCluster.Spec.APIServer
	if spec == nil || spec.ManagedLoadBalancer == nil || spec.ManagedLoadBalancer.ELB == nil {
		return ErrNoELBConfig
	}
	cfg := spec.ManagedLoadBalancer.ELB
	if openStackCluster.Status.APIServerElb == nil {
		openStackCluster.Status.APIServerElb = &infrav1.APIServerElbStatus{}
	}
	st := openStackCluster.Status.APIServerElb
	desc := identity(clusterResourceName)

	eip, err := s.reconcileEIP(ctx, st, clusterResourceName, cfg, persist)
	if err != nil {
		return err
	}
	lb, lbCreated, err := s.reconcileLB(ctx, openStackCluster, eip, clusterResourceName, desc, persist)
	if err != nil {
		return err
	}
	listener, err := s.reconcileListener(ctx, st, lb, clusterResourceName, desc, lbCreated, persist)
	if err != nil {
		return err
	}
	if err := s.reconcilePool(ctx, st, listener, clusterResourceName, desc, persist); err != nil {
		return err
	}
	return s.reconcileMonitor(ctx, st, clusterResourceName, persist)
}

func (s *Service) reconcileEIP(ctx context.Context, st *infrav1.APIServerElbStatus, name string, cfg *infrav1.APIServerLoadBalancerELB, persist StatusPersister) (*clients.ElbEIP, error) {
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
	eip, err := s.client.CreateEIP(ctx, clients.ElbEIPCreateOpts{
		Name:               name,
		BandwidthName:      name,
		BandwidthSize:      int(cfg.EIP.BandwidthSize),
		BandwidthShareType: cfg.EIP.BandwidthShareType,
	})
	if err != nil {
		return nil, fmt.Errorf("create eip: %w", err)
	}
	st.EIPID = eip.ID
	if err := persist(ctx); err != nil {
		return nil, fmt.Errorf("persist eip id: %w", err)
	}
	return eip, nil
}

func (s *Service) reconcileLB(ctx context.Context, c *infrav1.OpenStackCluster, eip *clients.ElbEIP, name, desc string, persist StatusPersister) (*clients.ElbLoadBalancer, bool, error) {
	cfg := c.Spec.APIServer.ManagedLoadBalancer.ELB
	var lb *clients.ElbLoadBalancer
	if cur := c.Status.APIServerManagedLoadBalancer; cur != nil && cur.ID != "" {
		got, err := s.client.GetLoadBalancer(ctx, cur.ID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return nil, false, fmt.Errorf("get load balancer %s: %w", cur.ID, err)
		}
		lb = got
	}
	created := false
	if lb == nil {
		var err error
		lb, err = s.client.CreateLoadBalancer(ctx, clients.ElbLoadBalancerCreateOpts{
			Name:              name,
			Description:       desc,
			VipSubnetCidrID:   cfg.VIPSubnetCidrID,
			AvailabilityZones: cfg.AvailabilityZones,
			PublicIPIDs:       []string{eip.ID},
		})
		if err != nil {
			return nil, false, fmt.Errorf("create load balancer: %w", err)
		}
		created = true
	}
	c.Status.APIServerManagedLoadBalancer = &infrav1.LoadBalancer{Name: name, ID: lb.ID, IP: eip.Address, InternalIP: lb.VipAddress}
	if created {
		if err := persist(ctx); err != nil {
			return nil, false, fmt.Errorf("persist load balancer id: %w", err)
		}
	}
	return lb, created, nil
}

func (s *Service) reconcileListener(ctx context.Context, st *infrav1.APIServerElbStatus, lb *clients.ElbLoadBalancer, name, desc string, lbCreated bool, persist StatusPersister) (*clients.ElbListener, error) {
	if st.ListenerID != "" {
		l, err := s.client.GetListener(ctx, st.ListenerID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return nil, fmt.Errorf("get listener %s: %w", st.ListenerID, err)
		}
		if err == nil && !lbCreated && l.LoadBalancerID == lb.ID {
			return l, nil
		}
		if err == nil {
			if derr := ignoreNotFound(s.client.DeleteListener(ctx, st.ListenerID)); derr != nil {
				return nil, fmt.Errorf("delete stale listener %s: %w", st.ListenerID, derr)
			}
		}
	}
	l, err := s.client.CreateListener(ctx, clients.ElbListenerCreateOpts{Name: name, Description: desc, LoadBalancerID: lb.ID, ProtocolPort: APIServerPort})
	if err != nil {
		return nil, fmt.Errorf("create listener: %w", err)
	}
	st.ListenerID = l.ID
	if err := persist(ctx); err != nil {
		return nil, fmt.Errorf("persist listener id: %w", err)
	}
	return l, nil
}

func (s *Service) reconcilePool(ctx context.Context, st *infrav1.APIServerElbStatus, listener *clients.ElbListener, name, desc string, persist StatusPersister) error {
	if st.PoolID != "" {
		p, err := s.client.GetPool(ctx, st.PoolID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get pool %s: %w", st.PoolID, err)
		}
		if err == nil && listener.DefaultPoolID == p.ID {
			return nil
		}
		if err == nil {
			if derr := ignoreNotFound(s.client.DeletePool(ctx, st.PoolID)); derr != nil {
				return fmt.Errorf("delete stale pool %s: %w", st.PoolID, derr)
			}
		}
	}
	p, err := s.client.CreatePool(ctx, clients.ElbPoolCreateOpts{Name: name, Description: desc, ListenerID: listener.ID})
	if err != nil {
		return fmt.Errorf("create pool: %w", err)
	}
	st.PoolID = p.ID
	if err := persist(ctx); err != nil {
		return fmt.Errorf("persist pool id: %w", err)
	}
	return nil
}

func (s *Service) reconcileMonitor(ctx context.Context, st *infrav1.APIServerElbStatus, name string, persist StatusPersister) error {
	if st.MonitorID != "" {
		m, err := s.client.GetMonitor(ctx, st.MonitorID)
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("get monitor %s: %w", st.MonitorID, err)
		}
		if err == nil && m.PoolID == st.PoolID {
			return nil
		}
		if err == nil {
			if derr := ignoreNotFound(s.client.DeleteMonitor(ctx, st.MonitorID)); derr != nil {
				return fmt.Errorf("delete stale monitor %s: %w", st.MonitorID, derr)
			}
		}
	}
	m, err := s.client.CreateMonitor(ctx, clients.ElbMonitorCreateOpts{
		Name:           name,
		PoolID:         st.PoolID,
		Delay:          monitorDelay,
		Timeout:        monitorTimeout,
		MaxRetries:     monitorMaxRetries,
		MaxRetriesDown: monitorMaxRetries,
	})
	if err != nil {
		return fmt.Errorf("create monitor: %w", err)
	}
	st.MonitorID = m.ID
	if err := persist(ctx); err != nil {
		return fmt.Errorf("persist monitor id: %w", err)
	}
	return nil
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
		if err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return fmt.Errorf("list members of pool %s: %w", st.PoolID, err)
		}
		for _, m := range members {
			if err := ignoreNotFound(s.client.DeleteMember(ctx, st.PoolID, m.ID)); err != nil {
				return fmt.Errorf("delete member %s: %w", m.ID, err)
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
		if err := ignoreNotFound(step.del(ctx, *step.id)); err != nil {
			return fmt.Errorf("delete %s %s: %w", step.what, *step.id, err)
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
