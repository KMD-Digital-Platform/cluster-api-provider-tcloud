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

package elbv3

import (
	"context"
	"fmt"
	"sync"

	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

// Op is one recorded call on a FakeElbClient.
type Op struct {
	Name   string
	ID     string
	PoolID string
}

func (o Op) String() string {
	if o.PoolID != "" {
		return fmt.Sprintf("%s(%s/%s)", o.Name, o.PoolID, o.ID)
	}
	return fmt.Sprintf("%s(%s)", o.Name, o.ID)
}

// FakeElbClient is an in-memory clients.ElbClient that records every call in order.
// Objects seeded with the Foreign* methods stand for resources the fork did not create.
type FakeElbClient struct {
	mu sync.Mutex

	// Ops is the ordered list of every call, successful or not.
	Ops []Op
	// FailOn makes the first call named by the key return the error, once.
	FailOn map[string]error

	EIPs      map[string]*clients.ElbEIP
	LBs       map[string]*clients.ElbLoadBalancer
	Listeners map[string]*clients.ElbListener
	Pools     map[string]*clients.ElbPool
	Monitors  map[string]*clients.ElbMonitor
	Members   map[string]map[string]*clients.ElbMember

	foreign map[string]bool
	nextID  int
}

// NewFakeElbClient returns an empty fake.
func NewFakeElbClient() *FakeElbClient {
	return &FakeElbClient{
		FailOn:    map[string]error{},
		EIPs:      map[string]*clients.ElbEIP{},
		LBs:       map[string]*clients.ElbLoadBalancer{},
		Listeners: map[string]*clients.ElbListener{},
		Pools:     map[string]*clients.ElbPool{},
		Monitors:  map[string]*clients.ElbMonitor{},
		Members:   map[string]map[string]*clients.ElbMember{},
		foreign:   map[string]bool{},
	}
}

// ForeignEIP seeds an EIP the fork did not create and returns its id.
func (f *FakeElbClient) ForeignEIP(address string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("foreign-eip")
	f.EIPs[id] = &clients.ElbEIP{ID: id, Address: address}
	f.foreign[id] = true
	return id
}

// ForeignLoadBalancer seeds a load balancer the fork did not create and returns its id.
func (f *FakeElbClient) ForeignLoadBalancer(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("foreign-lb")
	f.LBs[id] = &clients.ElbLoadBalancer{ID: id, Name: name}
	f.foreign[id] = true
	return id
}

// ForeignPool seeds a pool the fork did not create and returns its id.
func (f *FakeElbClient) ForeignPool(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("foreign-pool")
	f.Pools[id] = &clients.ElbPool{ID: id, Name: name}
	f.Members[id] = map[string]*clients.ElbMember{}
	f.foreign[id] = true
	return id
}

// ForeignMember seeds a member the fork did not create into any pool (the fork's own or a foreign one) and returns its id.
func (f *FakeElbClient) ForeignMember(poolID, address string, port int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("foreign-member")
	f.addMember(poolID, &clients.ElbMember{ID: id, Name: "foreign-" + address, Address: address, ProtocolPort: port})
	f.foreign[id] = true
	return id
}

// IsForeign reports whether the id was seeded with a Foreign* method.
func (f *FakeElbClient) IsForeign(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.foreign[id]
}

// OpNames returns the ordered call names.
func (f *FakeElbClient) OpNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.Ops))
	for _, o := range f.Ops {
		out = append(out, o.Name)
	}
	return out
}

// OpsNamed returns the recorded calls with the given name, in order.
func (f *FakeElbClient) OpsNamed(name string) []Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Op
	for _, o := range f.Ops {
		if o.Name == name {
			out = append(out, o)
		}
	}
	return out
}

// ForeignTouched returns every recorded call whose target id or pool id is foreign.
func (f *FakeElbClient) ForeignTouched() []Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Op
	for _, o := range f.Ops {
		if f.foreign[o.ID] || f.foreign[o.PoolID] {
			out = append(out, o)
		}
	}
	return out
}

// MemberAddresses returns the addresses currently in the pool.
func (f *FakeElbClient) MemberAddresses(poolID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.Members[poolID] {
		out = append(out, m.Address)
	}
	return out
}

func (f *FakeElbClient) newID(prefix string) string {
	f.nextID++
	return fmt.Sprintf("%s-%d", prefix, f.nextID)
}

func (f *FakeElbClient) addMember(poolID string, m *clients.ElbMember) {
	if f.Members[poolID] == nil {
		f.Members[poolID] = map[string]*clients.ElbMember{}
	}
	f.Members[poolID][m.ID] = m
}

func (f *FakeElbClient) record(name, id, poolID string) error {
	f.Ops = append(f.Ops, Op{Name: name, ID: id, PoolID: poolID})
	if err, ok := f.FailOn[name]; ok {
		delete(f.FailOn, name)
		return err
	}
	return nil
}

