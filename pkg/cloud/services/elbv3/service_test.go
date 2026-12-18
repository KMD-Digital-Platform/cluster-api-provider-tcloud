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
	"slices"
	"strings"
	"testing"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

type persistSnapshot struct {
	status    infrav1.APIServerElbStatus
	lbID      string
	createOps int
}

func recordingPersist(f *FakeElbClient, c *infrav1.OpenStackCluster, snaps *[]persistSnapshot) StatusPersister {
	return func(context.Context) error {
		*snaps = append(*snaps, persistSnapshot{status: elbStatus(c), lbID: lbID(c), createOps: len(hasCreateOp(f))})
		return nil
	}
}

func TestReconcileCreatesFromNothing(t *testing.T) {
	f := NewFakeElbClient()
	c := newTestCluster()
	var snaps []persistSnapshot
	if err := newTestService(f).Reconcile(context.Background(), c, testClusterName, recordingPersist(f, c, &snaps)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	wantOrder := []string{"CreateEIP", "CreateLoadBalancer", "CreateListener", "CreatePool", "CreateMonitor"}
	if got := hasCreateOp(f); !slices.Equal(got, wantOrder) {
		t.Fatalf("create order = %v, want %v", got, wantOrder)
	}

	t.Run("each id is persisted right after its create", func(t *testing.T) {
		if len(snaps) < len(wantOrder) {
			t.Fatalf("persist called %d times, want at least %d", len(snaps), len(wantOrder))
		}
		first := map[int]persistSnapshot{}
		for _, s := range snaps {
			if _, ok := first[s.createOps]; !ok {
				first[s.createOps] = s
			}
		}
		checks := []struct {
			creates int
			ok      func(persistSnapshot) bool
			what    string
		}{
			{1, func(s persistSnapshot) bool { return s.status.EIPID != "" }, "eipID"},
			{2, func(s persistSnapshot) bool { return s.lbID != "" }, "load balancer id"},
			{3, func(s persistSnapshot) bool { return s.status.ListenerID != "" }, "listenerID"},
			{4, func(s persistSnapshot) bool { return s.status.PoolID != "" }, "poolID"},
			{5, func(s persistSnapshot) bool { return s.status.MonitorID != "" }, "monitorID"},
		}
		for _, ch := range checks {
			s, ok := first[ch.creates]
			if !ok {
				t.Errorf("no persist between create %d and create %d", ch.creates, ch.creates+1)
				continue
			}
			if !ch.ok(s) {
				t.Errorf("after create %d, %s not persisted: %+v", ch.creates, ch.what, s)
			}
		}
	})

	t.Run("status carries the ids and endpoint", func(t *testing.T) {
		st := elbStatus(c)
		if st.EIPID == "" || st.ListenerID == "" || st.PoolID == "" || st.MonitorID == "" || lbID(c) == "" {
			t.Fatalf("incomplete status: %+v lb=%q", st, lbID(c))
		}
		lb := c.Status.APIServerManagedLoadBalancer
		if lb.IP != f.EIPs[st.EIPID].Address {
			t.Errorf("status IP = %q, want EIP address %q", lb.IP, f.EIPs[st.EIPID].Address)
		}
		if lb.InternalIP == "" {
			t.Errorf("status internalIP empty")
		}
	})

	t.Run("LB is created with the EIP id", func(t *testing.T) {
		lb := f.LBs[lbID(c)]
		if lb == nil || !slices.Equal(lb.PublicIPIDs, []string{elbStatus(c).EIPID}) {
			t.Fatalf("lb = %+v, want publicip_ids [%s]", lb, elbStatus(c).EIPID)
		}
	})

	t.Run("names and descriptions carry the cluster identity", func(t *testing.T) {
		st := elbStatus(c)
		named := map[string][2]string{
			"eip":      {f.OpsNamed("CreateEIP")[0].ID, ""},
			"lb":       {f.LBs[lbID(c)].Name, f.LBs[lbID(c)].Description},
			"listener": {f.Listeners[st.ListenerID].Name, f.Listeners[st.ListenerID].Description},
			"pool":     {f.Pools[st.PoolID].Name, f.Pools[st.PoolID].Description},
			"monitor":  {f.Monitors[st.MonitorID].Name, ""},
		}
		for kind, nd := range named {
			want := testClusterName
			if kind == "eip" || kind == "monitor" {
				want = testUID
			}
			if !strings.Contains(nd[0], want) {
				t.Errorf("%s name %q lacks %q", kind, nd[0], want)
			}
		}
		for _, kind := range []string{"lb", "listener", "pool"} {
			if !strings.Contains(named[kind][1], testClusterName) {
				t.Errorf("%s description %q lacks cluster name %q", kind, named[kind][1], testClusterName)
			}
		}
	})

	t.Run("second pass makes no create op", func(t *testing.T) {
		f.Ops = nil
		if err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist); err != nil {
			t.Fatalf("second Reconcile: %v", err)
		}
		if got := hasCreateOp(f); len(got) != 0 {
			t.Errorf("create ops on idempotent pass: %v", got)
		}
	})
}

