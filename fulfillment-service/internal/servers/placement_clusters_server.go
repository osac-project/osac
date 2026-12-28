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
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/cel-go/cel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Placement clusters are derived from the registered MaaS spoke WorkloadClusters rather than stored in their own
// table, so filtering, ordering and pagination run in memory over the derived list. Each API filters against its own
// message type, so that enum constants in filters use the package of the API that receives them.
var (
	privatePlacementClusterFilterEnv = newTypedFilterEnv[*privatev1.PlacementCluster]()
	publicPlacementClusterFilterEnv  = newTypedFilterEnv[*publicv1.PlacementCluster]()
)

// PrivatePlacementClustersServerBuilder contains the data and logic needed to create a private placement clusters
// server.
type PrivatePlacementClustersServerBuilder struct {
	logger                 *slog.Logger
	workloadClustersServer privatev1.WorkloadClustersServer
}

var _ privatev1.PlacementClustersServer = (*PrivatePlacementClustersServer)(nil)

// PrivatePlacementClustersServer lists the clusters that models can currently be placed on.
type PrivatePlacementClustersServer struct {
	privatev1.UnimplementedPlacementClustersServer
	logger                 *slog.Logger
	workloadClustersServer privatev1.WorkloadClustersServer
}

// NewPrivatePlacementClustersServer starts building a private placement clusters server.
func NewPrivatePlacementClustersServer() *PrivatePlacementClustersServerBuilder {
	return &PrivatePlacementClustersServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *PrivatePlacementClustersServerBuilder) SetLogger(value *slog.Logger) *PrivatePlacementClustersServerBuilder {
	b.logger = value
	return b
}

// SetWorkloadClustersServer sets the server used to read the registered MaaS spokes. This is mandatory.
func (b *PrivatePlacementClustersServerBuilder) SetWorkloadClustersServer(
	value privatev1.WorkloadClustersServer) *PrivatePlacementClustersServerBuilder {
	b.workloadClustersServer = value
	return b
}

// Build creates the server.
func (b *PrivatePlacementClustersServerBuilder) Build() (*PrivatePlacementClustersServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.workloadClustersServer == nil {
		return nil, errors.New("workload clusters server is mandatory")
	}
	return &PrivatePlacementClustersServer{logger: b.logger, workloadClustersServer: b.workloadClustersServer}, nil
}

// List returns the eligible placement clusters that match the request.
func (s *PrivatePlacementClustersServer) List(ctx context.Context,
	request *privatev1.PlacementClustersListRequest) (*privatev1.PlacementClustersListResponse, error) {
	items, err := s.items(ctx)
	if err != nil {
		return nil, err
	}
	page, total, err := listPlacementClusterPage(ctx, privatePlacementClusterFilterEnv, items, placementClusterListParams{
		offset: request.GetOffset(), limit: request.GetLimit(), hasLimit: request.HasLimit(),
		filter: request.GetFilter(), order: request.GetOrder(),
	}, func(item *privatev1.PlacementCluster) string { return item.GetMetadata().GetName() })
	if err != nil {
		return nil, err
	}
	return privatev1.PlacementClustersListResponse_builder{
		Size:  int32(len(page)), // #nosec G115 -- bounded by the number of registered clusters
		Total: int32(total),     // #nosec G115 -- bounded by the number of registered clusters
		Items: page,
	}.Build(), nil
}

// Get returns the eligible placement cluster with the requested identifier.
func (s *PrivatePlacementClustersServer) Get(ctx context.Context,
	request *privatev1.PlacementClustersGetRequest) (*privatev1.PlacementClustersGetResponse, error) {
	id := request.GetId()
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "object identifier is mandatory")
	}
	items, err := s.items(ctx)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(items, func(item *privatev1.PlacementCluster) bool { return item.GetId() == id })
	if index < 0 {
		return nil, status.Errorf(codes.NotFound, "placement cluster with identifier '%s' doesn't exist", id)
	}
	return privatev1.PlacementClustersGetResponse_builder{Object: items[index]}.Build(), nil
}

func (s *PrivatePlacementClustersServer) items(ctx context.Context) ([]*privatev1.PlacementCluster, error) {
	clusters, err := modelcatalog.ListEligibleModelClusters(ctx, s.workloadClustersServer)
	if err != nil {
		return nil, err
	}
	items := make([]*privatev1.PlacementCluster, 0, len(clusters))
	for _, cluster := range clusters {
		items = append(items, privatev1.PlacementCluster_builder{
			Id:       cluster.ID,
			Metadata: privatev1.Metadata_builder{Name: cluster.Name}.Build(),
			Status: privatev1.PlacementClusterStatus_builder{
				Role:     placementClusterRole(cluster.Role),
				Location: cluster.Location,
				Site:     cluster.Site,
			}.Build(),
		}.Build())
	}
	return items, nil
}

// placementClusterRole maps the `ai-grid/role` label value of a spoke to the placement cluster role.
func placementClusterRole(role string) privatev1.PlacementClusterRole {
	switch role {
	case "inference":
		return privatev1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_INFERENCE
	case "combined":
		return privatev1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_COMBINED
	default:
		return privatev1.PlacementClusterRole_PLACEMENT_CLUSTER_ROLE_UNSPECIFIED
	}
}

// PlacementClustersServerBuilder contains the data and logic needed to create a public placement clusters server.
type PlacementClustersServerBuilder struct {
	logger   *slog.Logger
	delegate privatev1.PlacementClustersServer
}

var _ publicv1.PlacementClustersServer = (*PlacementClustersServer)(nil)

