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

package clients

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gophercloud/utils/v2/openstack/clientconfig"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/listeners"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/loadbalancers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/members"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/monitors"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/pools"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/eips"

	"sigs.k8s.io/cluster-api-provider-openstack/pkg/metrics"
)

const elbHTTPTimeout = 30 * time.Second

// ErrElbNotFound is returned by ElbClient when the addressed object does not exist.
var ErrElbNotFound = errors.New("elb object not found")

// ElbEIP is an elastic IP.
type ElbEIP struct {
	ID      string
	Name    string
	Address string
}

// ElbEIPCreateOpts are the inputs to create an elastic IP.
type ElbEIPCreateOpts struct {
	Name               string
	BandwidthName      string
	BandwidthSize      int
	BandwidthShareType string
}

// ElbLoadBalancer is an ELB v3 load balancer.
type ElbLoadBalancer struct {
	ID                 string
	Name               string
	Description        string
	VipAddress         string
	ProvisioningStatus string
	PublicIPIDs        []string
}

// ElbLoadBalancerCreateOpts are the inputs to create a load balancer.
type ElbLoadBalancerCreateOpts struct {
	Name              string
	Description       string
	VipSubnetCidrID   string
	AvailabilityZones []string
	PublicIPIDs       []string
}

// ElbListener is an ELB v3 listener.
type ElbListener struct {
	ID             string
	Name           string
	Description    string
	LoadBalancerID string
	DefaultPoolID  string
	ProtocolPort   int
}

// ElbListenerCreateOpts are the inputs to create a TCP listener.
type ElbListenerCreateOpts struct {
	Name           string
	Description    string
	LoadBalancerID string
	ProtocolPort   int
}

// ElbPool is an ELB v3 pool.
type ElbPool struct {
	ID          string
	Name        string
	Description string
	MonitorID   string
}

// ElbPoolCreateOpts are the inputs to create a TCP pool on a listener.
type ElbPoolCreateOpts struct {
	Name        string
	Description string
	ListenerID  string
}

// ElbMonitor is an ELB v3 health monitor.
type ElbMonitor struct {
	ID     string
	Name   string
	PoolID string
}

// ElbMonitorCreateOpts are the inputs to create a TCP health monitor.
type ElbMonitorCreateOpts struct {
	Name           string
	PoolID         string
	Delay          int
	Timeout        int
	MaxRetries     int
	MaxRetriesDown int
}

// ElbMember is a member of an ELB v3 pool.
type ElbMember struct {
	ID           string
	Name         string
	Address      string
	ProtocolPort int
}

// ElbMemberCreateOpts are the inputs to add a pool member.
type ElbMemberCreateOpts struct {
	Name         string
	Address      string
	ProtocolPort int
	SubnetID     string
}

// ElbClient wraps the T Cloud EIP (VPC v1) and ELB v3 calls the fork needs.
// Every method returns an error satisfying errors.Is(err, ErrElbNotFound) when the object is gone.
type ElbClient interface {
	CreateEIP(ctx context.Context, opts ElbEIPCreateOpts) (*ElbEIP, error)
	GetEIP(ctx context.Context, id string) (*ElbEIP, error)
	ListEIPs(ctx context.Context) ([]ElbEIP, error)
	DeleteEIP(ctx context.Context, id string) error

	CreateLoadBalancer(ctx context.Context, opts ElbLoadBalancerCreateOpts) (*ElbLoadBalancer, error)
	GetLoadBalancer(ctx context.Context, id string) (*ElbLoadBalancer, error)
	ListLoadBalancers(ctx context.Context) ([]ElbLoadBalancer, error)
	DeleteLoadBalancer(ctx context.Context, id string) error

	CreateListener(ctx context.Context, opts ElbListenerCreateOpts) (*ElbListener, error)
	GetListener(ctx context.Context, id string) (*ElbListener, error)
	ListListeners(ctx context.Context, loadBalancerID string) ([]ElbListener, error)
	DeleteListener(ctx context.Context, id string) error

	CreatePool(ctx context.Context, opts ElbPoolCreateOpts) (*ElbPool, error)
	GetPool(ctx context.Context, id string) (*ElbPool, error)
	DeletePool(ctx context.Context, id string) error

	CreateMonitor(ctx context.Context, opts ElbMonitorCreateOpts) (*ElbMonitor, error)
	GetMonitor(ctx context.Context, id string) (*ElbMonitor, error)
	DeleteMonitor(ctx context.Context, id string) error

	ListMembers(ctx context.Context, poolID string) ([]ElbMember, error)
	CreateMember(ctx context.Context, poolID string, opts ElbMemberCreateOpts) (*ElbMember, error)
	DeleteMember(ctx context.Context, poolID, memberID string) error
}