const (
	fakeMaxNameLen        = 64
	fakeMaxDescriptionLen = 255
)

func checkLimits(kind, name, description string) error {
	if len(name) > fakeMaxNameLen {
		return fmt.Errorf("fake elb: %s name %q is %d chars, limit %d", kind, name, len(name), fakeMaxNameLen)
	}
	if len(description) > fakeMaxDescriptionLen {
		return fmt.Errorf("fake elb: %s description is %d chars, limit %d", kind, len(description), fakeMaxDescriptionLen)
	}
	return nil
}

func notFound(kind, id string) error {
	return fmt.Errorf("%w: %s %s", clients.ErrElbNotFound, kind, id)
}

func (f *FakeElbClient) CreateEIP(_ context.Context, opts clients.ElbEIPCreateOpts) (*clients.ElbEIP, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("eip", opts.Name, ""); err != nil {
		return nil, err
	}
	if err := checkLimits("bandwidth", opts.BandwidthName, ""); err != nil {
		return nil, err
	}
	if err := f.record("CreateEIP", opts.Name, ""); err != nil {
		return nil, err
	}
	id := f.newID("eip")
	e := &clients.ElbEIP{ID: id, Name: opts.Name, Address: fmt.Sprintf("203.0.113.%d", f.nextID)}
	f.EIPs[id] = e
	return e, nil
}

func (f *FakeElbClient) GetEIP(_ context.Context, id string) (*clients.ElbEIP, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("GetEIP", id, ""); err != nil {
		return nil, err
	}
	e, ok := f.EIPs[id]
	if !ok {
		return nil, notFound("eip", id)
	}
	return e, nil
}

func (f *FakeElbClient) ListEIPs(_ context.Context) ([]clients.ElbEIP, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("ListEIPs", "", ""); err != nil {
		return nil, err
	}
	out := make([]clients.ElbEIP, 0, len(f.EIPs))
	for _, e := range f.EIPs {
		out = append(out, *e)
	}
	return out, nil
}

func (f *FakeElbClient) DeleteEIP(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeleteEIP", id, ""); err != nil {
		return err
	}
	if _, ok := f.EIPs[id]; !ok {
		return notFound("eip", id)
	}
	delete(f.EIPs, id)
	return nil
}

func (f *FakeElbClient) CreateLoadBalancer(_ context.Context, opts clients.ElbLoadBalancerCreateOpts) (*clients.ElbLoadBalancer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("load balancer", opts.Name, opts.Description); err != nil {
		return nil, err
	}
	if err := f.record("CreateLoadBalancer", opts.Name, ""); err != nil {
		return nil, err
	}
	id := f.newID("lb")
	lb := &clients.ElbLoadBalancer{
		ID:                 id,
		Name:               opts.Name,
		Description:        opts.Description,
		VipAddress:         fmt.Sprintf("10.0.0.%d", f.nextID),
		ProvisioningStatus: "ACTIVE",
		PublicIPIDs:        opts.PublicIPIDs,
	}
	f.LBs[id] = lb
	return lb, nil
}

func (f *FakeElbClient) GetLoadBalancer(_ context.Context, id string) (*clients.ElbLoadBalancer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("GetLoadBalancer", id, ""); err != nil {
		return nil, err
	}
	lb, ok := f.LBs[id]
	if !ok {
		return nil, notFound("loadbalancer", id)
	}
	return lb, nil
}

func (f *FakeElbClient) ListLoadBalancers(_ context.Context) ([]clients.ElbLoadBalancer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("ListLoadBalancers", "", ""); err != nil {
		return nil, err
	}
	out := make([]clients.ElbLoadBalancer, 0, len(f.LBs))
	for _, lb := range f.LBs {
		out = append(out, *lb)
	}
	return out, nil
}

func (f *FakeElbClient) DeleteLoadBalancer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeleteLoadBalancer", id, ""); err != nil {
		return err
	}
	if _, ok := f.LBs[id]; !ok {
		return notFound("loadbalancer", id)
	}
	delete(f.LBs, id)
	return nil
}

func (f *FakeElbClient) CreateListener(_ context.Context, opts clients.ElbListenerCreateOpts) (*clients.ElbListener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("listener", opts.Name, opts.Description); err != nil {
		return nil, err
	}
	if err := f.record("CreateListener", opts.Name, ""); err != nil {
		return nil, err
	}
	id := f.newID("listener")
	l := &clients.ElbListener{ID: id, Name: opts.Name, Description: opts.Description, LoadBalancerID: opts.LoadBalancerID, ProtocolPort: opts.ProtocolPort}
	f.Listeners[id] = l
	return l, nil
}

