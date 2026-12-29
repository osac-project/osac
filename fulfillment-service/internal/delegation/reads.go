/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package delegation defines the transport boundary for tenant-selected VM reads.
package delegation

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/validation"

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

// Reads must authorize each call for the authenticated actor in the requested tenant.
// Ordinary VM servers deliberately do not implement this interface.
type Reads interface {
	List(context.Context, string, *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error)
	Get(context.Context, string, *publicv1.ComputeInstancesGetRequest) (*publicv1.ComputeInstancesGetResponse, error)
	Review(context.Context, string, *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error)
}

// RegisterReads registers only the delegated services on a dedicated gRPC server.
func RegisterReads(reg grpc.ServiceRegistrar, reads Reads) error {
	if reads == nil {
		return errors.New("delegated read backend is required")
	}
	publicv1.RegisterComputeInstancesServer(delegatedRegistrar{reg}, &vmServer{reads: reads})
	publicv1.RegisterSelfSubjectAccessReviewsServer(delegatedRegistrar{reg}, &reviewServer{reads: reads})
	return nil
}

// The ingress routes osac.delegated.* to the dedicated listener without
// rewriting paths. The ordinary listener does not register these names.
func delegatedName(name string) string {
	return "osac.delegated." + strings.TrimPrefix(name, "osac.public.")
}

func isDelegatedRPC(method string) bool {
	return method == publicv1.SelfSubjectAccessReviews_Create_FullMethodName || isSupportedReadRPC(method)
}

// Register only the allowed unary methods under their transport names. Keep
// the generated handlers (and thus the canonical public RPC names used for
// permission checks and audit) without changing shared service descriptors.
type delegatedRegistrar struct{ grpc.ServiceRegistrar }

func (r delegatedRegistrar) RegisterService(desc *grpc.ServiceDesc, impl any) {
	route := *desc
	route.ServiceName = delegatedName(desc.ServiceName)
	route.Methods = nil
	route.Streams = nil
	for _, method := range desc.Methods {
		if isDelegatedRPC("/" + desc.ServiceName + "/" + method.MethodName) {
			route.Methods = append(route.Methods, method)
		}
	}
	r.ServiceRegistrar.RegisterService(&route, impl)
}

type vmServer struct {
	publicv1.UnimplementedComputeInstancesServer
	reads Reads
}

func (s *vmServer) List(ctx context.Context, req *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
	return serveRead(ctx, req, s.reads.List)
}

func (s *vmServer) Get(ctx context.Context, req *publicv1.ComputeInstancesGetRequest) (*publicv1.ComputeInstancesGetResponse, error) {
	return serveRead(ctx, req, s.reads.Get)
}

type reviewServer struct {
	publicv1.UnimplementedSelfSubjectAccessReviewsServer
	reads Reads
}

func (s *reviewServer) Create(ctx context.Context, req *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	return serveRead(ctx, req, s.review)
}

func (s *reviewServer) review(ctx context.Context, target string, req *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	review := req.GetObject()
	spec := review.GetSpec()
	if !IsSupportedRead(spec.GetService(), spec.GetMethod()) {
		return nil, status.Error(codes.InvalidArgument, "delegated reviews support only public VM List and Get")
	}
	md := review.GetMetadata()
	if t := md.GetTenant(); t != "" && t != target {
		return nil, status.Error(codes.InvalidArgument, "review tenant conflicts with target tenant")
	}
	if md == nil {
		md = &publicv1.Metadata{}
		review.SetMetadata(md)
	}
	md.SetTenant(target)
	return s.reads.Review(ctx, target, req)
}

// IsSupportedRead checks the same RPC allowlist for CLI selections and access reviews as for reads.
func IsSupportedRead(service, method string) bool {
	return isSupportedReadRPC("/" + service + "/" + method)
}

// Only list RPCs with an explicit delegated handler and resource-specific project enforcement.
// An ordinary role granting additional methods must not expose them on the delegated listener.
func isSupportedReadRPC(fullMethod string) bool {
	switch fullMethod {
	case publicv1.ComputeInstances_List_FullMethodName, publicv1.ComputeInstances_Get_FullMethodName:
		return true
	default:
		return false
	}
}

func serveRead[Req, Resp any](ctx context.Context, req *Req, read func(context.Context, string, *Req) (*Resp, error)) (*Resp, error) {
	if len(metadata.ValueFromIncomingContext(ctx, "grpc-metadata-"+TargetKey)) != 0 {
		return nil, status.Error(codes.InvalidArgument, "use only the canonical target tenant selector")
	}
	target, err := Target(metadata.ValueFromIncomingContext(ctx, TargetKey))
	if err != nil {
		return nil, err
	}
	resp, err := read(ctx, target, req)
	if err != nil {
		return nil, err
	}
	if err := grpc.SetHeader(ctx, metadata.Pairs(ReceiptKey, target)); err != nil {
		return nil, err
	}
	return resp, nil
}