type elbClient struct {
	elb *golangsdk.ServiceClient
	vpc *golangsdk.ServiceClient
}

// NewElbClient authenticates against T Cloud with the clouds.yaml cloud the cluster already uses.
func NewElbClient(cloud clientconfig.Cloud, regionName string, caCert []byte) (ElbClient, error) {
	if cloud.AuthInfo == nil {
		return nil, errors.New("create elb client: cloud has no auth info")
	}
	if regionName == "" {
		regionName = cloud.RegionName
	}
	ai := cloud.AuthInfo
	domainName := ai.UserDomainName
	if domainName == "" {
		domainName = ai.DomainName
	}
	if err := requireHTTPS(ai.AuthURL); err != nil {
		return nil, err
	}
	provider, err := openstack.NewClient(ai.AuthURL)
	if err != nil {
		return nil, fmt.Errorf("create elb provider client: %w", err)
	}
	httpClient, err := elbHTTPClient(cloud, caCert)
	if err != nil {
		return nil, err
	}
	provider.HTTPClient = httpClient
	err = openstack.Authenticate(provider, golangsdk.AuthOptions{
		IdentityEndpoint: ai.AuthURL,
		Username:         ai.Username,
		Password:         ai.Password,
		DomainName:       domainName,
		TenantName:       ai.ProjectName,
		TenantID:         ai.ProjectID,
		AllowReauth:      true,
	})
	if err != nil {
		return nil, fmt.Errorf("authenticate elb client: %w", err)
	}
	eo := golangsdk.EndpointOpts{Region: regionName}
	elb, err := openstack.NewELBV3(provider, eo)
	if err != nil {
		return nil, fmt.Errorf("locate the ELB v3 endpoint: %w", err)
	}
	vpc, err := openstack.NewNetworkV1(provider, eo)
	if err != nil {
		return nil, fmt.Errorf("locate the VPC v1 endpoint: %w", err)
	}
	return &elbClient{elb: elb, vpc: vpc}, nil
}

// requireHTTPS refuses to send the clouds.yaml password over a plain-text auth URL.
func requireHTTPS(authURL string) error {
	u, err := url.Parse(authURL)
	if err != nil {
		return fmt.Errorf("create elb client: parse auth_url: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("create elb client: auth_url %q must use https", authURL)
	}
	return nil
}

// elbHTTPClient builds the HTTP client for the ELB and VPC calls with the TLS settings of the clouds.yaml
// cloud, as the OpenStack provider client does: `verify: false` skips server verification, and a cacert
// (the secret's cacert key, else the manager's --ca-certs) replaces the host's roots. The clouds.yaml
// cacert file field and client certificates are not read, as upstream. Unlike the OpenStack provider
// client, a cacert with content but no certificate is an error: it must not fall back to the host's roots.
func elbHTTPClient(cloud clientconfig.Cloud, caCert []byte) (http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cloud.Verify != nil {
		tlsConfig.InsecureSkipVerify = !*cloud.Verify
	}
	if len(caCert) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return http.Client{}, errors.New("create elb client: the cloud's cacert holds no PEM certificate")
		}
		tlsConfig.RootCAs = pool
	}
	return http.Client{
		Timeout:   elbHTTPTimeout,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsConfig},
	}, nil
}

func mapElbErr(err error) error {
	if err == nil {
		return nil
	}
	var nf404 golangsdk.ErrDefault404
	var nfRes golangsdk.ErrResourceNotFound
	if errors.As(err, &nf404) || errors.As(err, &nfRes) {
		return fmt.Errorf("%w: %w", ErrElbNotFound, err)
	}
	return err
}

func (c *elbClient) CreateEIP(_ context.Context, opts ElbEIPCreateOpts) (*ElbEIP, error) {
	mc := metrics.NewMetricPrometheusContext("elb_eip", "create")
	res, err := eips.Apply(c.vpc, eips.ApplyOpts{
		IP: eips.PublicIpOpts{Type: "5_bgp", Name: opts.Name},
		Bandwidth: eips.BandwidthOpts{
			Name:       opts.BandwidthName,
			Size:       opts.BandwidthSize,
			ShareType:  opts.BandwidthShareType,
			ChargeMode: "traffic",
		},
	}).Extract()
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return &ElbEIP{ID: res.ID, Name: opts.Name, Address: res.PublicAddress}, nil
}

