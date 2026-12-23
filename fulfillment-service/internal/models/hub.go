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

package models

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

type WorkloadClustersLister interface {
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

// PlacementCluster is a registered MaaS spoke that models can currently be placed on.
type PlacementCluster struct {
	// ID is the identifier of the WorkloadCluster that registers the spoke.
	ID string
	// Name is the cluster name used in model placements: the managed cluster name, or the WorkloadCluster name.
	Name string
	// Role is the AI Grid role of the spoke, either `inference` or `combined`.
	Role string
	// Location is the observed location of the spoke, or its site when the location is empty.
	Location string
	// Site is the observed site of the spoke.
	Site string
}

func listWorkloadClusters(ctx context.Context, client WorkloadClustersLister, filter string) ([]*privatev1.WorkloadCluster, error) {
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

// errNoMaaSHubRegistered reports that the WorkloadClusters API answered and no
// MAAS_HUB WorkloadCluster is registered, as opposed to a failure to list them.
var ErrNoMaaSHubRegistered = status.Error(codes.FailedPrecondition, "no MaaS Hub WorkloadCluster is registered")

func registeredMaaSHub(ctx context.Context, client WorkloadClustersLister) (*privatev1.WorkloadCluster, error) {
	filter := fmt.Sprintf("%d in this.spec.cluster_types", privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB)
	clusters, err := listWorkloadClusters(ctx, client, filter)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "failed to list registered MaaS Hub WorkloadClusters: %v", err)
	}
	switch len(clusters) {
	case 0:
		return nil, ErrNoMaaSHubRegistered
	case 1:
		return clusters[0], nil
	default:
		return nil, status.Errorf(codes.FailedPrecondition, "multiple MaaS Hub WorkloadClusters are registered; model management requires exactly one, found %d", len(clusters))
	}
}

func registeredMaaSHubID(ctx context.Context, client WorkloadClustersLister) (string, error) {
	hub, err := registeredMaaSHub(ctx, client)
	if err != nil {
		return "", err
	}
	return hub.GetId(), nil
}

// RegisteredMaaSHubIDFromLister returns the ID of the single registered MAAS_HUB
// WorkloadCluster using a WorkloadClusters list implementation.
func RegisteredMaaSHubIDFromLister(ctx context.Context, client WorkloadClustersLister) (string, error) {
	if client == nil {
		return "", status.Error(codes.FailedPrecondition, "WorkloadClusters API client is not configured")
	}
	return registeredMaaSHubID(ctx, client)
}

// RegisteredMaaSHubID returns the ID of the single registered MAAS_HUB WorkloadCluster.
func RegisteredMaaSHubID(ctx context.Context, client privatev1.WorkloadClustersClient) (string, error) {
	if client == nil {
		return "", status.Error(codes.FailedPrecondition, "WorkloadClusters API client is not configured")
	}
	return registeredMaaSHubID(ctx, workloadClustersClientLister{client: client})
}

// CatalogStatusIsFresh reports whether the registered MaaS Hub has a current
// catalog Application observation.
func CatalogStatusIsFresh(ctx context.Context, client WorkloadClustersLister) bool {
	hub, err := registeredMaaSHub(ctx, client)
	if err != nil {
		return false
	}
	_, err = catalogStatusReaderFromMaaSHub(hub)
	return err == nil
}

// errCatalogObservationsUnavailable reports that the registered MaaS Hub
// WorkloadCluster carries no (or stale) catalog Application observations, e.g.
// on lab clusters whose WorkloadCluster CRD never populates
// status.catalog_applications. Callers that only need observations for
// best-effort checks may soft-fail (log and continue) on this sentinel; every
// other error from catalogStatusReaderForMaaSHub is a real failure and must
// be surfaced.
var ErrCatalogObservationsUnavailable = status.Error(codes.Unavailable, "AI Grid catalog Application observations are not available from Fulfillment")

// AI Grid labels of a MaaS spoke ManagedCluster, and the values of its role label. They are declared in
// spec.maas_spoke_config.managed_cluster.labels, and the hub controller reports them as the ai_grid_member and role of
// status.maas_spoke_status.managed_cluster. The enabled label marks a spoke eligible for Model placement.
const (
	aiGridSpokeEnabledLabel = "ai-grid/enabled"
	aiGridSpokeRoleLabel    = "ai-grid/role"
	aiGridRoleIngress       = "ingress"
	aiGridRoleInference     = "inference"
	aiGridRoleCombined      = "combined"
)

// spokeManagedClusterName returns the cluster name used in model placements: the ACM ManagedCluster name of the spoke,
// or the WorkloadCluster name when the spoke doesn't set one.
func spokeManagedClusterName(cluster *privatev1.WorkloadCluster) string {
	if name := cluster.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName(); name != "" {
		return name
	}
	return cluster.GetMetadata().GetName()
}

// spokeSpecFallbackEnabled gates the lab soft-fail that infers Model
// placement eligibility from spec.maas_spoke_config when the controller has
// not observed status.maas_spoke_status.managed_cluster. Enabled by default so lab clusters without
// the spoke reconciler stay usable; set AI_GRID_SPOKE_SPEC_FALLBACK=0 in
// environments where eligibility must come from controller observations only.
var spokeSpecFallbackEnabled = envBoolOrDefault("AI_GRID_SPOKE_SPEC_FALLBACK", true)

