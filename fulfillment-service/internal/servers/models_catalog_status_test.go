package servers

import (
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestCatalogApplicationReportsSyncAndHealth(t *testing.T) {
	tests := []struct {
		name       string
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
	}{
		{name: "healthy", synced: "Synced", health: "Healthy", wantState: StateReady, wantSync: SyncSynced, wantLive: LiveReady},
		{name: "out of sync but live healthy", synced: "OutOfSync", health: "Healthy", wantState: StatePending, wantSync: SyncPending, wantLive: LiveReady},
		{name: "failed sync to current revision", phase: "Failed", tried: "r1", wanted: "r1", synced: "Missing", wantState: StateFailed, wantSync: SyncFailed, wantLive: LiveAbsent},
		{name: "old failed sync does not fail newer revision", phase: "Failed", tried: "r1", wanted: "r2", synced: "OutOfSync", health: "Missing", wantState: StatePending, wantSync: SyncPending, wantLive: LiveAbsent},
		{name: "retrying sync remains pending", phase: "Running", retryCount: 2, tried: "r1", wanted: "r1", synced: "Missing", wantState: StatePending, wantRetry: true, wantSync: SyncPending, wantLive: LiveAbsent},
		{name: "retrying sync with unknown operation revision", phase: "Running", retryCount: 2, wanted: "r2", synced: "Missing", wantState: StatePending, wantRetry: true, wantSync: SyncPending, wantLive: LiveAbsent},
		{name: "degraded inference still progressing", kind: kindLLMInferenceService, synced: "Synced", health: "Degraded", message: "Deployment does not have minimum availability", wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStarting},
		{name: "stopped inference is not failed", kind: kindLLMInferenceService, synced: "Synced", health: "Degraded", message: "Service is stopped", wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStopped},
		{name: "awaiting subscription model ref", kind: kindMaaSModelRef, synced: "Synced", health: "Degraded", message: maasAwaitingSubscription, wantState: StatePending, wantSync: SyncSynced, wantLive: LiveStarting},
		{name: "degraded model ref failed", kind: kindMaaSModelRef, synced: "Synced", health: "Degraded", message: "invalid tenant", wantState: StateFailed, wantSync: SyncSynced, wantLive: LiveFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := privatev1.CatalogApplicationObservation_builder{
				Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
				DesiredRevision: tt.wanted, OperationPhase: tt.phase, OperationRevision: tt.tried,
				RetryCount: tt.retryCount,
				Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
					Kind: tt.kind, Name: "model-a", SyncStatus: tt.synced, HealthStatus: tt.health, HealthMessage: tt.message,
				}.Build()},
			}.Build()
			reader := NewCatalogStatusReader([]*privatev1.CatalogApplicationObservation{app}, CatalogApps{})
			reports, err := reader.Read(t.Context(), ModelsSet, tt.kind)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			got, ok := reports["site-a"]["model-a"]
			if !ok {
				t.Fatal("resource report missing")
			}
			if got.State != tt.wantState || got.Retrying != tt.wantRetry || got.Sync != tt.wantSync || got.Live != tt.wantLive {
				t.Fatalf("report = %#v, want state=%v retry=%t sync=%v live=%v", got, tt.wantState, tt.wantRetry, tt.wantSync, tt.wantLive)
			}
		})
	}
}

func TestCatalogStatusReaderDoesNotApplyOldApplicationRevisionToNewGitIntent(t *testing.T) {
	app := privatev1.CatalogApplicationObservation_builder{
		Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
		DesiredRevision: "revision-a",
		Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
			Kind: kindLLMInferenceService, Name: "model-a", SyncStatus: "Synced", HealthStatus: "Healthy",
		}.Build()},
	}.Build()
	reports, err := NewCatalogStatusReader([]*privatev1.CatalogApplicationObservation{app}, CatalogApps{}).
		atRevision("revision-b").Read(t.Context(), ModelsSet, kindLLMInferenceService)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	got := reports["site-a"]["model-a"]
	if got.State != StatePending || got.Sync != SyncPending || got.Live != LiveReady {
		t.Fatalf("old-revision report = %#v, want pending sync with prior live health", got)
	}
}

func TestCatalogStatusReaderFiltersApplicationSetAndSharedResources(t *testing.T) {
	apps := []*privatev1.CatalogApplicationObservation{
		privatev1.CatalogApplicationObservation_builder{
			Name: "models-site-a", ApplicationSet: DefaultCatalogModelsAppSet, Cluster: "site-a",
			Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
				Kind: kindLLMInferenceService, Name: "model-a", Namespace: "models", SyncStatus: "Synced", HealthStatus: "Healthy",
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
	reports, err := reader.Read(t.Context(), IngressSet, kindLLMInferenceService)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(reports) != 0 {
		t.Fatalf("wrong ApplicationSet reports = %#v, want none", reports)
	}
	shared, err := reader.SharedResources(t.Context(), []ObjectKey{{Kind: kindLLMInferenceService, Namespace: "models", Name: "model-a"}})
	if err != nil {
		t.Fatalf("SharedResources: %v", err)
	}
	if len(shared) != 1 || shared[0].Application != "other-app" || !shared[0].Pruning {
		t.Fatalf("shared resources = %#v, want only the non-catalog pruning resource", shared)
	}
}