// PlacementClustersServer exposes the private placement clusters through the public API.
type PlacementClustersServer struct {
	publicv1.UnimplementedPlacementClustersServer
	logger    *slog.Logger
	delegate  privatev1.PlacementClustersServer
	outMapper *GenericMapper[*privatev1.PlacementCluster, *publicv1.PlacementCluster]
}

// NewPlacementClustersServer starts building a public placement clusters server.
func NewPlacementClustersServer() *PlacementClustersServerBuilder {
	return &PlacementClustersServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *PlacementClustersServerBuilder) SetLogger(value *slog.Logger) *PlacementClustersServerBuilder {
	b.logger = value
	return b
}

// SetDelegate sets the private server that computes the placement clusters. This is mandatory.
func (b *PlacementClustersServerBuilder) SetDelegate(value privatev1.PlacementClustersServer) *PlacementClustersServerBuilder {
	b.delegate = value
	return b
}

// Build creates the server.
func (b *PlacementClustersServerBuilder) Build() (*PlacementClustersServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.delegate == nil {
		return nil, errors.New("delegate is mandatory")
	}
	outMapper, err := NewGenericMapper[*privatev1.PlacementCluster, *publicv1.PlacementCluster]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	return &PlacementClustersServer{logger: b.logger, delegate: b.delegate, outMapper: outMapper}, nil
}

// List returns the eligible placement clusters that match the request. The filter is evaluated against the public
// type, so the private list is read whole and then filtered, ordered and paginated here.
func (s *PlacementClustersServer) List(ctx context.Context,
	request *publicv1.PlacementClustersListRequest) (*publicv1.PlacementClustersListResponse, error) {
	privateResponse, err := s.delegate.List(ctx, &privatev1.PlacementClustersListRequest{})
	if err != nil {
		return nil, err
	}
	items := make([]*publicv1.PlacementCluster, len(privateResponse.GetItems()))
	for i, item := range privateResponse.GetItems() {
		items[i] = &publicv1.PlacementCluster{}
		if err := s.outMapper.Copy(ctx, item, items[i]); err != nil {
			return nil, status.Errorf(codes.Internal, "failed to map placement cluster: %v", err)
		}
	}
	page, total, err := listPlacementClusterPage(ctx, publicPlacementClusterFilterEnv, items, placementClusterListParams{
		offset: request.GetOffset(), limit: request.GetLimit(), hasLimit: request.HasLimit(),
		filter: request.GetFilter(), order: request.GetOrder(),
	}, func(item *publicv1.PlacementCluster) string { return item.GetMetadata().GetName() })
	if err != nil {
		return nil, err
	}
	return publicv1.PlacementClustersListResponse_builder{
		Size:  int32(len(page)), // #nosec G115 -- bounded by the number of registered clusters
		Total: int32(total),     // #nosec G115 -- bounded by the number of registered clusters
		Items: page,
	}.Build(), nil
}

// Get returns the eligible placement cluster with the requested identifier.
func (s *PlacementClustersServer) Get(ctx context.Context,
	request *publicv1.PlacementClustersGetRequest) (*publicv1.PlacementClustersGetResponse, error) {
	privateResponse, err := s.delegate.Get(ctx, privatev1.PlacementClustersGetRequest_builder{Id: request.GetId()}.Build())
	if err != nil {
		return nil, err
	}
	object := &publicv1.PlacementCluster{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), object); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map placement cluster: %v", err)
	}
	return publicv1.PlacementClustersGetResponse_builder{Object: object}.Build(), nil
}

type placementClusterListParams struct {
	offset   int32
	limit    int32
	hasLimit bool
	filter   string
	order    string
}

type placementClusterObject interface {
	proto.Message
	GetId() string
}

// listPlacementClusterPage filters, orders and paginates placement clusters, and returns the page and the number of
// items that matched the filter. An omitted limit returns every matching item.
func listPlacementClusterPage[T placementClusterObject](ctx context.Context, env *cel.Env, items []T,
	params placementClusterListParams, name func(T) string) ([]T, int, error) {
	byID, descending, err := parsePlacementClusterOrder(params.order)
	if err != nil {
		return nil, 0, err
	}
	items, err = filterItems(ctx, env, items, params.filter)
	if err != nil {
		return nil, 0, filterError(err)
	}
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b T) int {
		var result int
		if byID {
			result = cmp.Compare(a.GetId(), b.GetId())
		} else {
			result = cmp.Or(cmp.Compare(name(a), name(b)), cmp.Compare(a.GetId(), b.GetId()))
		}
		if descending {
			result = -result
		}
		return result
	})
	limit, hasLimit := params.limit, params.hasLimit
	if !hasLimit {
		limit, hasLimit = int32(len(items)), true // #nosec G115 -- bounded by the number of registered clusters
	}
	page, err := paginate(items, params.offset, limit, hasLimit)
	if err != nil {
		return nil, 0, err
	}
	return page, len(items), nil
}

// parsePlacementClusterOrder parses an order of the form `<key> [asc|desc]`, where the key is `metadata.name` or
// `id`. An empty order sorts by `metadata.name` ascending.
func parsePlacementClusterOrder(order string) (byID, descending bool, err error) {
	fields := strings.Fields(order)
	if len(fields) == 0 {
		return false, false, nil
	}
	key := fields[0]
	if len(fields) == 2 {
		switch strings.ToLower(fields[1]) {
		case "asc":
		case "desc":
			descending = true
		default:
			key = ""
		}
	} else if len(fields) > 2 {
		key = ""
	}
	switch key {
	case "metadata.name":
		return false, descending, nil
	case "id":
		return true, descending, nil
	default:
		return false, false, status.Errorf(codes.InvalidArgument,
			"order %q is not supported; use metadata.name or id, optionally followed by asc or desc", order)
	}
}
