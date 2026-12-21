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
	"errors"
	"strings"
	"testing"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

// The marker format is what 1771cc40 wrote on the live load balancer; it must keep being read.
func TestMarkerFormatIsPinned(t *testing.T) {
	tests := []struct {
		name    string
		cluster string
		want    string
	}{
		{"plain", testClusterName, "cluster kmd-cluster (uid " + testUID + ")"},
		{"long name is cut, uid stays whole", strings.Repeat("n", 400), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := marker(tt.cluster, testUID)
			if tt.want != "" && got != tt.want {
				t.Errorf("marker = %q, want %q", got, tt.want)
			}
			if len(got) > maxDescriptionLen {
				t.Errorf("marker length %d exceeds %d", len(got), maxDescriptionLen)
			}
			if !strings.HasSuffix(got, " (uid "+testUID+")") {
				t.Errorf("marker %q lost the whole uid", got)
			}
		})
	}
}

// Parts written with the literal strings of 1771cc40 (not built through marker()) are still adopted.
func TestReconcileAdoptsParts1771cc40Wrote(t *testing.T) {
	const legacyMarker = "cluster " + testClusterName + " (uid " + testUID + ")"
	const legacyPart = "capo-" + testUID
	ctx := context.Background()
	f := NewFakeElbClient()
	c := newTestCluster()

	eip, _ := f.CreateEIP(ctx, clients.ElbEIPCreateOpts{Name: legacyPart})
	lb, _ := f.CreateLoadBalancer(ctx, clients.ElbLoadBalancerCreateOpts{Name: testClusterName, Description: legacyMarker, PublicIPIDs: []string{eip.ID}})
	l, _ := f.CreateListener(ctx, clients.ElbListenerCreateOpts{Name: testClusterName, Description: legacyMarker, LoadBalancerID: lb.ID, ProtocolPort: APIServerPort})
	p, _ := f.CreatePool(ctx, clients.ElbPoolCreateOpts{Name: testClusterName, Description: legacyMarker, ListenerID: l.ID})
	m, _ := f.CreateMonitor(ctx, clients.ElbMonitorCreateOpts{Name: legacyPart, PoolID: p.ID})
	f.Ops = nil

	if err := newTestService(f).Reconcile(ctx, c, testClusterName, noopPersist); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := hasCreateOp(f); len(got) != 0 {
		t.Errorf("create ops = %v, want none (all adopted)", got)
	}
	st := elbStatus(c)
	if st.EIPID != eip.ID || lbID(c) != lb.ID || st.ListenerID != l.ID || st.PoolID != p.ID || st.MonitorID != m.ID {
		t.Errorf("status = %+v lb=%q, want the legacy ids", st, lbID(c))
	}
}

// A description that carries the marker is not enough: the part must also carry the name the fork gives it.
func TestReconcileDoesNotAdoptMarkedPartWithForeignName(t *testing.T) {
	tests := []struct {
		name   string
		forget func(c *infrav1.OpenStackCluster)
		rename func(f *FakeElbClient, c *infrav1.OpenStackCluster, saved infrav1.APIServerElbStatus, lb string)
	}{
		{
			name:   "load balancer",
			forget: func(c *infrav1.OpenStackCluster) { c.Status.APIServerManagedLoadBalancer = nil },
			rename: func(f *FakeElbClient, _ *infrav1.OpenStackCluster, _ infrav1.APIServerElbStatus, lb string) {
				f.LBs[lb].Name = "someone-elses-lb"
			},
		},
		{
			name:   "listener",
			forget: func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.ListenerID = "" },
			rename: func(f *FakeElbClient, _ *infrav1.OpenStackCluster, st infrav1.APIServerElbStatus, _ string) {
				f.Listeners[st.ListenerID].Name = "someone-elses-listener"
			},
		},
		{
			name:   "pool",
			forget: func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.PoolID = "" },
			rename: func(f *FakeElbClient, _ *infrav1.OpenStackCluster, st infrav1.APIServerElbStatus, _ string) {
				f.Pools[st.PoolID].Name = "someone-elses-pool"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFakeElbClient()
			c := newTestCluster()
			seedOwn(t, f, c)
			saved, lb := elbStatus(c), lbID(c)
			tt.rename(f, c, saved, lb)
			tt.forget(c)

			err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("err = %v, want ErrPartMismatch", err)
			}
			if got := hasCreateOp(f); len(got) != 0 {
				t.Errorf("create ops = %v, want none", got)
			}
			for _, n := range f.OpNames() {
				if strings.HasPrefix(n, "Delete") {
					t.Errorf("unexpected %s", n)
				}
			}
		})
	}
}
