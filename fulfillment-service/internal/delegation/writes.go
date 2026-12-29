/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package delegation

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	v1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Reject conflicting ownership before billing or reference resolution. The
// normal public handler still validates writable fields and the merged object.
func checkWrite(ctx context.Context, req any, target, verb string) (context.Context, error) {
	denied := status.Error(codes.PermissionDenied, "delegated write outside the requested scope")
	var id, project string
	if verb == "Delete" {
		r, ok := req.(interface{ GetId() string })
		if !ok || r.GetId() == "" {
			return nil, denied
		}
		id = r.GetId()
	} else {
		msg, ok := req.(proto.Message)
		if !ok {
			return nil, denied
		}
		field, ok := reflection.ResolveFieldPath[protoreflect.Message](msg, "object")
		if !ok || !field.IsValid() {
			return nil, denied
		}
		obj, ok := field.Interface().(interface {
			GetId() string
			GetMetadata() *v1.Metadata
		})
		if !ok {
			return nil, denied
		}
		id = obj.GetId()
		md := obj.GetMetadata()
		project = md.GetProject()
		if t := md.GetTenant(); t != "" && t != target {
			return nil, denied
		}
		if verb == "Create" {
			if id != "" || project == "" {
				return nil, denied
			}
			md.SetTenant(target)
		} else {
			r, ok := req.(interface{ GetUpdateMask() *fieldmaskpb.FieldMask })
			if !ok || id == "" || len(r.GetUpdateMask().GetPaths()) == 0 {
				return nil, denied
			}
			for _, path := range r.GetUpdateMask().GetPaths() {
				if !strings.HasPrefix(path, "spec.") && path != "metadata.labels" && path != "metadata.annotations" && path != "metadata.description" {
					return nil, denied
				}
			}
		}
	}
	scoped, err := dao.ScopeMutation(ctx, id, project)
	var out *dao.ErrDenied
	if errors.As(err, &out) {
		return nil, denied
	}
	if err != nil {
		var missing *dao.ErrNotFound
		if errors.As(err, &missing) {
			if verb == "Create" {
				return nil, denied
			}
			return nil, status.Error(codes.NotFound, "workload not found")
		}
		return nil, status.Error(codes.Unavailable, "could not verify workload owner")
	}
	return scoped, nil
}
