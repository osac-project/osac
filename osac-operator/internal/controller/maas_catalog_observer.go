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

package controller

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	catalogObservationInterval         = 5 * time.Minute
	catalogObservationTimeout          = 30 * time.Second
	catalogApplicationNamespace        = "openshift-gitops"
	catalogModelsApplicationSet        = "acm-models-catalog-models"
	catalogIngressApplicationSet       = "acm-models-catalog-ingress"
	catalogSubscriptionsApplicationSet = "acm-models-catalog-subscriptions"
)

var catalogApplicationsGVR = schema.GroupVersionResource{
	Group: "argoproj.io", Version: "v1alpha1", Resource: "applications",
}

func (r *MaaSWorkloadClusterReconciler) reportCatalogApplications(
	ctx context.Context, hubID string, remote dynamic.Interface,
) error {
	namespace := os.Getenv("AI_GRID_CATALOG_APP_NAMESPACE")
	if namespace == "" {
		namespace = catalogApplicationNamespace
	}
	listCtx, cancel := context.WithTimeout(ctx, catalogObservationTimeout)
	defer cancel()
	applications, err := remote.Resource(catalogApplicationsGVR).Namespace(namespace).List(listCtx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list catalog Applications on MaaS Hub: %w", err)
	}
	observed := make([]*privatev1.CatalogApplicationObservation, 0, len(applications.Items))
	for index := range applications.Items {
		observed = append(observed, catalogApplicationObservation(&applications.Items[index]))
	}
	response, err := r.WorkloadClustersClient.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: hubID}.Build())
	if err != nil {
		return fmt.Errorf("read MaaS Hub WorkloadCluster before reporting catalog status: %w", err)
	}
	current := response.GetObject()
	if previous := current.GetStatus().GetCatalogApplications(); previous != nil &&
		previous.GetObservedAt() != nil && time.Since(previous.GetObservedAt().AsTime()) < catalogObservationInterval &&
		catalogApplicationObservationsEqual(previous.GetApplications(), observed) {
		return nil
	}
	observation := privatev1.CatalogApplicationsObservation_builder{
		ObservedAt: timestamppb.Now(), Applications: observed,
	}.Build()
	// Lock on the version read above, so that a concurrent change makes the
	// update fail with Aborted and the next pass reads and reports again.
	_, err = r.WorkloadClustersClient.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
		Object: privatev1.WorkloadCluster_builder{
			Id:       hubID,
			Metadata: privatev1.Metadata_builder{Version: current.GetMetadata().GetVersion()}.Build(),
			Status:   privatev1.WorkloadClusterStatus_builder{CatalogApplications: observation}.Build(),
		}.Build(),
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.catalog_applications"}},
		Lock:       true,
	}.Build())
	if err != nil {
		return fmt.Errorf("report catalog Application observations to Fulfillment: %w", err)
	}
	return nil
}

func catalogApplicationObservationsEqual(left, right []*privatev1.CatalogApplicationObservation) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if !proto.Equal(left[index], right[index]) {
			return false
		}
	}
	return true
}

func catalogApplicationObservation(app *unstructured.Unstructured) *privatev1.CatalogApplicationObservation {
	applicationSet, cluster := catalogApplicationOwner(app)
	phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
	message, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "message")
	retryCount, _, _ := unstructured.NestedInt64(app.Object, "status", "operationState", "retryCount")
	operationRevision, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "syncResult", "revision")
	desiredRevision, _, _ := unstructured.NestedString(app.Object, "status", "sync", "revision")
	entries, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	resources := make([]*privatev1.CatalogResourceObservation, 0, len(entries))
	relevantKinds := map[string]struct{}{
		"LLMInferenceService": {}, "NetworkPolicy": {}, "ExternalModel": {}, "MaaSModelRef": {},
		"MaaSSubscription": {}, "MaaSAuthPolicy": {},
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := entry["kind"].(string)
		if _, relevant := relevantKinds[kind]; !relevant {
			continue
		}
		name, _ := entry["name"].(string)
		resourceNamespace, _ := entry["namespace"].(string)
		syncStatus, _ := entry["status"].(string)
		healthStatus, _, _ := unstructured.NestedString(entry, "health", "status")
		healthMessage, _, _ := unstructured.NestedString(entry, "health", "message")
		requiresPruning, _ := entry["requiresPruning"].(bool)
		resources = append(resources, privatev1.CatalogResourceObservation_builder{
			Kind: kind, Namespace: resourceNamespace, Name: name, SyncStatus: catalogSyncStatus(syncStatus),
			HealthStatus: catalogHealthStatus(healthStatus), HealthMessage: healthMessage, RequiresPruning: requiresPruning,
		}.Build())
	}
	return privatev1.CatalogApplicationObservation_builder{
		Name: app.GetName(), ApplicationSet: applicationSet, Cluster: cluster,
		OperationPhase: catalogOperationPhase(phase), OperationMessage: message, RetryCount: retryCount,
		OperationRevision: operationRevision, DesiredRevision: desiredRevision, Resources: resources,
	}.Build()
}

// catalogOperationPhase converts an Argo CD sync operation phase. A phase
// that isn't reported, or isn't known, is unspecified.
func catalogOperationPhase(value string) privatev1.CatalogOperationPhase {
	switch value {
	case "Running":
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_RUNNING
	case "Terminating":
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_TERMINATING
	case "Failed":
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_FAILED
	case "Error":
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_ERROR
	case "Succeeded":
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_SUCCEEDED
	default:
		return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_UNSPECIFIED
	}
}

// catalogSyncStatus converts an Argo CD resource sync status. A status that
// isn't reported is unspecified, and one that isn't known is unknown.
func catalogSyncStatus(value string) privatev1.CatalogSyncStatus {
	switch value {
	case "":
		return privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNSPECIFIED
	case "Synced":
		return privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED
	case "OutOfSync":
		return privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_OUT_OF_SYNC
	default:
		return privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNKNOWN
	}
}

// catalogHealthStatus converts an Argo CD resource health status. A status
// that isn't reported is unspecified, and one that isn't known is unknown.
func catalogHealthStatus(value string) privatev1.CatalogHealthStatus {
	switch value {
	case "":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNSPECIFIED
	case "Healthy":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY
	case "Progressing":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_PROGRESSING
	case "Degraded":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_DEGRADED
	case "Suspended":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_SUSPENDED
	case "Missing":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_MISSING
	default:
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNKNOWN
	}
}

func catalogApplicationOwner(app *unstructured.Unstructured) (string, string) {
	knownSets := []string{
		catalogAppSetName("AI_GRID_CATALOG_MODELS_APPSET", catalogModelsApplicationSet),
		catalogAppSetName("AI_GRID_CATALOG_INGRESS_APPSET", catalogIngressApplicationSet),
		catalogAppSetName("AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET", catalogSubscriptionsApplicationSet),
	}
	for _, owner := range app.GetOwnerReferences() {
		if owner.Kind != "ApplicationSet" {
			continue
		}
		if !slices.Contains(knownSets, owner.Name) {
			return owner.Name, ""
		}
		cluster, found := strings.CutPrefix(app.GetName(), owner.Name+"-")
		if found && cluster != "" {
			return owner.Name, cluster
		}
		return owner.Name, ""
	}
	return "", ""
}

func catalogAppSetName(envName, fallback string) string {
	if value := os.Getenv(envName); value != "" {
		return value
	}
	return fallback
}
