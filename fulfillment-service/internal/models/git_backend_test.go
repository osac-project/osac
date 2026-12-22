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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/yaml"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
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

type backendModelStatusCase struct {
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
}

var _ = Describe("Models backend conversions", func() {
	DescribeTable("int32FromInt64",
		func(value int64, want int32, wantOK bool) {
			got, ok := int32FromInt64(value)
			Expect(got).To(Equal(want))
			Expect(ok).To(Equal(wantOK))
		},
		Entry("minimum", int64(-(1<<31)), int32(-1<<31), true),
		Entry("maximum", int64(1<<31-1), int32(1<<31-1), true),
		Entry("below minimum", int64(-(1<<31)-1), int32(0), false),
		Entry("above maximum", int64(1<<31), int32(0), false),
	)

	Describe("anyInt32Pointer", func() {
		DescribeTable("accepts valid values",
			func(value any, want int32) {
				got, ok := anyInt32Pointer(value)
				Expect(ok).To(BeTrue())
				Expect(got).ToNot(BeNil())
				Expect(*got).To(Equal(want))
			},
			Entry("int", int(2), int32(2)),
			Entry("int64", int64(3), int32(3)),
			Entry("integral float", float64(4), int32(4)),
		)

		DescribeTable("rejects invalid values",
			func(value any) {
				got, ok := anyInt32Pointer(value)
				Expect(ok).To(BeFalse())
				Expect(got).To(BeNil())
			},
			Entry("int64 above maximum", int64(1<<31)),
			Entry("int64 below minimum", int64(-(1<<31)-1)),
			Entry("fractional float", float64(1.5)),
			Entry("float above maximum", float64(1<<31)),
			Entry("string", "2"),
		)

		It("accepts nil as an absent value", func() {
			got, ok := anyInt32Pointer(nil)
			Expect(ok).To(BeTrue())
			Expect(got).To(BeNil())
		})
	})
})

