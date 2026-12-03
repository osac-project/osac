/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package servers

import (
	"context"
	"fmt"
	"sort"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const workloadClustersPageSize int32 = 100
const catalogApplicationsObservationMaxAge = 15 * time.Minute

type workloadClustersLister interface {
	List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error)
}

type workloadClustersClientLister struct {
	client privatev1.WorkloadClustersClient
}

func (l workloadClustersClientLister) List(
	ctx context.Context, request *privatev1.WorkloadClustersListRequest,
) (*privatev1.WorkloadClustersListResponse, error) {
	return l.client.List(ctx, request)
}

type modelPlacementCluster struct {
	name     string
	location string
}

func listWorkloadClusters(ctx context.Context, client workloadClustersLister, filter string) ([]*privatev1.WorkloadCluster, error) {
	if client == nil {
		return nil, status.Error(codes.FailedPrecondition, "WorkloadClusters API client is not configured")
	}
	var result []*privatev1.WorkloadCluster
	for offset := int32(0); ; offset += workloadClustersPageSize {
		request := privatev1.WorkloadClustersListRequest_builder{
			Offset: proto.Int32(offset), Limit: proto.Int32(workloadClustersPageSize), Filter: &filter,
		}.Build()
		response, err := client.List(ctx, request)
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, status.Error(codes.Internal, "WorkloadClusters API returned no list response")
		}
		items := response.GetItems()
		result = append(result, items...)
		if len(items) == 0 {
			return result, nil
		}
		total := response.GetTotal()
		if total <= offset || total-offset <= workloadClustersPageSize {
			return result, nil
		}
		if len(items) != int(workloadClustersPageSize) {
			return nil, status.Error(codes.Internal, "WorkloadClusters API returned a partial page before the final page")
		}
	}
}

func registeredMaaSHub(ctx context.Context, client workloadClustersLister, sourceHubID string) (*privatev1.WorkloadCluster, error) {
	filter := fmt.Sprintf("1 in this.spec.cluster_types && this.spec.source_hub.id == %q", sourceHubID)
	clusters, err := listWorkloadClusters(ctx, client, filter)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "failed to list registered MaaS Hub WorkloadClusters: %v", err)
	}
	switch len(clusters) {
	case 0:
		return nil, status.Errorf(codes.FailedPrecondition, "no MaaS Hub WorkloadCluster is registered for OSAC Hub %q", sourceHubID)
	case 1:
		return clusters[0], nil
	default:
		return nil, status.Errorf(codes.FailedPrecondition, "multiple MaaS Hub WorkloadClusters are registered for OSAC Hub %q; model management requires exactly one", sourceHubID)
	}
}

func registeredMaaSHubID(ctx context.Context, client workloadClustersLister, sourceHubID string) (string, error) {
	hub, err := registeredMaaSHub(ctx, client, sourceHubID)
	if err != nil {
		return "", err
	}
	return hub.GetId(), nil
}

func catalogStatusReaderForHub(ctx context.Context, client workloadClustersLister, sourceHubID string) (*CatalogStatusReader, error) {
	hub, err := registeredMaaSHub(ctx, client, sourceHubID)
	if err != nil {
		return nil, err
	}
	observation := hub.GetStatus().GetCatalogApplications()
	if observation == nil || observation.GetObservedAt() == nil ||
		time.Since(observation.GetObservedAt().AsTime()) > catalogApplicationsObservationMaxAge {
		return nil, status.Error(codes.Unavailable, "AI Grid catalog Application observations are not available from Fulfillment")
	}
	return NewCatalogStatusReader(observation.GetApplications(), CatalogApps{
		Namespace:     envOrDefault("AI_GRID_CATALOG_APP_NAMESPACE", DefaultCatalogAppNamespace),
		Models:        envOrDefault("AI_GRID_CATALOG_MODELS_APPSET", DefaultCatalogModelsAppSet),
		Ingress:       envOrDefault("AI_GRID_CATALOG_INGRESS_APPSET", DefaultCatalogIngressAppSet),
		Subscriptions: envOrDefault("AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET", DefaultCatalogSubscriptionsAppSet),
	}), nil
}

func listEligibleModelClusters(ctx context.Context, client workloadClustersLister, sourceHubID string) ([]modelPlacementCluster, error) {
	maasHubID, err := registeredMaaSHubID(ctx, client, sourceHubID)
	if err != nil {
		return nil, err
	}
	clusters, err := listMaaSSpokes(ctx, client, maasHubID)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "failed to list registered MaaS spokes: %v", err)
	}
	result := make([]modelPlacementCluster, 0, len(clusters))
	for _, cluster := range clusters {
		if !isEligibleModelPlacement(cluster) {
			continue
		}
		spoke := cluster.GetSpec().GetMaasSpokeConfig()
		name := spoke.GetManagedClusterName()
		if name == "" {
			name = cluster.GetMetadata().GetName()
		}
		location := cluster.GetStatus().GetMaasSpoke().GetLocation()
		if location == "" {
			location = cluster.GetStatus().GetMaasSpoke().GetSite()
		}
		result = append(result, modelPlacementCluster{name: name, location: location})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].name < result[j].name })
	return result, nil
}

func listMaaSSpokes(ctx context.Context, client workloadClustersLister, hubID string) ([]*privatev1.WorkloadCluster, error) {
	filter := fmt.Sprintf(
		`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`, hubID,
	)
	return listWorkloadClusters(ctx, client, filter)
}

func isEligibleModelPlacement(cluster *privatev1.WorkloadCluster) bool {
	spoke := cluster.GetStatus().GetMaasSpoke()
	if spoke == nil || !spoke.GetAiGridEnabled() {
		return false
	}
	if role := spoke.GetAiGridRole(); role != privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE && role != privatev1.AIGridRole_AI_GRID_ROLE_COMBINED {
		return false
	}
	available, reachable, ready := false, false, false
	for _, condition := range cluster.GetStatus().GetConditions() {
		switch condition.GetType() {
		case "Available":
			available = condition.GetStatus() == "True"
		case "Unreachable":
			reachable = condition.GetStatus() == "False"
		case "AIGridReady":
			ready = condition.GetStatus() == "True"
		}
	}
	return available && reachable && ready
}

func listEligibleIngressClusters(ctx context.Context, client workloadClustersLister, hubID string) ([]string, error) {
	maasHubID, err := registeredMaaSHubID(ctx, client, hubID)
	if err != nil {
		return nil, err
	}
	clusters, err := listMaaSSpokes(ctx, client, maasHubID)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		spoke := cluster.GetStatus().GetMaasSpoke()
		if spoke == nil || !spoke.GetAiGridEnabled() {
			continue
		}
		role := spoke.GetAiGridRole()
		if role != privatev1.AIGridRole_AI_GRID_ROLE_INGRESS && role != privatev1.AIGridRole_AI_GRID_ROLE_COMBINED {
			continue
		}
		name := cluster.GetSpec().GetMaasSpokeConfig().GetManagedClusterName()
		if name == "" {
			name = cluster.GetMetadata().GetName()
		}
		result = append(result, name)
	}
	sort.Strings(result)
	return result, nil
}
