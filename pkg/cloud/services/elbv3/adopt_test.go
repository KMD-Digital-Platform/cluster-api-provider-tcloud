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
	"testing"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
)

func TestReconcileAdoptsUnpersistedParts(t *testing.T) {
	tests := []struct {
		name     string
		forget   func(c *infrav1.OpenStackCluster)
		noCreate string
		recorded func(c *infrav1.OpenStackCluster) string
		want     func(f *FakeElbClient, st infrav1.APIServerElbStatus, lb string) string
	}{
		{
			name:     "eip",
			forget:   func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.EIPID = "" },
			noCreate: "CreateEIP",
			recorded: func(c *infrav1.OpenStackCluster) string { return elbStatus(c).EIPID },
			want:     func(_ *FakeElbClient, st infrav1.APIServerElbStatus, _ string) string { return st.EIPID },
		},
		{
			name: "load balancer",
			forget: func(c *infrav1.OpenStackCluster) {
				c.Status.APIServerManagedLoadBalancer = nil
			},
			noCreate: "CreateLoadBalancer",
			recorded: lbID,
			want:     func(_ *FakeElbClient, _ infrav1.APIServerElbStatus, lb string) string { return lb },
		},
		{
			name:     "listener",
			forget:   func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.ListenerID = "" },
			noCreate: "CreateListener",
			recorded: func(c *infrav1.OpenStackCluster) string { return elbStatus(c).ListenerID },
			want:     func(_ *FakeElbClient, st infrav1.APIServerElbStatus, _ string) string { return st.ListenerID },
		},
		{
			name:     "pool",
			forget:   func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.PoolID = "" },
			noCreate: "CreatePool",
			recorded: func(c *infrav1.OpenStackCluster) string { return elbStatus(c).PoolID },
			want:     func(_ *FakeElbClient, st infrav1.APIServerElbStatus, _ string) string { return st.PoolID },
		},
		{
			name:     "monitor",
			forget:   func(c *infrav1.OpenStackCluster) { c.Status.APIServerElb.MonitorID = "" },
			noCreate: "CreateMonitor",
			recorded: func(c *infrav1.OpenStackCluster) string { return elbStatus(c).MonitorID },
			want:     func(_ *FakeElbClient, st infrav1.APIServerElbStatus, _ string) string { return st.MonitorID },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFakeElbClient()
			c := newTestCluster()
			seedOwn(t, f, c)
			oldStatus, oldLB := elbStatus(c), lbID(c)
			tt.forget(c)

			var persisted []string
			persist := func(context.Context) error { persisted = append(persisted, tt.recorded(c)); return nil }
			if err := newTestService(f).Reconcile(context.Background(), c, testClusterName, persist); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if n := len(f.OpsNamed(tt.noCreate)); n != 0 {
				t.Errorf("%s ops = %d, want 0 (adopt, not create)", tt.noCreate, n)
			}
			want := tt.want(f, oldStatus, oldLB)
			if got := tt.recorded(c); got != want {
				t.Errorf("recorded id = %q, want adopted %q", got, want)
			}
			if len(persisted) == 0 || persisted[0] != want {
				t.Errorf("first persist recorded %v, want the adopted id %q first", persisted, want)
			}
			for _, op := range f.Ops {
				if len(op.Name) >= 6 && op.Name[:6] == "Delete" {
					t.Errorf("unexpected %s", op)
				}
			}
		})
	}
}

