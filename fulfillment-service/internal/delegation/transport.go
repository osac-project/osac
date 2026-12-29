/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package delegation defines the transport boundary for tenant-selected workload operations.
package delegation

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	TargetKey = "x-osac-target-tenant"
	// ReceiptKey distinguishes a successful delegated response from an ordinary server ignoring the selector.
	ReceiptKey = "x-osac-delegated-tenant"
)

// Target validates a single selector. The result is request input, not a grant or membership.
func Target(values []string) (string, error) {
	if len(values) != 1 || len(validation.IsDNS1123Label(values[0])) != 0 {
		return "", status.Error(codes.InvalidArgument, "expected exactly one target tenant (a DNS label)")
	}
	return values[0], nil
}

// Registrar mirrors the ordinary resource registration pass. Only enabled
// public workload CRUD methods reach the dedicated server. Keep the generated
// handlers and canonical method names for validation, authorization and audit.
type Registrar struct {
	Ordinary, Delegated grpc.ServiceRegistrar
	Writes              bool
}

func (r Registrar) RegisterService(desc *grpc.ServiceDesc, impl any) {
	if r.Ordinary != nil {
		r.Ordinary.RegisterService(desc, impl)
	}
	if r.Delegated == nil {
		return
	}
	route := *desc
	route.ServiceName = delegatedName(desc.ServiceName)
	route.Methods = nil
	route.Streams = nil
	for _, method := range desc.Methods {
		full := "/" + desc.ServiceName + "/" + method.MethodName
		if isDelegatedRPC(full, r.Writes) {
			route.Methods = append(route.Methods, method)
		}
	}
	if len(route.Methods) > 0 {
		r.Delegated.RegisterService(&route, impl)
	}
}

func delegatedName(name string) string {
	return "osac.delegated." + strings.TrimPrefix(name, "osac.public.")
}

func isDelegatedRPC(method string, writes bool) bool {
	if method == publicv1.SelfSubjectAccessReviews_Create_FullMethodName {
		return true
	}
	workload, ok := serviceaccounts.WorkloadFor(method)
	return ok && (writes || workload.Read())
}

func Supported(service, method string) bool {
	_, ok := serviceaccounts.WorkloadFor("/" + service + "/" + method)
	return ok
}

// Transport runs inside the authenticated, audited interceptor chain. Require
// the selector even on direct gRPC calls. Never confirm an ordinary response.
func Transport(writes bool, authorize func(context.Context, string, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error)) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if len(metadata.ValueFromIncomingContext(ctx, "grpc-metadata-"+TargetKey)) != 0 {
			return nil, status.Error(codes.InvalidArgument, "use only the canonical target tenant selector")
		}
		target, err := Target(metadata.ValueFromIncomingContext(ctx, TargetKey))
		if err != nil {
			return nil, err
		}
		if !isDelegatedRPC(info.FullMethod, writes) {
			return nil, status.Error(codes.Unimplemented, "unsupported delegated operation")
		}
		if review, ok := req.(*publicv1.SelfSubjectAccessReviewsCreateRequest); ok {
			obj := review.GetObject()
			spec := obj.GetSpec()
			method := "/" + spec.GetService() + "/" + spec.GetMethod()
			if !Supported(spec.GetService(), spec.GetMethod()) || !isDelegatedRPC(method, writes) {
				return nil, status.Error(codes.InvalidArgument, "unsupported delegated operation")
			}
			if t := obj.GetMetadata().GetTenant(); t != "" && t != target {
				return nil, status.Error(codes.InvalidArgument, "review tenant conflicts with target tenant")
			}
			if obj.GetMetadata() == nil {
				obj.SetMetadata(&publicv1.Metadata{})
			}
			obj.GetMetadata().SetTenant(target)
		}
		resp, err := authorize(ctx, target, req, info, handler)
		if err != nil {
			return nil, err
		}
		if err := grpc.SetHeader(ctx, metadata.Pairs(ReceiptKey, target)); err != nil {
			return nil, err
		}
		return resp, nil
	}
}