func (c *elbClient) GetEIP(_ context.Context, id string) (*ElbEIP, error) {
	mc := metrics.NewMetricPrometheusContext("elb_eip", "get")
	res, err := eips.Get(c.vpc, id).Extract()
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return &ElbEIP{ID: res.ID, Name: res.Name, Address: res.PublicAddress}, nil
}

func (c *elbClient) ListEIPs(_ context.Context) ([]ElbEIP, error) {
	mc := metrics.NewMetricPrometheusContext("elb_eip", "list")
	listed, err := eips.List(c.vpc, eips.ListOpts{})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	out := make([]ElbEIP, 0, len(listed))
	for _, e := range listed {
		out = append(out, ElbEIP{ID: e.ID, Name: e.Name, Address: e.PublicAddress})
	}
	return out, nil
}

func (c *elbClient) DeleteEIP(_ context.Context, id string) error {
	mc := metrics.NewMetricPrometheusContext("elb_eip", "delete")
	err := eips.Delete(c.vpc, id).ExtractErr()
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(err))
}

func toElbLoadBalancer(lb *loadbalancers.LoadBalancer) *ElbLoadBalancer {
	ids := make([]string, 0, len(lb.PublicIps))
	for _, p := range lb.PublicIps {
		ids = append(ids, p.PublicIpID)
	}
	return &ElbLoadBalancer{
		ID:                 lb.ID,
		Name:               lb.Name,
		Description:        lb.Description,
		VipAddress:         lb.VipAddress,
		ProvisioningStatus: lb.ProvisioningStatus,
		PublicIPIDs:        ids,
	}
}

func (c *elbClient) CreateLoadBalancer(_ context.Context, opts ElbLoadBalancerCreateOpts) (*ElbLoadBalancer, error) {
	mc := metrics.NewMetricPrometheusContext("elb_loadbalancer", "create")
	lb, err := loadbalancers.Create(c.elb, loadbalancers.CreateOpts{
		Name:                 opts.Name,
		Description:          opts.Description,
		VipSubnetCidrID:      opts.VipSubnetCidrID,
		AvailabilityZoneList: opts.AvailabilityZones,
		PublicIpIDs:          opts.PublicIPIDs,
	})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbLoadBalancer(lb), nil
}

func (c *elbClient) GetLoadBalancer(_ context.Context, id string) (*ElbLoadBalancer, error) {
	mc := metrics.NewMetricPrometheusContext("elb_loadbalancer", "get")
	lb, err := loadbalancers.Get(c.elb, id)
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbLoadBalancer(lb), nil
}

func (c *elbClient) ListLoadBalancers(_ context.Context) ([]ElbLoadBalancer, error) {
	mc := metrics.NewMetricPrometheusContext("elb_loadbalancer", "list")
	listed, err := loadbalancers.List(c.elb, loadbalancers.ListOpts{})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	out := make([]ElbLoadBalancer, 0, len(listed))
	for i := range listed {
		out = append(out, *toElbLoadBalancer(&listed[i]))
	}
	return out, nil
}

func (c *elbClient) DeleteLoadBalancer(_ context.Context, id string) error {
	mc := metrics.NewMetricPrometheusContext("elb_loadbalancer", "delete")
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(loadbalancers.Delete(c.elb, id)))
}

func toElbListener(l *listeners.Listener) *ElbListener {
	out := &ElbListener{
		ID:            l.ID,
		Name:          l.Name,
		Description:   l.Description,
		DefaultPoolID: l.DefaultPoolID,
		ProtocolPort:  l.ProtocolPort,
	}
	if len(l.Loadbalancers) > 0 {
		out.LoadBalancerID = l.Loadbalancers[0].ID
	}
	return out
}

func (c *elbClient) CreateListener(_ context.Context, opts ElbListenerCreateOpts) (*ElbListener, error) {
	mc := metrics.NewMetricPrometheusContext("elb_listener", "create")
	l, err := listeners.Create(c.elb, listeners.CreateOpts{
		Name:           opts.Name,
		Description:    opts.Description,
		LoadbalancerID: opts.LoadBalancerID,
		Protocol:       listeners.ProtocolTCP,
		ProtocolPort:   opts.ProtocolPort,
	})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbListener(l), nil
}

func (c *elbClient) GetListener(_ context.Context, id string) (*ElbListener, error) {
	mc := metrics.NewMetricPrometheusContext("elb_listener", "get")
	l, err := listeners.Get(c.elb, id)
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbListener(l), nil
}

