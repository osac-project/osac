package servers

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/yaml"
)

type failingWorkloadClustersLister struct {
	err error
}

type conflictingModelsWriter struct {
	gitops.Writer
	conflictsRemaining int
	commits            int
}

func (w *conflictingModelsWriter) Commit(ctx context.Context, base string, change gitops.Change) (string, error) {
	w.commits++
	if w.conflictsRemaining > 0 {
		w.conflictsRemaining--
		return "", gitops.ErrConflict
	}
	return w.Writer.Commit(ctx, base, change)
}

func (l failingWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return nil, l.err
}

func TestInt32FromInt64(t *testing.T) {
	tests := []struct {
		name  string
		value int64
		want  int32
		ok    bool
	}{
		{name: "minimum", value: -(1 << 31), want: -1 << 31, ok: true},
		{name: "maximum", value: 1<<31 - 1, want: 1<<31 - 1, ok: true},
		{name: "below minimum", value: -(1 << 31) - 1},
		{name: "above maximum", value: 1 << 31},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := int32FromInt64(test.value)
			if got != test.want || ok != test.ok {
				t.Fatalf("int32FromInt64(%d) = (%d, %t), want (%d, %t)", test.value, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestAnyInt32PointerValidatesValues(t *testing.T) {
	valid := []struct {
		name  string
		value any
		want  int32
	}{
		{name: "int", value: int(2), want: 2},
		{name: "int64", value: int64(3), want: 3},
		{name: "integral float", value: float64(4), want: 4},
	}
	for _, test := range valid {
		t.Run(test.name, func(t *testing.T) {
			got, ok := anyInt32Pointer(test.value)
			if !ok || got == nil || *got != test.want {
				t.Fatalf("anyInt32Pointer(%v) = (%v, %t), want (%d, true)", test.value, got, ok, test.want)
			}
		})
	}

	for _, value := range []any{int64(1 << 31), int64(-(1 << 31) - 1), float64(1.5), float64(1 << 31), "2"} {
		if got, ok := anyInt32Pointer(value); ok || got != nil {
			t.Errorf("anyInt32Pointer(%v) = (%v, %t), want (nil, false)", value, got, ok)
		}
	}
	if got, ok := anyInt32Pointer(nil); !ok || got != nil {
		t.Fatalf("anyInt32Pointer(nil) = (%v, %t), want (nil, true)", got, ok)
	}
}

func TestApplyBackendModelStatus(t *testing.T) {
	tests := []struct {
		name            string
		model           backendModel
		unplaced        bool
		inference       ObjectReports
		refs            ObjectReports
		externals       ObjectReports
		ingressClusters []string
		wantPhase       string
		wantReason      string
		wantState       string
		wantDeployment  string
		wantMaas        string
	}{
		{
			name:           "unplaced model",
			model:          testBackendModel("granite-3b"),
			unplaced:       true,
			wantPhase:      "MODEL_PHASE_PENDING",
			wantReason:     "Unplaced",
			wantState:      "MODEL_STATE_SAVED_TO_GIT",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_UNSPECIFIED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		},
		{
			name:           "no cluster has reported",
			model:          testBackendModel("granite-3b"),
			inference:      ObjectReports{},
			wantPhase:      "MODEL_PHASE_PENDING",
			wantReason:     "SavedToGit",
			wantState:      "MODEL_STATE_SAVED_TO_GIT",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_UNSPECIFIED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		},
		{
			name:  "ready and available",
			model: testBackendModel("granite-3b"),
			inference: ObjectReports{"site-a": {"granite-3b": {
				State: StateReady, Sync: SyncSynced, Live: LiveReady,
			}}},
			refs:            ObjectReports{"site-a": {"granite-3b": {State: StateReady}}},
			externals:       ObjectReports{"site-a": {"granite-3b": {State: StateReady}}},
			ingressClusters: []string{"site-a"},
			wantPhase:       "MODEL_PHASE_READY",
			wantReason:      "Ready",
			wantState:       "MODEL_STATE_READY",
			wantDeployment:  "MODEL_DEPLOYMENT_STATE_RUNNING",
			wantMaas:        "MODEL_MAAS_STATE_AVAILABLE",
		},
		{
			name:  "failed deployment",
			model: testBackendModel("granite-3b"),
			inference: ObjectReports{"site-a": {"granite-3b": {
				State: StateFailed, Sync: SyncFailed, Live: LiveFailed,
			}}},
			wantPhase:      "MODEL_PHASE_FAILED",
			wantReason:     "Failed",
			wantState:      "MODEL_STATE_FAILED",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_FAILED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		},
		{
			// The failed sync fails the rollout, but the previous deployment
			// is still live and healthy, so MaaS can keep serving it.
			name:  "failed sync fails the rollout but keeps the live deployment available",
			model: testBackendModel("granite-3b"),
			inference: ObjectReports{"site-a": {"granite-3b": {
				State: StateReady, Sync: SyncFailed, Live: LiveReady,
			}}},
			refs:            ObjectReports{"site-a": {"granite-3b": {State: StateReady}}},
			externals:       ObjectReports{"site-a": {"granite-3b": {State: StateReady}}},
			ingressClusters: []string{"site-a"},
			wantPhase:       "MODEL_PHASE_FAILED",
			wantReason:      "Failed",
			wantState:       "MODEL_STATE_FAILED",
			wantDeployment:  "MODEL_DEPLOYMENT_STATE_FAILED",
			wantMaas:        "MODEL_MAAS_STATE_AVAILABLE",
		},
		{
			// MaaS failures fail the phase but leave the deployment and
			// rollout states, which exclude MaaS, alone.
			name:  "ingress failure keeps the starting deployment",
			model: testBackendModel("granite-3b"),
			inference: ObjectReports{"site-a": {"granite-3b": {
				State: StatePending, Sync: SyncSynced, Live: LiveStarting,
			}}},
			refs:            ObjectReports{"site-a": {"granite-3b": {State: StateFailed}}},
			externals:       ObjectReports{"site-a": {"granite-3b": {State: StateFailed}}},
			ingressClusters: []string{"site-a"},
			wantPhase:       "MODEL_PHASE_FAILED",
			wantReason:      "Failed",
			wantState:       "MODEL_STATE_STARTING",
			wantDeployment:  "MODEL_DEPLOYMENT_STATE_STARTING",
			wantMaas:        "MODEL_MAAS_STATE_FAILED",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			model := test.model
			if test.unplaced {
				model.Spec.Placement = backendModelPlacement{}
			}

			applyBackendModelStatus(&model, test.inference, test.refs, test.externals, test.ingressClusters)

			if got := model.Status.Phase; got != test.wantPhase {
				t.Errorf("phase = %q, want %q", got, test.wantPhase)
			}
			if got := model.Status.Reason; got != test.wantReason {
				t.Errorf("reason = %q, want %q", got, test.wantReason)
			}
			if got := model.Status.State; got != test.wantState {
				t.Errorf("state = %q, want %q", got, test.wantState)
			}
			if got := model.Status.Deployment; got != test.wantDeployment {
				t.Errorf("deployment = %q, want %q", got, test.wantDeployment)
			}
			if got := model.Status.Maas; got != test.wantMaas {
				t.Errorf("MaaS state = %q, want %q", got, test.wantMaas)
			}
		})
	}
}

func TestBackendModelReportedStateKeepsHealthyPreviousRevisionReady(t *testing.T) {
	phase, state, reason, failed := backendModelReportedState(
		ObjectReport{Sync: SyncPending, Live: LiveReady}, "MODEL_DEPLOYMENT_STATE_RUNNING",
	)
	if phase != "MODEL_PHASE_PENDING" || state != "MODEL_STATE_READY" || reason != "Ready" || failed {
		t.Fatalf("reported state = (%q, %q, %q, %t), want pending phase with ready live state", phase, state, reason, failed)
	}
}

func TestCollectBackendModelIngressPrioritizesFailures(t *testing.T) {
	statusValue := &backendModelStatus{}
	refs := ObjectReports{"site-a": {"granite-3b": {
		State: StatePending, AwaitingSubscriptionAndBackend: true,
	}}}
	externals := ObjectReports{"site-a": {"granite-3b": {State: StateFailed}}}
	summary := collectBackendModelIngress(statusValue, "granite-3b", []string{"site-a"}, refs, externals)
	if len(statusValue.Ingress) != 1 || statusValue.Ingress[0].State != "MODEL_MAAS_STATE_FAILED" {
		t.Fatalf("ingress state = %#v, want FAILED", statusValue.Ingress)
	}
	if !summary.failed || summary.awaitingSubscriptionAndBackend {
		t.Fatalf("ingress summary = %#v, want failed without awaiting state", summary)
	}
}

func TestCollectBackendModelIngressReportsCombinedWaitingState(t *testing.T) {
	statusValue := &backendModelStatus{}
	refs := ObjectReports{"site-a": {"granite-3b": {
		State: StatePending, AwaitingSubscriptionAndBackend: true,
	}}}
	externals := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}
	summary := collectBackendModelIngress(statusValue, "granite-3b", []string{"site-a"}, refs, externals)
	if len(statusValue.Ingress) != 1 || statusValue.Ingress[0].State != "MODEL_MAAS_STATE_AWAITING_SUBSCRIPTION_AND_BACKEND" {
		t.Fatalf("ingress state = %#v, want awaiting subscription and backend", statusValue.Ingress)
	}
	setBackendModelMaaSStatus(statusValue, backendModelDeploymentSummary{}, summary, 1)
	if statusValue.Maas != "MODEL_MAAS_STATE_AWAITING_SUBSCRIPTION_AND_BACKEND" {
		t.Fatalf("MaaS summary = %q, want awaiting subscription and backend", statusValue.Maas)
	}
}

func TestApplyBackendModelStatusPartiallyReadyBeforeIngressPublishes(t *testing.T) {
	model := testBackendModel("granite-3b")
	model.Status.Placement = &backendPlacementStatus{SelectedClusters: []string{"site-a", "site-b"}}
	inference := ObjectReports{
		"site-a": {"granite-3b": {State: StateReady, Sync: SyncSynced, Live: LiveReady}},
		"site-b": {"granite-3b": {State: StateFailed, Sync: SyncFailed, Live: LiveFailed}},
	}
	refs := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}
	externals := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}

	applyBackendModelStatus(&model, inference, refs, externals, []string{"site-a"})

	if model.Status.Phase != "MODEL_PHASE_FAILED" || model.Status.Deployment != "MODEL_DEPLOYMENT_STATE_FAILED" {
		t.Errorf("phase=%q deployment=%q, want FAILED/FAILED", model.Status.Phase, model.Status.Deployment)
	}
	if model.Status.State != "MODEL_STATE_PARTIALLY_READY" {
		t.Errorf("state=%q, want PARTIALLY_READY while MaaS is pending", model.Status.State)
	}
}

