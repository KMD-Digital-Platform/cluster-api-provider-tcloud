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
	"testing"
	"time"

	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

func TestPlanMembers(t *testing.T) {
	member := func(id, ip string) clients.ElbMember {
		return clients.ElbMember{ID: id, Address: ip, ProtocolPort: APIServerPort}
	}
	tests := []struct {
		name            string
		machines        []MachineView
		members         []clients.ElbMember
		clusterDeleting bool
		wantAdd         []string
		wantRemove      []string
		wantBlocked     []string
	}{
		{
			name:     "ready machine without member is added",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
			wantAdd:  []string{"10.0.0.1"},
		},
		{
			name:     "ready machine with member adds nothing",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
			members:  []clients.ElbMember{member("a", "10.0.0.1")},
		},
		{
			name:     "not-ready machine adds nothing",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1"}},
		},
		{
			name:     "deleting machine without member is not added even if ready",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true, Deleting: true}},
		},
		{
			name: "duplicate machine IPs add once",
			machines: []MachineView{
				{Name: "m1", IP: "10.0.0.1", Ready: true},
				{Name: "m2", IP: "10.0.0.1", Ready: true},
			},
			wantAdd: []string{"10.0.0.1"},
		},
		{
			name: "replacement plans add and remove together",
			machines: []MachineView{
				{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "new", IP: "10.0.0.2", Ready: true},
			},
			members:    []clients.ElbMember{member("a", "10.0.0.1")},
			wantAdd:    []string{"10.0.0.2"},
			wantRemove: []string{"a"},
		},
		{
			name: "deleting machine member is kept while no other ready member exists",
			machines: []MachineView{
				{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "new", IP: "10.0.0.2"},
			},
			members:     []clients.ElbMember{member("a", "10.0.0.1")},
			wantBlocked: []string{"old"},
		},
		{
			name: "deleting machine member is removed when another ready member exists",
			machines: []MachineView{
				{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "other", IP: "10.0.0.2", Ready: true},
			},
			members:    []clients.ElbMember{member("a", "10.0.0.1"), member("b", "10.0.0.2")},
			wantRemove: []string{"a"},
		},
		{
			name: "deleting machines do not count toward the floor",
			machines: []MachineView{
				{Name: "d1", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "d2", IP: "10.0.0.2", Ready: true, Deleting: true},
			},
			members:     []clients.ElbMember{member("a", "10.0.0.1"), member("b", "10.0.0.2")},
			wantBlocked: []string{"d1", "d2"},
		},
		{
			name:            "cluster deleting removes the last member",
			machines:        []MachineView{{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true}},
			members:         []clients.ElbMember{member("a", "10.0.0.1")},
			clusterDeleting: true,
			wantRemove:      []string{"a"},
		},
		{
			name:       "member matching no machine is removed",
			machines:   []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
			members:    []clients.ElbMember{member("a", "10.0.0.1"), member("stale", "10.9.9.9")},
			wantRemove: []string{"stale"},
		},
		{
			name:     "members on other ports are ignored",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
			members: []clients.ElbMember{
				member("a", "10.0.0.1"),
				{ID: "other", Address: "10.9.9.9", ProtocolPort: 22623},
			},
		},
		{
			name:    "no visible machine removes nothing",
			members: []clients.ElbMember{member("a", "10.0.0.1")},
		},
		{
			name:            "no visible machine removes members when the cluster is deleting",
			members:         []clients.ElbMember{member("a", "10.0.0.1")},
			clusterDeleting: true,
			wantRemove:      []string{"a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := PlanMembers(tt.machines, tt.members, tt.clusterDeleting)
			var gotAdd, gotRemove []string
			for _, a := range plan.Add {
				gotAdd = append(gotAdd, a.IP)
			}
			for _, r := range plan.Remove {
				gotRemove = append(gotRemove, r.Member.ID)
			}
			if tt.clusterDeleting {
				gotAdd, tt.wantAdd = nil, nil
			}
			if !equalSet(gotAdd, tt.wantAdd) {
				t.Errorf("add = %v, want %v", gotAdd, tt.wantAdd)
			}
			if !equalSet(gotRemove, tt.wantRemove) {
				t.Errorf("remove = %v, want %v", gotRemove, tt.wantRemove)
			}
			if !equalSet(plan.Blocked, tt.wantBlocked) {
				t.Errorf("blocked = %v, want %v", plan.Blocked, tt.wantBlocked)
			}
		})
	}
}

