/*
Copyright (c) 2026 Red Hat, Inc.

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

package computeinstance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// RegistrationHold is an optional gate for initial disk registration.
type RegistrationHold interface {
	Held(context.Context, *privatev1.ComputeInstance) (bool, error)
}

// TestRegistrationHoldOptions identifies one disposable-deployment reservation.
type TestRegistrationHoldOptions struct {
	Client    clnt.Client
	ConfigMap clnt.ObjectKey
	UID       types.UID
	Now       func() time.Time
}

// TestRegistrationReservation is the immutable part of a lease document.
// It is exported so the fixture helper can construct lease documents that
// match the controller's schema without duplicating the definition.
type TestRegistrationReservation struct {
	Version   int       `json:"version"`
	RunID     string    `json:"runID"`
	Tenant    string    `json:"tenant"`
	Project   string    `json:"project"`
	VMName    string    `json:"vmName"`
	ArmedAt   time.Time `json:"armedAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// TestRegistrationLease is the full lease document including the mutable
// binding and release fields. Exported for the fixture helper.
type TestRegistrationLease struct {
	TestRegistrationReservation
	VMID     string `json:"vmID"`
	Released bool   `json:"released"`
}

// Aliases for internal use.
type testRegistrationReservation = TestRegistrationReservation
type testRegistrationLease = TestRegistrationLease

type testRegistrationHold struct {
	mu sync.Mutex
	TestRegistrationHoldOptions
	reservation testRegistrationReservation
	uid         types.UID
	boundID     string
	finished    bool
}

// TestRegistrationHoldName pins the immutable reservation, excluding binding and release.
func TestRegistrationHoldName(leaseJSON string) (string, error) {
	lease, err := parseTestRegistrationLease(leaseJSON)
	if err != nil {
		return "", err
	}
	return testRegistrationLeaseName(lease.TestRegistrationReservation)
}

func testRegistrationLeaseName(reservation testRegistrationReservation) (string, error) {
	data, err := json.Marshal(reservation)
	if err != nil {
		return "", errors.New("cannot encode test registration hold")
	}
	digest := sha256.Sum256(data)
	return "registration-hold-" + hex.EncodeToString(digest[:20]), nil
}

var testRegistrationLeaseKeys = []string{"version", "runID", "tenant", "project", "vmName", "armedAt", "expiresAt", "vmID", "released"}

// countTopLevelKeys counts raw top-level JSON object keys. Unlike map decoding,
// it does not collapse duplicate keys, so a repeated key is detected as a
// different count from the accepted key set.
func countTopLevelKeys(document string) (int, error) {
	decoder := json.NewDecoder(strings.NewReader(document))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return 0, errors.New("invalid test registration hold document")
	}
	count := 0
	for decoder.More() {
		if _, err := decoder.Token(); err != nil {
			return 0, errors.New("invalid test registration hold document")
		}
		count++
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			return 0, errors.New("invalid test registration hold document")
		}
	}
	return count, nil
}

func parseTestRegistrationLease(document string) (testRegistrationLease, error) {
	var lease testRegistrationLease
	invalid := errors.New("invalid test registration hold document")
	if len(document) > 8192 {
		return lease, invalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(document), &fields) != nil {
		return lease, invalid
	}
	if rawKeys, countErr := countTopLevelKeys(document); countErr != nil || rawKeys != len(testRegistrationLeaseKeys) {
		return lease, invalid
	}
	for _, key := range testRegistrationLeaseKeys {
		value, found := fields[key]
		if !found || string(value) == "null" {
			return lease, invalid
		}
	}
	decoder := json.NewDecoder(strings.NewReader(document))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&lease) != nil || decoder.Decode(new(any)) != io.EOF {
		return lease, invalid
	}
	if lease.Version != 1 || strings.TrimSpace(lease.RunID) == "" ||
		strings.TrimSpace(lease.Tenant) == "" || strings.TrimSpace(lease.VMName) == "" ||
		lease.ArmedAt.IsZero() || !lease.ExpiresAt.After(lease.ArmedAt) ||
		lease.ExpiresAt.Sub(lease.ArmedAt) > 10*time.Minute {
		return lease, invalid
	}
	for _, key := range []string{"armedAt", "expiresAt"} {
		var value string
		if json.Unmarshal(fields[key], &value) != nil || !strings.HasSuffix(value, "Z") {
			return lease, invalid
		}
	}
	return lease, nil
}

// NewTestRegistrationHold loads an explicitly enabled, finite test reservation.
// A missing lease is permanently inactive: startup must not block reconciliation
// on a reservation that no longer exists.
func NewTestRegistrationHold(ctx context.Context, options TestRegistrationHoldOptions) (RegistrationHold, error) {
	if options.Client == nil || options.Now == nil || options.ConfigMap.Namespace == "" || options.ConfigMap.Name == "" || options.UID == "" {
		return nil, errors.New("test registration hold requires client, clock, namespaced ConfigMap and UID")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	object := &corev1.ConfigMap{}
	err := options.Client.Get(ctx, options.ConfigMap, object)
	if apierrors.IsNotFound(err) {
		return &testRegistrationHold{TestRegistrationHoldOptions: options, finished: true}, nil
	}
	if err != nil {
		return nil, errors.New("cannot load test registration hold")
	}
	lease, err := parseTestRegistrationLease(object.Data["lease.json"])
	if err != nil {
		return nil, err
	}
	name, err := testRegistrationLeaseName(lease.TestRegistrationReservation)
	if err != nil {
		return nil, err
	}
	if object.UID != options.UID || name != options.ConfigMap.Name {
		return nil, errors.New("test registration hold identity mismatch")
	}
	if options.Now().Before(lease.ArmedAt) {
		return nil, errors.New("test registration hold is armed in the future")
	}
	return &testRegistrationHold{
		TestRegistrationHoldOptions: options,
		reservation:                 lease.TestRegistrationReservation,
		uid:                         object.UID,
		boundID:                     lease.VMID,
		finished:                    lease.Released || !object.DeletionTimestamp.IsZero() || !options.Now().Before(lease.ExpiresAt),
	}, nil
}

func (h *testRegistrationHold) matches(instance *privatev1.ComputeInstance) bool {
	metadata := instance.GetMetadata()
	created := metadata.GetCreationTimestamp()
	return instance.GetId() != "" && !metadata.HasDeletionTimestamp() &&
		metadata.GetTenant() == h.reservation.Tenant && metadata.GetProject() == h.reservation.Project &&
		metadata.GetName() == h.reservation.VMName && created != nil && created.CheckValid() == nil &&
		!created.AsTime().Before(h.reservation.ArmedAt) && created.AsTime().Before(h.reservation.ExpiresAt) &&
		!created.AsTime().After(h.Now()) && (h.boundID == "" || h.boundID == instance.GetId())
}

func (h *testRegistrationHold) Held(ctx context.Context, instance *privatev1.ComputeInstance) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.finished || !h.Now().Before(h.reservation.ExpiresAt) {
		h.finished = true
		return false, nil
	}
	if !h.matches(instance) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, min(2*time.Second, h.reservation.ExpiresAt.Sub(h.Now())))
	defer cancel()
	for range 3 {
		if !h.Now().Before(h.reservation.ExpiresAt) {
			h.finished = true
			return false, nil
		}
		object := &corev1.ConfigMap{}
		err := h.Client.Get(ctx, h.ConfigMap, object)
		if apierrors.IsNotFound(err) || (err == nil && (object.UID != h.uid || !object.DeletionTimestamp.IsZero())) {
			h.finished = true
			return false, nil
		}
		if err != nil {
			return false, errors.New("cannot read test registration hold")
		}
		lease, err := parseTestRegistrationLease(object.Data["lease.json"])
		if err != nil {
			return false, err
		}
		if name, nameErr := testRegistrationLeaseName(lease.TestRegistrationReservation); nameErr != nil ||
			name != h.ConfigMap.Name || (h.boundID != "" && lease.VMID != h.boundID) {
			return false, errors.New("test registration hold reservation changed")
		}
		if lease.Released {
			h.finished = true
			return false, nil
		}
		if lease.VMID != "" {
			h.boundID = lease.VMID
			return lease.VMID == instance.GetId() && h.Now().Before(h.reservation.ExpiresAt), nil
		}
		lease.VMID = instance.GetId()
		data, err := json.Marshal(lease)
		if err != nil {
			return false, errors.New("cannot encode test registration hold")
		}
		object.Data["lease.json"] = string(data)
		err = h.Client.Update(ctx, object)
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return false, errors.New("cannot bind test registration hold")
		}
		h.boundID = instance.GetId()
		return h.Now().Before(h.reservation.ExpiresAt), nil
	}
	return false, errors.New("test registration hold binding conflicted")
}
