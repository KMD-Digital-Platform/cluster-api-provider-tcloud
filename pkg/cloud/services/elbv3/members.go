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

	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
)

// MachineView is the part of a control-plane Machine the member plan needs.
type MachineView struct {
	Name     string
	IP       string
	Ready    bool
	Deleting bool
}

// AddAction adds a member for a Ready control-plane Machine.
type AddAction struct {
	Machine string
	IP      string
}

// RemoveAction removes a member; Machine is empty when the member matches no Machine.
type RemoveAction struct {
	Member  clients.ElbMember
	Machine string
}

// Plan is the ordered result of PlanMembers: execute Add before Remove.
// Blocked names the deleting Machines whose member is not removable yet.
type Plan struct {
	Add     []AddAction
	Remove  []RemoveAction
	Blocked []string
}

// PlanMembers is pure. members are the members of the fork's own pool.
func PlanMembers(machines []MachineView, members []clients.ElbMember, clusterDeleting bool) Plan {
	return Plan{}
}

// MemberSyncResult reports one SyncMembers pass.
type MemberSyncResult struct {
	Added   []string
	Removed []string
	Blocked []string
}

// MachineBlocked reports whether the named Machine's member is still in the pool.
func (r MemberSyncResult) MachineBlocked(name string) bool {
	for _, b := range r.Blocked {
		if b == name {
			return true
		}
	}
	return false
}

// SyncMembers lists the members of the pool recorded in status, plans, executes the adds before
// the removes and touches only that pool.
func (s *Service) SyncMembers(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, machines []MachineView, clusterDeleting bool) (MemberSyncResult, error) {
	return MemberSyncResult{}, ErrNotImplemented
}