func TestPlanMembersOrphanRemoveHasNoMachine(t *testing.T) {
	plan := PlanMembers(
		[]MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
		[]clients.ElbMember{{ID: "stale", Address: "10.9.9.9", ProtocolPort: APIServerPort}},
		false,
	)
	if len(plan.Remove) != 1 || plan.Remove[0].Machine != "" {
		t.Fatalf("remove = %+v, want one action with empty Machine", plan.Remove)
	}
}

func TestSyncMembers(t *testing.T) {
	ctx := context.Background()

	t.Run("replacement creates every member before deleting any", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		seedMember(t, f, c.Status.APIServerElb.PoolID, "old", "10.0.0.1")
		machines := []MachineView{
			{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true},
			{Name: "new", IP: "10.0.0.2", Ready: true},
		}
		res, err := newTestService(f).SyncMembers(ctx, c, machines, false)
		if err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		creates, deletes := opIndexes(f, "CreateMember"), opIndexes(f, "DeleteMember")
		if len(creates) != 1 || len(deletes) != 1 {
			t.Fatalf("ops = %v, want one CreateMember and one DeleteMember", f.Ops)
		}
		if creates[0] > deletes[0] {
			t.Errorf("DeleteMember at %d before CreateMember at %d", deletes[0], creates[0])
		}
		if got := f.MemberAddresses(c.Status.APIServerElb.PoolID); !equalSet(got, []string{"10.0.0.2"}) {
			t.Errorf("members = %v, want [10.0.0.2]", got)
		}
		if res.MachineBlocked("old") {
			t.Errorf("old reported blocked after its member was removed")
		}
	})

	t.Run("deleting machine is blocked while it is the only ready member", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		seedMember(t, f, c.Status.APIServerElb.PoolID, "old", "10.0.0.1")
		machines := []MachineView{
			{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true},
			{Name: "new", IP: "10.0.0.2"},
		}
		res, err := newTestService(f).SyncMembers(ctx, c, machines, false)
		if err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		if !res.MachineBlocked("old") {
			t.Errorf("MachineBlocked(old) = false, want true; result %+v", res)
		}
		if res.MachineBlocked("new") {
			t.Errorf("MachineBlocked(new) = true, want false")
		}
		if n := len(f.OpsNamed("DeleteMember")); n != 0 {
			t.Errorf("DeleteMember ops = %d, want 0", n)
		}
	})

	t.Run("cluster deleting removes the member and unblocks the machine", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		seedMember(t, f, c.Status.APIServerElb.PoolID, "old", "10.0.0.1")
		machines := []MachineView{{Name: "old", IP: "10.0.0.1", Ready: true, Deleting: true}}
		res, err := newTestService(f).SyncMembers(ctx, c, machines, true)
		if err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		if res.MachineBlocked("old") {
			t.Errorf("MachineBlocked(old) = true, want false")
		}
		if got := f.MemberAddresses(c.Status.APIServerElb.PoolID); len(got) != 0 {
			t.Errorf("members = %v, want none", got)
		}
	})

	t.Run("member matching no machine is removed from the own pool", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		seedMember(t, f, c.Status.APIServerElb.PoolID, "stale", "10.9.9.9")
		machines := []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}}
		if _, err := newTestService(f).SyncMembers(ctx, c, machines, false); err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		if got := f.MemberAddresses(c.Status.APIServerElb.PoolID); !equalSet(got, []string{"10.0.0.1"}) {
			t.Errorf("members = %v, want [10.0.0.1]", got)
		}
	})

	t.Run("operates only on the pool recorded in status", func(t *testing.T) {
		f := NewFakeElbClient()
		c := newTestCluster()
		seedOwn(t, f, c)
		own := c.Status.APIServerElb.PoolID
		foreignPool := f.ForeignPool("someone-else")
		f.ForeignMember(foreignPool, "10.7.7.7", APIServerPort)
		machines := []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}}
		if _, err := newTestService(f).SyncMembers(ctx, c, machines, false); err != nil {
			t.Fatalf("SyncMembers: %v", err)
		}
		if len(f.Ops) == 0 {
			t.Fatalf("no ops recorded")
		}
		for _, o := range f.Ops {
			if o.PoolID != own {
				t.Errorf("op %s touched pool %q, want only %q", o, o.PoolID, own)
			}
		}
	})
}

