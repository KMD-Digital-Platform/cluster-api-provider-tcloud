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
// OrphansSkipped is set when members matching no Machine were kept because a control-plane view has no IP.
type Plan struct {
	Add            []AddAction
	Remove         []RemoveAction
	Blocked        []string
	OrphansSkipped bool
}

// PlanMembers is pure. members are the members of the fork's own pool.
// The floor counts Ready, non-deleting Machines that have or will get a member.
func PlanMembers(machines []MachineView, members []clients.ElbMember, clusterDeleting bool) Plan {
	var plan Plan
	byIP := map[string]MachineView{}
	for _, m := range machines {
		if m.IP != "" {
			if _, dup := byIP[m.IP]; !dup {
				byIP[m.IP] = m
			}
		}
	}
	have := map[string]bool{}
	var own []clients.ElbMember
	for _, mem := range members {
		if mem.ProtocolPort != APIServerPort {
			continue
		}
		own = append(own, mem)
		have[mem.Address] = true
	}

	floor := 0
	unknownIP := false
	added := map[string]bool{}
	for _, m := range machines {
		if m.IP == "" {
			unknownIP = true
		}
		if m.IP == "" || !m.Ready || m.Deleting {
			continue
		}
		floor++
		if !have[m.IP] && !added[m.IP] && !clusterDeleting {
			added[m.IP] = true
			plan.Add = append(plan.Add, AddAction{Machine: m.Name, IP: m.IP})
		}
	}

	blocked := map[string]bool{}
	for _, mem := range own {
		m, matched := byIP[mem.Address]
		switch {
		case clusterDeleting:
			plan.Remove = append(plan.Remove, RemoveAction{Member: mem, Machine: m.Name})
		case !matched:
			switch {
			case unknownIP:
				plan.OrphansSkipped = true
			case floor > 0:
				plan.Remove = append(plan.Remove, RemoveAction{Member: mem})
			}
		case m.Deleting:
			if floor > 0 {
				plan.Remove = append(plan.Remove, RemoveAction{Member: mem, Machine: m.Name})
			} else if !blocked[m.Name] {
				blocked[m.Name] = true
				plan.Blocked = append(plan.Blocked, m.Name)
			}
		}
	}
	return plan
}

// MemberSyncResult reports one SyncMembers pass.
type MemberSyncResult struct {
	Added          []string
	Removed        []string
	Blocked        []string
	OrphansSkipped bool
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
	var res MemberSyncResult
	st := openStackCluster.Status.APIServerElb
	if st == nil || st.PoolID == "" {
		return res, ErrPoolNotRecorded
	}
	poolID := st.PoolID
	var subnetID string
	if apiServer := openStackCluster.Spec.APIServer; apiServer != nil && apiServer.ManagedLoadBalancer != nil && apiServer.ManagedLoadBalancer.ELB != nil {
		subnetID = apiServer.ManagedLoadBalancer.ELB.VIPSubnetCidrID
	}
	members, err := s.client.ListMembers(ctx, poolID)
	if err != nil {
		return res, fmt.Errorf("list members of pool %s: %w", poolID, err)
	}
	plan := PlanMembers(machines, members, clusterDeleting)
	res.Blocked = plan.Blocked
	res.OrphansSkipped = plan.OrphansSkipped
	if plan.OrphansSkipped {
		s.logger.Info("Keeping members that match no Machine: a control plane Machine has no member IP yet", "pool", poolID)
	}
	for _, a := range plan.Add {
		_, err := s.client.CreateMember(ctx, poolID, clients.ElbMemberCreateOpts{
			Name:         openStackCluster.Name + "-" + a.Machine,
			Address:      a.IP,
			ProtocolPort: APIServerPort,
			SubnetID:     subnetID,
		})
		if err != nil {
			return res, fmt.Errorf("add member %s: %w", a.IP, err)
		}
		res.Added = append(res.Added, a.IP)
	}
	for _, r := range plan.Remove {
		if err := s.client.DeleteMember(ctx, poolID, r.Member.ID); err != nil && !errors.Is(err, clients.ErrElbNotFound) {
			return res, fmt.Errorf("remove member %s: %w", r.Member.ID, err)
		}
		res.Removed = append(res.Removed, r.Member.ID)
	}
	return res, nil
}
