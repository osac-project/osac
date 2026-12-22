/*
Copyright (c) 2026 Red Hat Inc.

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

package gitops

import (
	"context"
	"errors"
)

// ErrNotConfigured reports that the process has no repository to read or
// commit to (AI_GRID_GIT_URL is unset). Like ErrNotReady, its text is safe to
// pass to clients.
var ErrNotConfigured = errors.New("gitops: no repository configured; set AI_GRID_GIT_URL")

// Unconfigured is a Writer for a process started without a repository: every
// Head and Commit fails with ErrNotConfigured, so the APIs that need Git
// answer an error while the others serve as usual.
type Unconfigured struct{}

var _ Writer = Unconfigured{}

// Head fails with ErrNotConfigured.
func (Unconfigured) Head(context.Context) (Snapshot, error) { return nil, ErrNotConfigured }

// FreshHead fails with ErrNotConfigured.
func (Unconfigured) FreshHead(context.Context) (Snapshot, error) { return nil, ErrNotConfigured }

// Commit fails with ErrNotConfigured.
func (Unconfigured) Commit(context.Context, string, Change) (string, error) {
	return "", ErrNotConfigured
}