func TestReconcileRecreatesMissingParts(t *testing.T) {
	tests := []struct {
		name   string
		remove func(f *FakeElbClient, st infrav1.APIServerElbStatus, lb string)
		wantOp string
		newID  func(c *infrav1.OpenStackCluster) string
		oldID  func(st infrav1.APIServerElbStatus, lb string) string
	}{
		{
			name: "load balancer",
			remove: func(f *FakeElbClient, st infrav1.APIServerElbStatus, lb string) {
				delete(f.LBs, lb)
				delete(f.Listeners, st.ListenerID)
				delete(f.Pools, st.PoolID)
				delete(f.Monitors, st.MonitorID)
			},
			wantOp: "CreateLoadBalancer",
			newID:  lbID,
			oldID:  func(_ infrav1.APIServerElbStatus, lb string) string { return lb },
		},
		{
			name: "listener",
			remove: func(f *FakeElbClient, st infrav1.APIServerElbStatus, _ string) {
				delete(f.Listeners, st.ListenerID)
				delete(f.Pools, st.PoolID)
				delete(f.Monitors, st.MonitorID)
			},
			wantOp: "CreateListener",
			newID:  func(c *infrav1.OpenStackCluster) string { return elbStatus(c).ListenerID },
			oldID:  func(st infrav1.APIServerElbStatus, _ string) string { return st.ListenerID },
		},
		{
			name: "pool",
			remove: func(f *FakeElbClient, st infrav1.APIServerElbStatus, _ string) {
				delete(f.Pools, st.PoolID)
				delete(f.Monitors, st.MonitorID)
			},
			wantOp: "CreatePool",
			newID:  func(c *infrav1.OpenStackCluster) string { return elbStatus(c).PoolID },
			oldID:  func(st infrav1.APIServerElbStatus, _ string) string { return st.PoolID },
		},
		{
			name:   "monitor",
			remove: func(f *FakeElbClient, st infrav1.APIServerElbStatus, _ string) { delete(f.Monitors, st.MonitorID) },
			wantOp: "CreateMonitor",
			newID:  func(c *infrav1.OpenStackCluster) string { return elbStatus(c).MonitorID },
			oldID:  func(st infrav1.APIServerElbStatus, _ string) string { return st.MonitorID },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFakeElbClient()
			c := newTestCluster()
			seedOwn(t, f, c)
			oldStatus, oldLB := elbStatus(c), lbID(c)
			tt.remove(f, oldStatus, oldLB)

			if err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if n := len(f.OpsNamed(tt.wantOp)); n != 1 {
				t.Errorf("%s ops = %d, want 1; ops %v", tt.wantOp, n, f.OpNames())
			}
			if n := len(f.OpsNamed("CreateEIP")); n != 0 {
				t.Errorf("CreateEIP ops = %d, want 0", n)
			}
			if got, old := tt.newID(c), tt.oldID(oldStatus, oldLB); got == "" || got == old {
				t.Errorf("id after recreate = %q, old %q; want a new id", got, old)
			}
			if elbStatus(c).EIPID != oldStatus.EIPID {
				t.Errorf("eipID changed to %q", elbStatus(c).EIPID)
			}
		})
	}
}

func TestReconcileMissingEIPIsAnErrorNeverANewEIP(t *testing.T) {
	f := NewFakeElbClient()
	c := newTestCluster()
	seedOwn(t, f, c)
	gone := elbStatus(c).EIPID
	delete(f.EIPs, gone)

	err := newTestService(f).Reconcile(context.Background(), c, testClusterName, noopPersist)
	if !errors.Is(err, ErrEIPMissing) {
		t.Fatalf("err = %v, want ErrEIPMissing", err)
	}
	if n := len(f.OpsNamed("CreateEIP")); n != 0 {
		t.Errorf("CreateEIP ops = %d, want 0", n)
	}
	if got := elbStatus(c).EIPID; got != gone {
		t.Errorf("eipID = %q, want unchanged %q", got, gone)
	}
}

