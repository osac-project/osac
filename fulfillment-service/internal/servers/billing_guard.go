/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Stable reasons carried in the ErrorInfo detail of the provider-dependent billing failures.
const (
	// billingNotConfiguredReason reports that the deployment has no billing provider.
	billingNotConfiguredReason = "BILLING_NOT_CONFIGURED"

	// billingProviderUnavailableReason reports that a provider is configured but unusable, for example because its
	// credential Secret is unreadable.
	billingProviderUnavailableReason = "BILLING_PROVIDER_UNAVAILABLE"

	// billingAccountUnavailableReason reports that a tenant has no current CONNECTED assignment to an active billing
	// account, so tenant-scoped billing reads fail instead of falling back to the global service rates.
	billingAccountUnavailableReason = "BILLING_ACCOUNT_UNAVAILABLE"
)

// requireAdapter is the guard every provider-dependent billing handler calls first. It returns the adapter to use, so
// a handler never holds a nil adapter, and fails with FAILED_PRECONDITION/BILLING_NOT_CONFIGURED (HTTP 400 over REST)
// when billing is off, or UNAVAILABLE/BILLING_PROVIDER_UNAVAILABLE (HTTP 503 over REST) when the adapter could not be
// built. Neither failure names the provider URL, a Secret, or the cause. Only the provider status server reads the
// provider directly, because it reports the two states separately instead of failing.
func requireAdapter(provider *billing.Provider) (billing.Adapter, error) {
	if !provider.IsConfigured() {
		return nil, billingFailure(codes.FailedPrecondition, "billing is not configured",
			billingNotConfiguredReason)
	}
	adapter, err := provider.Adapter()
	if err != nil || adapter == nil {
		return nil, billingFailure(codes.Unavailable, "billing provider is unavailable",
			billingProviderUnavailableReason)
	}
	return adapter, nil
}

// NewBillingAvailabilityInterceptor returns a unary interceptor that reports billing availability for the given
// provider-dependent methods before any later interceptor or handler validates their request. Reference resolution
// runs after this interceptor, so without it a disabled deployment answered an unresolved account reference with
// INVALID_ARGUMENT instead of the stable FAILED_PRECONDITION/BILLING_NOT_CONFIGURED. Only a disabled provider
// short-circuits: a configured but unusable provider keeps the existing order and the handler's
// UNAVAILABLE/BILLING_PROVIDER_UNAVAILABLE. It makes no provider call.
func NewBillingAvailabilityInterceptor(provider *billing.Provider,
	methods ...string) grpc.UnaryServerInterceptor {
	guarded := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		guarded[method] = struct{}{}
	}
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler) (any, error) {
		if provider != nil && !provider.IsConfigured() {
			if _, ok := guarded[info.FullMethod]; ok {
				if _, err := requireAdapter(provider); err != nil {
					return nil, err
				}
			}
		}
		return handler(ctx, request)
	}
}

func connectedTenantBillingAccount(ctx context.Context, assignments *dao.GenericDAO[*privatev1.TenantBillingAssignment],
	accounts *dao.GenericDAO[*privatev1.BillingAccount], tenantID string,
) (account *privatev1.BillingAccount, ineligible, err error) {
	unavailable := failedPreconditionWithReason(billingAccountUnavailableReason,
		"tenant has no connected billing account")
	if !auth.SubjectFromContext(ctx).Tenants.Contains(tenantID) {
		return nil, unavailable, nil
	}
	_, account, err = connectedActiveAssignmentAccount(ctx, assignments, accounts, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if account == nil || assignmentAccountState(account) != billing.AccountActive {
		return nil, unavailable, nil
	}
	return account, nil, nil
}

// billingFailure builds a status error carrying the stable reason as an ErrorInfo detail, falling back to the plain
// status error when the detail cannot be attached.
func billingFailure(code codes.Code, message, reason string) error {
	result := status.New(code, message)
	if detailed, err := result.WithDetails(&errdetails.ErrorInfo{Reason: reason}); err == nil {
		result = detailed
	}
	return result.Err()
}

// mapClassifiedBillingError classifies a *billing.Error from provider I/O: unavailability or a timeout becomes
// UNAVAILABLE with unavailableReason, and any other classified failure surfaces the provider's reason as
// FAILED_PRECONDITION detail. The caller picks unavailableReason so discovery can report a stable token while
// assignment reports the provider's own reason (e.g. TIMEOUT).
func mapClassifiedBillingError(err *billing.Error, unavailableReason string) error {
	if err.Reason == billing.ReasonUnavailable || err.Reason == billing.ReasonTimeout {
		return billingFailure(codes.Unavailable,
			fmt.Sprintf("billing provider is unavailable: %s", err.Reason), unavailableReason)
	}
	return billingFailure(codes.FailedPrecondition,
		fmt.Sprintf("billing provider error: %s", err.Reason), string(err.Reason))
}
