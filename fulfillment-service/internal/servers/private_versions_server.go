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

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// PrivateVersionsServerBuilder contains the dependencies needed to build the
// private inventory projection.
type PrivateVersionsServerBuilder struct {
	logger *slog.Logger
}

// PrivateVersionsServer owns the protected inventory projection. Registration
// persistence and lease updates are added by the component-registration work;
// the built-in API object is always available to authorized private callers.
type PrivateVersionsServer struct {
	privatev1.UnimplementedVersionsServer
	logger *slog.Logger
}

func NewPrivateVersionsServer() *PrivateVersionsServerBuilder {
	return &PrivateVersionsServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *PrivateVersionsServerBuilder) SetLogger(value *slog.Logger) *PrivateVersionsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateVersionsServerBuilder) Build() (*PrivateVersionsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	return &PrivateVersionsServer{logger: b.logger}, nil
}

func (s *PrivateVersionsServer) Get(ctx context.Context, request *privatev1.VersionsGetRequest) (*privatev1.VersionsGetResponse, error) {
	if request.GetId() != apiVersionObjectID {
		return nil, grpcstatus.Error(grpccodes.NotFound, "version not found")
	}
	return &privatev1.VersionsGetResponse{Object: privateAPIObject()}, nil
}

func (s *PrivateVersionsServer) List(ctx context.Context, request *privatev1.VersionsListRequest) (*privatev1.VersionsListResponse, error) {
	items, err := filterItems(ctx, privateVersionFilterEnv, []*privatev1.Version{privateAPIObject()}, request.GetFilter())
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
	return &privatev1.VersionsListResponse{Size: size, Total: total, Items: items}, nil
}

var privateVersionFilterEnv = newTypedFilterEnv[*privatev1.Version]()

func privateAPIObject() *privatev1.Version {
	return privatev1.Version_builder{
		Id:     apiVersionObjectID,
		Status: privatev1.VersionStatus_builder{ApiVersion: publicAPIVersion}.Build(),
	}.Build()
}
