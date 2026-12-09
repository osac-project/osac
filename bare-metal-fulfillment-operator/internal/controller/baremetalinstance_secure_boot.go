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
	"fmt"

	v1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
)

// secureBootRejection is a terminal backend admission failure. Reason is a
// HostConditionReason* constant; Message identifies Secure Boot as the reason.
type secureBootRejection struct {
	Reason  string
	Message string
}

func resolveSecureBoot(policy v1alpha1.BareMetalInstanceSecureBoot, support management.SecureBootSupport) (*bool, *secureBootRejection) {
	switch policy {
	case v1alpha1.SecureBootUnspecified:
		return nil, nil
	case v1alpha1.SecureBootDisabled:
		decision := false
		return &decision, nil
	case v1alpha1.SecureBootPreferred:
		switch support {
		case management.SecureBootSupportUnsupported:
			decision := false
			return &decision, nil
		case management.SecureBootSupportRequestOnly, management.SecureBootSupportFailClosed:
			decision := true
			return &decision, nil
		default:
			decision := false
			return &decision, nil
		}
	case v1alpha1.SecureBootRequired:
		switch support {
		case management.SecureBootSupportFailClosed:
			decision := true
			return &decision, nil
		case management.SecureBootSupportRequestOnly:
			return nil, &secureBootRejection{
				Reason:  v1alpha1.HostConditionReasonSecureBootEnforcementUnsupported,
				Message: "provider cannot enforce Secure Boot",
			}
		default:
			return nil, &secureBootRejection{
				Reason:  v1alpha1.HostConditionReasonSecureBootUnsupported,
				Message: "provider cannot issue Secure Boot requests",
			}
		}
	default:
		return nil, &secureBootRejection{
			Reason:  v1alpha1.HostConditionReasonSecureBootUnsupported,
			Message: fmt.Sprintf("unknown Secure Boot policy %q", policy),
		}
	}
}
