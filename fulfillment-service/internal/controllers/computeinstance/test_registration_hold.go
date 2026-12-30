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

// MaxTestRegistrationHoldLifetime bounds every lease. A lease that cannot be
// read or parsed when the controller starts is retried until this deadline
// after startup and then expires, so a restart can never block unrelated
// reconciliation indefinitely.
const MaxTestRegistrationHoldLifetime = 10 * time.Minute

// DefaultTestRegistrationHoldLifetime is the reservation lifetime a fixture
// install uses when the caller does not set one.
const DefaultTestRegistrationHoldLifetime = 5 * time.Minute

type testRegistrationHold struct {
	mu sync.Mutex
	TestRegistrationHoldOptions
	reservation testRegistrationReservation
	// degraded marks a lease whose state is unknown because it could not be
	// read or parsed at startup. A degraded hold gates nothing; every Held
	// call retries the lease and adopts it once it becomes readable, until
	// retryUntil expires the hold permanently.
	degraded   bool
	retryUntil time.Time
	uid        types.UID
	boundID    string
	finished   bool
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
		lease.ExpiresAt.Sub(lease.ArmedAt) > MaxTestRegistrationHoldLifetime {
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
// A missing or replaced lease is permanently inactive: startup must not block
// reconciliation on a reservation that no longer exists. A lease that cannot
// be read or parsed leaves the hold degraded: Held retries the lease and the
// hold expires at most MaxTestRegistrationHoldLifetime after startup, so an
// unreadable lease can never keep a restarted controller down or hold
// reconciliation indefinitely.
func NewTestRegistrationHold(ctx context.Context, options TestRegistrationHoldOptions) (RegistrationHold, error) {
	if options.Client == nil || options.Now == nil || options.ConfigMap.Namespace == "" || options.ConfigMap.Name == "" || options.UID == "" {
		return nil, errors.New("test registration hold requires client, clock, namespaced ConfigMap and UID")
	}
	hold := &testRegistrationHold{
		TestRegistrationHoldOptions: options,
		degraded:                    true,
		retryUntil:                  options.Now().Add(MaxTestRegistrationHoldLifetime),
	}
	// A failed startup read or parse never fails the controller; the degraded
	// hold retries the lease on every Held call and surfaces those errors.
	_ = hold.adopt(ctx)
	return hold, nil
}

// adopt reads the lease and moves the hold to the lease's state. A missing or
// replaced lease finishes the hold; a valid, armed lease is adopted and clears
// the degraded state. It returns an error only while the lease cannot be read
// or parsed, which the caller retries. A lease armed in the future keeps the
// hold degraded so adoption is retried once it arms.
func (h *testRegistrationHold) adopt(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	object := &corev1.ConfigMap{}
	err := h.Client.Get(ctx, h.ConfigMap, object)
	if apierrors.IsNotFound(err) {
		h.finished = true
		h.degraded = false
		return nil
	}
	if err != nil {
		return errors.New("cannot read test registration hold")
	}
	lease, err := parseTestRegistrationLease(object.Data["lease.json"])
	if err != nil {
		return err
	}
	name, err := testRegistrationLeaseName(lease.TestRegistrationReservation)
	if err != nil {
		return err
	}
	if object.UID != h.UID || name != h.ConfigMap.Name {
		// The pinned lease no longer exists; never follow its replacement.
		h.finished = true
		h.degraded = false
		return nil
	}
	if h.Now().Before(lease.ArmedAt) {
		return nil
	}
	h.degraded = false
	h.reservation = lease.TestRegistrationReservation
	h.uid = object.UID
	h.boundID = lease.VMID
	h.finished = lease.Released || !object.DeletionTimestamp.IsZero() || !h.Now().Before(lease.ExpiresAt)
	return nil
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
	if h.finished {
		return false, nil
	}
	if h.degraded {
		if !h.Now().Before(h.retryUntil) {
			// The lease stayed unreadable or unparsable past the bounded
			// recovery deadline; expire the hold so reconciliation proceeds.
			h.finished = true
			return false, nil
		}
		if err := h.adopt(ctx); err != nil {
			return false, err
		}
		if h.finished {
			return false, nil
		}
		if h.degraded {
			// The lease is still unreadable, unparsable or not yet armed;
			// gate nothing and let the next reconciliation retry.
			return false, nil
		}
	}
	if !h.Now().Before(h.reservation.ExpiresAt) {
		h.finished = true
		return false, nil
	}
	if !h.matches(instance) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, min(2*time.Second, h.reservation.ExpiresAt.Sub(h.Now())))
	defer cancel()
	// testRegistrationBindAttempts bounds optimistic lease-binding retries;
	// conflicts past the last attempt surface as an error instead of looping.
	const testRegistrationBindAttempts = 3
	for range testRegistrationBindAttempts {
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
			if !h.Now().Before(h.reservation.ExpiresAt) {
				// Expiry is terminal: a later clock rollback must not reactivate the hold.
				h.finished = true
				return false, nil
			}
			return lease.VMID == instance.GetId(), nil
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
		if !h.Now().Before(h.reservation.ExpiresAt) {
			// Expiry is terminal on the successful-binding path too, not only
			// on the conflict-retry path above.
			h.finished = true
			return false, nil
		}
		return true, nil
	}
	return false, errors.New("test registration hold binding conflicted")
}
