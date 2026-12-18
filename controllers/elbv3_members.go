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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/collections"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/cloud/services/elbv3"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

// currentMachine overrides the view of the Machine being reconciled, whose status is not persisted yet.
type currentMachine struct {
	name     string
	ip       string
	ready    bool
	deleting bool
}

func machineInternalIP(osm *infrav1.OpenStackMachine) string {
	for _, a := range osm.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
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
			views = append(views, elbv3.MachineView{Name: m.Name, IP: cur.ip, Ready: cur.ready, Deleting: cur.deleting || !m.DeletionTimestamp.IsZero()})
			continue
		}
		view := elbv3.MachineView{Name: m.Name, Deleting: !m.DeletionTimestamp.IsZero()}
		osm := &infrav1.OpenStackMachine{}
		err := c.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.InfrastructureRef.Name}, osm)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil, fmt.Errorf("get OpenStackMachine for Machine %s: %w", m.Name, err)
		default:
			view.IP = machineInternalIP(osm)
			view.Ready = osm.Status.Initialization != nil && osm.Status.Initialization.Provisioned
			view.Deleting = view.Deleting || !osm.DeletionTimestamp.IsZero()
		}
		views = append(views, view)
	}
	if cur != nil && !seenCurrent {
		views = append(views, elbv3.MachineView{Name: cur.name, IP: cur.ip, Ready: cur.ready, Deleting: cur.deleting})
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