func TestMergeBackendModelUpdateKeepsServedName(t *testing.T) {
	current := testBackendModel("granite-3b")
	current.Metadata.Version = 1
	current.Spec.Model.Name = "served-granite"
	requested := testBackendModel("granite-3b")
	requested.Spec.Model.URI = "hf://ibm-granite/granite-3b-v2"

	merged, err := mergeBackendModelUpdate(current, requested, []string{"spec.model"})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged.Spec.Model.URI != requested.Spec.Model.URI || merged.Spec.Model.Name != "served-granite" {
		t.Fatalf("model source = %#v, want new URI with the served name kept", merged.Spec.Model)
	}
}

func TestApplyBackendModelStatusPartiallyAvailableWithFailedCluster(t *testing.T) {
	model := testBackendModel("granite-3b")
	model.Status.Placement = &backendPlacementStatus{SelectedClusters: []string{"site-a", "site-b"}}
	inference := ObjectReports{
		"site-a": {"granite-3b": {State: StateReady, Sync: SyncSynced, Live: LiveReady}},
		"site-b": {"granite-3b": {State: StateFailed, Sync: SyncFailed, Live: LiveFailed, Message: "failed to sync"}},
	}
	refs := ObjectReports{"site-a": {"granite-3b": {State: StateReady}}}
	externals := ObjectReports{"site-a": {"granite-3b": {State: StateReady}}}

	applyBackendModelStatus(&model, inference, refs, externals, []string{"site-a"})

	if model.Status.Phase != "MODEL_PHASE_PARTIALLY_AVAILABLE" || model.Status.Reason != "PartiallyAvailable" {
		t.Errorf("phase=%q reason=%q, want PARTIALLY_AVAILABLE/PartiallyAvailable", model.Status.Phase, model.Status.Reason)
	}
	if model.Status.State != "MODEL_STATE_PARTIALLY_READY" || model.Status.Deployment != "MODEL_DEPLOYMENT_STATE_FAILED" {
		t.Errorf("state=%q deployment=%q, want PARTIALLY_READY/FAILED", model.Status.State, model.Status.Deployment)
	}
	if len(model.Status.Clusters) != 2 || model.Status.Clusters[1].Cluster != "site-b" ||
		model.Status.Clusters[1].Phase != "MODEL_PHASE_FAILED" || model.Status.Clusters[1].Message != "failed to sync" {
		t.Errorf("failed cluster details = %#v", model.Status.Clusters)
	}
	if !strings.Contains(model.Status.Message, "site-b: failed to sync") {
		t.Errorf("aggregate message = %q, want failed cluster detail", model.Status.Message)
	}
}

