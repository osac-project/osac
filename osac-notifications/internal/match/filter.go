/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    10|"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package match

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/types"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const maxFilterLength = 2048

var (
	envOnce sync.Once
	env     *cel.Env
	envErr  error
)

func getCelEnv() (*cel.Env, error) {
	envOnce.Do(func() {
		var model *privatev1.Notification
		options := []cel.EnvOption{
			cel.ClearMacros(),
			cel.Types(model),
			cel.Variable("this", cel.ObjectType(string(model.ProtoReflect().Descriptor().FullName()))),
		}
		options = appendNotificationEnumConstants(options,
			privatev1.NotificationKind_NOTIFICATION_KIND_UNSPECIFIED.Descriptor(),
			privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_UNSPECIFIED.Descriptor(),
			privatev1.NotificationScope_NOTIFICATION_SCOPE_UNSPECIFIED.Descriptor(),
			privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED.Descriptor(),
		)
		env, envErr = cel.NewEnv(options...)
	})
	return env, envErr
}

func appendNotificationEnumConstants(options []cel.EnvOption, enums ...protoreflect.EnumDescriptor) []cel.EnvOption {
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

func compileFilter(filter string) (cel.Program, error) {
	if filter == "" {
		return nil, fmt.Errorf("filter is required")
	}
	if len(filter) > maxFilterLength {
		return nil, fmt.Errorf("filter exceeds maximum length of %d", maxFilterLength)
	}
	celEnv, err := getCelEnv()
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

func rejectComprehensions(parsed *cel.Ast) error {
	root := celast.NavigateAST(parsed.NativeRep())
	if len(celast.MatchDescendants(root, celast.KindMatcher(celast.ComprehensionKind))) > 0 {
		return fmt.Errorf("filter must not use loops or comprehensions")
	}
	return nil
}

// notificationFromAccepted maps a CloudEvent onto a Notification for CEL.
func notificationFromAccepted(accepted *cevent.Accepted) (*privatev1.Notification, error) {
	var kind privatev1.NotificationKind
	switch accepted.Kind {
	case "event":
		kind = privatev1.NotificationKind_NOTIFICATION_KIND_EVENT
	case "quota":
		kind = privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA
	case "meter":
		kind = privatev1.NotificationKind_NOTIFICATION_KIND_METER
	case "billing":
		kind = privatev1.NotificationKind_NOTIFICATION_KIND_BILLING
	case "announcement":
		kind = privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT
	default:
		return nil, fmt.Errorf("unsupported kind %q", accepted.Kind)
	}
	severity, err := cevent.SeverityFromSegment(accepted.Severity)
	if err != nil {
		return nil, err
	}
	spec := privatev1.NotificationSpec_builder{
		Kind:     kind,
		Severity: severity,
		Type:     accepted.Type,
		Source:   accepted.Source,
		Title:    accepted.Data.Title,
	}.Build()
	if accepted.Data.Description != "" {
		spec.SetDescription(accepted.Data.Description)
	}
	if resource := cevent.MapResource(accepted.Tenant, accepted.Data.Resource); resource != nil {
		spec.SetObject(resource)
	}
	if len(accepted.Data.Details) > 0 {
		details := make(map[string]string, len(accepted.Data.Details))
		for k, v := range accepted.Data.Details {
			details[k] = fmt.Sprint(v)
		}
		spec.SetDetails(details)
	}
	return privatev1.Notification_builder{
		Metadata: privatev1.Metadata_builder{
			Tenant: accepted.Tenant,
		}.Build(),
		Spec: spec,
	}.Build(), nil
}

// EvalFilter evaluates a subscription CEL filter against an accepted CloudEvent.
// Filters compile against a Notification bound as this. Evaluation builds this
// from the CloudEvent.
func EvalFilter(ctx context.Context, filter string, accepted *cevent.Accepted) (bool, error) {
	if filter == "" {
		return false, fmt.Errorf("empty filter")
	}
	if accepted == nil {
		return false, fmt.Errorf("accepted event is required")
	}
	prg, err := compileFilter(filter)
	if err != nil {
		return false, err
	}
	notification, err := notificationFromAccepted(accepted)
	if err != nil {
		return false, err
	}
	out, _, err := prg.ContextEval(ctx, map[string]any{"this": notification})
	if err != nil {
		return false, err
	}
	v, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("filter did not evaluate to bool")
	}
	return v, nil
}