var _ = Describe("Models backend status", func() {
	DescribeTable("applyBackendModelStatus",
		func(test backendModelStatusCase) {
			model := test.model
			if test.unplaced {
				model.Spec.Placement = backendModelPlacement{}
			}

			applyBackendModelStatus(&model, test.inference, test.refs, test.externals, test.ingressClusters)

			Expect(model.Status.Phase).To(Equal(test.wantPhase), "phase")
			Expect(model.Status.Reason).To(Equal(test.wantReason), "reason")
			Expect(model.Status.State).To(Equal(test.wantState), "state")
			Expect(model.Status.Deployment).To(Equal(test.wantDeployment), "deployment")
			Expect(model.Status.Maas).To(Equal(test.wantMaas), "MaaS state")
		},
		Entry("unplaced model", backendModelStatusCase{
			model:          testBackendModel("granite-3b"),
			unplaced:       true,
			wantPhase:      "MODEL_PHASE_PENDING",
			wantReason:     "Unplaced",
			wantState:      "MODEL_STATE_SAVED_TO_GIT",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_UNSPECIFIED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		}),
		Entry("no cluster has reported", backendModelStatusCase{
			model:          testBackendModel("granite-3b"),
			inference:      ObjectReports{},
			wantPhase:      "MODEL_PHASE_PENDING",
			wantReason:     "SavedToGit",
			wantState:      "MODEL_STATE_SAVED_TO_GIT",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_UNSPECIFIED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		}),
		Entry("ready and available", backendModelStatusCase{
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
		}),
		Entry("failed deployment", backendModelStatusCase{
			model: testBackendModel("granite-3b"),
			inference: ObjectReports{"site-a": {"granite-3b": {
				State: StateFailed, Sync: SyncFailed, Live: LiveFailed,
			}}},
			wantPhase:      "MODEL_PHASE_FAILED",
			wantReason:     "Failed",
			wantState:      "MODEL_STATE_FAILED",
			wantDeployment: "MODEL_DEPLOYMENT_STATE_FAILED",
			wantMaas:       "MODEL_MAAS_STATE_UNSPECIFIED",
		}),
		// The failed sync fails the rollout, but the previous deployment
		// is still live and healthy, so MaaS can keep serving it.
		Entry("failed sync fails the rollout but keeps the live deployment available", backendModelStatusCase{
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
		}),
		// MaaS failures fail the phase but leave the deployment and
		// rollout states, which exclude MaaS, alone.
		Entry("ingress failure keeps the starting deployment", backendModelStatusCase{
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
		}),
	)

	It("keeps syncing while the previous revision is healthy", func() {
		// A healthy previous revision does not make the latest desired revision
		// ready: live health is counted separately for MaaS availability.
		phase, state, reason, failed := backendModelReportedState(
			ObjectReport{Sync: SyncPending, Live: LiveReady}, "MODEL_DEPLOYMENT_STATE_RUNNING",
		)
		Expect(phase).To(Equal("MODEL_PHASE_PENDING"))
		Expect(state).To(Equal("MODEL_STATE_SYNCING"))
		Expect(reason).To(Equal("NotReady"))
		Expect(failed).To(BeFalse())
	})

	It("prioritizes ingress failures", func() {
		statusValue := &backendModelStatus{}
		refs := ObjectReports{"site-a": {"granite-3b": {
			State: StatePending, AwaitingSubscriptionAndBackend: true,
		}}}
		externals := ObjectReports{"site-a": {"granite-3b": {State: StateFailed}}}
		summary := collectBackendModelIngress(statusValue, "granite-3b", []string{"site-a"}, refs, externals)
		Expect(statusValue.Ingress).To(HaveLen(1))
		Expect(statusValue.Ingress[0].State).To(Equal("MODEL_MAAS_STATE_FAILED"))
		// Failed without awaiting state:
		Expect(summary.failed).To(BeTrue())
		Expect(summary.awaitingSubscriptionAndBackend).To(BeFalse())
	})

	It("reports the combined ingress waiting state", func() {
		statusValue := &backendModelStatus{}
		refs := ObjectReports{"site-a": {"granite-3b": {
			State: StatePending, AwaitingSubscriptionAndBackend: true,
		}}}
		externals := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}
		summary := collectBackendModelIngress(statusValue, "granite-3b", []string{"site-a"}, refs, externals)
		Expect(statusValue.Ingress).To(HaveLen(1))
		Expect(statusValue.Ingress[0].State).To(Equal("MODEL_MAAS_STATE_AWAITING_SUBSCRIPTION_AND_BACKEND"))
		setBackendModelMaaSStatus(statusValue, backendModelDeploymentSummary{}, summary, 1)
		Expect(statusValue.Maas).To(Equal("MODEL_MAAS_STATE_AWAITING_SUBSCRIPTION_AND_BACKEND"))
	})

	It("is partially ready before ingress publishes", func() {
		model := testBackendModel("granite-3b")
		model.Status.Placement = &backendPlacementStatus{SelectedClusters: []string{"site-a", "site-b"}}
		inference := ObjectReports{
			"site-a": {"granite-3b": {State: StateReady, Sync: SyncSynced, Live: LiveReady}},
			"site-b": {"granite-3b": {State: StateFailed, Sync: SyncFailed, Live: LiveFailed}},
		}
		refs := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}
		externals := ObjectReports{"site-a": {"granite-3b": {State: StatePending}}}

		applyBackendModelStatus(&model, inference, refs, externals, []string{"site-a"})

		Expect(model.Status.Phase).To(Equal("MODEL_PHASE_FAILED"))
		Expect(model.Status.Deployment).To(Equal("MODEL_DEPLOYMENT_STATE_FAILED"))
		Expect(model.Status.State).To(Equal("MODEL_STATE_PARTIALLY_READY"), "partially ready while MaaS is pending")
	})

	It("keeps the served name when merging an update", func() {
		current := testBackendModel("granite-3b")
		current.Metadata.Version = 1
		current.Spec.Model.Name = "served-granite"
		requested := testBackendModel("granite-3b")
		requested.Spec.Model.URI = "hf://ibm-granite/granite-3b-v2"

		merged, err := mergeBackendModelUpdate(current, requested, []string{"spec.model"})
		Expect(err).ToNot(HaveOccurred())
		// New URI with the served name kept:
		Expect(merged.Spec.Model.URI).To(Equal(requested.Spec.Model.URI))
		Expect(merged.Spec.Model.Name).To(Equal("served-granite"))
	})

	It("is partially available with a failed cluster", func() {
		model := testBackendModel("granite-3b")
		model.Status.Placement = &backendPlacementStatus{SelectedClusters: []string{"site-a", "site-b"}}
		inference := ObjectReports{
			"site-a": {"granite-3b": {State: StateReady, Sync: SyncSynced, Live: LiveReady}},
			"site-b": {"granite-3b": {State: StateFailed, Sync: SyncFailed, Live: LiveFailed, Message: "failed to sync"}},
		}
		refs := ObjectReports{"site-a": {"granite-3b": {State: StateReady}}}
		externals := ObjectReports{"site-a": {"granite-3b": {State: StateReady}}}

		applyBackendModelStatus(&model, inference, refs, externals, []string{"site-a"})

		Expect(model.Status.Phase).To(Equal("MODEL_PHASE_PARTIALLY_AVAILABLE"))
		Expect(model.Status.Reason).To(Equal("PartiallyAvailable"))
		Expect(model.Status.State).To(Equal("MODEL_STATE_PARTIALLY_READY"))
		Expect(model.Status.Deployment).To(Equal("MODEL_DEPLOYMENT_STATE_FAILED"))
		Expect(model.Status.Clusters).To(HaveLen(2), "failed cluster details")
		Expect(model.Status.Clusters[1].Cluster).To(Equal("site-b"))
		Expect(model.Status.Clusters[1].Phase).To(Equal("MODEL_PHASE_FAILED"))
		Expect(model.Status.Clusters[1].Message).To(Equal("failed to sync"))
		Expect(model.Status.Message).To(ContainSubstring("site-b: failed to sync"), "aggregate message")
	})
})