func TestGitModelsBackendListReturnsCatalogWhenStatusIsUnavailable(t *testing.T) {
	ctx := context.Background()
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	if _, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b")); err != nil {
		t.Fatalf("create model: %v", err)
	}
	backend.workloadClusters = failingWorkloadClustersLister{err: context.DeadlineExceeded}

	var listed backendModelsListResponse
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed); err != nil {
		t.Fatalf("List returned error while hub is unreachable: %v", err)
	}
	if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].ID != "granite-3b" {
		t.Fatalf("List returned total=%d items=%#v, want Git catalog model", listed.Total, listed.Items)
	}
	if listed.Items[0].Status.Reason != "StatusUnavailable" {
		t.Fatalf("status reason = %q, want StatusUnavailable", listed.Items[0].Status.Reason)
	}
	if !strings.Contains(listed.Items[0].Status.Message, "could not be read") {
		t.Fatalf("status message = %q, want unavailable explanation", listed.Items[0].Status.Message)
	}
}

func TestGitModelsBackendCRUD(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	model := backendModel{
		ID:       "granite-3b",
		Metadata: backendModelMetadata{Name: "granite-3b"},
		Spec: backendModelSpec{
			Model:    backendModelSource{URI: "hf://ibm-granite/granite-3b"},
			Replicas: modelsInt32Ptr(1),
			Main: backendModelContainer{
				Requests: map[string]string{"nvidia.com/gpu": "1"},
				Limits:   map[string]string{"nvidia.com/gpu": "1"},
			},
			Placement: backendModelPlacement{LabelSelector: &backendModelLabelSelector{
				MatchExpressions: []backendModelSelectorRequirement{{Key: "name", Operator: backendModelOperatorIn, Values: []string{"site-a"}}},
			}},
		},
	}
	var created backendModelResponse
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Create", backendModelRequest{Object: model}, &created); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Object.Metadata.Version != 1 {
		t.Fatalf("created version = %d, want 1", created.Object.Metadata.Version)
	}
	if _, exists := created.Object.Metadata.Annotations[modelsGitVersionAnnotation]; exists {
		t.Fatal("internal git version annotation leaked in the API response")
	}

	var listed backendModelsListResponse
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed); err != nil {
		t.Fatalf("List: %v", err)
	}
	if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].Spec.Model.URI != model.Spec.Model.URI {
		t.Fatalf("List returned total=%d items=%#v", listed.Total, listed.Items)
	}

	var current backendModelResponse
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Get", map[string]string{"id": model.ID}, &current); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if current.Object.Spec.Main.Requests["nvidia.com/gpu"] != "1" {
		t.Fatalf("Get lost compute resources: %#v", current.Object.Spec.Main)
	}

	updatedModel := current.Object
	updatedModel.Spec.Replicas = modelsInt32Ptr(2)
	var updated backendModelResponse
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Update", backendModelsUpdateRequest{
		Object: updatedModel, UpdateMask: "spec.replicas", Lock: true,
	}, &updated); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Object.Metadata.Version != 2 || updated.Object.Spec.Replicas == nil || *updated.Object.Spec.Replicas != 2 {
		t.Fatalf("Update returned %#v", updated.Object)
	}

	err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Delete", backendModelsDeleteRequest{ID: model.ID, ResourceVersion: 2}, nil)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	listed = backendModelsListResponse{}
	if err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed); err != nil {
		t.Fatalf("List after delete: %v", err)
	}
	if listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("List after delete returned %#v", listed)
	}
}

