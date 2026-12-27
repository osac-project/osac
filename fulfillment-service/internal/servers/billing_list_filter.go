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
	"errors"
	"fmt"
	"time"

	"github.com/google/cel-go/cel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// newTypedFilterEnv builds the CEL environment for evaluating a 'filter' expression against items of proto
// message type T, following the 'this' and 'now' conventions documented in docs/FILTER.md. The message type is
// fixed, so the result is built once at package scope; there is nothing per-request to configure.
func newTypedFilterEnv[T proto.Message]() *cel.Env {
	var model T
	desc := model.ProtoReflect().Descriptor()
	env, err := cel.NewEnv(
		cel.Types(model),
		cel.Variable("this", cel.ObjectType(string(desc.FullName()))),
		cel.Variable("now", cel.TimestampType),
	)
	if err != nil {
		panic(fmt.Sprintf("failed to create CEL filter environment for %s: %v", desc.FullName(), err))
	}
	return env
}

// filterItems returns the subset of items for which the CEL filter expression evaluates to true against 'this'.
// An empty filter matches every item. env comes from newTypedFilterEnv for the items' message type. The filter
// sees one 'now' for the whole call, as the DAO-backed lists do through the database clock.
func filterItems[T proto.Message](ctx context.Context, env *cel.Env, items []T, filter string) ([]T, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if filter == "" {
		return items, nil
	}
	tree, issues := env.Compile(filter)
	// Compilation does not observe the context, so a compile or type error may belong to a request that finished
	// while it ran. Reporting the request's own status keeps the caller's cancellation from being blamed on the
	// filter it sent.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if issues != nil && issues.Err() != nil {
		return nil, issues.Err()
	}
	if !tree.OutputType().IsExactType(cel.BoolType) {
		return nil, fmt.Errorf("filter result must be a boolean, but it is of type '%v'", tree.OutputType())
	}
	// ContextEval needs an interrupt frequency to observe cancellation inside CEL comprehensions.
	program, err := env.Program(tree, cel.InterruptCheckFrequency(100))
	// Building the program is context-blind as well, and the loop below runs zero times for an empty input, so
	// without this check a finished request would be reported as a successful empty result.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	result := make([]T, 0, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value, _, err := program.ContextEval(ctx, map[string]any{"this": item, "now": now})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		accepted, ok := value.Value().(bool)
		if !ok {
			return nil, fmt.Errorf("filter result must be a boolean, but it is of type '%T'", value.Value())
		}
		if accepted {
			result = append(result, item)
		}
	}
	return result, nil
}

// filterError reports a failed filter compilation or evaluation. A cancelled or expired request keeps its own
// transport status instead of being reported as an invalid filter, which would blame the caller's input for the
// caller's own cancellation.
func filterError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	return status.Errorf(codes.InvalidArgument, "invalid filter: %s", err)
}
