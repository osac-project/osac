/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tool calls include token exchange and at most one public API request. Do not
// keep an HTTP request open indefinitely if either dependency stalls.
const toolCallTimeout = 30 * time.Second

func toolCallContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, toolCallTimeout)
}

type toolError struct {
	RequestID        string   `json:"request_id"`
	Category         string   `json:"category"`
	GRPCCode         string   `json:"grpc_code"`
	OriginalGRPCCode string   `json:"-"`
	Message          string   `json:"message"`
	Retryable        bool     `json:"retryable"`
	Details          []string `json:"details"`
}

func (e *toolError) Error() string {
	encoded, err := json.Marshal(e)
	if err != nil {
		return `{"category":"upstream_failure","grpc_code":"Unknown","message":"The OSAC request failed.","retryable":false,"details":[]}`
	}
	return string(encoded)
}

type toolRequestIDKey struct{}

func newToolRequestID() string { return uuid.NewString() }

func withToolRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, toolRequestIDKey{}, requestID)
}

func toolRequestIDFromContext(ctx context.Context) string {
	requestID, _ := ctx.Value(toolRequestIDKey{}).(string)
	return requestID
}

func newToolError(category, grpcCode, message string, retryable bool) *toolError {
	return newToolErrorWithRequestID(newToolRequestID(), category, grpcCode, message, retryable)
}

func newToolErrorWithRequestID(requestID, category, grpcCode, message string, retryable bool) *toolError {
	return &toolError{
		RequestID: requestID,
		Category:  category,
		GRPCCode:  grpcCode,
		Message:   message,
		Retryable: retryable,
		Details:   []string{},
	}
}

func safeTokenExchangeError(err error) error {
	return safeTokenExchangeErrorWithRequestID(err, newToolRequestID())
}

func safeTokenExchangeErrorWithRequestID(err error, requestID string) error {
	if errors.Is(err, errOAuthTokenExchangeUnavailable) {
		return newToolErrorWithRequestID(
			requestID,
			"service_unavailable",
			"Unavailable",
			"The authentication service is currently unavailable. Retry after checking service status.",
			true,
		)
	}
	return newToolErrorWithRequestID(
		requestID,
		"authentication",
		"Unauthenticated",
		"MCP authentication failed. Sign in again and retry.",
		false,
	)
}

func safeInvalidRequestError(err error) *toolError {
	envelope := newToolError(
		"invalid_request",
		"InvalidArgument",
		"The request arguments were rejected. Correct the request and try again.",
		false,
	)
	envelope.Details = []string{err.Error()}
	return envelope
}

func safeMissingPrerequisiteError(kind, id string) error {
	envelope := newToolError(
		"not_found",
		"NotFound",
		"A required prerequisite is missing. The dependent operation was not performed.",
		false,
	)
	detail := fmt.Sprintf("%s %s is missing", kind, id)
	if id == "" {
		detail = fmt.Sprintf("%s is not configured", kind)
	}
	envelope.Details = []string{detail}
	return envelope
}

// safeMissingSecretReferenceError returns guidance for a missing Secret.
func safeMissingSecretReferenceError(reference string) error {
	envelope := newToolError(
		"not_found",
		"NotFound",
		"A required Secret is missing. Create it in the existing OSAC UI at /secrets/create and repair the owning configuration before retrying.",
		false,
	)
	envelope.Details = []string{fmt.Sprintf("Secret reference %s is missing", reference)}
	return envelope
}

// missingSecretReferenceFromAPIError extracts a missing Secret reference.
func missingSecretReferenceFromAPIError(err error) (string, bool) {
	if status.Code(err) != codes.InvalidArgument {
		return "", false
	}
	const prefix = "there is no secret with identifier or name '"
	const suffix = "'"
	message := status.Convert(err).Message()
	if !strings.HasPrefix(message, prefix) || !strings.HasSuffix(message, suffix) ||
		len(message) <= len(prefix)+len(suffix) {
		return "", false
	}
	reference := message[len(prefix) : len(message)-len(suffix)]
	if reference == "" {
		return "", false
	}
	return reference, true
}

func safeUnauthorizedPrerequisiteError(kind, id string) error {
	envelope := newToolError(
		"authorization",
		"PermissionDenied",
		"The caller is not authorized for a required prerequisite. No identity escalation was attempted.",
		false,
	)
	envelope.Details = []string{
		fmt.Sprintf("The caller cannot access or create %s %s with the caller's existing permissions", kind, id),
	}
	return envelope
}

func safeStaleVersionError() error {
	return newToolError(
		"conflict",
		"Aborted",
		"The resource version is stale. Retrieve the current version and retry.",
		false,
	)
}

func safeUnknownOutcomeError(kind, id string) error {
	envelope := newToolError(
		"unknown_outcome",
		"Unknown",
		"The Create result could not be confirmed. Check the resource before retrying.",
		false,
	)
	envelope.Details = []string{fmt.Sprintf("%s ID %s may exist; use get_resource to check it.", kind, id)}
	return envelope
}

func safePrerequisiteError(kind, id string, err error) error {
	switch status.Code(err) {
	case codes.NotFound:
		return safeMissingPrerequisiteError(kind, id)
	case codes.PermissionDenied:
		return safeUnauthorizedPrerequisiteError(kind, id)
	default:
		return safePublicAPIError(err)
	}
}

func safePublicAPIError(err error) error {
	originalCode := status.Code(err).String()
	var envelope *toolError
	switch status.Code(err) {
	case codes.InvalidArgument:
		envelope = newToolError("invalid_request", "InvalidArgument", "The request arguments were rejected. Correct the request and try again.", false)
	case codes.Unauthenticated:
		envelope = newToolError("authentication", "Unauthenticated", "OSAC authentication failed. Sign in again and retry.", false)
	case codes.PermissionDenied:
		envelope = newToolError("authorization", "PermissionDenied", "The caller is not authorized for this operation. Request the needed access.", false)
	case codes.NotFound:
		envelope = newToolError("not_found", "NotFound", "The requested OSAC resource was not found.", false)
	case codes.AlreadyExists:
		envelope = newToolError("conflict", "AlreadyExists", "The resource already exists or conflicts with current state. Resolve the conflict and retry.", false)
	case codes.Aborted:
		envelope = newToolError("conflict", "Aborted", "The operation conflicted with current OSAC state. Review the resource before retrying.", false)
	case codes.FailedPrecondition:
		envelope = newToolError("protocol_incompatible", "FailedPrecondition", "The request is incompatible with the current OSAC service. Update the client and retry.", false)
	case codes.ResourceExhausted:
		envelope = newToolError("rate_limited", "ResourceExhausted", "The OSAC service is busy. Wait and retry.", true)
	case codes.Canceled:
		envelope = newToolError("service_unavailable", "Canceled", "The OSAC request was canceled before completion.", false)
	case codes.DeadlineExceeded:
		envelope = newToolError("service_unavailable", "DeadlineExceeded", "The OSAC request timed out. Retry after checking service status.", true)
	case codes.Unavailable:
		envelope = newToolError("service_unavailable", "Unavailable", "The OSAC service is currently unavailable. Retry after checking service status.", true)
	default:
		if errors.Is(err, context.DeadlineExceeded) {
			envelope = newToolError("service_unavailable", "DeadlineExceeded", "The OSAC request timed out. Retry after checking service status.", true)
		} else {
			envelope = newToolError("upstream_failure", "Unknown", "The OSAC request failed. Use the request ID when reporting the issue.", false)
		}
	}
	setOriginalGRPCCode(envelope, originalCode)
	return envelope
}