func TestGitModelsBackendRetriesCommitConflicts(t *testing.T) {
	ctx := context.Background()
	for _, operation := range []string{"create", "update", "delete"} {
		t.Run(operation, func(t *testing.T) {
			writer := &conflictingModelsWriter{Writer: gitops.NewMemoryWriter(nil)}
			backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
			model := testBackendModel("granite-3b")
			if operation != "create" {
				var err error
				model, err = backend.create(ctx, "hub-id", model)
				if err != nil {
					t.Fatalf("seed model: %v", err)
				}
			}
			writer.conflictsRemaining = 1
			before := writer.commits
			var err error
			switch operation {
			case "create":
				_, err = backend.create(ctx, "hub-id", model)
			case "update":
				model.Spec.Replicas = modelsInt32Ptr(2)
				_, err = backend.update(ctx, backendModelsUpdateRequest{Object: model, Lock: true})
			case "delete":
				err = backend.delete(ctx, backendModelsDeleteRequest{ID: model.ID, ResourceVersion: model.Metadata.Version})
			}
			if err != nil {
				t.Fatalf("%s after conflict: %v", operation, err)
			}
			if got := writer.commits - before; got != 2 {
				t.Fatalf("%s made %d commits, want two attempts", operation, got)
			}
		})
	}
}

