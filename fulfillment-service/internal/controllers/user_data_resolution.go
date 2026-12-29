/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controllers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// UserDataSecretKey is the key used in the user-data Secret to store the cloud-init content.
const UserDataSecretKey = "userdata"

// Reasons classifying a user-data Secret resolution failure. Permanent reports
// which of them are terminal.
const (
	UserDataResolutionReasonSecretNotFound    = "SecretNotFound"
	UserDataResolutionReasonSecretInvalid     = "SecretInvalid"
	UserDataResolutionReasonSecretUnavailable = "SecretUnavailable"
	UserDataResolutionReasonInternalError     = "InternalError"
)

// UserDataResolutionRetryDelay is the initial delay callers should use when
// wrapping a retryable user-data Secret resolution failure with RequeueAfter.
// The shared reconciler doubles it after each failed retry, up to one minute.
const UserDataResolutionRetryDelay = time.Second

// UserDataResolutionError marks a user-data Secret resolution failure,
// classified by Reason. It intentionally does not implement RequeueAfter, so an
// unwrapped error is never requeued.
type UserDataResolutionError struct {
	Reason string
	Err    error
}

// Permanent reports whether the failure is terminal: retrying cannot succeed.
func (e *UserDataResolutionError) Permanent() bool {
	switch e.Reason {
	case UserDataResolutionReasonSecretNotFound, UserDataResolutionReasonSecretInvalid:
		return true
	default:
		return false
	}
}

func (e *UserDataResolutionError) Error() string {
	return fmt.Sprintf("failed to fetch user_data_source.secret: %v", e.Err)
}

func (e *UserDataResolutionError) Unwrap() error {
	return e.Err
}

// ResolveUserData returns the cloud-init content from an inline source or from
// the referenced Secret. It only classifies failures; callers decide the retry
// and status policy.
func ResolveUserData(
	ctx context.Context,
	secretsClient privatev1.SecretsClient,
	source *privatev1.UserDataSource,
) (string, error) {
	if source == nil {
		return "", nil
	}
	reference := source.GetSecret()
	if reference == nil {
		return source.GetInline(), nil
	}
	if reference.GetId() == "" {
		return "", &UserDataResolutionError{
			Reason: UserDataResolutionReasonSecretInvalid,
			Err:    status.Error(codes.InvalidArgument, "user_data_source.secret must have an id"),
		}
	}
	if secretsClient == nil {
		return "", &UserDataResolutionError{
			Reason: UserDataResolutionReasonInternalError,
			Err:    errors.New("secrets client is required to resolve user_data_source.secret"),
		}
	}

	response, err := secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{
		Id: reference.GetId(),
	}.Build())
	if err != nil {
		var reason string
		switch status.Code(err) {
		case codes.NotFound:
			reason = UserDataResolutionReasonSecretNotFound
		case codes.InvalidArgument:
			reason = UserDataResolutionReasonSecretInvalid
		case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
			reason = UserDataResolutionReasonSecretUnavailable
		default:
			reason = UserDataResolutionReasonInternalError
		}
		return "", &UserDataResolutionError{Reason: reason, Err: err}
	}

	value, ok := response.GetObject().GetData()[UserDataSecretKey]
	if !ok || len(value) == 0 {
		return "", &UserDataResolutionError{
			Reason: UserDataResolutionReasonSecretInvalid,
			Err: status.Errorf(
				codes.InvalidArgument,
				"secret %q is missing non-empty data[%q]",
				reference.GetId(),
				UserDataSecretKey,
			),
		}
	}
	return string(value), nil
}
