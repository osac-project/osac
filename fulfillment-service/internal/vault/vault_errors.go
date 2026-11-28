/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package vault

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	vaultapi "github.com/hashicorp/vault/api"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

// ErrorDetail returns the messages of the provisioning errors in the chain,
// which name the failed step, the tenant and the provider HTTP status. It is
// meant for log lines: provider response bodies are never included, so a
// failure is reported without leaking secrets. It returns an empty string when
// the chain holds no provisioning error, for example for token or login
// failures whose text may reproduce a provider response body.
func ErrorDetail(err error) string {
	var details []string
	for err != nil {
		if provisioning, ok := err.(*provisioningError); ok {
			details = append(details, provisioning.Error())
		}
		err = errors.Unwrap(err)
	}
	return strings.Join(details, ": ")
}

// ToGrpcError converts a vault error to an appropriate gRPC status error.
func ToGrpcError(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, vaultapi.ErrSecretNotFound) {
		return grpcstatus.Error(grpccodes.NotFound,
			"secret not found in vault")
	}

	var responseErr *vaultapi.ResponseError
	if errors.As(err, &responseErr) {
		switch responseErr.StatusCode {
		case http.StatusBadRequest:
			if slices.Contains(responseErr.Errors, "check-and-set parameter did not match the current version") {
				return grpcstatus.Error(grpccodes.Aborted,
					"vault secret version changed; re-read and retry the update")
			}
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"invalid vault request")
		case http.StatusUnauthorized:
			return grpcstatus.Error(grpccodes.Unauthenticated,
				"vault authentication failed")
		case http.StatusForbidden:
			return grpcstatus.Error(grpccodes.PermissionDenied,
				"vault access denied")
		case http.StatusNotFound:
			return grpcstatus.Error(grpccodes.NotFound,
				"secret not found in vault")
		case http.StatusTooManyRequests:
			return grpcstatus.Error(grpccodes.ResourceExhausted,
				"vault rate limit exceeded")
		case http.StatusServiceUnavailable:
			return grpcstatus.Error(grpccodes.Unavailable,
				"vault unavailable")
		case http.StatusInternalServerError:
			return grpcstatus.Error(grpccodes.Internal,
				"vault internal error")
		}
		return grpcstatus.Error(grpccodes.Internal,
			fmt.Sprintf("vault operation failed (HTTP %d)", responseErr.StatusCode))
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return grpcstatus.Error(grpccodes.Unavailable,
			"vault operation failed")
	}

	return grpcstatus.Error(grpccodes.Internal,
		"vault operation failed")
}

// IsSecretNotFound reports whether a Vault operation failed because its secret
// is absent. It accepts the Vault API errors returned by the secret store and
// gRPC NotFound errors returned by implementations of SecretStore.
func IsSecretNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, vaultapi.ErrSecretNotFound) {
		return true
	}
	var responseErr *vaultapi.ResponseError
	if errors.As(err, &responseErr) && responseErr.StatusCode == http.StatusNotFound {
		return true
	}
	return grpcstatus.Code(err) == grpccodes.NotFound
}

// isPermissionDeniedError checks if the error is a Vault permission denied error (HTTP 403).
func isPermissionDeniedError(err error) bool {
	var respErr *vaultapi.ResponseError
	if errors.As(err, &respErr) && respErr.StatusCode == http.StatusForbidden {
		return true
	}
	return false
}