func CatalogStatusReaderForMaaSHub(ctx context.Context, client WorkloadClustersLister, maasHubID string) (*CatalogStatusReader, error) {
	hub, err := registeredMaaSHub(ctx, client)
	if err != nil {
		return nil, err
	}
	if hub.GetId() != maasHubID {
		return nil, status.Errorf(codes.FailedPrecondition, "MaaS Hub WorkloadCluster %q is not the registered MAAS_HUB", maasHubID)
	}
	return catalogStatusReaderFromMaaSHub(hub)
}

func catalogStatusReaderForMaaSHub(ctx context.Context, client WorkloadClustersLister, maasHubID string) (*CatalogStatusReader, error) {
	return CatalogStatusReaderForMaaSHub(ctx, client, maasHubID)
}

func catalogStatusReaderFromMaaSHub(hub *privatev1.WorkloadCluster) (*CatalogStatusReader, error) {
	observation := hub.GetStatus().GetCatalogApplications()
	if observation == nil || observation.GetObservedAt() == nil ||
		time.Since(observation.GetObservedAt().AsTime()) > catalogApplicationsObservationMaxAge {
		return nil, ErrCatalogObservationsUnavailable
	}
	return NewCatalogStatusReader(observation.GetApplications(), CatalogApps{
		Namespace:     envOrDefault("AI_GRID_CATALOG_APP_NAMESPACE", DefaultCatalogAppNamespace),
		Models:        envOrDefault("AI_GRID_CATALOG_MODELS_APPSET", DefaultCatalogModelsAppSet),
		Ingress:       envOrDefault("AI_GRID_CATALOG_INGRESS_APPSET", DefaultCatalogIngressAppSet),
		Subscriptions: envOrDefault("AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET", DefaultCatalogSubscriptionsAppSet),
	}), nil
}

func ListEligibleModelClusters(ctx context.Context, client WorkloadClustersLister) ([]PlacementCluster, error) {
	clusters, err := listAllMaaSSpokes(ctx, client)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "failed to list registered MaaS spokes: %v", err)
	}
	result := make([]PlacementCluster, 0, len(clusters))
	for _, cluster := range clusters {
		role, eligible := eligibleModelPlacementRole(cluster)
		if !eligible {
			continue
		}
		name := spokeManagedClusterName(cluster)
		managed := cluster.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
		site := managed.GetSite()
		location := managed.GetLocationLabel()
		if location == "" {
			location = site
		}
		result = append(result, PlacementCluster{
			ID: cluster.GetId(), Name: name, Role: role, Location: location, Site: site,
		})
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Name != result[j].Name {
			return result[i].Name < result[j].Name
		}
		return result[i].ID < result[j].ID
	})
	return result, nil
}

func listAllMaaSSpokes(ctx context.Context, client WorkloadClustersLister) ([]*privatev1.WorkloadCluster, error) {
	filter := fmt.Sprintf("%d in this.spec.cluster_types", privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE)
	return listWorkloadClusters(ctx, client, filter)
}

func listMaaSSpokes(ctx context.Context, client WorkloadClustersLister, maasHubID string) ([]*privatev1.WorkloadCluster, error) {
	filter := fmt.Sprintf(
		`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`, maasHubID,
	)
	return listWorkloadClusters(ctx, client, filter)
}

func isEligibleModelPlacement(cluster *privatev1.WorkloadCluster) bool {
	_, eligible := eligibleModelPlacementRole(cluster)
	return eligible
}

// eligibleModelPlacementRole returns the AI Grid role of the cluster and whether models can currently be placed on
// it.
func eligibleModelPlacementRole(cluster *privatev1.WorkloadCluster) (string, bool) {
	// Prefer status.maas_spoke_status.managed_cluster (the controller's
	// observation); it is authoritative once present, including an explicitly
	// observed disabled state, which spec.maas_spoke_config cannot override.
	// Lab soft-fail, gated by spokeSpecFallbackEnabled: when the observation is
	// empty (spoke reconciler not deployed), fall back to the declared
	// ManagedCluster labels in spec.maas_spoke_config so Models can place on
	// discovered inference spokes (Deploy stays enabled in the UI).
	enabled := false
	role := ""
	if managed := cluster.GetStatus().GetMaasSpokeStatus().GetManagedCluster(); managed != nil {
		enabled = managed.GetAiGridMember()
		role = managed.GetRole()
	} else if cfg := cluster.GetSpec().GetMaasSpokeConfig(); cfg != nil && spokeSpecFallbackEnabled {
		labels := cfg.GetManagedCluster().GetLabels()
		enabled = labels[aiGridSpokeEnabledLabel] == "true"
		role = labels[aiGridSpokeRoleLabel]
	}
	if !enabled {
		return role, false
	}
	if role != aiGridRoleInference && role != aiGridRoleCombined {
		return role, false
	}
	available, reachable, labelsReconciled := false, false, false
	for _, condition := range cluster.GetStatus().GetConditions() {
		switch condition.GetType() {
		case "Available":
			available = condition.GetStatus() == "True"
		case "Unreachable":
			reachable = condition.GetStatus() == "False"
		case "LabelsReconciled":
			labelsReconciled = condition.GetStatus() == "True"
		}
	}
	return role, available && reachable && labelsReconciled
}

func listEligibleIngressClusters(ctx context.Context, client WorkloadClustersLister, maasHubID string) ([]string, error) {
	clusters, err := listMaaSSpokes(ctx, client, maasHubID)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		managed := cluster.GetStatus().GetMaasSpokeStatus().GetManagedCluster()
		if managed == nil || !managed.GetAiGridMember() {
			continue
		}
		role := managed.GetRole()
		if role != aiGridRoleIngress && role != aiGridRoleCombined {
			continue
		}
		result = append(result, spokeManagedClusterName(cluster))
	}
	sort.Strings(result)
	return result, nil
}
