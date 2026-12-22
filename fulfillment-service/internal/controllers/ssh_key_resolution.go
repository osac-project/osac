/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/sshkey"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/secretreference"
)

// Reasons classifying an SSH-key Secret resolution failure. Permanent reports
// which of them are terminal.
const (
	SSHKeyResolutionReasonSecretNotFound    = "SecretNotFound"
	SSHKeyResolutionReasonSecretInvalid     = "SecretInvalid"
	SSHKeyResolutionReasonSecretUnavailable = "SecretUnavailable"
	SSHKeyResolutionReasonInternalError     = "InternalError"
)

// SSHKeyResolutionRetryDelay is the initial delay callers should use when
// wrapping a retryable SSH-key Secret resolution failure with RequeueAfter.
// The shared reconciler doubles it after each failed retry, up to one minute.
const SSHKeyResolutionRetryDelay = time.Second

// SSHKeyResolutionError marks an SSH-key Secret resolution failure, classified
// by Reason. It intentionally does not implement RequeueAfter, so an unwrapped
// error is never requeued.
type SSHKeyResolutionError struct {
	Reason string
	Err    error
}

// Permanent reports whether the failure is terminal: retrying cannot succeed.
func (e *SSHKeyResolutionError) Permanent() bool {
	switch e.Reason {
	case SSHKeyResolutionReasonSecretNotFound, SSHKeyResolutionReasonSecretInvalid:
		return true
	default:
		return false
	}
}

func (e *SSHKeyResolutionError) Error() string {
	return fmt.Sprintf("failed to resolve SSH public key Secret: %v", e.Err)
}

func (e *SSHKeyResolutionError) Unwrap() error {
	return e.Err
}

func classifySSHKeyResolutionError(err error) *SSHKeyResolutionError {
	var reason string
	switch status.Code(err) {
	case codes.NotFound:
		reason = SSHKeyResolutionReasonSecretNotFound
	case codes.InvalidArgument:
		reason = SSHKeyResolutionReasonSecretInvalid
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		reason = SSHKeyResolutionReasonSecretUnavailable
	default:
		reason = SSHKeyResolutionReasonInternalError
	}
	return &SSHKeyResolutionError{Reason: reason, Err: err}
}

func validateResolvedSSHKey(identifier string, secret *privatev1.Secret) (string, error) {
	if err := sshkey.ValidateSSHKeySecretData(secret.GetType(), secret.GetData()); err != nil {
		return "", status.Errorf(
			codes.InvalidArgument,
			"SSH key Secret %q is invalid: %v",
			identifier,
			err,
		)
	}
	return string(secret.GetData()["public_key"]), nil
}

// ResolveSSHKey fetches and validates the SSH key Secret referenced by an instance. Protected
// system-project references are resolved within ownerTenant before the Secret value is fetched.
func ResolveSSHKey(
	ctx context.Context,
	secretsClient privatev1.SecretsClient,
	reference *privatev1.SecretReference,
	ownerTenants ...string,
) (string, error) {
	if reference == nil {
		return "", nil
	}
	fail := func(err error) (string, error) {
		return "", classifySSHKeyResolutionError(err)
	}
	if len(ownerTenants) > 1 {
		return fail(status.Error(codes.InvalidArgument, "SSH key owner tenant must be provided at most once"))
	}
	ownerTenant := ""
	if len(ownerTenants) == 1 {
		ownerTenant = ownerTenants[0]
	}
	project := reference.GetProject()
	if (project == auth.SystemProjectName || strings.HasPrefix(project, auth.SystemProjectName+".")) && ownerTenant == "" {
		return fail(status.Error(codes.InvalidArgument, "SSH key owner tenant is required for system-project references"))
	}
	protected := auth.IsInReservedSystemProjectScope(ownerTenant, project)
	id := reference.GetId()
	var secret *privatev1.Secret
	if protected {
		if (reference.GetTenant() != "" && reference.GetTenant() != ownerTenant) || reference.GetShared() {
			return fail(status.Error(codes.InvalidArgument, "SSH key reference must select the consuming resource's tenant"))
		}
		var err error
		secret, err = secretreference.Resolve(ctx, secretsClient, ownerTenant, reference)
		if err != nil {
			return fail(err)
		}
	} else if id == "" {
		return fail(status.Error(codes.InvalidArgument, "SSH key Secret reference has no id"))
	}

	if !protected {
		response, err := secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: id}.Build())
		if err != nil {
			return fail(err)
		}
		if response == nil || response.GetObject() == nil {
			return fail(status.Error(codes.Internal, "SSH key Secret Get returned no object"))
		}
		secret = response.GetObject()
	}
	key, err := validateResolvedSSHKey(secret.GetId(), secret)
	if err != nil {
		return fail(err)
	}
	return key, nil
}
