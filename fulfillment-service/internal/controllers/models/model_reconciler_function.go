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

// Package models reconciles database-backed Models into the AI Grid GitOps
// catalog and stores rollout feedback through the private Models API.
package models

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	modelRetryInterval = 30 * time.Second
)

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	projector  *modelcatalog.ModelsGitProjector
}

func NewFunction() *FunctionBuilder { return &FunctionBuilder{} }

func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

func (b *FunctionBuilder) SetProjector(value *modelcatalog.ModelsGitProjector) *FunctionBuilder {
	b.projector = value
	return b
}

func (b *FunctionBuilder) Build() (*function, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.connection == nil {
		return nil, errors.New("connection is mandatory")
	}
	if b.projector == nil {
		return nil, errors.New("models Git projector is mandatory")
	}
	return &function{
		logger:                 b.logger,
		modelsClient:           privatev1.NewModelsClient(b.connection),
		workloadClustersClient: privatev1.NewWorkloadClustersClient(b.connection),
		projector:              b.projector,
	}, nil
}

type function struct {
	logger                 *slog.Logger
	modelsClient           privatev1.ModelsClient
	workloadClustersClient privatev1.WorkloadClustersClient
	projector              *modelcatalog.ModelsGitProjector
}

func (f *function) Run(ctx context.Context, model *privatev1.Model) error {
	if model == nil || model.GetId() == "" {
		return status.Error(codes.InvalidArgument, "model and model.id are required")
	}
	if model.GetMetadata().GetDeletionTimestamp() != nil {
		if err := f.projectorDelete(ctx, model); err != nil {
			return controllers.RequeueAtInterval(err, modelRetryInterval)
		}
		if err := f.removeGitFinalizer(ctx, model); err != nil {
			return controllers.RequeueAtInterval(err, modelRetryInterval)
		}
		return nil
	}

	// Updates and deletes reach Git even while the MaaS Hub is unavailable;
	// hub access is only needed to observe their rollout status. Creates
	// still need the hub for the catalog ownership check, so they fail and
	// are retried until the hub can be resolved.
	maasHubID, err := modelcatalog.RegisteredMaaSHubID(ctx, f.workloadClustersClient)
	if err != nil {
		f.logger.WarnContext(ctx, "cannot resolve registered MaaS Hub for Model status; continuing Git projection", "error", err)
		maasHubID = ""
	}
	statusValue, err := f.projector.Reconcile(ctx, maasHubID, model)
	if err != nil {
		return controllers.RequeueAtInterval(err, modelRetryInterval)
	}
	if proto.Equal(model.GetStatus(), statusValue) {
		return nil
	}
	updated := proto.Clone(model).(*privatev1.Model)
	updated.SetStatus(statusValue)
	_, err = f.modelsClient.Update(ctx, privatev1.ModelsUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
		Lock:       true,
	}.Build())
	if err != nil {
		return controllers.RequeueAtInterval(fmt.Errorf("persist observed Model status: %w", err), modelRetryInterval)
	}
	return nil
}

func (f *function) projectorDelete(ctx context.Context, model *privatev1.Model) error {
	_, err := f.projector.Reconcile(ctx, "", model)
	return err
}

func (f *function) removeGitFinalizer(ctx context.Context, model *privatev1.Model) error {
	metadata := model.GetMetadata()
	if !slices.Contains(metadata.GetFinalizers(), modelcatalog.ModelGitFinalizer) {
		return nil
	}
	updated := proto.Clone(model).(*privatev1.Model)
	finalizers := slices.DeleteFunc(slices.Clone(metadata.GetFinalizers()), func(value string) bool {
		return value == modelcatalog.ModelGitFinalizer
	})
	updated.GetMetadata().SetFinalizers(finalizers)
	_, err := f.modelsClient.Update(ctx, privatev1.ModelsUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
		Lock:       true,
	}.Build())
	return err
}