func TestGitModelsBackendConvertsExhaustedConflict(t *testing.T) {
	writer := &conflictingModelsWriter{
		Writer: gitops.NewMemoryWriter(nil), conflictsRemaining: gitops.ConflictAttempts,
	}
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	_, err := backend.create(context.Background(), "hub-id", testBackendModel("granite-3b"))
	if status.Code(err) != codes.Aborted || writer.commits != gitops.ConflictAttempts {
		t.Fatalf("create error = %v after %d attempts, want Aborted after %d attempts", err, writer.commits, gitops.ConflictAttempts)
	}
}

func TestGitModelsBackendRejectsStaleUpdate(t *testing.T) {
	ctx := context.Background()
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	model := testBackendModel("granite-3b")
	if _, err := backend.create(ctx, "hub-id", model); err != nil {
		t.Fatalf("Create: %v", err)
	}
	model.Metadata.Version = 99
	model.Spec.Replicas = modelsInt32Ptr(2)
	err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Update", backendModelsUpdateRequest{Object: model, Lock: true}, &backendModelResponse{})
	if status.Code(err) != codes.Aborted {
		t.Fatalf("Update error = %v, want Aborted", err)
	}
}

func TestGitModelsBackendMaskedUpdateMergesAgainstCurrentSnapshot(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	model := testBackendModel("granite-3b")
	model.Metadata.Labels = map[string]string{"team": "platform"}
	model.Spec.Replicas = modelsInt32Ptr(1)
	if _, err := backend.create(ctx, "hub-id", model); err != nil {
		t.Fatalf("create model: %v", err)
	}
	stale, err := backend.get(ctx, "hub-id", model.ID)
	if err != nil {
		t.Fatalf("read initial model: %v", err)
	}

	labelsUpdate := stale
	labelsUpdate.Metadata.Labels = map[string]string{"team": "inference"}
	if _, err := backend.update(ctx, backendModelsUpdateRequest{
		Object: labelsUpdate, UpdateMask: "metadata.labels",
	}); err != nil {
		t.Fatalf("update labels: %v", err)
	}

	replicasUpdate := stale
	replicasUpdate.Spec.Replicas = modelsInt32Ptr(4)
	if _, err := backend.update(ctx, backendModelsUpdateRequest{
		Object: replicasUpdate, UpdateMask: "spec.replicas",
	}); err != nil {
		t.Fatalf("update replicas from stale snapshot: %v", err)
	}

	got, err := backend.get(ctx, "hub-id", model.ID)
	if err != nil {
		t.Fatalf("read updated model: %v", err)
	}
	if got.Metadata.Labels["team"] != "inference" {
		t.Fatalf("labels = %#v, stale replicas update lost concurrent labels", got.Metadata.Labels)
	}
	if got.Spec.Replicas == nil || *got.Spec.Replicas != 4 {
		t.Fatalf("replicas = %v, want 4", got.Spec.Replicas)
	}
}

