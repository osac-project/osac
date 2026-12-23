/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	apiVersionObjectID = "api"
	publicAPIVersion   = "v1"
)

// VersionsServerBuilder contains the dependencies needed to build the public
// compatibility projection.
type VersionsServerBuilder struct {
	logger *slog.Logger
}

// VersionsServer is the public compatibility projection. It deliberately does
// not delegate to the protected inventory: the public API has exactly one
// object and never exposes registration evidence.
type VersionsServer struct {
	publicv1.UnimplementedVersionsServer
	logger *slog.Logger
}

func NewVersionsServer() *VersionsServerBuilder {
	return &VersionsServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *VersionsServerBuilder) SetLogger(value *slog.Logger) *VersionsServerBuilder {
	b.logger = value
	return b
}

func (b *VersionsServerBuilder) Build() (*VersionsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	return &VersionsServer{logger: b.logger}, nil
}

func (s *VersionsServer) Get(ctx context.Context, request *publicv1.VersionsGetRequest) (*publicv1.VersionsGetResponse, error) {
	if request.GetId() != apiVersionObjectID {
		return nil, grpcstatus.Error(grpccodes.NotFound, "version not found")
	}
	return &publicv1.VersionsGetResponse{Object: publicAPIObject()}, nil
}

func (s *VersionsServer) List(ctx context.Context, request *publicv1.VersionsListRequest) (*publicv1.VersionsListResponse, error) {
	items, err := filterItems(ctx, publicVersionFilterEnv, []*publicv1.Version{publicAPIObject()}, request.GetFilter())
	if err != nil {
		return nil, filterError(err)
	}
	total, err := versionListSize(len(items))
	if err != nil {
		return nil, err
	}
	items, err = paginate(items, request.GetOffset(), request.GetLimit(), request.HasLimit())
	if err != nil {
		return nil, err
	}
	size, err := versionListSize(len(items))
	if err != nil {
		return nil, err
	}
	return &publicv1.VersionsListResponse{Size: size, Total: total, Items: items}, nil
}

var publicVersionFilterEnv = newTypedFilterEnv[*publicv1.Version]()

func publicAPIObject() *publicv1.Version {
	return publicv1.Version_builder{
		Id:     apiVersionObjectID,
		Status: publicv1.VersionStatus_builder{ApiVersion: publicAPIVersion}.Build(),
	}.Build()
}

func versionListSize(length int) (int32, error) {
	if length > 1<<31-1 {
		return 0, grpcstatus.Error(grpccodes.Internal, "version list is too large")
	}
	return int32(length), nil //nolint:gosec // bounded above by the int32 maximum above
}
