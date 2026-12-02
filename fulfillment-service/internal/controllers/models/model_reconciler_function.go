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
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	aiGridHubLabel     = "ai-grid"
	modelRetryInterval = 30 * time.Second
)

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	projector  *servers.ModelsGitProjector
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

func (b *FunctionBuilder) SetProjector(value *servers.ModelsGitProjector) *FunctionBuilder {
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
		logger:       b.logger,
		modelsClient: privatev1.NewModelsClient(b.connection),
		hubsClient:   privatev1.NewHubsClient(b.connection),
		projector:    b.projector,
	}, nil
}

type function struct {
	logger       *slog.Logger
	modelsClient privatev1.ModelsClient
	hubsClient   privatev1.HubsClient
	projector    *servers.ModelsGitProjector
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

	// Project desired state to Git even while the AI Grid Hub is unavailable.
	// Hub access is only needed to observe rollout status; it must not prevent
	// the database-backed intent from reaching the GitOps repository.
	hubID, err := f.aiGridHubID(ctx)
	if err != nil {
		f.logger.WarnContext(ctx, "cannot resolve AI Grid Hub for Model status; continuing Git projection", "error", err)
		hubID = ""
	}
	statusValue, err := f.projector.Reconcile(ctx, hubID, model)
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
	if !slices.Contains(metadata.GetFinalizers(), servers.ModelGitFinalizer) {
		return nil
	}
	updated := proto.Clone(model).(*privatev1.Model)
	finalizers := slices.DeleteFunc(slices.Clone(metadata.GetFinalizers()), func(value string) bool {
		return value == servers.ModelGitFinalizer
	})
	updated.GetMetadata().SetFinalizers(finalizers)
	_, err := f.modelsClient.Update(ctx, privatev1.ModelsUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
		Lock:       true,
	}.Build())
	return err
}

func (f *function) aiGridHubID(ctx context.Context) (string, error) {
	const pageSize int32 = 100
	var matches []*privatev1.Hub
	for offset := int32(0); ; offset += pageSize {
		response, err := f.hubsClient.List(ctx, privatev1.HubsListRequest_builder{
			Offset: proto.Int32(offset), Limit: proto.Int32(pageSize),
		}.Build())
		if err != nil {
			return "", err
		}
		for _, hub := range response.GetItems() {
			if hub.GetMetadata().GetLabels()[aiGridHubLabel] == "true" {
				matches = append(matches, hub)
			}
		}
		if len(response.GetItems()) < int(pageSize) || offset+pageSize >= response.GetTotal() {
			break
		}
	}
	if len(matches) != 1 {
		return "", status.Errorf(codes.FailedPrecondition, "model reconciliation requires exactly one AI Grid Hub; found %d", len(matches))
	}
	return matches[0].GetId(), nil
}
