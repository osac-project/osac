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

package deployed

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type suppliedToken struct {
	auth.TokenSource
	access string
}

func (s suppliedToken) Token(context.Context) (*auth.Token, error) {
	return &auth.Token{Access: s.access}, nil
}

func TestObserverIdentityPin(t *testing.T) {
	for _, test := range []struct {
		name    string
		claims  map[string]any
		allowed bool
	}{
		{"preferred identity", map[string]any{"preferred_username": "observer"}, true},
		{"issuer username claim", map[string]any{"username": "observer"}, true},
		{"other identity", map[string]any{"username": "administrator"}, false},
		{"conflicting claims", map[string]any{"preferred_username": "administrator", "username": "observer"}, false},
		{"missing identity", map[string]any{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := NewWithT(t)
			claims, err := json.Marshal(test.claims)
			g.Expect(err).NotTo(HaveOccurred())
			// Unsigned parsing fixtures never leave this unit test; authorization is server-owned.
			access := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims) + "."
			source := &observerTokens{TokenSource: suppliedToken{access: access}, name: "observer"}
			_, err = source.Token(context.Background())
			if test.allowed {
				g.Expect(err).NotTo(HaveOccurred())
			} else {
				g.Expect(err).To(HaveOccurred())
			}
		})
	}
}

func TestRunOwnedDeletionBoundary(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*ownedRun, *ownedVM, *publicv1.ComputeInstance)
	}{
		{"exact owned VM", func(*ownedRun, *ownedVM, *publicv1.ComputeInstance) {}},
		{"replacement ID", func(_ *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) { vm.SetId("replacement") }},
		{"different tenant", func(_ *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) { vm.GetMetadata().SetTenant("other") }},
		{"different project", func(_ *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) { vm.GetMetadata().SetProject("other") }},
		{"different name", func(_ *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) { vm.GetMetadata().SetName("retained") }},
		{"missing run label", func(_ *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) { vm.GetMetadata().SetLabels(nil) }},
		{"preexisting resource", func(run *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) {
			vm.GetMetadata().SetCreationTimestamp(timestamppb.New(run.StartedAt.Add(-time.Hour)))
		}},
		{"outside admission window", func(run *ownedRun, _ *ownedVM, vm *publicv1.ComputeInstance) {
			vm.GetMetadata().SetCreationTimestamp(timestamppb.New(run.StartedAt.Add(time.Hour)))
		}},
		{"not attempted by run", func(_ *ownedRun, owned *ownedVM, _ *publicv1.ComputeInstance) { owned.Attempted = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := NewWithT(t)
			run := &ownedRun{RunID: "run", Tenant: "tenant", Project: "", StartedAt: time.Now().UTC()}
			owned := ownedVM{Name: "new-vm", ID: "owned", Attempted: true}
			vm := publicv1.ComputeInstance_builder{Id: "owned", Metadata: publicv1.Metadata_builder{
				Name: "new-vm", Tenant: "tenant", Labels: map[string]string{ownershipLabel: "run"}, CreationTimestamp: timestamppb.New(run.StartedAt),
			}.Build()}.Build()
			test.mutate(run, &owned, vm)
			g.Expect(ownsVM(run, owned, vm)).To(Equal(test.name == "exact owned VM"))
		})
	}
}
