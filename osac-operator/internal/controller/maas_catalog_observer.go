/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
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
	_, err = r.WorkloadClustersClient.Signal(ctx, privatev1.WorkloadClustersSignalRequest_builder{
		Id: hubID, ObservedCatalog: observation, ResourceVersion: current.GetMetadata().GetVersion(),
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
			Kind: kind, Namespace: resourceNamespace, Name: name, SyncStatus: syncStatus,
			HealthStatus: healthStatus, HealthMessage: healthMessage, RequiresPruning: requiresPruning,
		}.Build())
	}
	return privatev1.CatalogApplicationObservation_builder{
		Name: app.GetName(), ApplicationSet: applicationSet, Cluster: cluster,
		OperationPhase: phase, OperationMessage: message, RetryCount: retryCount,
		OperationRevision: operationRevision, DesiredRevision: desiredRevision, Resources: resources,
	}.Build()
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
