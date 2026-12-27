/*
Copyright 2026.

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

package controller

import (
	"context"
	"fmt"
	"sync/atomic"
)

// MockVendorProvisioner is a test-only VendorProvisioner that succeeds
// immediately with deterministic IDs. It tracks call counts for test
// assertions. Set CreateErr or DeleteErr to simulate vendor failures.
type MockVendorProvisioner struct {
	createCount atomic.Int64
	deleteCount atomic.Int64

	// LastCreateReq and LastDeleteReq record the most recent request the
	// controller passed in, so tests can assert the controller populates the
	// vendor request fields (tenant, tier, protocol, provider, ...) correctly.
	LastCreateReq     VendorCreateVolumeRequest
	CreateResponse    VendorCreateVolumeResponse
	UseCreateResponse bool
	LastDeleteReq     VendorDeleteVolumeRequest

	// CreateErr, when non-nil, is returned by CreateVolume instead of
	// succeeding. Allows tests to simulate vendor failures.
	CreateErr error

	// Pending makes CreateVolume return an in-progress response so the
	// controller's requeue and vendor-context persistence can be tested.
	Pending bool

	// DeleteErr, when non-nil, is returned by DeleteVolume instead of
	// succeeding.
	DeleteErr error

	// ValidateErr, when non-nil, is returned by ValidateTenantConfig so tests
	// can fail the controller's preflight before it records a create-intent
	// checkpoint. validateCount records how often the preflight ran.
	ValidateErr   error
	validateCount atomic.Int64
}

// NewMockVendorProvisioner creates a mock provisioner that succeeds by default.
func NewMockVendorProvisioner() *MockVendorProvisioner {
	return &MockVendorProvisioner{}
}

// CreateVolume returns a deterministic vendor volume ID composed of
// "mock-" plus a monotonic counter. Protocol is fixed
// strings suitable for test assertions.
func (m *MockVendorProvisioner) CreateVolume(_ context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	m.LastCreateReq = req
	n := m.createCount.Add(1)
	if m.CreateErr != nil {
		return VendorCreateVolumeResponse{}, m.CreateErr
	}
	if m.UseCreateResponse {
		return m.CreateResponse, nil
	}
	if m.Pending {
		return VendorCreateVolumeResponse{
			Protocol: "Block",
			Pending:  true,
			VendorContext: map[string]string{
				"pending": "true",
			},
		}, nil
	}
	return VendorCreateVolumeResponse{
		VendorVolumeID: fmt.Sprintf("mock-%d", n),
		Protocol:       "Block",
	}, nil
}

// ValidateTenantConfig records the call and returns ValidateErr (nil by
// default), implementing vendorTenantConfigValidator so tests exercise the
// controller's pre-checkpoint preflight.
func (m *MockVendorProvisioner) ValidateTenantConfig(_ context.Context, _ string) error {
	m.validateCount.Add(1)
	return m.ValidateErr
}

// ValidateCallCount returns the number of times ValidateTenantConfig was called.
func (m *MockVendorProvisioner) ValidateCallCount() int64 {
	return m.validateCount.Load()
}

// DeleteVolume records the call and returns DeleteErr (nil by default).
func (m *MockVendorProvisioner) DeleteVolume(_ context.Context, req VendorDeleteVolumeRequest) error {
	m.LastDeleteReq = req
	m.deleteCount.Add(1)
	return m.DeleteErr
}

// CreateCallCount returns the number of times CreateVolume was called.
func (m *MockVendorProvisioner) CreateCallCount() int64 {
	return m.createCount.Load()
}

// DeleteCallCount returns the number of times DeleteVolume was called.
func (m *MockVendorProvisioner) DeleteCallCount() int64 {
	return m.deleteCount.Load()
}