func TestGitModelsBackendDeleteLegacyModelWithoutCatalogFiles(t *testing.T) {
	ctx := context.Background()
	id := "legacy-model"
	seed := map[string][]byte{
		modelDeploymentPath(id):              []byte("apiVersion: serving.kserve.io/v1beta1\nkind: LLMInferenceService\nmetadata:\n  annotations:\n    ai-grid/version: \"1\"\n    ai-grid/clusters: site-a\nspec:\n  model:\n    uri: hf://example/legacy\n  replicas: 1\n"),
		modelDeploymentKustomizationPath(id): []byte("resources:\n- deployment.yaml\n"),
		modelsGitIngressIndex:                []byte("resources:\n- ../models/legacy-model/catalog\n"),
		modelClusterIndex("site-a"):          []byte("resources:\n- ../../models/legacy-model/deployment\n"),
	}
	writer := gitops.NewMemoryWriter(seed)
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	if err := backend.delete(ctx, backendModelsDeleteRequest{ID: id}); err != nil {
		t.Fatalf("delete legacy model: %v", err)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head: %v", err)
	}
	for _, file := range []string{modelDeploymentPath(id), modelDeploymentKustomizationPath(id), modelCatalogPath(id), modelCatalogKustomizationPath(id)} {
		if _, err := head.Read(file); !errors.Is(err, gitops.ErrNotFound) {
			t.Errorf("read %s error = %v, want ErrNotFound", file, err)
		}
	}
	for _, index := range []string{modelsGitIngressIndex, modelClusterIndex("site-a")} {
		resources, err := readModelsKustomization(head, index)
		if err != nil {
			t.Fatalf("read index %s: %v", index, err)
		}
		if len(resources) != 0 {
			t.Errorf("index %s resources = %v, want empty", index, resources)
		}
	}
}

func TestGitModelsBackendRejectsSubscribedDelete(t *testing.T) {
	ctx := context.Background()
	seed := map[string][]byte{
		"catalog/subscriptions/team-a.yaml": []byte("apiVersion: maas.opendatahub.io/v1alpha1\nkind: MaaSSubscription\nmetadata:\n  name: team-a\n  namespace: models-as-a-service\nspec:\n  modelRefs:\n  - name: granite-3b\n    namespace: models-as-a-service\n"),
	}
	backend := newGitModelsBackend(gitops.NewMemoryWriter(seed), slog.New(slog.DiscardHandler))
	if _, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Delete", backendModelsDeleteRequest{ID: "granite-3b"}, nil)
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "team-a") {
		t.Fatalf("Delete error = %v, want FailedPrecondition naming subscription", err)
	}
}

func TestBackendModelUpdatePreservesFullModelSpec(t *testing.T) {
	current := backendModel{
		ID:       "granite-3b",
		Metadata: backendModelMetadata{Name: "granite-3b", Version: 3},
		Spec: backendModelSpec{
			Model: backendModelSource{URI: "hf://ibm-granite/granite-3b", Name: "served-granite"},
			Main: backendModelContainer{
				Image: "quay.io/example/model:latest",
				Env:   []backendModelEnv{{Name: "MODEL_MODE", Value: "optimized"}},
			},
			Router: &backendModelRouter{
				Scheduler:   true,
				GatewayRefs: []backendModelGateway{{Name: "custom-gateway", Namespace: "gateway-system", SectionName: "https"}},
			},
			BaseRefs: []string{"granite-serving-profile"},
			Runtime:  "vllm",
		},
	}
	model := publicv1.Model_builder{
		Id:       current.ID,
		Metadata: publicv1.Metadata_builder{Name: current.ID}.Build(),
		Spec: publicv1.ModelSpec_builder{
			Model:    publicv1.ModelSource_builder{Uri: current.Spec.Model.URI}.Build(),
			BaseRefs: current.Spec.BaseRefs,
			Runtime:  current.Spec.Runtime,
			Main: publicv1.ModelContainer_builder{
				Image: current.Spec.Main.Image,
				Env: []*publicv1.ModelEnvVar{publicv1.ModelEnvVar_builder{
					Name: current.Spec.Main.Env[0].Name, Value: current.Spec.Main.Env[0].Value,
				}.Build()},
			}.Build(),
			Placement: publicv1.ModelPlacement_builder{LabelSelector: publicv1.ModelLabelSelector_builder{
				MatchExpressions: []*publicv1.ModelLabelSelectorRequirement{publicv1.ModelLabelSelectorRequirement_builder{
					Key: "name", Operator: publicv1.ModelLabelSelectorOperator_MODEL_LABEL_SELECTOR_OPERATOR_IN, Values: []string{"site-a"},
				}.Build()},
			}.Build()}.Build(),
		}.Build(),
	}.Build()

	updated, err := backendModelForUpdate(model, current)
	if err != nil {
		t.Fatalf("convert model for update: %v", err)
	}
	if updated.Spec.Model.Name != current.Spec.Model.Name || updated.Spec.Main.Image != current.Spec.Main.Image {
		t.Fatalf("update lost model source or image fields: %#v", updated.Spec)
	}
	if len(updated.Spec.Main.Env) != 1 || updated.Spec.Main.Env[0] != current.Spec.Main.Env[0] {
		t.Fatalf("update lost container environment: %#v", updated.Spec.Main.Env)
	}
	if updated.Spec.Router == nil || !updated.Spec.Router.Scheduler || updated.Spec.Router.GatewayRefs[0] != current.Spec.Router.GatewayRefs[0] {
		t.Fatalf("update lost router configuration: %#v", updated.Spec.Router)
	}
	if updated.Spec.Runtime != current.Spec.Runtime || updated.Spec.BaseRefs[0] != current.Spec.BaseRefs[0] {
		t.Fatalf("update lost base_refs or runtime fields: %#v", updated.Spec)
	}
}