func TestReconcileAdoptionNeedsExactlyOneMarkerMatch(t *testing.T) {
	t.Run("two marked load balancers is an error and creates nothing", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		c.Status.APIServerManagedLoadBalancer = nil
		c.Status.APIServerElb = &infrav1.APIServerElbStatus{EIPID: elbStatus(c).EIPID}
		eipID := ""
		for id := range f.EIPs {
			eipID = id
		}
		c.Status.APIServerElb.EIPID = eipID
		dup := *f.LBs[firstKey(f.LBs)]
		dup.ID = "lb-dup"
		f.LBs[dup.ID] = &dup
		f.Ops = nil

		err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
		if !errors.Is(err, ErrAmbiguousAdoption) {
			t.Fatalf("err = %v, want ErrAmbiguousAdoption", err)
		}
		if got := hasCreateOp(f); len(got) != 0 {
			t.Errorf("create ops = %v, want none", got)
		}
		if lbID(c) != "" {
			t.Errorf("status lb id = %q, want empty", lbID(c))
		}
	})

	t.Run("two marked eips is an error", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		dup := *f.EIPs[firstKey(f.EIPs)]
		dup.ID = "eip-dup"
		f.EIPs[dup.ID] = &dup
		c.Status.APIServerElb.EIPID = ""
		f.Ops = nil

		err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
		if !errors.Is(err, ErrAmbiguousAdoption) {
			t.Fatalf("err = %v, want ErrAmbiguousAdoption", err)
		}
		if got := hasCreateOp(f); len(got) != 0 {
			t.Errorf("create ops = %v, want none", got)
		}
	})

	t.Run("foreign load balancer without the uid marker is never adopted", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		own := lbID(c)
		delete(f.LBs, own)
		delete(f.Listeners, elbStatus(c).ListenerID)
		delete(f.Pools, elbStatus(c).PoolID)
		delete(f.Monitors, elbStatus(c).MonitorID)
		c.Status.APIServerManagedLoadBalancer = nil
		foreign := f.ForeignLoadBalancer(testClusterName)
		f.LBs[foreign].Description = marker(testClusterName, "someone-elses-uid")
		f.LBs[foreign].PublicIPIDs = []string{elbStatus(c).EIPID}
		f.Ops = nil

		if err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if lbID(c) == foreign || lbID(c) == "" {
			t.Errorf("status lb id = %q, want a newly created one", lbID(c))
		}
		if n := len(f.OpsNamed("CreateLoadBalancer")); n != 1 {
			t.Errorf("CreateLoadBalancer ops = %d, want 1", n)
		}
		if touched := f.ForeignTouched(); len(touched) != 0 {
			t.Errorf("foreign objects touched: %v", touched)
		}
	})

	t.Run("a marked load balancer bound to another eip is not adopted", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		f.LBs[lbID(c)].PublicIPIDs = []string{"some-other-eip"}
		c.Status.APIServerManagedLoadBalancer = nil
		f.Ops = nil

		err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
		if !errors.Is(err, ErrPartMismatch) {
			t.Fatalf("err = %v, want ErrPartMismatch", err)
		}
		if got := hasCreateOp(f); len(got) != 0 {
			t.Errorf("create ops = %v, want none", got)
		}
	})
}

func TestReconcileMismatchIsAnErrorAndTouchesNothing(t *testing.T) {
	tests := []struct {
		name   string
		break_ func(f *FakeElbClient, c *infrav1.OpenStackCluster)
	}{
		{
			name: "listener on another load balancer",
			break_: func(f *FakeElbClient, c *infrav1.OpenStackCluster) {
				f.Listeners[elbStatus(c).ListenerID].LoadBalancerID = "other-lb"
			},
		},
		{
			name: "pool is not the default pool of the listener",
			break_: func(f *FakeElbClient, c *infrav1.OpenStackCluster) {
				f.Listeners[elbStatus(c).ListenerID].DefaultPoolID = "other-pool"
			},
		},
		{
			name: "monitor on another pool",
			break_: func(f *FakeElbClient, c *infrav1.OpenStackCluster) {
				f.Monitors[elbStatus(c).MonitorID].PoolID = "other-pool"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFakeElbClient()
			c := newTestCluster()
			seedOwn(t, f, c)
			before := elbStatus(c)
			tt.break_(f, c)
			f.Ops = nil

			err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("err = %v, want ErrPartMismatch", err)
			}
			for _, n := range f.OpNames() {
				if len(n) >= 6 && (n[:6] == "Delete" || n[:6] == "Create") {
					t.Errorf("mutating call %s on mismatch; ops %v", n, f.OpNames())
				}
			}
			if elbStatus(c) != before {
				t.Errorf("status changed to %+v, want %+v", elbStatus(c), before)
			}
		})
	}
}

func firstKey[V any](m map[string]V) string {
	for k := range m {
		return k
	}
	return ""
}
