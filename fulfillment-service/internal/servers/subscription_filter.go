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
	"fmt"
	"sync"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/types"
	"google.golang.org/protobuf/reflect/protoreflect"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const subscriptionMaxFilterLength = 2048

var (
	subscriptionFilterEnvOnce sync.Once
	subscriptionFilterEnv     *cel.Env
	subscriptionFilterEnvErr  error
)

func getSubscriptionFilterEnv() (*cel.Env, error) {
	subscriptionFilterEnvOnce.Do(func() {
		var model *publicv1.Notification
		options := []cel.EnvOption{
			cel.ClearMacros(),
			cel.Types(model),
			cel.Variable("this", cel.ObjectType(string(model.ProtoReflect().Descriptor().FullName()))),
		}
		options = appendSubscriptionNotificationEnumConstants(options,
			publicv1.NotificationKind_NOTIFICATION_KIND_UNSPECIFIED.Descriptor(),
			publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_UNSPECIFIED.Descriptor(),
			publicv1.NotificationScope_NOTIFICATION_SCOPE_UNSPECIFIED.Descriptor(),
			publicv1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED.Descriptor(),
		)
		subscriptionFilterEnv, subscriptionFilterEnvErr = cel.NewEnv(options...)
	})
	return subscriptionFilterEnv, subscriptionFilterEnvErr
}

func appendSubscriptionNotificationEnumConstants(
	options []cel.EnvOption, enums ...protoreflect.EnumDescriptor,
) []cel.EnvOption {
	for _, enumDesc := range enums {
		values := enumDesc.Values()
		for i := range values.Len() {
			valueDesc := values.Get(i)
			options = append(options, cel.Constant(
				string(valueDesc.Name()),
				cel.IntType,
				types.Int(valueDesc.Number()),
			))
		}
	}
	return options
}

// validateSubscriptionFilter compiles a subscription CEL filter. Filters compile
// against a Notification bound as this. Evaluation activates this from the
// CloudEvent in osac-notifications.
func validateSubscriptionFilter(filter string) error {
	if filter == "" {
		return fmt.Errorf("filter is required")
	}
	if len(filter) > subscriptionMaxFilterLength {
		return fmt.Errorf("filter exceeds maximum length of %d", subscriptionMaxFilterLength)
	}
	env, err := getSubscriptionFilterEnv()
	if err != nil {
		return fmt.Errorf("subscription filter environment: %w", err)
	}
	ast, issues := env.Compile(filter)
	if issues != nil && issues.Err() != nil {
		return fmt.Errorf("invalid filter: %w", issues.Err())
	}
	if ast.OutputType() != cel.BoolType {
		return fmt.Errorf("filter must evaluate to bool")
	}
	if err := rejectSubscriptionFilterComprehensions(ast); err != nil {
		return err
	}
	_, err = env.Program(ast)
	if err != nil {
		return fmt.Errorf("invalid filter: %w", err)
	}
	return nil
}

func rejectSubscriptionFilterComprehensions(parsed *cel.Ast) error {
	root := celast.NavigateAST(parsed.NativeRep())
	if len(celast.MatchDescendants(root, celast.KindMatcher(celast.ComprehensionKind))) > 0 {
		return fmt.Errorf("filter must not use loops or comprehensions")
	}
	return nil
}
