/*
Copyright 2020 The Kubernetes Authors.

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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
)

func TestUsesELBv3(t *testing.T) {
	tests := []struct {
		name string
		lb   *infrav1.APIServerLoadBalancer
		want bool
	}{
		{name: "no api server load balancer", lb: nil, want: false},
		{name: "backend unset keeps octavia", lb: &infrav1.APIServerLoadBalancer{}, want: false},
		{name: "backend octavia", lb: &infrav1.APIServerLoadBalancer{Backend: infrav1.APIServerLoadBalancerBackendOctavia}, want: false},
		{name: "backend elbv3", lb: &infrav1.APIServerLoadBalancer{Backend: infrav1.APIServerLoadBalancerBackendELBv3}, want: true},
		{name: "backend elbv3 but disabled", lb: &infrav1.APIServerLoadBalancer{Enabled: ptr.To(false), Backend: infrav1.APIServerLoadBalancerBackendELBv3}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			osc := &infrav1.OpenStackCluster{Spec: infrav1.OpenStackClusterSpec{APIServer: &infrav1.APIServer{ManagedLoadBalancer: tt.lb}}}
			if got := usesELBv3(osc); got != tt.want {
				t.Errorf("usesELBv3 = %v, want %v", got, tt.want)
			}
		})
	}
}

func viewScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme, infrav1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	return scheme
}

func viewMachine(name string, cp, ready bool) *clusterv1.Machine {
	m := &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{clusterv1.ClusterNameLabel: "c"}}}
	m.Spec.InfrastructureRef.Name = name
	if cp {
		m.Labels[clusterv1.MachineControlPlaneLabel] = ""
	}
	if ready {
		m.Status.Conditions = []metav1.Condition{{Type: clusterv1.ReadyCondition, Status: metav1.ConditionTrue, Reason: "Ready"}}
	}
	return m
}

func viewOSM(name, ip string, provisioned bool) *infrav1.OpenStackMachine {
	return &infrav1.OpenStackMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Annotations: map[string]string{elbMemberIPAnnotation: ip}},
		Status: infrav1.OpenStackMachineStatus{
			Addresses:      []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}},
			Initialization: &infrav1.MachineInitialization{Provisioned: provisioned},
		},
	}
}

func TestELBv3MachineViewsOverrideCurrentAndSkipWorkers(t *testing.T) {
	scheme := viewScheme(t)
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		viewMachine("cp1", true, true), viewMachine("cp2", true, false), viewMachine("worker", false, true),
		viewOSM("cp1", "10.0.0.1", true), viewOSM("cp2", "10.0.0.2", false), viewOSM("worker", "10.0.0.9", true),
	).Build()

	views, err := elbv3MachineViews(context.Background(), c, cluster, &currentMachine{name: "cp2", ip: "10.0.0.22", ready: true})
	if err != nil {
		t.Fatalf("elbv3MachineViews: %v", err)
	}
	got := map[string]string{}
	ready := map[string]bool{}
	for _, v := range views {
		got[v.Name] = v.IP
		ready[v.Name] = v.Ready
	}
	if len(got) != 2 || got["cp1"] != "10.0.0.1" || got["cp2"] != "10.0.0.22" || !ready["cp1"] || !ready["cp2"] {
		t.Errorf("views = %+v, want cp1 and cp2 only, cp2 overridden", views)
	}
}

func TestELBv3MachineViewsReadyIsTheMachineReadyCondition(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(viewScheme(t)).WithObjects(
		viewMachine("provisioned-only", true, false), viewOSM("provisioned-only", "10.0.0.1", true),
		viewMachine("machine-ready", true, true), viewOSM("machine-ready", "10.0.0.2", false),
	).Build()
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}

	views, err := elbv3MachineViews(context.Background(), c, cluster, nil)
	if err != nil {
		t.Fatalf("elbv3MachineViews: %v", err)
	}
	ready := map[string]bool{}
	for _, v := range views {
		ready[v.Name] = v.Ready
	}
	if ready["provisioned-only"] || !ready["machine-ready"] {
		t.Errorf("ready = %v, want provisioned-only false and machine-ready true", ready)
	}
}

func TestELBv3MemberIPIsOneFunctionForAddAndViews(t *testing.T) {
	osm := viewOSM("cp1", "10.2.0.5", true)
	osm.Status.Addresses = []corev1.NodeAddress{
		{Type: corev1.NodeInternalIP, Address: "10.1.0.5"},
		{Type: corev1.NodeInternalIP, Address: "10.2.0.5"},
	}

	if got := memberIP(osm); got != "10.2.0.5" {
		t.Fatalf("memberIP = %q, want the recorded member IP 10.2.0.5, not the first InternalIP", got)
	}
	c := fake.NewClientBuilder().WithScheme(viewScheme(t)).WithObjects(viewMachine("cp1", true, true), osm).Build()
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}}
	views, err := elbv3MachineViews(context.Background(), c, cluster, nil)
	if err != nil {
		t.Fatalf("elbv3MachineViews: %v", err)
	}
	if len(views) != 1 || views[0].IP != memberIP(osm) {
		t.Errorf("views = %+v, want IP %q", views, memberIP(osm))
	}
}

func TestELBv3MemberIPWithoutRecordIsEmpty(t *testing.T) {
	osm := viewOSM("cp1", "10.1.0.5", true)
	osm.Annotations = nil
	if got := memberIP(osm); got != "" {
		t.Errorf("memberIP = %q, want empty without a recorded member IP", got)
	}
}
