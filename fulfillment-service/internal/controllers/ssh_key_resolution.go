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

type protectedSSHKeyScope struct {
	tenant  string
	project string
	name    string
}

func matchesProtectedSSHKeyMetadata(secret *privatev1.Secret, scope protectedSSHKeyScope) bool {
	metadata := secret.GetMetadata()
	return metadata != nil && metadata.GetTenant() == scope.tenant &&
		metadata.GetProject() == scope.project && metadata.GetName() == scope.name
}

func resolveProtectedSSHKeyID(
	ctx context.Context,
	secretsClient privatev1.SecretsClient,
	reference *privatev1.SecretReference,
	ownerTenant string,
) (string, error) {
	if (reference.GetTenant() != "" && reference.GetTenant() != ownerTenant) || reference.GetShared() {
		return "", status.Error(codes.InvalidArgument, "SSH key reference must select the consuming resource's tenant")
	}
	if reference.GetName() == "" {
		return "", status.Error(codes.InvalidArgument, "SSH key system-project reference has no name")
	}

	project := reference.GetProject()
	scope := protectedSSHKeyScope{tenant: ownerTenant, project: project, name: reference.GetName()}
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q",
		ownerTenant,
		project,
		reference.GetName(),
	)
	listResponse, err := secretsClient.List(ctx, privatev1.SecretsListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return "", err
	}
	if listResponse == nil {
		return "", status.Error(codes.Internal, "SSH key Secret List returned no response")
	}
	items := listResponse.GetItems()
	if listResponse.GetSize() != 1 || listResponse.GetTotal() != 1 || len(items) != 1 {
		return "", status.Error(codes.NotFound,
			"SSH key Secret was not found in the consuming tenant's system project")
	}
	listedSecret := items[0]
	if listedSecret.GetId() == "" || !matchesProtectedSSHKeyMetadata(listedSecret, scope) {
		return "", status.Error(codes.NotFound,
			"SSH key Secret was not found in the consuming tenant's system project")
	}
	if reference.GetId() != "" && reference.GetId() != listedSecret.GetId() {
		return "", status.Error(codes.InvalidArgument, "SSH key Secret reference ID and name do not match")
	}
	return listedSecret.GetId(), nil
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
	ownerTenant string,
) (string, error) {
	if reference == nil {
		return "", nil
	}
	fail := func(err error) (string, error) {
		return "", classifySSHKeyResolutionError(err)
	}
	project := reference.GetProject()
	if (project == auth.SystemProjectName || strings.HasPrefix(project, auth.SystemProjectName+".")) && ownerTenant == "" {
		return fail(status.Error(codes.InvalidArgument, "SSH key owner tenant is required for system-project references"))
	}
	protected := auth.IsInReservedSystemProjectScope(ownerTenant, project)
	id := reference.GetId()
	var scope protectedSSHKeyScope
	if protected {
		var err error
		id, err = resolveProtectedSSHKeyID(ctx, secretsClient, reference, ownerTenant)
		if err != nil {
			return fail(err)
		}
		scope = protectedSSHKeyScope{tenant: ownerTenant, project: project, name: reference.GetName()}
	} else if id == "" {
		return fail(status.Error(codes.InvalidArgument, "SSH key Secret reference has no id"))
	}

	response, err := secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{
		Id: id,
	}.Build())
	if err != nil {
		return fail(err)
	}
	if response == nil || response.GetObject() == nil {
		return fail(status.Error(codes.Internal, "SSH key Secret Get returned no object"))
	}
	secret := response.GetObject()
	if protected && (secret.GetId() != id || !matchesProtectedSSHKeyMetadata(secret, scope)) {
		return fail(status.Error(codes.NotFound,
			"SSH key Secret was not found in the consuming tenant's system project"))
	}
	key, err := validateResolvedSSHKey(id, secret)
	if err != nil {
		return fail(err)
	}
	return key, nil
}
