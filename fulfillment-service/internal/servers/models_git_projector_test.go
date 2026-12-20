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

package servers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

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

func TestModelsGitProjectorDeletesProjectionMissingFromCachedHead(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	stale, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read cached head: %v", err)
	}
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	if _, err := backend.create(ctx, "", testBackendModel("granite-3b")); err != nil {
		t.Fatalf("seed model projection: %v", err)
	}
	projector, err := NewModelsGitProjector(&staleHeadWriter{Writer: writer, stale: stale}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	model := privatev1.Model_builder{
		Id: "granite-3b", Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
	}.Build()
	model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("delete projection missing from cached head: %v", err)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head after deletion: %v", err)
	}
	if _, err := head.Read(modelDeploymentPath(model.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("deployment read error = %v, want ErrNotFound", err)
	}
	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("repeat deletion after confirmed absence: %v", err)
	}
}

func TestModelsGitProjectorCompletesCleanupWhenDeploymentFileIsAlreadyMissing(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	backend := newGitModelsBackend(writer, slog.New(slog.DiscardHandler))
	if _, err := backend.create(ctx, "", testBackendModel("granite-3b")); err != nil {
		t.Fatalf("seed model projection: %v", err)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head: %v", err)
	}
	if _, err := writer.Commit(ctx, head.Revision(), gitops.Change{
		Delete: []string{modelDeploymentPath("granite-3b")}, Message: "remove deployment file",
	}); err != nil {
		t.Fatalf("remove deployment file: %v", err)
	}
	projector, err := NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	publicModel, err := testBackendModel("granite-3b").toOSAC()
	if err != nil {
		t.Fatalf("convert desired model: %v", err)
	}
	mapper, err := NewGenericMapper[*publicv1.Model, *privatev1.Model]().SetLogger(slog.New(slog.DiscardHandler)).SetStrict(false).Build()
	if err != nil {
		t.Fatalf("create mapper: %v", err)
	}
	model := &privatev1.Model{}
	if err := mapper.Copy(ctx, publicModel, model); err != nil {
		t.Fatalf("map model: %v", err)
	}
	model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("complete Git cleanup: %v", err)
	}
	head, err = writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head after cleanup: %v", err)
	}
	for _, file := range []string{
		modelDeploymentPath("granite-3b"), modelDeploymentKustomizationPath("granite-3b"),
		modelCatalogPath("granite-3b"), modelCatalogKustomizationPath("granite-3b"),
	} {
		if _, err := head.Read(file); !errors.Is(err, gitops.ErrNotFound) {
			t.Errorf("read %s error = %v, want ErrNotFound", file, err)
		}
	}
	catalogModels, err := readModelCatalogIndex(head)
	if err != nil {
		t.Fatalf("read model catalog index: %v", err)
	}
	if slices.Contains(catalogModels, "granite-3b") {
		t.Fatalf("catalog index still contains model: %v", catalogModels)
	}
	for _, index := range []string{modelsGitIngressIndex, modelClusterIndex("site-a")} {
		resources, err := readModelsKustomization(head, index)
		if err != nil {
			t.Fatalf("read index %s: %v", index, err)
		}
		resource := modelIngressResource("granite-3b")
		if index == modelClusterIndex("site-a") {
			resource = modelClusterResource("granite-3b")
		}
		if slices.Contains(resources, resource) {
			t.Errorf("index %s still contains resource %q", index, resource)
		}
	}
}

func TestModelsGitProjectorAppliesDesiredStateIdempotentlyAndDeletes(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	projector, err := NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	mapper, err := NewGenericMapper[*publicv1.Model, *privatev1.Model]().SetLogger(slog.New(slog.DiscardHandler)).SetStrict(false).Build()
	if err != nil {
		t.Fatalf("create mapper: %v", err)
	}
	model := &privatev1.Model{}
	initialModel, err := testBackendModel("granite-3b").toOSAC()
	if err != nil {
		t.Fatalf("convert initial model: %v", err)
	}
	if err := mapper.Copy(ctx, initialModel, model); err != nil {
		t.Fatalf("map model: %v", err)
	}

	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("create Git projection: %v", err)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read first head: %v", err)
	}
	firstRevision := head.Revision()
	if _, err := head.Read(modelDeploymentPath(model.GetId())); err != nil {
		t.Fatalf("read projected deployment: %v", err)
	}
	publicModel := &publicv1.Model{}
	if err := projector.outMapper.Copy(ctx, model, publicModel); err != nil {
		t.Fatalf("map stored model: %v", err)
	}
	current, err := projector.backend.get(ctx, "", model.GetId())
	if err != nil {
		t.Fatalf("read projected model: %v", err)
	}
	want, err := backendModelForUpdate(publicModel, current)
	if err != nil {
		t.Fatalf("convert model for update: %v", err)
	}
	if !projector.backend.sameModelProjection(current, want) {
		currentModel, currentErr := current.toOSAC()
		wantModel, wantErr := want.toOSAC()
		if currentErr != nil || wantErr != nil {
			t.Fatalf("convert projected models for diagnostic: current=%v desired=%v", currentErr, wantErr)
		}
		t.Fatalf("projection differs after create:\ncurrent public spec: %v\nwanted public spec: %v\ncurrent labels: %#v\nwanted labels: %#v\ncurrent annotations: %#v\nwanted annotations: %#v", currentModel.GetSpec(), wantModel.GetSpec(), current.Metadata.Labels, want.Metadata.Labels, current.Metadata.Annotations, want.Metadata.Annotations)
	}

	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("reconcile unchanged model: %v", err)
	}
	head, err = writer.Head(ctx)
	if err != nil {
		t.Fatalf("read second head: %v", err)
	}
	if got := head.Revision(); got != firstRevision {
		t.Fatalf("unchanged model created Git revision %q; want %q", got, firstRevision)
	}

	model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("delete Git projection: %v", err)
	}
	head, err = writer.Head(ctx)
	if err != nil {
		t.Fatalf("read final head: %v", err)
	}
	if _, err := head.Read(modelDeploymentPath(model.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("deployment read error = %v, want %v", err, gitops.ErrNotFound)
	}
}

func TestSameModelProjectionComparesRenderedDefaultsAndReservedLabels(t *testing.T) {
	backend := newGitModelsBackend(gitops.NewMemoryWriter(nil), slog.New(slog.DiscardHandler))
	current := testBackendModel("granite-3b")
	desired := testBackendModel("granite-3b")
	current.Spec.Scaling = &backendModelScaling{MinReplicas: 1, MaxReplicas: 4}
	desired.Spec.Scaling = &backendModelScaling{MaxReplicas: 4}
	desired.Spec.Rollout = &backendModelRollout{}
	desired.Metadata.Labels = map[string]string{
		modelsGitLabel: "user-value", modelsGitManagedByLabel: "user-value",
	}
	if !backend.sameModelProjection(current, desired) {
		t.Fatal("same effective projection was treated as a change")
	}
}