func (f *FakeElbClient) GetListener(_ context.Context, id string) (*clients.ElbListener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("GetListener", id, ""); err != nil {
		return nil, err
	}
	l, ok := f.Listeners[id]
	if !ok {
		return nil, notFound("listener", id)
	}
	return l, nil
}

func (f *FakeElbClient) ListListeners(_ context.Context, loadBalancerID string) ([]clients.ElbListener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("ListListeners", loadBalancerID, ""); err != nil {
		return nil, err
	}
	var out []clients.ElbListener
	for _, l := range f.Listeners {
		if l.LoadBalancerID == loadBalancerID {
			out = append(out, *l)
		}
	}
	return out, nil
}

func (f *FakeElbClient) DeleteListener(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeleteListener", id, ""); err != nil {
		return err
	}
	if _, ok := f.Listeners[id]; !ok {
		return notFound("listener", id)
	}
	delete(f.Listeners, id)
	return nil
}

func (f *FakeElbClient) CreatePool(_ context.Context, opts clients.ElbPoolCreateOpts) (*clients.ElbPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("pool", opts.Name, opts.Description); err != nil {
		return nil, err
	}
	if err := f.record("CreatePool", opts.Name, ""); err != nil {
		return nil, err
	}
	id := f.newID("pool")
	p := &clients.ElbPool{ID: id, Name: opts.Name, Description: opts.Description}
	f.Pools[id] = p
	f.Members[id] = map[string]*clients.ElbMember{}
	if l, ok := f.Listeners[opts.ListenerID]; ok {
		l.DefaultPoolID = id
	}
	return p, nil
}

func (f *FakeElbClient) GetPool(_ context.Context, id string) (*clients.ElbPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("GetPool", id, ""); err != nil {
		return nil, err
	}
	p, ok := f.Pools[id]
	if !ok {
		return nil, notFound("pool", id)
	}
	return p, nil
}

func (f *FakeElbClient) DeletePool(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeletePool", id, ""); err != nil {
		return err
	}
	if _, ok := f.Pools[id]; !ok {
		return notFound("pool", id)
	}
	delete(f.Pools, id)
	delete(f.Members, id)
	return nil
}

func (f *FakeElbClient) CreateMonitor(_ context.Context, opts clients.ElbMonitorCreateOpts) (*clients.ElbMonitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("monitor", opts.Name, ""); err != nil {
		return nil, err
	}
	if err := f.record("CreateMonitor", opts.Name, ""); err != nil {
		return nil, err
	}
	id := f.newID("monitor")
	m := &clients.ElbMonitor{ID: id, Name: opts.Name, PoolID: opts.PoolID}
	f.Monitors[id] = m
	if p, ok := f.Pools[opts.PoolID]; ok {
		p.MonitorID = id
	}
	return m, nil
}

func (f *FakeElbClient) GetMonitor(_ context.Context, id string) (*clients.ElbMonitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("GetMonitor", id, ""); err != nil {
		return nil, err
	}
	m, ok := f.Monitors[id]
	if !ok {
		return nil, notFound("monitor", id)
	}
	return m, nil
}

func (f *FakeElbClient) DeleteMonitor(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeleteMonitor", id, ""); err != nil {
		return err
	}
	if _, ok := f.Monitors[id]; !ok {
		return notFound("monitor", id)
	}
	delete(f.Monitors, id)
	return nil
}

func (f *FakeElbClient) ListMembers(_ context.Context, poolID string) ([]clients.ElbMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("ListMembers", "", poolID); err != nil {
		return nil, err
	}
	if _, ok := f.Pools[poolID]; !ok {
		return nil, notFound("pool", poolID)
	}
	out := make([]clients.ElbMember, 0, len(f.Members[poolID]))
	for _, m := range f.Members[poolID] {
		out = append(out, *m)
	}
	return out, nil
}

func (f *FakeElbClient) CreateMember(_ context.Context, poolID string, opts clients.ElbMemberCreateOpts) (*clients.ElbMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := checkLimits("member", opts.Name, ""); err != nil {
		return nil, err
	}
	if err := f.record("CreateMember", opts.Address, poolID); err != nil {
		return nil, err
	}
	if _, ok := f.Pools[poolID]; !ok {
		return nil, notFound("pool", poolID)
	}
	id := f.newID("member")
	m := &clients.ElbMember{ID: id, Name: opts.Name, Address: opts.Address, ProtocolPort: opts.ProtocolPort}
	f.addMember(poolID, m)
	return m, nil
}

func (f *FakeElbClient) DeleteMember(_ context.Context, poolID, memberID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("DeleteMember", memberID, poolID); err != nil {
		return err
	}
	if _, ok := f.Members[poolID][memberID]; !ok {
		return notFound("member", memberID)
	}
	delete(f.Members[poolID], memberID)
	return nil
}

var _ clients.ElbClient = (*FakeElbClient)(nil)
