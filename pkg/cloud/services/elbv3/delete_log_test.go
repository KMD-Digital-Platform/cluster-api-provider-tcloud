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
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
)

type logEntry struct {
	level int
	text  string
}

type captureSink struct {
	mu      sync.Mutex
	entries *[]logEntry
	kv      []any
}

func (c *captureSink) Init(logr.RuntimeInfo) {}
func (c *captureSink) Enabled(int) bool      { return true }
func (c *captureSink) Error(err error, msg string, kv ...any) {
	c.add(-1, msg+" "+err.Error(), kv)
}
func (c *captureSink) Info(level int, msg string, kv ...any) { c.add(level, msg, kv) }
func (c *captureSink) WithValues(kv ...any) logr.LogSink {
	return &captureSink{entries: c.entries, kv: append(slices.Clone(c.kv), kv...)}
}
func (c *captureSink) WithName(string) logr.LogSink { return c }

func (c *captureSink) add(level int, msg string, kv []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.entries = append(*c.entries, logEntry{level: level, text: msg + " " + fmt.Sprint(append(slices.Clone(c.kv), kv...)...)})
}

func capturingService(f *FakeElbClient) (*Service, *[]logEntry) {
	entries := &[]logEntry{}
	return NewServiceWithClient(f, logr.New(&captureSink{entries: entries})), entries
}

type persistRecord struct {
	opCount int
	elb     infrav1.APIServerElbStatus
	lbID    string
}

func deletePersistRecorder(f *FakeElbClient, c *infrav1.OpenStackCluster, out *[]persistRecord) StatusPersister {
	return func(context.Context) error {
		*out = append(*out, persistRecord{opCount: len(f.Ops), elb: elbStatus(c), lbID: lbID(c)})
		return nil
	}
}

func memberIDs(f *FakeElbClient, poolID string) []string {
	var out []string
	for id := range f.Members[poolID] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func seedDeletable(t *testing.T, memberCount int) (*FakeElbClient, *infrav1.OpenStackCluster, []string) {
	t.Helper()
	f := NewFakeElbClient()
	c := newTestCluster()
	seedOwn(t, f, c)
	st := c.Status.APIServerElb
	for i := range memberCount {
		seedMember(t, f, st.PoolID, fmt.Sprintf("m%d", i), fmt.Sprintf("10.0.0.%d", i+1))
	}
	ids := memberIDs(f, st.PoolID)
	ids = append(ids, st.MonitorID, st.PoolID, st.ListenerID, c.Status.APIServerManagedLoadBalancer.ID, st.EIPID)
	return f, c, ids
}

func deleteOps(f *FakeElbClient) []string {
	var out []string
	for _, n := range f.OpNames() {
		if strings.HasPrefix(n, "Delete") {
			out = append(out, n)
		}
	}
	return out
}

func TestDeleteLogsEachStepInOrder(t *testing.T) {
	tests := []struct {
		name    string
		members int
	}{
		{"no members", 0},
		{"one member", 1},
		{"two members", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, tt.members)
			svc, entries := capturingService(f)
			if err := svc.Delete(context.Background(), c, noopPersist); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			var want []string
			for _, o := range f.OpsNamed("DeleteMember") {
				want = append(want, o.ID)
			}
			for _, n := range []string{"DeleteMonitor", "DeletePool", "DeleteListener", "DeleteLoadBalancer", "DeleteEIP"} {
				want = append(want, f.OpsNamed(n)[0].ID)
			}
			if len(*entries) != len(want) {
				t.Fatalf("got %d log lines, want %d (one per id): %v", len(*entries), len(want), *entries)
			}
			for i, e := range *entries {
				if e.level != 0 {
					t.Errorf("line %d level = %d, want Info (0): %q", i, e.level, e.text)
				}
				if !strings.Contains(e.text, want[i]) {
					t.Errorf("line %d = %q, want it to carry id %q (order members, monitor, pool, listener, load balancer, EIP)", i, e.text, want[i])
				}
				if strings.Contains(e.text, "Already gone") {
					t.Errorf("line %d claims already gone on a successful delete: %q", i, e.text)
				}
			}
		})
	}
}

