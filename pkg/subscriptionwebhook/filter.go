/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subscriptionwebhook

import (
	"fmt"
	"sync"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
)

// AttrNames are the string CEL variables available in subscription filters.
// fulfillment-service compiles against these; osac-notifications evaluates them.
var AttrNames = []string{
	"kind",
	"severity",
	"event_type",
	"title",
	"tenant",
}

const (
	// MaxFilterLength rejects oversized filter text before compile.
	MaxFilterLength = 2048
)

var (
	envOnce sync.Once
	env     *cel.Env
	envErr  error
)

// NewEnv returns the shared CEL environment for subscription webhook filters.
func NewEnv() (*cel.Env, error) {
	envOnce.Do(func() {
		opts := make([]cel.EnvOption, 0, len(AttrNames)+1)
		opts = append(opts, cel.ClearMacros())
		for _, name := range AttrNames {
			opts = append(opts, cel.Variable(name, cel.StringType))
		}
		env, envErr = cel.NewEnv(opts...)
	})
	return env, envErr
}

// CompileFilter compiles a subscription CEL filter.
func CompileFilter(filter string) (cel.Program, error) {
	if filter == "" {
		return nil, fmt.Errorf("filter is required")
	}
	if len(filter) > MaxFilterLength {
		return nil, fmt.Errorf("filter exceeds maximum length of %d", MaxFilterLength)
	}
	celEnv, err := NewEnv()
	if err != nil {
		return nil, fmt.Errorf("subscription filter environment: %w", err)
	}
	ast, issues := celEnv.Compile(filter)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("invalid filter: %w", issues.Err())
	}
	if ast.OutputType() != cel.BoolType {
		return nil, fmt.Errorf("filter must evaluate to bool")
	}
	if err := rejectComprehensions(ast); err != nil {
		return nil, err
	}
	prg, err := celEnv.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("invalid filter: %w", err)
	}
	return prg, nil
}

// ValidateFilter compiles a subscription CEL filter against AttrNames.
func ValidateFilter(filter string) error {
	_, err := CompileFilter(filter)
	return err
}

func rejectComprehensions(parsed *cel.Ast) error {
	root := celast.NavigateAST(parsed.NativeRep())
	if len(celast.MatchDescendants(root, celast.KindMatcher(celast.ComprehensionKind))) > 0 {
		return fmt.Errorf("filter must not use loops or comprehensions")
	}
	return nil
}