func TestRenderModelsPreservesSourceRouterAndAnnotations(t *testing.T) {
	model := testBackendModel("granite-3b")
	model.Metadata.Annotations = map[string]string{"example.com/owner": "platform"}
	model.Spec.Model.Name = "served-granite"
	model.Spec.Main.Image = "quay.io/example/model:latest"
	model.Spec.Main.Env = []backendModelEnv{{Name: "MODEL_MODE", Value: "optimized"}}
	model.Spec.Router = &backendModelRouter{
		Scheduler:   true,
		GatewayRefs: []backendModelGateway{{Name: "custom-gateway", Namespace: "gateway-system", SectionName: "https"}},
	}
	model.Metadata.Version = 1

	deployment, err := renderModelsDeployment(model, "ai-grid-internal-models", "redhat-ai-grid")
	if err != nil {
		t.Fatalf("render deployment: %v", err)
	}
	var llm map[string]any
	if err := yaml.Unmarshal(deployment, &llm); err != nil {
		t.Fatalf("parse deployment: %v", err)
	}
	spec, _ := llm["spec"].(map[string]any)
	modelSource, _ := spec["model"].(map[string]any)
	if modelSource["name"] != "served-granite" {
		t.Fatalf("LLMInferenceService model name = %v", modelSource["name"])
	}
	router, _ := spec["router"].(map[string]any)
	if _, found := router["scheduler"]; !found {
		t.Fatalf("LLMInferenceService router lost scheduler: %#v", router)
	}
	template, _ := spec["template"].(map[string]any)
	containers, _ := template["containers"].([]any)
	main, _ := containers[0].(map[string]any)
	if main["image"] != "quay.io/example/model:latest" {
		t.Fatalf("main image = %v", main["image"])
	}

	catalog, err := renderModelsCatalog(model, "models-as-a-service")
	if err != nil {
		t.Fatalf("render catalog: %v", err)
	}
	documents := strings.Split(string(catalog), "---\n")
	var external, modelRef map[string]any
	if err := yaml.Unmarshal([]byte(documents[0]), &external); err != nil {
		t.Fatalf("parse ExternalModel: %v", err)
	}
	if err := yaml.Unmarshal([]byte(documents[1]), &modelRef); err != nil {
		t.Fatalf("parse MaaSModelRef: %v", err)
	}
	externalSpec, _ := external["spec"].(map[string]any)
	providerRefs, _ := externalSpec["externalProviderRefs"].([]any)
	provider, _ := providerRefs[0].(map[string]any)
	if provider["targetModel"] != "served-granite" {
		t.Fatalf("ExternalModel targetModel = %v", provider["targetModel"])
	}
	metadata, _ := modelRef["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	if annotations["example.com/owner"] != "platform" {
		t.Fatalf("MaaSModelRef annotations = %#v", annotations)
	}
}

