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
	"os"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// Rights to patch the OpenStackCluster status imply delete-by-id on T Cloud ELB (Delete acts on the ids
// recorded there), so the manager role gets exactly what the controller uses on that subresource:
// the cluster is only ever written with Status().Patch.
func TestManagerRoleOpenStackClusterStatusVerbs(t *testing.T) {
	raw, err := os.ReadFile("../config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(raw, &role); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		resource string
		want     []string
	}{
		{"openstackclusters/status", []string{"get", "patch"}},
		{"openstackclusters", []string{"create", "delete", "get", "list", "patch", "update", "watch"}},
	}
	for _, tt := range tests {
		t.Run(tt.resource, func(t *testing.T) {
			var got []string
			for _, r := range role.Rules {
				if slices.Contains(r.APIGroups, "infrastructure.cluster.x-k8s.io") && slices.Contains(r.Resources, tt.resource) {
					got = append(got, r.Verbs...)
				}
			}
			slices.Sort(got)
			got = slices.Compact(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("verbs on %s = %v, want %v", tt.resource, got, tt.want)
			}
		})
	}
}
