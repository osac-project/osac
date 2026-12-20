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
	"bytes"
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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
		return nil, p.delete(ctx, model)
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
		if !p.backend.sameModelProjection(current, updated) {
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

func (p *ModelsGitProjector) delete(ctx context.Context, model *privatev1.Model) error {
	publicModel := &publicv1.Model{}
	if err := p.outMapper.Copy(ctx, model, publicModel); err != nil {
		return status.Errorf(codes.Internal, "map deleting Model for Git cleanup: %v", err)
	}
	desired, err := backendModelFromOSAC(publicModel)
	if err != nil {
		return status.Errorf(codes.Internal, "convert deleting Model for Git cleanup: %v", err)
	}
	return p.backend.delete(ctx, backendModelsDeleteRequest{ID: model.GetId(), Clusters: backendModelSelectedClusters(desired)})
}

func (b *gitModelsBackend) sameModelProjection(current, desired backendModel) bool {
	// Compare what the renderer will write, so omitted and explicit defaults
	// produce the same result and reserved system labels do not cause loops.
	current.Metadata.Version = 1
	desired.Metadata.Version = 1
	currentDeployment, err := renderModelsDeployment(current, b.modelsNamespace, b.gridNamespace)
	if err != nil {
		return false
	}
	desiredDeployment, err := renderModelsDeployment(desired, b.modelsNamespace, b.gridNamespace)
	if err != nil {
		return false
	}
	currentCatalog, err := renderModelsCatalog(current, b.subscriptionNamespace)
	if err != nil {
		return false
	}
	desiredCatalog, err := renderModelsCatalog(desired, b.subscriptionNamespace)
	if err != nil {
		return false
	}
	return bytes.Equal(currentDeployment, desiredDeployment) && bytes.Equal(currentCatalog, desiredCatalog)
}
