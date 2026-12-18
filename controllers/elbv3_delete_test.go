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

package controllers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1alpha1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1alpha1"
	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/cloud/services/elbv3"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

type elbDeleteFixture struct {
	reconciler *OpenStackMachineReconciler
	c          client.Client
	elb        *elbv3.FakeElbClient
	scope      *scope.WithLogger
	osc        *infrav1.OpenStackCluster
	machine    *clusterv1.Machine
	osm        *infrav1.OpenStackMachine
	poolID     string
}

func newELBDeleteFixture(t *testing.T, withSecondReady bool) *elbDeleteFixture {
	t.Helper()
	scheme := viewScheme(t)
	if err := infrav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	osc := &infrav1.OpenStackCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns", UID: types.UID("uid-1")},
		Spec: infrav1.OpenStackClusterSpec{APIServer: &infrav1.APIServer{ManagedLoadBalancer: &infrav1.APIServerLoadBalancer{
			Backend: infrav1.APIServerLoadBalancerBackendELBv3,
			ELB:     &infrav1.APIServerLoadBalancerELB{VIPSubnetCidrID: "subnet-1"},
		}}},
		Status: infrav1.OpenStackClusterStatus{
			Initialization: &infrav1.ClusterInitialization{Provisioned: true},
			Network:        &infrav1.NetworkStatusWithSubnets{},
		},
	}

	elb := elbv3.NewFakeElbClient()
	ctx := context.Background()
	lb, err := elb.CreateLoadBalancer(ctx, clients.ElbLoadBalancerCreateOpts{Name: "c"})
	if err != nil {
		t.Fatalf("seed lb: %v", err)
	}
	l, err := elb.CreateListener(ctx, clients.ElbListenerCreateOpts{Name: "c", LoadBalancerID: lb.ID, ProtocolPort: elbv3.APIServerPort})
	if err != nil {
		t.Fatalf("seed listener: %v", err)
	}
	p, err := elb.CreatePool(ctx, clients.ElbPoolCreateOpts{Name: "c", ListenerID: l.ID})
	if err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	osc.Status.APIServerElb = &infrav1.APIServerElbStatus{PoolID: p.ID}
	if _, err := elb.CreateMember(ctx, p.ID, clients.ElbMemberCreateOpts{Name: "m-cp1", Address: "10.0.0.1", ProtocolPort: elbv3.APIServerPort}); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}
	machine := viewMachine("cp1", true, true)
	machine.Finalizers = []string{"test/hold"}
	now := metav1.Now()
	machine.DeletionTimestamp = &now
	osm := viewOSM("cp1", "10.0.0.1", true)
	osm.Finalizers = []string{infrav1.MachineFinalizer}
	server := &infrav1alpha1.OpenStackServer{ObjectMeta: metav1.ObjectMeta{Name: "cp1", Namespace: "ns"}}
	objs := []client.Object{cluster, machine, osm, server}
	if withSecondReady {
		if _, err := elb.CreateMember(ctx, p.ID, clients.ElbMemberCreateOpts{Name: "m-cp2", Address: "10.0.0.2", ProtocolPort: elbv3.APIServerPort}); err != nil {
			t.Fatalf("seed member: %v", err)
		}
		objs = append(objs, viewMachine("cp2", true, true), viewOSM("cp2", "10.0.0.2", true))
	}
	elb.Ops = nil

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	factory := scope.NewMockScopeFactory(gomock.NewController(t), "")
	factory.ElbClient = elb
	return &elbDeleteFixture{
		reconciler: &OpenStackMachineReconciler{Client: c},
		c:          c,
		elb:        elb,
		scope:      scope.NewWithLogger(factory, logr.Discard()),
		osc:        osc,
		machine:    machine,
		osm:        osm,
		poolID:     p.ID,
	}
}

func TestReconcileDeleteELBv3BlockedMemberKeepsFinalizerAndServer(t *testing.T) {
	fx := newELBDeleteFixture(t, false)

	res, err := fx.reconciler.reconcileDelete(context.Background(), fx.scope, "c", fx.osc, fx.machine, fx.osm)
	if err != nil {
		t.Fatalf("reconcileDelete: %v", err)
	}
	if res.RequeueAfter != waitForELBMemberRemoval {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, waitForELBMemberRemoval)
	}
	if len(fx.osm.Finalizers) != 1 || fx.osm.Finalizers[0] != infrav1.MachineFinalizer {
		t.Errorf("finalizers = %v, want the machine finalizer kept", fx.osm.Finalizers)
	}
	server := &infrav1alpha1.OpenStackServer{}
	if err := fx.c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "cp1"}, server); err != nil {
		t.Errorf("server must not be deleted while its member is kept: %v", err)
	}
	if n := len(fx.elb.OpsNamed("DeleteMember")); n != 0 {
		t.Errorf("DeleteMember ops = %d, want 0", n)
	}
}

