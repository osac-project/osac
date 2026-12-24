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
	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("MaaS catalog observer", func() {
	It("converts the Argo CD status of a catalog Application", func() {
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

		Expect(observation.GetOperationPhase()).To(Equal(privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_FAILED))
		type statuses struct {
			sync   privatev1.CatalogSyncStatus
			health privatev1.CatalogHealthStatus
		}
		want := []statuses{
			{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_OUT_OF_SYNC, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_DEGRADED},
			{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY},
			// Values Argo CD may add later are reported as unknown, not as missing.
			{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNKNOWN, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNKNOWN},
			{privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNSPECIFIED, privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNSPECIFIED},
		}
		got := make([]statuses, 0, len(observation.GetResources()))
		for _, resource := range observation.GetResources() {
			got = append(got, statuses{resource.GetSyncStatus(), resource.GetHealthStatus()})
		}
		Expect(got).To(Equal(want))
	})
})
