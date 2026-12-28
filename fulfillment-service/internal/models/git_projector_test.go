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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type staleHeadWriter struct {
	gitops.Writer
	stale gitops.Snapshot
}

func (w *staleHeadWriter) Head(context.Context) (gitops.Snapshot, error) {
	return w.stale, nil
}

var _ = Describe("Models Git projector", func() {
	It("deletes a projection missing from the cached head", func(ctx SpecContext) {
		writer := gitops.NewMemoryWriter(nil)
		stale, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read cached head")
		backend := newTestGitModelsBackend(writer)
		_, err = backend.create(ctx, "hub-id", testBackendModel("granite-3b"))
		Expect(err).ToNot(HaveOccurred(), "seed model projection")
		projector, err := NewModelsGitProjector(&staleHeadWriter{Writer: writer, stale: stale}, logger)
		Expect(err).ToNot(HaveOccurred(), "create projector")
		model := privatev1.Model_builder{
			Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
		}.Build()
		model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		_, err = projector.Reconcile(ctx, "", model)
		Expect(err).ToNot(HaveOccurred(), "delete projection missing from cached head")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read Git head after deletion")
		_, err = head.Read(modelDeploymentPath(model.GetId()))
		Expect(err).To(MatchError(gitops.ErrNotFound))
		_, err = projector.Reconcile(ctx, "", model)
		Expect(err).ToNot(HaveOccurred(), "repeat deletion after confirmed absence")
	})

	It("projects model objects into the configured subscription namespace", func(ctx SpecContext) {
		writer := gitops.NewMemoryWriter(nil)
		projector, err := NewModelsGitProjector(writer, logger)
		Expect(err).ToNot(HaveOccurred(), "create projector")
		projector.SetSubscriptionNamespace("custom-maas")
		projector.backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
			maasHubWorkloadClusterWithObservations("hub-id", privatev1.CatalogApplicationsObservation_builder{
				ObservedAt: timestamppb.Now(),
			}.Build()),
		}}
		model := &privatev1.Model{}
		initialModel, err := testBackendModel("granite-3b").toOSAC()
		Expect(err).ToNot(HaveOccurred(), "convert initial model")
		Expect(copyProtoMessage(initialModel, model)).To(Succeed(), "map model")

		_, err = projector.Reconcile(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "create Git projection")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read head")
		data, err := head.Read(modelCatalogPath(model.GetId()))
		Expect(err).ToNot(HaveOccurred(), "read projected catalog objects")
		Expect(string(data)).To(ContainSubstring("namespace: custom-maas"))
		Expect(string(data)).ToNot(ContainSubstring("namespace: " + DefaultSubscriptionNamespace))
	})

	It("applies desired state idempotently and deletes", func(ctx SpecContext) {
		writer := gitops.NewMemoryWriter(nil)
		projector, err := NewModelsGitProjector(writer, logger)
		Expect(err).ToNot(HaveOccurred(), "create projector")
		projector.backend.workloadClusters = staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
			maasHubWorkloadClusterWithObservations("hub-id", privatev1.CatalogApplicationsObservation_builder{
				ObservedAt: timestamppb.Now(),
			}.Build()),
		}}
		model := &privatev1.Model{}
		initialModel, err := testBackendModel("granite-3b").toOSAC()
		Expect(err).ToNot(HaveOccurred(), "convert initial model")
		Expect(copyProtoMessage(initialModel, model)).To(Succeed(), "map model")

		_, err = projector.Reconcile(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "create Git projection")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read first head")
		firstRevision := head.Revision()
		_, err = head.Read(modelDeploymentPath(model.GetId()))
		Expect(err).ToNot(HaveOccurred(), "read projected deployment")
		publicModel := &publicv1.Model{}
		Expect(copyProtoMessage(model, publicModel)).To(Succeed(), "map stored model")
		current, err := projector.backend.get(ctx, "hub-id", model.GetId())
		Expect(err).ToNot(HaveOccurred(), "read projected model")
		want, err := backendModelForUpdate(publicModel, current)
		Expect(err).ToNot(HaveOccurred(), "convert model for update")
		if !sameModelProjection(current, want) {
			currentModel, currentErr := current.toOSAC()
			wantModel, wantErr := want.toOSAC()
			Expect(currentErr).ToNot(HaveOccurred(), "convert current projected model for diagnostic")
			Expect(wantErr).ToNot(HaveOccurred(), "convert desired projected model for diagnostic")
			Fail(fmt.Sprintf("projection differs after create:\ncurrent public spec: %v\nwanted public spec: %v\ncurrent labels: %#v\nwanted labels: %#v\ncurrent annotations: %#v\nwanted annotations: %#v", currentModel.GetSpec(), wantModel.GetSpec(), current.Metadata.Labels, want.Metadata.Labels, current.Metadata.Annotations, want.Metadata.Annotations))
		}

		_, err = projector.Reconcile(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "reconcile unchanged model")
		head, err = writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read second head")
		Expect(head.Revision()).To(Equal(firstRevision), "unchanged model created a Git revision")

		model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		_, err = projector.Reconcile(ctx, "hub-id", model)
		Expect(err).ToNot(HaveOccurred(), "delete Git projection")
		head, err = writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "read final head")
		_, err = head.Read(modelDeploymentPath(model.GetId()))
		Expect(err).To(MatchError(gitops.ErrNotFound))
	})
})
