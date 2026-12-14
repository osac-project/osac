/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controllers

import "errors"

// TerminalError marks err as final: the reconciler will log it but not retry
// it. The cause remains reachable through errors.Is and errors.As. This mirrors
// reconcile.TerminalError from sigs.k8s.io/controller-runtime, which the
// operator side of OSAC already uses.
func TerminalError(err error) error {
	return &terminalError{err: err}
}

// IsTerminal reports whether err, or any error in its tree, joined errors
// included, was marked as final with TerminalError.
func IsTerminal(err error) bool {
	return errors.Is(err, TerminalError(nil))
}

// TerminalCause returns the error a TerminalError wraps, or err itself when it
// is not terminal. Reconcilers that record err.Error() into a status field use
// this to keep the recorded text free of TerminalError's prefix. It returns the
// cause of the first terminal error found: for fmt.Errorf("ctx: %w",
// TerminalError(x)) it returns x, dropping the "ctx:" prefix, and inside an
// errors.Join it returns that member's cause, dropping its siblings.
func TerminalCause(err error) error {
	var terminal *terminalError
	if errors.As(err, &terminal) {
		return terminal.err
	}
	return err
}

type terminalError struct {
	err error
}

// Unwrap returns nil if te.err is nil.
func (te *terminalError) Unwrap() error {
	return te.err
}

func (te *terminalError) Error() string {
	if te.err == nil {
		return "nil terminal error"
	}
	return "terminal error: " + te.err.Error()
}

func (te *terminalError) Is(target error) bool {
	_, ok := target.(*terminalError)
	return ok
}