func TestDelete(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes members, monitor, pool, listener, LB, EIP in order", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		seedMember(t, f, c.Status.APIServerElb.PoolID, "m1", "10.0.0.1")
		if err := newTestService(f).Delete(ctx, c, noopPersist); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		var deletes []string
		for _, n := range f.OpNames() {
			if strings.HasPrefix(n, "Delete") {
				deletes = append(deletes, n)
			}
		}
		want := []string{"DeleteMember", "DeleteMonitor", "DeletePool", "DeleteListener", "DeleteLoadBalancer", "DeleteEIP"}
		if !slices.Equal(deletes, want) {
			t.Errorf("delete order = %v, want %v", deletes, want)
		}
		if len(f.EIPs)+len(f.LBs)+len(f.Listeners)+len(f.Pools)+len(f.Monitors) != 0 {
			t.Errorf("objects left: eips=%d lbs=%d listeners=%d pools=%d monitors=%d", len(f.EIPs), len(f.LBs), len(f.Listeners), len(f.Pools), len(f.Monitors))
		}
		if st := elbStatus(c); st != (infrav1.APIServerElbStatus{}) {
			t.Errorf("status ids not cleared: %+v", st)
		}
	})

	t.Run("tolerates objects that are already gone", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		st := elbStatus(c)
		delete(f.Listeners, st.ListenerID)
		delete(f.LBs, lbID(c))
		if err := newTestService(f).Delete(ctx, c, noopPersist); err != nil {
			t.Fatalf("Delete with missing objects: %v", err)
		}
		if _, ok := f.EIPs[st.EIPID]; ok {
			t.Errorf("EIP still present after Delete")
		}
	})

	t.Run("nothing in status makes no call", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		if err := newTestService(f).Delete(ctx, c, noopPersist); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if len(f.Ops) != 0 {
			t.Errorf("ops = %v, want none", f.Ops)
		}
	})
}

func TestForeignObjectsAreNeverTouched(t *testing.T) {
	ctx := context.Background()
	seedForeign := func(f *FakeElbClient) (eip, lb, pool, member string) {
		eip = f.ForeignEIP("198.51.100.1")
		lb = f.ForeignLoadBalancer(testClusterName)
		pool = f.ForeignPool(testClusterName)
		member = f.ForeignMember(pool, "10.0.0.1", APIServerPort)
		f.Ops = nil
		return eip, lb, pool, member
	}
	assertUntouched := func(t *testing.T, f *FakeElbClient, eip, lb, pool, member string) {
		t.Helper()
		if touched := f.ForeignTouched(); len(touched) != 0 {
			t.Errorf("foreign objects touched: %v", touched)
		}
		if f.EIPs[eip] == nil || f.LBs[lb] == nil || f.Pools[pool] == nil || f.Members[pool][member] == nil {
			t.Errorf("a foreign object disappeared")
		}
		if len(f.Ops) == 0 {
			t.Errorf("no ops recorded; the operation did nothing")
		}
	}

	t.Run("Reconcile", func(t *testing.T) {
		f := NewFakeElbClient()
		eip, lb, pool, member := seedForeign(f)
		c := newTestCluster()
		if err := newTestService(f).Reconcile(ctx, c, testClusterName, noopPersist); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		assertUntouched(t, f, eip, lb, pool, member)
	})
	t.Run("SyncMembers", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		eip, lb, pool, member := seedForeign(f)
		machines := []MachineView{{Name: "m1", IP: "10.0.0.2", Ready: true}}
		if _, err := newTestService(f).SyncMembers(ctx, c, machines, false); err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		assertUntouched(t, f, eip, lb, pool, member)
	})
	t.Run("Delete", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		eip, lb, pool, member := seedForeign(f)
		if err := newTestService(f).Delete(ctx, c, noopPersist); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		assertUntouched(t, f, eip, lb, pool, member)
	})
}

var _ clients.ElbClient = (*FakeElbClient)(nil)

func TestReconcileNamesAndDescriptionsStayWithinLimits(t *testing.T) {
	long := strings.Repeat("n", 63) + "-" + strings.Repeat("c", 253)
	tests := []struct {
		name                string
		clusterResourceName string
	}{
		{"tenant namespace and name", "ddip-computing-tenants-lkth-poc"},
		{"longest namespace and name", long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFakeElbClient()
			c := newTestCluster()
			if err := newTestService(f).Reconcile(context.Background(), c, tt.clusterResourceName, noopPersist); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			for _, lb := range f.LBs {
				if !strings.Contains(lb.Description, testUID) {
					t.Errorf("lb description %q lacks the cluster uid", lb.Description)
				}
			}

			c.Status.APIServerElb = nil
			c.Status.APIServerManagedLoadBalancer = nil
			f.Ops = nil
			if err := newTestService(f).Reconcile(context.Background(), c, tt.clusterResourceName, noopPersist); err != nil {
				t.Fatalf("adopting Reconcile: %v", err)
			}
			if got := hasCreateOp(f); len(got) != 0 {
				t.Errorf("create ops after adoption = %v, want none", got)
			}
		})
	}
}
