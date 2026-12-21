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
	"fmt"
	"math"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/collections"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/cloud/services/elbv3"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

// currentMachine overrides the view of the Machine being reconciled, whose status is not persisted yet.
type currentMachine struct {
	name        string
	ip          string
	ready       bool
	addEligible bool
	deleting    bool
	age         time.Duration
	addresses   []string
}

func machineAge(m metav1.Object) time.Duration {
	created := m.GetCreationTimestamp()
	if created.IsZero() {
		return time.Duration(math.MaxInt64)
	}
	return time.Since(created.Time)
}

func statusAddresses(osm *infrav1.OpenStackMachine) []string {
	out := make([]string, 0, len(osm.Status.Addresses))
	for _, a := range osm.Status.Addresses {
		out = append(out, a.Address)
	}
	return out
}

const elbMemberIPAnnotation = "infrastructure.cluster.x-k8s.io/elb-member-ip"

// memberIP is the only reader of a Machine's member IP: the address the add path recorded on the OpenStackMachine.
func memberIP(osm *infrav1.OpenStackMachine) string {
	return osm.Annotations[elbMemberIPAnnotation]
}

func recordMemberIP(osm *infrav1.OpenStackMachine, ip string) {
	if ip == "" {
		return
	}
	if osm.Annotations == nil {
		osm.Annotations = map[string]string{}
	}
	osm.Annotations[elbMemberIPAnnotation] = ip
}

func elbv3MachineViews(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster, cur *currentMachine) ([]elbv3.MachineView, error) {
	machines, err := collections.GetFilteredMachinesForCluster(ctx, c, cluster, collections.ControlPlaneMachines(cluster.Name))
	if err != nil {
		return nil, fmt.Errorf("list control plane machines: %w", err)
	}
	views := make([]elbv3.MachineView, 0, len(machines)+1)
	seenCurrent := false
	for _, m := range machines {
		if cur != nil && m.Name == cur.name {
			seenCurrent = true
			views = append(views, elbv3.MachineView{Name: m.Name, IP: cur.ip, Ready: cur.ready, AddEligible: cur.addEligible, Deleting: cur.deleting || !m.DeletionTimestamp.IsZero(), Age: machineAge(m), Addresses: cur.addresses})
			continue
		}
		view := elbv3.MachineView{Name: m.Name, Deleting: !m.DeletionTimestamp.IsZero(), Age: machineAge(m)}
		osm := &infrav1.OpenStackMachine{}
		err := c.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.InfrastructureRef.Name}, osm)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil, fmt.Errorf("get OpenStackMachine for Machine %s: %w", m.Name, err)
		default:
			view.IP = memberIP(osm)
			view.Addresses = statusAddresses(osm)
			view.Ready = conditions.IsTrue(m, clusterv1.ReadyCondition)
			view.Deleting = view.Deleting || !osm.DeletionTimestamp.IsZero()
		}
		views = append(views, view)
	}
	if cur != nil && !seenCurrent {
		views = append(views, elbv3.MachineView{Name: cur.name, IP: cur.ip, Ready: cur.ready, AddEligible: cur.addEligible, Deleting: cur.deleting, Age: cur.age, Addresses: cur.addresses})
	}
	return views, nil
}

func clusterIsDeleting(cluster *clusterv1.Cluster, openStackCluster *infrav1.OpenStackCluster) bool {
	return !cluster.DeletionTimestamp.IsZero() || !openStackCluster.DeletionTimestamp.IsZero()
}

// syncELBv3Members runs the member plan for the cluster.
func syncELBv3Members(ctx context.Context, scope *scope.WithLogger, c client.Reader, cluster *clusterv1.Cluster, openStackCluster *infrav1.OpenStackCluster, cur *currentMachine) (elbv3.MemberSyncResult, error) {
	svc, err := elbv3.NewService(scope, scope.Logger())
	if err != nil {
		return elbv3.MemberSyncResult{}, err
	}
	views, err := elbv3MachineViews(ctx, c, cluster, cur)
	if err != nil {
		return elbv3.MemberSyncResult{}, err
	}
	res, err := svc.SyncMembers(ctx, openStackCluster, views, clusterIsDeleting(cluster, openStackCluster))
	if err != nil {
		return res, fmt.Errorf("sync ELB v3 members: %w", err)
	}
	return res, nil
}