func TestPlanMembersOrphanRemovalGuards(t *testing.T) {
	stale := clients.ElbMember{ID: "stale", Address: "10.9.9.9", ProtocolPort: APIServerPort}
	own := clients.ElbMember{ID: "a", Address: "10.0.0.1", ProtocolPort: APIServerPort}
	tests := []struct {
		name            string
		machines        []MachineView
		clusterDeleting bool
		wantRemove      []string
		wantSkipped     bool
	}{
		{
			name: "a control plane view without an IP blocks orphan removal",
			machines: []MachineView{
				{Name: "m1", IP: "10.0.0.1", Ready: true},
				{Name: "m2", Ready: true},
			},
			wantSkipped: true,
		},
		{
			name:     "orphan removal keeps the Ready floor",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1"}},
		},
		{
			name:     "orphan removal keeps the Ready floor when the only machine is deleting",
			machines: []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true, Deleting: true}},
		},
		{
			name:       "orphan is removed when a Ready machine holds the floor",
			machines:   []MachineView{{Name: "m1", IP: "10.0.0.1", Ready: true}},
			wantRemove: []string{"stale"},
		},
		{
			name:            "cluster deleting removes orphans without the floor",
			machines:        []MachineView{{Name: "m1", Ready: true}},
			clusterDeleting: true,
			wantRemove:      []string{"a", "stale"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := PlanMembers(tt.machines, []clients.ElbMember{own, stale}, tt.clusterDeleting)
			var gotRemove []string
			for _, r := range plan.Remove {
				if r.Member.ID == "stale" || tt.clusterDeleting {
					gotRemove = append(gotRemove, r.Member.ID)
				}
			}
			if !equalSet(gotRemove, tt.wantRemove) {
				t.Errorf("remove = %v, want %v", gotRemove, tt.wantRemove)
			}
			if plan.OrphansSkipped != tt.wantSkipped {
				t.Errorf("OrphansSkipped = %v, want %v", plan.OrphansSkipped, tt.wantSkipped)
			}
		})
	}
}

func TestSyncMembersSkipsOrphansWhileAViewHasNoIP(t *testing.T) {
	f := NewFakeElbClient()
	c := newTestCluster()
	seedOwn(t, f, c)
	pool := elbStatus(c).PoolID
	seedMember(t, f, pool, "stale", "10.9.9.9")

	res, err := newTestService(f).SyncMembers(context.Background(), c, []MachineView{
		{Name: "m1", IP: "10.0.0.1", Ready: true},
		{Name: "m2", Ready: true},
	}, false)
	if err != nil {
		t.Fatalf("SyncMembers: %v", err)
	}
	if !res.OrphansSkipped {
		t.Errorf("OrphansSkipped = false, want true")
	}
	if n := len(f.OpsNamed("DeleteMember")); n != 0 {
		t.Errorf("DeleteMember ops = %d, want 0", n)
	}
}

