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
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

const (
	testClusterName = "kmd-cluster"
	testUID         = "6f1c0a52-0000-4000-8000-000000000001"
)

var (
	testMarker = marker(testClusterName, testUID)
	testPart   = partName(testClusterName, testUID)
)

func newTestCluster() *infrav1.OpenStackCluster {
	return &infrav1.OpenStackCluster{
		ObjectMeta: metav1.ObjectMeta{Name: testClusterName, Namespace: "ns", UID: testUID},
		Spec: infrav1.OpenStackClusterSpec{
			APIServer: &infrav1.APIServer{
				ManagedLoadBalancer: &infrav1.APIServerLoadBalancer{
					Backend: infrav1.APIServerLoadBalancerBackendELBv3,
					ELB: &infrav1.APIServerLoadBalancerELB{
						AvailabilityZones: []string{"eu-de-01"},
						VIPSubnetCidrID:   "subnet-1",
						EIP:               infrav1.APIServerLoadBalancerELBEIP{BandwidthSize: 10, BandwidthShareType: "PER"},
					},
				},
			},
		},
	}
}

func newTestService(f *FakeElbClient) *Service {
	return NewServiceWithClient(f, logr.Discard())
}

func noopPersist(context.Context) error { return nil }

func elbStatus(c *infrav1.OpenStackCluster) infrav1.APIServerElbStatus {
	if c.Status.APIServerElb == nil {
		return infrav1.APIServerElbStatus{}
	}
	return *c.Status.APIServerElb
}

func lbID(c *infrav1.OpenStackCluster) string {
	if c.Status.APIServerManagedLoadBalancer == nil {
		return ""
	}
	return c.Status.APIServerManagedLoadBalancer.ID
}

// seedOwn creates a complete set of fork-owned parts directly in the fake and records their ids in status.
func seedOwn(t *testing.T, f *FakeElbClient, c *infrav1.OpenStackCluster) {
	t.Helper()
	ctx := context.Background()
	eip, err := f.CreateEIP(ctx, clients.ElbEIPCreateOpts{Name: testPart})
	if err != nil {
		t.Fatalf("seed eip: %v", err)
	}
	lb, err := f.CreateLoadBalancer(ctx, clients.ElbLoadBalancerCreateOpts{Name: testClusterName, Description: testMarker, PublicIPIDs: []string{eip.ID}})
	if err != nil {
		t.Fatalf("seed lb: %v", err)
	}
	l, err := f.CreateListener(ctx, clients.ElbListenerCreateOpts{Name: testClusterName, Description: testMarker, LoadBalancerID: lb.ID, ProtocolPort: APIServerPort})
	if err != nil {
		t.Fatalf("seed listener: %v", err)
	}
	p, err := f.CreatePool(ctx, clients.ElbPoolCreateOpts{Name: testClusterName, Description: testMarker, ListenerID: l.ID})
	if err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	m, err := f.CreateMonitor(ctx, clients.ElbMonitorCreateOpts{Name: testPart, PoolID: p.ID})
	if err != nil {
		t.Fatalf("seed monitor: %v", err)
	}
	c.Status.APIServerManagedLoadBalancer = &infrav1.LoadBalancer{Name: testClusterName, ID: lb.ID, IP: eip.Address, InternalIP: lb.VipAddress}
	c.Status.APIServerElb = &infrav1.APIServerElbStatus{EIPID: eip.ID, ListenerID: l.ID, PoolID: p.ID, MonitorID: m.ID}
	f.Ops = nil
}

func seedMember(t *testing.T, f *FakeElbClient, poolID, name, address string) string {
	t.Helper()
	m, err := f.CreateMember(context.Background(), poolID, clients.ElbMemberCreateOpts{Name: name, Address: address, ProtocolPort: APIServerPort})
	if err != nil {
		t.Fatalf("seed member: %v", err)
	}
	f.Ops = nil
	return m.ID
}

func opIndexes(f *FakeElbClient, name string) []int {
	var out []int
	for i, o := range f.Ops {
		if o.Name == name {
			out = append(out, i)
		}
	}
	return out
}

func sorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func equalSet(a, b []string) bool {
	return slices.Equal(sorted(a), sorted(b))
}

func hasCreateOp(f *FakeElbClient) []string {
	var out []string
	for _, n := range f.OpNames() {
		if strings.HasPrefix(n, "Create") {
			out = append(out, n)
		}
	}
	return out
}
