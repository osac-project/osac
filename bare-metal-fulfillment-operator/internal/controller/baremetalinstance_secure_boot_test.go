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
	"strings"
	"testing"

	v1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
	"k8s.io/utils/ptr"
)

type secureBootAdmissionCase struct {
	name         string
	policy       v1alpha1.BareMetalInstanceSecureBoot
	support      management.SecureBootSupport
	wantDecision *bool
	wantReason   string
}

var secureBootAdmissionCases = []secureBootAdmissionCase{
	{
		name:    "legacy absence proceeds without persisting on unsupported provider",
		policy:  v1alpha1.SecureBootUnspecified,
		support: management.SecureBootSupportUnsupported,
	},
	{
		name:    "legacy absence proceeds without persisting on request-only provider",
		policy:  v1alpha1.SecureBootUnspecified,
		support: management.SecureBootSupportRequestOnly,
	},
	{
		name:    "legacy absence proceeds without persisting on fail-closed provider",
		policy:  v1alpha1.SecureBootUnspecified,
		support: management.SecureBootSupportFailClosed,
	},
	{
		name:         "disabled resolves false on unsupported provider",
		policy:       v1alpha1.SecureBootDisabled,
		support:      management.SecureBootSupportUnsupported,
		wantDecision: ptr.To(false),
	},
	{
		name:         "disabled resolves false on request-only provider",
		policy:       v1alpha1.SecureBootDisabled,
		support:      management.SecureBootSupportRequestOnly,
		wantDecision: ptr.To(false),
	},
	{
		name:         "disabled resolves false on fail-closed provider",
		policy:       v1alpha1.SecureBootDisabled,
		support:      management.SecureBootSupportFailClosed,
		wantDecision: ptr.To(false),
	},
	{
		name:         "preferred falls back to false on unsupported provider",
		policy:       v1alpha1.SecureBootPreferred,
		support:      management.SecureBootSupportUnsupported,
		wantDecision: ptr.To(false),
	},
	{
		name:         "preferred falls back to false on unknown provider capability",
		policy:       v1alpha1.SecureBootPreferred,
		support:      management.SecureBootSupport(255),
		wantDecision: ptr.To(false),
	},
	{
		name:         "preferred resolves true on request-only provider",
		policy:       v1alpha1.SecureBootPreferred,
		support:      management.SecureBootSupportRequestOnly,
		wantDecision: ptr.To(true),
	},
	{
		name:         "preferred resolves true on fail-closed provider",
		policy:       v1alpha1.SecureBootPreferred,
		support:      management.SecureBootSupportFailClosed,
		wantDecision: ptr.To(true),
	},
	{
		name:         "required resolves true on fail-closed provider",
		policy:       v1alpha1.SecureBootRequired,
		support:      management.SecureBootSupportFailClosed,
		wantDecision: ptr.To(true),
	},
	{
		name:       "required rejected without decision on request-only provider",
		policy:     v1alpha1.SecureBootRequired,
		support:    management.SecureBootSupportRequestOnly,
		wantReason: v1alpha1.HostConditionReasonSecureBootEnforcementUnsupported,
	},
	{
		name:       "required rejected without decision on unsupported provider",
		policy:     v1alpha1.SecureBootRequired,
		support:    management.SecureBootSupportUnsupported,
		wantReason: v1alpha1.HostConditionReasonSecureBootUnsupported,
	},
	{
		name:       "unknown value rejected conservatively even on a fail-closed provider",
		policy:     "Enabled",
		support:    management.SecureBootSupportFailClosed,
		wantReason: v1alpha1.HostConditionReasonSecureBootUnsupported,
	},
}

func TestResolveSecureBoot(t *testing.T) {
	for _, tt := range secureBootAdmissionCases {
		t.Run(tt.name, func(t *testing.T) {
			decision, rejection := resolveSecureBoot(tt.policy, tt.support)
			if tt.wantDecision == nil {
				if decision != nil {
					t.Fatalf("resolveSecureBoot(%q, %d) decision = %t, want nil", tt.policy, tt.support, *decision)
				}
			} else {
				if decision == nil {
					t.Fatalf("resolveSecureBoot(%q, %d) decision = nil, want %t", tt.policy, tt.support, *tt.wantDecision)
				}
				if *decision != *tt.wantDecision {
					t.Errorf("resolveSecureBoot(%q, %d) decision = %t, want %t", tt.policy, tt.support, *decision, *tt.wantDecision)
				}
			}
			if tt.wantReason == "" {
				if rejection != nil {
					t.Fatalf("resolveSecureBoot(%q, %d) rejection = %+v, want nil", tt.policy, tt.support, rejection)
				}
				return
			}
			if rejection == nil {
				t.Fatalf("resolveSecureBoot(%q, %d) rejection = nil, want %q", tt.policy, tt.support, tt.wantReason)
			}
			if rejection.Reason != tt.wantReason {
				t.Errorf("rejection.Reason = %q, want %q", rejection.Reason, tt.wantReason)
			}
			if !strings.Contains(rejection.Message, "Secure Boot") {
				t.Errorf("rejection.Message = %q, want it to identify Secure Boot", rejection.Message)
			}
		})
	}
}