func TestPlanMembersFloorCountsOnlyCAPIReadyMachines(t *testing.T) {
	member := func(id, ip string) clients.ElbMember {
		return clients.ElbMember{ID: id, Address: ip, ProtocolPort: APIServerPort}
	}
	tests := []struct {
		name        string
		machines    []MachineView
		members     []clients.ElbMember
		wantAdd     []string
		wantRemove  []string
		wantBlocked []string
	}{
		{
			name: "deleting member is kept when the reconciled machine is only add eligible",
			machines: []MachineView{
				{Name: "a", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "b", IP: "10.0.0.2"},
				{Name: "c", IP: "10.0.0.3"},
				{Name: "d", IP: "10.0.0.4", AddEligible: true},
			},
			members:     []clients.ElbMember{member("ma", "10.0.0.1")},
			wantAdd:     []string{"10.0.0.4"},
			wantBlocked: []string{"a"},
		},
		{
			name: "deleting member is removed when another machine is CAPI Ready",
			machines: []MachineView{
				{Name: "a", IP: "10.0.0.1", Ready: true, Deleting: true},
				{Name: "b", IP: "10.0.0.2", Ready: true},
				{Name: "c", IP: "10.0.0.3"},
				{Name: "d", IP: "10.0.0.4", AddEligible: true},
			},
			members:    []clients.ElbMember{member("ma", "10.0.0.1"), member("mb", "10.0.0.2")},
			wantAdd:    []string{"10.0.0.4"},
			wantRemove: []string{"ma"},
		},
		{
			name: "orphan is kept when only an add eligible machine could hold the floor",
			machines: []MachineView{
				{Name: "d", IP: "10.0.0.4", AddEligible: true},
			},
			members: []clients.ElbMember{member("stale", "10.9.9.9")},
			wantAdd: []string{"10.0.0.4"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := PlanMembers(tt.machines, tt.members, false)
			var gotAdd, gotRemove []string
			for _, a := range plan.Add {
				gotAdd = append(gotAdd, a.IP)
			}
			for _, r := range plan.Remove {
				gotRemove = append(gotRemove, r.Member.ID)
			}
			if !equalSet(gotAdd, tt.wantAdd) {
				t.Errorf("add = %v, want %v", gotAdd, tt.wantAdd)
			}
			if !equalSet(gotRemove, tt.wantRemove) {
				t.Errorf("remove = %v, want %v", gotRemove, tt.wantRemove)
			}
			if !equalSet(plan.Blocked, tt.wantBlocked) {
				t.Errorf("blocked = %v, want %v", plan.Blocked, tt.wantBlocked)
			}
		})
	}
}

func TestPlanMembersUnknownIPBounds(t *testing.T) {
	stale := clients.ElbMember{ID: "stale", Address: "10.9.9.9", ProtocolPort: APIServerPort}
	ready := MachineView{Name: "m1", IP: "10.0.0.1", Ready: true}
	tests := []struct {
		name        string
		noIP        MachineView
		members     []clients.ElbMember
		wantRemove  []string
		wantBlocked []string
		wantSkipped bool
	}{
		{
			name:        "young machine without IP keeps orphans",
			noIP:        MachineView{Name: "young", Age: time.Minute},
			members:     []clients.ElbMember{stale},
			wantSkipped: true,
		},
		{
			name:       "machine without IP older than the bound no longer keeps orphans",
			noIP:       MachineView{Name: "old", Age: UnknownIPGrace + time.Minute},
			members:    []clients.ElbMember{stale},
			wantRemove: []string{"stale"},
		},
		{
			name:        "deleting machine without recorded IP holds while its status address has a member and no other Ready machine exists",
			noIP:        MachineView{Name: "gone", Deleting: true, Age: time.Hour, Addresses: []string{"10.0.0.7"}},
			members:     []clients.ElbMember{{ID: "mg", Address: "10.0.0.7", ProtocolPort: APIServerPort}},
			wantBlocked: []string{"gone"},
		},
		{
			name:       "deleting machine without recorded IP is released once a Ready machine holds the floor",
			noIP:       MachineView{Name: "gone", Deleting: true, Age: time.Hour, Addresses: []string{"10.0.0.7"}},
			members:    []clients.ElbMember{{ID: "mg", Address: "10.0.0.7", ProtocolPort: APIServerPort}},
			wantRemove: []string{"mg"},
		},
		{
			name:    "deleting machine whose status address has no member is not held",
			noIP:    MachineView{Name: "gone", Deleting: true, Age: time.Hour, Addresses: []string{"10.0.0.7"}},
			members: []clients.ElbMember{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			machines := []MachineView{tt.noIP}
			if tt.wantBlocked == nil {
				machines = append(machines, ready)
			}
			members := slices.Clone(tt.members)
			plan := PlanMembers(machines, members, false)
			var gotRemove []string
			for _, r := range plan.Remove {
				gotRemove = append(gotRemove, r.Member.ID)
			}
			if !equalSet(gotRemove, tt.wantRemove) {
				t.Errorf("remove = %v, want %v", gotRemove, tt.wantRemove)
			}
			if !equalSet(plan.Blocked, tt.wantBlocked) {
				t.Errorf("blocked = %v, want %v", plan.Blocked, tt.wantBlocked)
			}
			if plan.OrphansSkipped != tt.wantSkipped {
				t.Errorf("OrphansSkipped = %v, want %v", plan.OrphansSkipped, tt.wantSkipped)
			}
		})
	}
}