func TestDeleteNotFoundIsLoggedAsAlreadyGoneAndContinues(t *testing.T) {
	tests := []struct {
		name   string
		failOn string
		idOf   func(c *infrav1.OpenStackCluster, memberID string) string
	}{
		{"member", "DeleteMember", func(_ *infrav1.OpenStackCluster, m string) string { return m }},
		{"monitor", "DeleteMonitor", func(c *infrav1.OpenStackCluster, _ string) string { return c.Status.APIServerElb.MonitorID }},
		{"pool", "DeletePool", func(c *infrav1.OpenStackCluster, _ string) string { return c.Status.APIServerElb.PoolID }},
		{"listener", "DeleteListener", func(c *infrav1.OpenStackCluster, _ string) string { return c.Status.APIServerElb.ListenerID }},
		{"load balancer", "DeleteLoadBalancer", func(c *infrav1.OpenStackCluster, _ string) string { return c.Status.APIServerManagedLoadBalancer.ID }},
		{"eip", "DeleteEIP", func(c *infrav1.OpenStackCluster, _ string) string { return c.Status.APIServerElb.EIPID }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, 1)
			id := tt.idOf(c, memberIDs(f, c.Status.APIServerElb.PoolID)[0])
			f.FailOn[tt.failOn] = fmt.Errorf("%w: gone", clients.ErrElbNotFound)
			svc, entries := capturingService(f)
			if err := svc.Delete(context.Background(), c, noopPersist); err != nil {
				t.Fatalf("Delete must continue past not-found: %v", err)
			}
			var gone []string
			for _, e := range *entries {
				if strings.Contains(e.text, "Already gone") {
					gone = append(gone, e.text)
				}
			}
			if len(gone) != 1 || !strings.Contains(gone[0], id) {
				t.Errorf("want exactly one \"Already gone\" line carrying %q, got %v", id, gone)
			}
			want := []string{"DeleteMember", "DeleteMonitor", "DeletePool", "DeleteListener", "DeleteLoadBalancer", "DeleteEIP"}
			if got := deleteOps(f); !slices.Equal(got, want) {
				t.Errorf("ops = %v, want %v", got, want)
			}
			if got := elbStatus(c); got != (infrav1.APIServerElbStatus{}) || lbID(c) != "" {
				t.Errorf("status not cleared after not-found counted as done: %+v lb=%q", got, lbID(c))
			}
		})
	}
}

