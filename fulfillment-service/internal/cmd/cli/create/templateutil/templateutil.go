/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package templateutil provides shared lookup behavior for create commands that
// resolve a template by ID or name.
package templateutil

import (
	"context"
	"fmt"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/exit"
)

// ListFunc fetches templates matching a CEL filter. It returns the requested
// page and the server-side total.
type ListFunc[T any] func(filter string, limit int32) ([]T, int32, error)

// RenderConflictFunc renders a template name or ID that matched multiple
// templates.
type RenderConflictFunc[T any] func(ctx context.Context, matches []T, total int32)

// RenderNotFoundFunc renders suggestions when a template name or ID has no
// matches.
type RenderNotFoundFunc[T any] func(ctx context.Context, examples []T)

// FindScopedOrShared resolves a template by ID or name in the selected tenant
// or the shared tenant. It returns exactly one template, or an error after
// rendering command-specific conflict and not-found output.
func FindScopedOrShared[T any](
	ctx context.Context,
	ref string,
	list ListFunc[T],
	renderConflict RenderConflictFunc[T],
	renderNotFound RenderNotFoundFunc[T],
) (result T, err error) {
	filter := fmt.Sprintf("this.id == %[1]q || this.metadata.name == %[1]q", ref)
	filter = lookup.ScopedOrSharedFilter(ctx, filter)
	matches, total, err := list(filter, 10)
	if err != nil {
		return result, fmt.Errorf("failed to list templates: %w", err)
	}

	if len(matches) == 1 {
		result = matches[0]
		return result, nil
	}

	if len(matches) > 1 {
		if renderConflict != nil {
			renderConflict(ctx, matches, total)
		}
		return result, exit.Error(1)
	}

	examples, _, err := list(lookup.ScopedOrSharedFilter(ctx, ""), 10)
	if err != nil {
		return result, fmt.Errorf("failed to list templates: %w", err)
	}
	if renderNotFound != nil {
		renderNotFound(ctx, examples)
	}
	return result, exit.Error(1)
}
