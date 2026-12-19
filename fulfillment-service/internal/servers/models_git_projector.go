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
	"maps"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// ModelGitFinalizer keeps a deleted model in PostgreSQL until its GitOps
// projection has been removed.
const ModelGitFinalizer = "maas.osac.io/model-git"

// ModelsGitProjector applies stored model intent to the AI Grid catalog and
// reads its rollout status for persistence back through the private API.
type ModelsGitProjector struct {
	backend      *gitModelsBackend
	outMapper    *GenericMapper[*privatev1.Model, *publicv1.Model]
	statusMapper *GenericMapper[*publicv1.ModelStatus, *privatev1.ModelStatus]
}

func NewModelsGitProjector(writer gitops.Writer, logger *slog.Logger) (*ModelsGitProjector, error) {
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	outMapper, err := NewGenericMapper[*privatev1.Model, *publicv1.Model]().
		SetLogger(logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	statusMapper, err := NewGenericMapper[*publicv1.ModelStatus, *privatev1.ModelStatus]().
		SetLogger(logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	return &ModelsGitProjector{
		backend:      newGitModelsBackend(writer, logger),
		outMapper:    outMapper,
		statusMapper: statusMapper,
	}, nil
}

func (p *ModelsGitProjector) SetWorkloadClustersClient(client privatev1.WorkloadClustersClient) *ModelsGitProjector {
	if client == nil {
		p.backend.workloadClusters = nil
	} else {
		p.backend.workloadClusters = workloadClustersClientLister{client: client}
	}
	return p
}

// Reconcile applies one database-backed model to Git. A model with a deletion
// timestamp is removed from the catalog; other models are created or updated
// only when their projected desired state differs.
func (p *ModelsGitProjector) Reconcile(ctx context.Context, maasHubID string, model *privatev1.Model) (*privatev1.ModelStatus, error) {
	if model == nil || model.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "model and model.id are required")
	}
	if model.GetMetadata().GetDeletionTimestamp() != nil {
		return nil, p.delete(ctx, model.GetId())
	}

	publicModel := &publicv1.Model{}
	if err := p.outMapper.Copy(ctx, model, publicModel); err != nil {
		return nil, status.Errorf(codes.Internal, "map stored Model for Git projection: %v", err)
	}
	desired, err := backendModelFromOSAC(publicModel)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "convert stored Model for Git projection: %v", err)
	}

	current, err := p.backend.get(ctx, maasHubID, model.GetId())
	if status.Code(err) == codes.NotFound {
		_, err = p.backend.create(ctx, maasHubID, desired)
	} else if err == nil {
		updated, convertErr := backendModelForUpdate(publicModel, current)
		if convertErr != nil {
			return nil, status.Errorf(codes.Internal, "convert stored Model update for Git projection: %v", convertErr)
		}
		if !sameModelProjection(current, updated) {
			_, err = p.backend.update(ctx, backendModelsUpdateRequest{Object: updated})
		}
	}
	if err != nil {
		return nil, err
	}

	// Read the Argo CD and hub observations after the Git projection is in
	// place, then return them to the caller for a private status update.
	current, err = p.backend.get(ctx, maasHubID, model.GetId())
	if err != nil {
		return nil, err
	}
	observedModel, err := current.toOSAC()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "convert observed Model status: %v", err)
	}
	observed := observedModel.GetStatus()
	privateStatus := &privatev1.ModelStatus{}
	if err := p.statusMapper.Copy(ctx, observed, privateStatus); err != nil {
		return nil, status.Errorf(codes.Internal, "map observed Model status: %v", err)
	}
	return privateStatus, nil
}

func (p *ModelsGitProjector) delete(ctx context.Context, id string) error {
	head, err := p.backend.writer.Head(ctx)
	if err != nil {
		return modelsGitError("delete", id, err)
	}
	if _, err := head.Read(modelDeploymentPath(id)); errors.Is(err, gitops.ErrNotFound) {
		head, err = p.backend.writer.FreshHead(ctx)
		if err != nil {
			return modelsGitError("delete", id, err)
		}
		if _, err := head.Read(modelDeploymentPath(id)); errors.Is(err, gitops.ErrNotFound) {
			return nil
		} else if err != nil {
			return modelsGitError("delete", id, err)
		}
	} else if err != nil {
		return modelsGitError("delete", id, err)
	}
	if err := p.backend.delete(ctx, backendModelsDeleteRequest{ID: id}); status.Code(err) == codes.NotFound {
		return nil
	} else {
		return err
	}
}

func sameModelProjection(current, desired backendModel) bool {
	currentModel, currentErr := current.toOSAC()
	desiredModel, desiredErr := desired.toOSAC()
	if currentErr != nil || desiredErr != nil {
		return false
	}
	currentClusters := backendModelSelectedClusters(current)
	desiredClusters := backendModelSelectedClusters(desired)
	currentSpec := proto.Clone(currentModel.GetSpec()).(*publicv1.ModelSpec)
	desiredSpec := proto.Clone(desiredModel.GetSpec()).(*publicv1.ModelSpec)
	currentSpec.SetPlacement(nil)
	desiredSpec.SetPlacement(nil)
	canonicalizeModelProjectionSpec(currentSpec)
	canonicalizeModelProjectionSpec(desiredSpec)
	return proto.Equal(currentSpec, desiredSpec) && slices.Equal(currentClusters, desiredClusters) &&
		maps.Equal(current.Metadata.Labels, desired.Metadata.Labels) &&
		maps.Equal(current.Metadata.Annotations, desired.Metadata.Annotations)
}

func canonicalizeModelProjectionSpec(spec *publicv1.ModelSpec) {
	if scaling := spec.GetScaling(); scaling != nil && scaling.GetMinReplicas() <= 0 {
		scaling.SetMinReplicas(1)
	}
	// Rollout is accepted only for the default All strategy and isn't
	// rendered into the catalog, so either representation projects identically.
	spec.SetRollout(nil)
	router := spec.GetRouter()
	if router == nil {
		router = &publicv1.ModelRouter{}
		spec.SetRouter(router)
	}
	if !router.GetManagedRoute() && !router.GetScheduler() && len(router.GetGatewayRefs()) == 0 {
		router.SetManagedRoute(true)
	}
	if len(router.GetGatewayRefs()) == 0 {
		router.SetGatewayRefs([]*publicv1.ModelGatewayRef{
			publicv1.ModelGatewayRef_builder{Name: "openshift-ai-inference", Namespace: "openshift-ingress"}.Build(),
		})
	}
}