func TestDeletePersistsStatusBeforeReturningError(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name       string
		failOn     string
		wantErrHas string
		wantElb    func(orig infrav1.APIServerElbStatus) infrav1.APIServerElbStatus
		wantLB     bool
		notRun     []string
	}{
		{
			name: "member", failOn: "DeleteMember", wantErrHas: "member",
			wantElb: func(o infrav1.APIServerElbStatus) infrav1.APIServerElbStatus { return o },
			wantLB:  true,
			notRun:  []string{"DeleteMonitor", "DeletePool", "DeleteListener", "DeleteLoadBalancer", "DeleteEIP"},
		},
		{
			name: "monitor", failOn: "DeleteMonitor", wantErrHas: "monitor",
			wantElb: func(o infrav1.APIServerElbStatus) infrav1.APIServerElbStatus { return o },
			wantLB:  true,
			notRun:  []string{"DeletePool", "DeleteListener", "DeleteLoadBalancer", "DeleteEIP"},
		},
		{
			name: "listener", failOn: "DeleteListener", wantErrHas: "listener",
			wantElb: func(o infrav1.APIServerElbStatus) infrav1.APIServerElbStatus {
				o.MonitorID, o.PoolID = "", ""
				return o
			},
			wantLB: true,
			notRun: []string{"DeleteLoadBalancer", "DeleteEIP"},
		},
		{
			name: "eip", failOn: "DeleteEIP", wantErrHas: "eip",
			wantElb: func(o infrav1.APIServerElbStatus) infrav1.APIServerElbStatus {
				o.MonitorID, o.PoolID, o.ListenerID = "", "", ""
				return o
			},
			wantLB: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, 1)
			orig := elbStatus(c)
			origLB := lbID(c)
			f.FailOn[tt.failOn] = boom
			svc, _ := capturingService(f)
			var persisted []persistRecord
			err := svc.Delete(context.Background(), c, deletePersistRecorder(f, c, &persisted))
			if !errors.Is(err, boom) {
				t.Fatalf("Delete error = %v, want it to wrap %v", err, boom)
			}
			if err.Error() == boom.Error() || !strings.Contains(err.Error(), tt.wantErrHas) {
				t.Errorf("Delete error = %q, want it wrapped with %q context", err, tt.wantErrHas)
			}
			if len(persisted) == 0 {
				t.Fatalf("persist never called before returning the error")
			}
			last := persisted[len(persisted)-1]
			if last.opCount != len(f.Ops) {
				t.Errorf("last persist saw %d ops, the failing call was op %d: status was not persisted after the failure", last.opCount, len(f.Ops))
			}
			if want := tt.wantElb(orig); last.elb != want {
				t.Errorf("persisted elb status = %+v, want %+v", last.elb, want)
			}
			if (last.lbID != "") != tt.wantLB || (tt.wantLB && last.lbID != origLB) {
				t.Errorf("persisted lb id = %q, want kept=%v (%q)", last.lbID, tt.wantLB, origLB)
			}
			for _, n := range tt.notRun {
				if len(f.OpsNamed(n)) != 0 {
					t.Errorf("%s ran after the failing step", n)
				}
			}
		})
	}
}

func TestDeleteSkipsEmptyIDsWithoutLogging(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *infrav1.OpenStackCluster)
		wantOps []string
	}{
		{
			"nil status",
			func(c *infrav1.OpenStackCluster) {
				c.Status.APIServerElb, c.Status.APIServerManagedLoadBalancer = nil, nil
			},
			nil,
		},
		{
			"no load balancer id",
			func(c *infrav1.OpenStackCluster) { c.Status.APIServerManagedLoadBalancer = nil },
			[]string{"DeleteMonitor", "DeletePool", "DeleteListener", "DeleteEIP"},
		},
		{
			"only listener and eip",
			func(c *infrav1.OpenStackCluster) {
				c.Status.APIServerManagedLoadBalancer = nil
				c.Status.APIServerElb.MonitorID, c.Status.APIServerElb.PoolID = "", ""
			},
			[]string{"DeleteListener", "DeleteEIP"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, 0)
			tt.mutate(c)
			svc, entries := capturingService(f)
			if err := svc.Delete(context.Background(), c, noopPersist); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if got := deleteOps(f); !slices.Equal(got, tt.wantOps) {
				t.Errorf("ops = %v, want %v", got, tt.wantOps)
			}
			if len(*entries) != len(tt.wantOps) {
				t.Errorf("got %d log lines for %d deletes (none for skipped steps): %v", len(*entries), len(tt.wantOps), *entries)
			}
		})
	}
}

func TestDeleteLogMessagesAreCapitalised(t *testing.T) {
	f, c, _ := seedDeletable(t, 1)
	f.FailOn["DeleteMonitor"] = fmt.Errorf("%w: gone", clients.ErrElbNotFound)
	svc, entries := capturingService(f)
	if err := svc.Delete(context.Background(), c, noopPersist); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(*entries) == 0 {
		t.Fatal("no log lines")
	}
	for _, e := range *entries {
		if first := e.text[:1]; first != strings.ToUpper(first) {
			t.Errorf("log message %q does not start with a capital letter", e.text)
		}
	}
}

