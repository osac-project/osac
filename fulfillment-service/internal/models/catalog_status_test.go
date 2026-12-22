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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type catalogReportCase struct {
	phase      string
	retryCount int64
	tried      string
	wanted     string
	synced     string
	health     string
	kind       string
	message    string
	wantState  ObjectState
	wantRetry  bool
	wantSync   SyncState
	wantLive   LiveState
}

var _ = Describe("Catalog status reader", func() {
	DescribeTable("reports sync and health of catalog applications",
		func(ctx SpecContext, tt catalogReportCase) {
			app := privatev1.CatalogApplicationObservation_builder{
				Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
				DesiredRevision: tt.wanted, OperationPhase: testCatalogOperationPhase(tt.phase), OperationRevision: tt.tried,
				RetryCount: tt.retryCount,
				Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
					Kind: tt.kind, Name: "model-a", SyncStatus: testCatalogSyncStatus(tt.synced), HealthStatus: testCatalogHealthStatus(tt.health), HealthMessage: tt.message,
				}.Build()},
			}.Build()
			reader := NewCatalogStatusReader([]*privatev1.CatalogApplicationObservation{app}, CatalogApps{})
			reports, err := reader.Read(ctx, ModelsSet, tt.kind)
			Expect(err).ToNot(HaveOccurred())
			got, ok := reports["site-a"]["model-a"]
			Expect(ok).To(BeTrue(), "resource report missing")
			Expect(got.State).To(Equal(tt.wantState))
			Expect(got.Retrying).To(Equal(tt.wantRetry))
			Expect(got.Sync).To(Equal(tt.wantSync))
			Expect(got.Live).To(Equal(tt.wantLive))
		},
		Entry("healthy", catalogReportCase{synced: "Synced", health: "Healthy", wantState: StateReady, wantSync: SyncSynced, wantLive: LiveReady}),
		Entry("out of sync but live healthy", catalogReportCase{synced: "OutOfSync", health: "Healthy", wantState: StatePending, wantSync: SyncPending, wantLive: LiveReady}),
		Entry("failed sync to current revision", catalogReportCase{phase: "Failed", tried: "r1", wanted: "r1", synced: "Missing", wantState: StateFailed, wantSync: SyncFailed, wantLive: LiveAbsent}),
		Entry("old failed sync does not fail newer revision", catalogReportCase{phase: "Failed", tried: "r1", wanted: "r2", synced: "OutOfSync", health: "Missing", wantState: StatePending, wantSync: SyncPending, wantLive: LiveAbsent}),
		Entry("retrying sync remains pending", catalogReportCase{phase: "Running", retryCount: 2, tried: "r1", wanted: "r1", synced: "Missing", wantState: StatePending, wantRetry: true, wantSync: SyncPending, wantLive: LiveAbsent}),
		Entry("retrying sync with unknown operation revision", catalogReportCase{phase: "Running", retryCount: 2, wanted: "r2", synced: "Missing", wantState: StatePending, wantRetry: true, wantSync: SyncPending, wantLive: LiveAbsent}),
		Entry("degraded inference still progressing", catalogReportCase{kind: kindLLMInferenceService, synced: "Synced", health: "Degraded", message: "Deployment does not have minimum availability", wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStarting}),
		Entry("stopped inference is not failed", catalogReportCase{kind: kindLLMInferenceService, synced: "Synced", health: "Degraded", message: "Service is stopped", wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStopped}),
		Entry("awaiting subscription model ref", catalogReportCase{kind: kindMaaSModelRef, synced: "Synced", health: "Degraded", message: maasAwaitingSubscription, wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStarting}),
		Entry("degraded model ref failed", catalogReportCase{kind: kindMaaSModelRef, synced: "Synced", health: "Degraded", message: "invalid tenant", wantState: StateFailed, wantSync: SyncSynced, wantLive: LiveFailed}),
		Entry("degraded previous revision does not fail newer revision", catalogReportCase{kind: kindMaaSModelRef, phase: "Failed", tried: "r1", wanted: "r2", synced: "OutOfSync", health: "Degraded", message: "invalid tenant", wantState: StatePending, wantSync: SyncPending, wantLive: LiveFailed}),
	)

	It("does not apply an old application revision to new Git intent", func(ctx SpecContext) {
		app := privatev1.CatalogApplicationObservation_builder{
			Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
			DesiredRevision: "revision-a",
			Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
				Kind: kindLLMInferenceService, Name: "model-a", SyncStatus: privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED, HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
			}.Build()},
		}.Build()
		reports, err := NewCatalogStatusReader([]*privatev1.CatalogApplicationObservation{app}, CatalogApps{}).
			atRevision("revision-b").Read(ctx, ModelsSet, kindLLMInferenceService)
		Expect(err).ToNot(HaveOccurred())
		got := reports["site-a"]["model-a"]
		// Pending sync with prior live health:
		Expect(got.State).To(Equal(StatePending))
		Expect(got.Sync).To(Equal(SyncPending))
		Expect(got.Live).To(Equal(LiveReady))
	})

	It("filters by ApplicationSet and reports shared resources", func(ctx SpecContext) {
		apps := []*privatev1.CatalogApplicationObservation{
			privatev1.CatalogApplicationObservation_builder{
				Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
				Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
					Kind: kindLLMInferenceService, Name: "model-a", Namespace: "models", SyncStatus: privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED, HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
				}.Build()},
			}.Build(),
			privatev1.CatalogApplicationObservation_builder{
				Name: "other-app", ApplicationSet: "other-set", Cluster: "site-b",
				Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
					Kind: kindLLMInferenceService, Name: "model-a", Namespace: "models", RequiresPruning: true,
				}.Build()},
			}.Build(),
		}
		reader := NewCatalogStatusReader(apps, CatalogApps{})
		reports, err := reader.Read(ctx, IngressSet, kindLLMInferenceService)
		Expect(err).ToNot(HaveOccurred())
		Expect(reports).To(BeEmpty(), "wrong ApplicationSet reports")
		shared, err := reader.SharedResources(ctx, []ObjectKey{{Kind: kindLLMInferenceService, Namespace: "models", Name: "model-a"}})
		Expect(err).ToNot(HaveOccurred())
		// Only the non-catalog pruning resource:
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Application).To(Equal("other-app"))
		Expect(shared[0].Pruning).To(BeTrue())
	})
})

// testCatalogOperationPhase converts the Argo CD phase names used by the
// cases above into the reported enum.
func testCatalogOperationPhase(value string) privatev1.CatalogOperationPhase {
	for phase, name := range map[privatev1.CatalogOperationPhase]string{
		privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_RUNNING: "Running",
		privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_FAILED:  "Failed",
		privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_ERROR:   "Error",
	} {
		if name == value {
			return phase
		}
	}
	return privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_UNSPECIFIED
}

// testCatalogSyncStatus converts the Argo CD sync names used by the cases
// above into the reported enum. Any other non-empty name is unknown.
func testCatalogSyncStatus(value string) privatev1.CatalogSyncStatus {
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

// testCatalogHealthStatus converts the Argo CD health names used by the
// cases above into the reported enum.
func testCatalogHealthStatus(value string) privatev1.CatalogHealthStatus {
	switch value {
	case "":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNSPECIFIED
	case "Healthy":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY
	case "Degraded":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_DEGRADED
	case "Missing":
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_MISSING
	default:
		return privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNKNOWN
	}
}
