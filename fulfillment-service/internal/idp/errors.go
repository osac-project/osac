/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package idp

import "fmt"

// ErrNotFound indicates that a requested IDP resource (organization, group, etc.) does not exist.
type ErrNotFound struct {
	Kind string
	Name string
}

func (e *ErrNotFound) Error() string {
	if e.Name != "" {
		return fmt.Sprintf("%s %q not found", e.Kind, e.Name)
	}
	return fmt.Sprintf("%s not found", e.Kind)
}

// ErrRollbackCleanup reports that identity-provider creation failed and the
// compensating cleanup also failed. The original and cleanup errors remain
// available to callers for retry classification and diagnostics.
type ErrRollbackCleanup struct {
	Err        error
	CleanupErr error
}

func (e *ErrRollbackCleanup) Error() string {
	return fmt.Sprintf("identity provider rollback cleanup failed: %v (cleanup error: %v)", e.Err, e.CleanupErr)
}

func (e *ErrRollbackCleanup) Unwrap() []error {
	return []error{e.Err, e.CleanupErr}
}

// ErrOrganizationConflict reports a conflict while configuring an identity
// provider's Organization membership or domain routing. It is distinct from a
// realm-level alias collision: the realm provider operation succeeded, but one
// of the Organization operations conflicted with Keycloak's current state.
type ErrOrganizationConflict struct {
	Operation string
	Err       error
}

func (e *ErrOrganizationConflict) Error() string {
	if e.Operation == "" {
		return fmt.Sprintf("identity provider organization conflict: %v", e.Err)
	}
	return fmt.Sprintf("identity provider organization %s conflict: %v", e.Operation, e.Err)
}

func (e *ErrOrganizationConflict) Unwrap() error {
	return e.Err
}
