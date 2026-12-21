/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestCatalogApplicationObservationConvertsArgoCDStatus(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "models-site-a"},
		"status": map[string]any{
			"operationState": map[string]any{"phase": "Failed", "message": "sync failed", "retryCount": int64(2)},
			"resources": []any{
				map[string]any{
					"kind": "LLMInferenceService", "name": "granite-3b", "status": "OutOfSync",
					"health": map[string]any{"status": "Degraded", "message": "not ready"},
				},
				map[string]any{"kind": "MaaSModelRef", "name": "granite-3b", "status": "Synced", "health": map[string]any{"status": "Healthy"}},
				map[string]any{"kind": "ExternalModel", "name": "granite-3b", "status": "Strange", "health": map[string]any{"status": "Strange"}},
				map[string]any{"kind": "NetworkPolicy", "name": "granite-3b-grid"},
			},
		},
	}}

	observation := catalogApplicationObservation(app)

	if got := observation.GetOperationPhase(); got != privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_FAILED {
		t.Errorf("operation phase = %v, want FAILED", got)
	}
	want := []struct {
		sync   privatev1.CatalogSyncStatus
		health privatev1.CatalogHealthStatus
	}{
		{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_OUT_OF_SYNC, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_DEGRADED},
		{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY},
		// Values Argo CD may add later are reported as unknown, not as missing.
		{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNKNOWN, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNKNOWN},
		{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNSPECIFIED, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNSPECIFIED},
	}
	resources := observation.GetResources()
	if len(resources) != len(want) {
		t.Fatalf("resources = %d, want %d", len(resources), len(want))
	}
	for i, resource := range resources {
		if resource.GetSyncStatus() != want[i].sync || resource.GetHealthStatus() != want[i].health {
			t.Errorf("resource %s: sync=%v health=%v, want sync=%v health=%v",
				resource.GetKind(), resource.GetSyncStatus(), resource.GetHealthStatus(), want[i].sync, want[i].health)
		}
	}
}