var _ = Describe("Git Models backend", func() {
	It("lists the catalog when status is unavailable", func(ctx SpecContext) {
		backend := newTestGitModelsBackend(gitops.NewMemoryWriter(nil))
		_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
		Expect(err).ToNot(HaveOccurred(), "create model")
		backend.workloadClusters = failingWorkloadClustersLister{err: context.DeadlineExceeded}

		var listed backendModelsListResponse
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed)
		Expect(err).ToNot(HaveOccurred(), "List returned error while hub is unreachable")
		// Git catalog model:
		Expect(listed.Total).To(BeEquivalentTo(1))
		Expect(listed.Items).To(HaveLen(1))
		Expect(listed.Items[0].ID).To(Equal("granite-3b"))
		Expect(listed.Items[0].Status.Reason).To(Equal("StatusUnavailable"))
		Expect(listed.Items[0].Status.Message).To(ContainSubstring("could not be read"))
	})

	It("supports create, list, get, update and delete", func(ctx SpecContext) {
		writer := gitops.NewMemoryWriter(nil)
		backend := newTestGitModelsBackend(writer)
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
		err := backend.call(ctx, "hub-id", "ai_grid.v1.Models/Create", backendModelRequest{Object: model}, &created)
		Expect(err).ToNot(HaveOccurred(), "Create")
		Expect(created.Object.Metadata.Version).To(BeEquivalentTo(1), "created version")
		Expect(created.Object.Metadata.Annotations).ToNot(HaveKey(modelsGitVersionAnnotation),
			"internal git version annotation leaked in the API response")

		var listed backendModelsListResponse
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed)
		Expect(err).ToNot(HaveOccurred(), "List")
		Expect(listed.Total).To(BeEquivalentTo(1))
		Expect(listed.Items).To(HaveLen(1))
		Expect(listed.Items[0].Spec.Model.URI).To(Equal(model.Spec.Model.URI))

		var current backendModelResponse
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/Get", map[string]string{"id": model.ID}, &current)
		Expect(err).ToNot(HaveOccurred(), "Get")
		Expect(current.Object.Spec.Main.Requests).To(HaveKeyWithValue("nvidia.com/gpu", "1"), "Get lost compute resources")

		updatedModel := current.Object
		updatedModel.Spec.Replicas = modelsInt32Ptr(2)
		var updated backendModelResponse
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/Update", backendModelsUpdateRequest{
			Object: updatedModel, UpdateMask: "spec.replicas", Lock: true,
		}, &updated)
		Expect(err).ToNot(HaveOccurred(), "Update")
		Expect(updated.Object.Metadata.Version).To(BeEquivalentTo(2))
		Expect(updated.Object.Spec.Replicas).To(HaveValue(BeEquivalentTo(2)))

		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/Delete", backendModelsDeleteRequest{ID: model.ID, ResourceVersion: 2}, nil)
		Expect(err).ToNot(HaveOccurred(), "Delete")
		listed = backendModelsListResponse{}
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/List", backendModelsListRequest{}, &listed)
		Expect(err).ToNot(HaveOccurred(), "List after delete")
		Expect(listed.Total).To(BeZero())
		Expect(listed.Items).To(BeEmpty())
	})

	DescribeTable("retries commit conflicts",
		func(ctx SpecContext, operation string) {
			writer := &conflictingModelsWriter{Writer: gitops.NewMemoryWriter(nil)}
			backend := newTestGitModelsBackend(writer)
			model := testBackendModel("granite-3b")
			if operation != "create" {
				var err error
				model, err = backend.create(ctx, "hub-id", model)
				Expect(err).ToNot(HaveOccurred(), "seed model")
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
			Expect(err).ToNot(HaveOccurred(), "%s after conflict", operation)
			Expect(writer.commits-before).To(Equal(2), "%s should make two commit attempts", operation)
		},
		Entry("create", "create"),
		Entry("update", "update"),
		Entry("delete", "delete"),
	)

	It("converts an exhausted conflict to Aborted", func(ctx SpecContext) {
		writer := &conflictingModelsWriter{
			Writer: gitops.NewMemoryWriter(nil), conflictsRemaining: gitops.ConflictAttempts,
		}
		backend := newTestGitModelsBackend(writer)
		_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
		Expect(status.Code(err)).To(Equal(codes.Aborted), "create error = %v", err)
		Expect(writer.commits).To(Equal(gitops.ConflictAttempts))
	})

	It("rejects a stale update", func(ctx SpecContext) {
		backend := newTestGitModelsBackend(gitops.NewMemoryWriter(nil))
		model := testBackendModel("granite-3b")
		_, err := backend.create(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "Create")
		model.Metadata.Version = 99
		model.Spec.Replicas = modelsInt32Ptr(2)
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/Update", backendModelsUpdateRequest{Object: model, Lock: true}, &backendModelResponse{})
		Expect(status.Code(err)).To(Equal(codes.Aborted), "Update error = %v", err)
	})

	It("merges a masked update against the current snapshot", func(ctx SpecContext) {
		writer := gitops.NewMemoryWriter(nil)
		backend := newTestGitModelsBackend(writer)
		model := testBackendModel("granite-3b")
		model.Metadata.Labels = map[string]string{"team": "platform"}
		model.Spec.Replicas = modelsInt32Ptr(1)
		_, err := backend.create(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "create model")
		stale, err := backend.get(ctx, "hub-id", model.ID)
		Expect(err).ToNot(HaveOccurred(), "read initial model")

		labelsUpdate := stale
		labelsUpdate.Metadata.Labels = map[string]string{"team": "inference"}
		_, err = backend.update(ctx, backendModelsUpdateRequest{
			Object: labelsUpdate, UpdateMask: "metadata.labels",
		})
		Expect(err).ToNot(HaveOccurred(), "update labels")

		replicasUpdate := stale
		replicasUpdate.Spec.Replicas = modelsInt32Ptr(4)
		_, err = backend.update(ctx, backendModelsUpdateRequest{
			Object: replicasUpdate, UpdateMask: "spec.replicas",
		})
		Expect(err).ToNot(HaveOccurred(), "update replicas from stale snapshot")

		got, err := backend.get(ctx, "hub-id", model.ID)
		Expect(err).ToNot(HaveOccurred(), "read updated model")
		Expect(got.Metadata.Labels).To(HaveKeyWithValue("team", "inference"), "stale replicas update lost concurrent labels")
		Expect(got.Spec.Replicas).To(HaveValue(BeEquivalentTo(4)))
	})

	It("deletes a legacy model without catalog files", func(ctx SpecContext) {
		id := "legacy-model"
		seed := map[string][]byte{
			modelDeploymentPath(id):              []byte("apiVersion: serving.kserve.io/v1beta1\nkind: LLMInferenceService\nmetadata:\n  annotations:\n    ai-grid/version: \"1\"\n    ai-grid/clusters: site-a\nspec:\n  model:\n    uri: hf://example/legacy\n  replicas: 1\n"),
			modelDeploymentKustomizationPath(id): []byte("resources:\n- deployment.yaml\n"),
			modelsGitIngressIndex:                []byte("resources:\n- ../models/legacy-model/catalog\n"),
			modelClusterIndex("site-a"):          []byte("resources:\n- ../../models/legacy-model/deployment\n"),
		}
		writer := gitops.NewMemoryWriter(seed)
		backend := newGitModelsBackend(writer, logger)
		Expect(backend.delete(ctx, backendModelsDeleteRequest{ID: id})).To(Succeed(), "delete legacy model")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read Git head")
		for _, file := range []string{modelDeploymentPath(id), modelDeploymentKustomizationPath(id), modelCatalogPath(id), modelCatalogKustomizationPath(id)} {
			_, err := head.Read(file)
			Expect(err).To(MatchError(gitops.ErrNotFound), "read %s", file)
		}
		for _, index := range []string{modelsGitIngressIndex, modelClusterIndex("site-a")} {
			resources, err := readModelsKustomization(head, index)
			Expect(err).ToNot(HaveOccurred(), "read index %s", index)
			Expect(resources).To(BeEmpty(), "index %s resources", index)
		}
	})

	It("rejects deleting a subscribed model", func(ctx SpecContext) {
		seed := map[string][]byte{
			"catalog/subscriptions/team-a.yaml": []byte("apiVersion: maas.opendatahub.io/v1alpha1\nkind: MaaSSubscription\nmetadata:\n  name: team-a\n  namespace: models-as-a-service\nspec:\n  modelRefs:\n  - name: granite-3b\n    namespace: models-as-a-service\n"),
		}
		backend := newTestGitModelsBackend(gitops.NewMemoryWriter(seed))
		_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
		Expect(err).ToNot(HaveOccurred(), "Create")
		err = backend.call(ctx, "hub-id", "ai_grid.v1.Models/Delete", backendModelsDeleteRequest{ID: "granite-3b"}, nil)
		// FailedPrecondition naming the subscription:
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition), "Delete error = %v", err)
		Expect(err).To(MatchError(ContainSubstring("team-a")))
	})

	It("preserves the full model spec on update", func() {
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
		Expect(err).ToNot(HaveOccurred(), "convert model for update")
		// Model source and image fields:
		Expect(updated.Spec.Model.Name).To(Equal(current.Spec.Model.Name))
		Expect(updated.Spec.Main.Image).To(Equal(current.Spec.Main.Image))
		// Container environment:
		Expect(updated.Spec.Main.Env).To(HaveLen(1))
		Expect(updated.Spec.Main.Env[0]).To(Equal(current.Spec.Main.Env[0]))
		// Router configuration:
		Expect(updated.Spec.Router).ToNot(BeNil())
		Expect(updated.Spec.Router.Scheduler).To(BeTrue())
		Expect(updated.Spec.Router.GatewayRefs[0]).To(Equal(current.Spec.Router.GatewayRefs[0]))
		// Base refs and runtime fields:
		Expect(updated.Spec.Runtime).To(Equal(current.Spec.Runtime))
		Expect(updated.Spec.BaseRefs[0]).To(Equal(current.Spec.BaseRefs[0]))
	})

	It("renders models preserving source, router and annotations", func() {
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
		Expect(err).ToNot(HaveOccurred(), "render deployment")
		var llm map[string]any
		Expect(yaml.Unmarshal(deployment, &llm)).To(Succeed(), "parse deployment")
		spec, _ := llm["spec"].(map[string]any)
		modelSource, _ := spec["model"].(map[string]any)
		Expect(modelSource["name"]).To(Equal("served-granite"), "LLMInferenceService model name")
		router, _ := spec["router"].(map[string]any)
		Expect(router).To(HaveKey("scheduler"), "LLMInferenceService router lost scheduler")
		template, _ := spec["template"].(map[string]any)
		containers, _ := template["containers"].([]any)
		main, _ := containers[0].(map[string]any)
		Expect(main["image"]).To(Equal("quay.io/example/model:latest"), "main image")

		catalog, err := renderModelsCatalog(model, "models-as-a-service")
		Expect(err).ToNot(HaveOccurred(), "render catalog")
		documents := strings.Split(string(catalog), "---\n")
		var external, modelRef map[string]any
		Expect(yaml.Unmarshal([]byte(documents[0]), &external)).To(Succeed(), "parse ExternalModel")
		Expect(yaml.Unmarshal([]byte(documents[1]), &modelRef)).To(Succeed(), "parse MaaSModelRef")
		externalSpec, _ := external["spec"].(map[string]any)
		providerRefs, _ := externalSpec["externalProviderRefs"].([]any)
		provider, _ := providerRefs[0].(map[string]any)
		Expect(provider["targetModel"]).To(Equal("served-granite"), "ExternalModel targetModel")
		metadata, _ := modelRef["metadata"].(map[string]any)
		annotations, _ := metadata["annotations"].(map[string]any)
		Expect(annotations["example.com/owner"]).To(Equal("platform"), "MaaSModelRef annotations")
	})

	Describe("catalog ownership checks on create", func() {
		It("fails closed when the WorkloadClusters client is not configured", func(ctx SpecContext) {
			writer := gitops.NewMemoryWriter(nil)
			backend := newGitModelsBackend(writer, logger)
			_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
			Expect(err).To(HaveOccurred(), "create succeeded without a WorkloadClusters client")
			Expect(status.Code(err)).To(Equal(codes.Unavailable), "create error = %v", err)

			head, err := writer.Head(ctx)
			Expect(err).ToNot(HaveOccurred(), "read Git head")
			_, err = head.Read(modelDeploymentPath("granite-3b"))
			Expect(err).To(MatchError(gitops.ErrNotFound), "model projection was written without an ownership check")
		})

		It("soft-fails when catalog observations are missing", func(ctx SpecContext) {
			// Lab condition: a registered MaaS Hub whose WorkloadCluster status never
			// populates catalog_applications. The ownership check must be skipped, not
			// block the Git projection.
			backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), logger)
			backend.catalogOwnershipSoftFail = true
			backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
				maasHubWorkloadClusterWithObservations("hub-id", nil),
			}}
			_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
			Expect(err).ToNot(HaveOccurred(), "create with missing catalog observations")
		})

		It("blocks missing observations by default", func(ctx SpecContext) {
			// Without AI_GRID_CATALOG_OWNERSHIP_SOFT_FAIL, missing observations must
			// block the create: a new model must not overwrite objects that another
			// Argo CD Application owns.
			GinkgoT().Setenv("AI_GRID_CATALOG_OWNERSHIP_SOFT_FAIL", "")
			backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), logger)
			backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
				maasHubWorkloadClusterWithObservations("hub-id", nil),
			}}
			_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
			Expect(err).To(HaveOccurred(), "create succeeded with missing observations while soft-fail is disabled")
			Expect(status.Code(err)).To(Equal(codes.Unavailable), "create error = %v", err)
		})

		It("fails when the WorkloadCluster list fails", func(ctx SpecContext) {
			// A real read failure (hub unreachable, permission error) must still block
			// the create: soft-fail applies only to missing catalog observations.
			backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), logger)
			backend.workloadClusters = failingWorkloadClustersLister{err: context.DeadlineExceeded}
			_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
			Expect(err).To(HaveOccurred(), "create succeeded while hub status could not be read")
			Expect(status.Code(err)).To(Equal(codes.Unavailable), "create error = %v", err)
		})

		It("rejects objects owned outside the catalog", func(ctx SpecContext) {
			backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), logger)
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
			_, err := backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
			Expect(err).To(HaveOccurred(), "create succeeded for objects an outside Application already delivers")
			Expect(status.Code(err)).To(Equal(codes.AlreadyExists), "create error = %v", err)
			_, err = backend.create(ctx, "hub-id", testBackendModel("merlinite-7b"))
			Expect(err).ToNot(HaveOccurred(), "create for a non-colliding model with live observations")
		})
	})
})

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

func newTestGitModelsBackend(writer gitops.Writer) *gitModelsBackend {
	backend := newGitModelsBackend(writer, logger)
	observation := privatev1.CatalogApplicationsObservation_builder{
		ObservedAt: timestamppb.Now(),
	}.Build()
	backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		maasHubWorkloadClusterWithObservations("hub-id", observation),
	}}
	return backend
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