func TestDeleteLogsTheFailedStepInsideDelete(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name, failOn, kind string
		id                 func(c *infrav1.OpenStackCluster, f *FakeElbClient) string
	}{
		{"member", "DeleteMember", "member", func(c *infrav1.OpenStackCluster, f *FakeElbClient) string {
			return memberIDs(f, c.Status.APIServerElb.PoolID)[0]
		}},
		{"monitor", "DeleteMonitor", "monitor", func(c *infrav1.OpenStackCluster, _ *FakeElbClient) string { return c.Status.APIServerElb.MonitorID }},
		{"load balancer", "DeleteLoadBalancer", "load balancer", func(c *infrav1.OpenStackCluster, _ *FakeElbClient) string {
			return c.Status.APIServerManagedLoadBalancer.ID
		}},
		{"eip", "DeleteEIP", "eip", func(c *infrav1.OpenStackCluster, _ *FakeElbClient) string { return c.Status.APIServerElb.EIPID }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, 1)
			id := tt.id(c, f)
			f.FailOn[tt.failOn] = boom
			svc, entries := capturingService(f)
			if err := svc.Delete(context.Background(), c, noopPersist); !errors.Is(err, boom) {
				t.Fatalf("Delete error = %v, want %v", err, boom)
			}
			var failed []logEntry
			for _, e := range *entries {
				if e.level == -1 {
					failed = append(failed, e)
				}
			}
			if len(failed) != 1 {
				t.Fatalf("got %d error log lines, want exactly 1: %v", len(failed), *entries)
			}
			for _, want := range []string{"Failed", tt.kind, id, "boom"} {
				if !strings.Contains(failed[0].text, want) {
					t.Errorf("error line %q lacks %q", failed[0].text, want)
				}
			}
		})
	}
}

func TestDeleteJoinsThePersistErrorWithTheDeleteError(t *testing.T) {
	boom := errors.New("boom")
	persistBoom := errors.New("persist boom")
	tests := []struct {
		name   string
		failOn string
	}{
		{"member step", "DeleteMember"},
		{"monitor step", "DeleteMonitor"},
		{"eip step", "DeleteEIP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c, _ := seedDeletable(t, 1)
			f.FailOn[tt.failOn] = boom
			svc, _ := capturingService(f)
			// Persist works after each successful step and fails only once the delete has failed.
			persist := func(context.Context) error {
				if len(f.FailOn) == 0 {
					return persistBoom
				}
				return nil
			}
			err := svc.Delete(context.Background(), c, persist)
			if !errors.Is(err, boom) {
				t.Errorf("error %v does not wrap the delete error", err)
			}
			if !errors.Is(err, persistBoom) {
				t.Errorf("error %v does not wrap the persist error", err)
			}
			if !strings.Contains(err.Error(), "persist after failed delete") {
				t.Errorf("error %q lacks the persist context", err)
			}
		})
	}
}

func TestDeleteListMembersNotFoundIsLoggedAsAlreadyGone(t *testing.T) {
	f, c, _ := seedDeletable(t, 1)
	poolID := c.Status.APIServerElb.PoolID
	f.FailOn["ListMembers"] = fmt.Errorf("%w: gone", clients.ErrElbNotFound)
	svc, entries := capturingService(f)
	if err := svc.Delete(context.Background(), c, noopPersist); err != nil {
		t.Fatalf("Delete must continue past a not-found member list: %v", err)
	}
	var gone []string
	for _, e := range *entries {
		if strings.Contains(e.text, "Already gone") && strings.Contains(e.text, "members") {
			gone = append(gone, e.text)
		}
	}
	if len(gone) != 1 || !strings.Contains(gone[0], poolID) {
		t.Errorf("want exactly one \"Already gone\" members line carrying pool %q, got %v (all: %v)", poolID, gone, *entries)
	}
}
