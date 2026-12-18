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

// Package elbv3 creates and keeps the API server load balancer of a cluster on T Cloud ELB v3.
package elbv3

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"

	infrav1 "sigs.k8s.io/cluster-api-provider-openstack/api/v1beta2"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/clients"
	"sigs.k8s.io/cluster-api-provider-openstack/pkg/scope"
)

// APIServerPort is the port every member serves the API on.
const APIServerPort = 6443

// ErrNotImplemented is returned by the stubs of the prototype skeleton.
var ErrNotImplemented = errors.New("elbv3: not implemented")

// ErrEIPMissing is returned when the recorded EIP no longer exists; the endpoint is immutable, so none is recreated.
var ErrEIPMissing = errors.New("elbv3: recorded EIP is gone")

// StatusPersister writes the cluster status after each create so a crash resumes from the recorded ids.
type StatusPersister func(ctx context.Context) error

// Service reconciles the ELB v3 API load balancer of one cluster.
type Service struct {
	client clients.ElbClient
	logger logr.Logger
}

// NewService builds a Service from the scope's ELB client.
func NewService(s scope.Scope, logger logr.Logger) (*Service, error) {
	c, err := s.NewElbClient()
	if err != nil {
		return nil, fmt.Errorf("create elb client: %w", err)
	}
	return NewServiceWithClient(c, logger), nil
}

// NewServiceWithClient builds a Service on an explicit client.
func NewServiceWithClient(c clients.ElbClient, logger logr.Logger) *Service {
	return &Service{client: c, logger: logger}
}

// Reconcile creates the missing parts in order EIP, LB, listener, pool, monitor, records each id in
// openStackCluster.Status via persist, and fills Status.APIServerManagedLoadBalancer.
// It acts only on ids recorded in status and never searches by name.
func (s *Service) Reconcile(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, clusterResourceName string, persist StatusPersister) error {
	return ErrNotImplemented
}

// Delete removes members, monitor, pool, listener, LB, EIP, acting only on ids recorded in status,
// and clears each id from status after its delete.
func (s *Service) Delete(ctx context.Context, openStackCluster *infrav1.OpenStackCluster, persist StatusPersister) error {
	return ErrNotImplemented
}