func TestReconcileDeleteELBv3RemovesMemberBeforeServerWhenAnotherIsReady(t *testing.T) {
	fx := newELBDeleteFixture(t, true)

	if _, err := fx.reconciler.reconcileDelete(context.Background(), fx.scope, "c", fx.osc, fx.machine, fx.osm); err != nil {
		t.Fatalf("reconcileDelete: %v", err)
	}
	if got := fx.elb.MemberAddresses(fx.poolID); len(got) != 1 || got[0] != "10.0.0.2" {
		t.Errorf("members = %v, want only 10.0.0.2", got)
	}
	server := &infrav1alpha1.OpenStackServer{}
	err := fx.c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "cp1"}, server)
	if err == nil {
		t.Errorf("server still exists, want it deleted after its member was removed")
	}
}

func TestSyncELBv3MembersNeverTouchesForeignPoolOrMember(t *testing.T) {
	fx := newELBDeleteFixture(t, true)
	foreignPool := fx.elb.ForeignPool("someone-elses")
	foreignMember := fx.elb.ForeignMember(foreignPool, "10.9.9.9", elbv3.APIServerPort)
	foreignInOwn := fx.elb.ForeignMember(fx.poolID, "10.8.8.8", 22623)
	fx.elb.Ops = nil
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}
	fx.osc.DeletionTimestamp = nil

	if _, err := syncELBv3Members(context.Background(), fx.scope, fx.c, cluster, fx.osc, nil); err != nil {
		t.Fatalf("syncELBv3Members: %v", err)
	}
	if touched := fx.elb.ForeignTouched(); len(touched) != 0 {
		t.Errorf("foreign objects touched: %v (member %s, other-port member %s)", touched, foreignMember, foreignInOwn)
	}
}

func TestSyncELBv3MembersFloorCountsOnlyCAPIReadyMachines(t *testing.T) {
	tests := []struct {
		name        string
		bReady      bool
		wantBlocked bool
		wantMembers []string
	}{
		{"current machine add eligible but not Ready does not release the deleting member", false, true, []string{"10.0.0.1", "10.0.0.4"}},
		{"a CAPI Ready machine releases the deleting member", true, false, []string{"10.0.0.2", "10.0.0.4"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newELBDeleteFixture(t, false)
			cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}
			for _, o := range []client.Object{
				viewMachine("cpb", true, tt.bReady), viewOSM("cpb", "10.0.0.2", true),
				viewMachine("cpc", true, false), viewOSM("cpc", "10.0.0.3", true),
				viewMachine("cpd", true, false), viewOSM("cpd", "10.0.0.4", true),
			} {
				if err := fx.c.Create(context.Background(), o); err != nil {
					t.Fatalf("create: %v", err)
				}
			}
			if tt.bReady {
				if _, err := fx.elb.CreateMember(context.Background(), fx.poolID, clients.ElbMemberCreateOpts{Name: "m-cpb", Address: "10.0.0.2", ProtocolPort: elbv3.APIServerPort}); err != nil {
					t.Fatalf("seed member: %v", err)
				}
			}
			res, err := syncELBv3Members(context.Background(), fx.scope, fx.c, cluster, fx.osc, &currentMachine{name: "cpd", ip: "10.0.0.4", addEligible: true})
			if err != nil {
				t.Fatalf("syncELBv3Members: %v", err)
			}
			if got := res.MachineBlocked("cp1"); got != tt.wantBlocked {
				t.Errorf("MachineBlocked(cp1) = %v, want %v", got, tt.wantBlocked)
			}
			got := fx.elb.MemberAddresses(fx.poolID)
			slices.Sort(got)
			if !slices.Equal(got, tt.wantMembers) {
				t.Errorf("members = %v, want %v", got, tt.wantMembers)
			}
		})
	}
}

func TestSyncELBv3MembersDeletingMachineWithoutRecordedIPHoldsByStatusAddress(t *testing.T) {
	fx := newELBDeleteFixture(t, false)
	fx.osm.Annotations = nil
	if err := fx.c.Update(context.Background(), fx.osm); err != nil {
		t.Fatalf("update osm: %v", err)
	}
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}

	res, err := syncELBv3Members(context.Background(), fx.scope, fx.c, cluster, fx.osc, &currentMachine{
		name: "cp1", ready: true, deleting: true, age: time.Hour, addresses: statusAddresses(fx.osm),
	})
	if err != nil {
		t.Fatalf("syncELBv3Members: %v", err)
	}
	if !res.MachineBlocked("cp1") {
		t.Errorf("MachineBlocked(cp1) = false, want true: member 10.0.0.1 matches its status address")
	}
	if n := len(fx.elb.OpsNamed("DeleteMember")); n != 0 {
		t.Errorf("DeleteMember ops = %d, want 0", n)
	}
}