func (c *elbClient) ListListeners(_ context.Context, loadBalancerID string) ([]ElbListener, error) {
	mc := metrics.NewMetricPrometheusContext("elb_listener", "list")
	listed, err := listeners.List(c.elb, listeners.ListOpts{LoadBalancerID: []string{loadBalancerID}})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	out := make([]ElbListener, 0, len(listed))
	for i := range listed {
		out = append(out, *toElbListener(&listed[i]))
	}
	return out, nil
}

func (c *elbClient) DeleteListener(_ context.Context, id string) error {
	mc := metrics.NewMetricPrometheusContext("elb_listener", "delete")
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(listeners.Delete(c.elb, id)))
}

func toElbPool(p *pools.Pool) *ElbPool {
	return &ElbPool{ID: p.ID, Name: p.Name, Description: p.Description, MonitorID: p.MonitorID}
}

func (c *elbClient) CreatePool(_ context.Context, opts ElbPoolCreateOpts) (*ElbPool, error) {
	mc := metrics.NewMetricPrometheusContext("elb_pool", "create")
	p, err := pools.Create(c.elb, pools.CreateOpts{
		Name:        opts.Name,
		Description: opts.Description,
		ListenerID:  opts.ListenerID,
		LBMethod:    "ROUND_ROBIN",
		Protocol:    "TCP",
	})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbPool(p), nil
}

func (c *elbClient) GetPool(_ context.Context, id string) (*ElbPool, error) {
	mc := metrics.NewMetricPrometheusContext("elb_pool", "get")
	p, err := pools.Get(c.elb, id)
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return toElbPool(p), nil
}

func (c *elbClient) DeletePool(_ context.Context, id string) error {
	mc := metrics.NewMetricPrometheusContext("elb_pool", "delete")
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(pools.Delete(c.elb, id)))
}

func (c *elbClient) CreateMonitor(_ context.Context, opts ElbMonitorCreateOpts) (*ElbMonitor, error) {
	mc := metrics.NewMetricPrometheusContext("elb_monitor", "create")
	m, err := monitors.Create(c.elb, monitors.CreateOpts{
		Name:           opts.Name,
		PoolID:         opts.PoolID,
		Type:           monitors.TypeTCP,
		Delay:          opts.Delay,
		Timeout:        opts.Timeout,
		MaxRetries:     opts.MaxRetries,
		MaxRetriesDown: opts.MaxRetriesDown,
	})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return &ElbMonitor{ID: m.ID, Name: m.Name, PoolID: opts.PoolID}, nil
}

func (c *elbClient) GetMonitor(_ context.Context, id string) (*ElbMonitor, error) {
	mc := metrics.NewMetricPrometheusContext("elb_monitor", "get")
	m, err := monitors.Get(c.elb, id)
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	out := &ElbMonitor{ID: m.ID, Name: m.Name}
	if len(m.Pools) > 0 {
		out.PoolID = m.Pools[0].ID
	}
	return out, nil
}

func (c *elbClient) DeleteMonitor(_ context.Context, id string) error {
	mc := metrics.NewMetricPrometheusContext("elb_monitor", "delete")
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(monitors.Delete(c.elb, id)))
}

func (c *elbClient) ListMembers(_ context.Context, poolID string) ([]ElbMember, error) {
	mc := metrics.NewMetricPrometheusContext("elb_member", "list")
	listed, err := members.List(c.elb, poolID, members.ListOpts{})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	out := make([]ElbMember, 0, len(listed))
	for _, m := range listed {
		out = append(out, ElbMember{ID: m.ID, Name: m.Name, Address: m.Address, ProtocolPort: m.ProtocolPort})
	}
	return out, nil
}

func (c *elbClient) CreateMember(_ context.Context, poolID string, opts ElbMemberCreateOpts) (*ElbMember, error) {
	mc := metrics.NewMetricPrometheusContext("elb_member", "create")
	m, err := members.Create(c.elb, poolID, members.CreateOpts{
		Name:         opts.Name,
		Address:      opts.Address,
		ProtocolPort: opts.ProtocolPort,
		SubnetID:     opts.SubnetID,
	})
	if mc.ObserveRequestIgnoreNotFound(err) != nil {
		return nil, mapElbErr(err)
	}
	return &ElbMember{ID: m.ID, Name: m.Name, Address: m.Address, ProtocolPort: m.ProtocolPort}, nil
}

func (c *elbClient) DeleteMember(_ context.Context, poolID, memberID string) error {
	if memberID == "" {
		return errors.New("delete member: empty member id")
	}
	mc := metrics.NewMetricPrometheusContext("elb_member", "delete")
	return mapElbErr(mc.ObserveRequestIgnoreNotFound(members.Delete(c.elb, poolID, memberID)))
}