func testBackendModel(id string) backendModel {
	return backendModel{
		ID: id, Metadata: backendModelMetadata{Name: id},
		Spec: backendModelSpec{
			Model: backendModelSource{URI: "hf://ibm-granite/granite-3b"},
			Placement: backendModelPlacement{LabelSelector: &backendModelLabelSelector{
				MatchExpressions: []backendModelSelectorRequirement{{Key: "name", Operator: backendModelOperatorIn, Values: []string{"site-a"}}},
			}},
		},
	}
}

func modelsInt32Ptr(value int32) *int32 { return &value }

type staticWorkloadClustersLister struct {
	items []*privatev1.WorkloadCluster
}

func (l staticWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{Total: int32(len(l.items)), Items: l.items}.Build(), nil
}

func maasHubWorkloadClusterWithObservations(id string, observation *privatev1.CatalogApplicationsObservation) *privatev1.WorkloadCluster {
	status := privatev1.WorkloadClusterStatus_builder{}
	if observation != nil {
		status.CatalogApplications = observation
	}
	return privatev1.WorkloadCluster_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Name: id}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
		Status: status.Build(),
	}.Build()
}

func TestGitModelsBackendCreateSoftFailsWhenCatalogObservationsMissing(t *testing.T) {
	// Lab condition: a registered MaaS Hub whose WorkloadCluster status never
	// populates catalog_applications. The ownership check must be skipped, not
	// block the Git projection.
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	backend.catalogOwnershipSoftFail = true
	backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		maasHubWorkloadClusterWithObservations("hub-id", nil),
	}}
	if _, err := backend.create(context.Background(), "hub-id", testBackendModel("granite-3b")); err != nil {
		t.Fatalf("create with missing catalog observations: %v", err)
	}
}

func TestGitModelsBackendCreateBlocksMissingObservationsWhenSoftFailDisabled(t *testing.T) {
	// With AI_GRID_CATALOG_OWNERSHIP_SOFT_FAIL=0 (catalogOwnershipSoftFail
	// false), missing observations must block the create again: environments
	// that rely on collision detection cannot silently lose the check.
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	backend.catalogOwnershipSoftFail = false
	backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		maasHubWorkloadClusterWithObservations("hub-id", nil),
	}}
	_, err := backend.create(context.Background(), "hub-id", testBackendModel("granite-3b"))
	if err == nil {
		t.Fatal("create succeeded with missing observations while soft-fail is disabled, want Unavailable")
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("create error = %v, want Unavailable", err)
	}
}

func TestGitModelsBackendCreateFailsWhenWorkloadClusterListFails(t *testing.T) {
	// A real read failure (hub unreachable, permission error) must still block
	// the create: soft-fail applies only to missing catalog observations.
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	backend.workloadClusters = failingWorkloadClustersLister{err: context.DeadlineExceeded}
	_, err := backend.create(context.Background(), "hub-id", testBackendModel("granite-3b"))
	if err == nil {
		t.Fatal("create succeeded while hub status could not be read, want Unavailable")
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("create error = %v, want Unavailable", err)
	}
}

func TestGitModelsBackendCreateRejectsObjectsOwnedOutsideCatalog(t *testing.T) {
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	inference := backend.modelsNamespace
	observation := privatev1.CatalogApplicationsObservation_builder{
		ObservedAt: timestamppb.Now(),
		Applications: []*privatev1.CatalogApplicationObservation{privatev1.CatalogApplicationObservation_builder{
			Name: "tenant-operator", ApplicationSet: "tenant-operator", Cluster: "spoke-a",
			Resources: []*privatev1.CatalogResourceObservation{privatev1.CatalogResourceObservation_builder{
				Kind: "LLMInferenceService", Namespace: inference, Name: "granite-3b",
			}.Build()},
		}.Build()},
	}.Build()
	backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		maasHubWorkloadClusterWithObservations("hub-id", observation),
	}}
	_, err := backend.create(context.Background(), "hub-id", testBackendModel("granite-3b"))
	if err == nil {
		t.Fatal("create succeeded for objects an outside Application already delivers, want AlreadyExists")
	}
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("create error = %v, want AlreadyExists", err)
	}
	if _, err := backend.create(context.Background(), "hub-id", testBackendModel("merlinite-7b")); err != nil {
		t.Fatalf("create for a non-colliding model with live observations: %v", err)
	}
}
