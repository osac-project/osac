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
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type modelAPIStub struct {
	privatev1.UnimplementedModelsServer
	updates []*privatev1.ModelsUpdateRequest
}

func (s *modelAPIStub) Update(_ context.Context, request *privatev1.ModelsUpdateRequest) (*privatev1.ModelsUpdateResponse, error) {
	s.updates = append(s.updates, proto.Clone(request).(*privatev1.ModelsUpdateRequest))
	return privatev1.ModelsUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
}

type workloadClustersAPIStub struct {
	privatev1.UnimplementedWorkloadClustersServer
}

func (workloadClustersAPIStub) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{}.Build(), nil
}

func TestRunProjectsModelWhileMaaSHubIsUnavailable(t *testing.T) {
	ctx := context.Background()
	api := &modelAPIStub{}
	connection := newModelReconcilerConnection(t, api, workloadClustersAPIStub{})
	writer := gitops.NewMemoryWriter(nil)
	projector, err := modelcatalog.NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	function, err := NewFunction().
		SetLogger(slog.New(slog.DiscardHandler)).
		SetConnection(connection).
		SetProjector(projector).
		Build()
	if err != nil {
		t.Fatalf("create reconciler function: %v", err)
	}

	if err := function.Run(ctx, testReconcileModel()); err != nil {
		t.Fatalf("reconcile model without a registered MAAS_HUB WorkloadCluster: %v", err)
	}

	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head: %v", err)
	}
	index, err := head.Read("catalog/models/index.yaml")
	if err != nil {
		t.Fatalf("read model catalog index: %v", err)
	}
	if !strings.Contains(string(index), "granite-3b") {
		t.Fatalf("model catalog index %q does not contain granite-3b", index)
	}
	if len(api.updates) != 1 {
		t.Fatalf("status updates = %d, want 1", len(api.updates))
	}
	if got := api.updates[0].GetUpdateMask().GetPaths(); len(got) != 1 || got[0] != "status" {
		t.Fatalf("status update mask = %v, want [status]", got)
	}
	if got := api.updates[0].GetObject().GetStatus().GetReason(); got != "HubUnavailable" {
		t.Fatalf("observed status = %v, want reason HubUnavailable", api.updates[0].GetObject().GetStatus())
	}
}

func TestRunRemovesGitProjectionBeforeReleasingFinalizer(t *testing.T) {
	ctx := context.Background()
	api := &modelAPIStub{}
	connection := newModelReconcilerConnection(t, api, workloadClustersAPIStub{})
	writer := gitops.NewMemoryWriter(nil)
	projector, err := modelcatalog.NewModelsGitProjector(writer, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	model := testReconcileModel()
	if _, err := projector.Reconcile(ctx, "", model); err != nil {
		t.Fatalf("seed Git projection: %v", err)
	}
	model.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	function, err := NewFunction().
		SetLogger(slog.New(slog.DiscardHandler)).
		SetConnection(connection).
		SetProjector(projector).
		Build()
	if err != nil {
		t.Fatalf("create reconciler function: %v", err)
	}

	if err := function.Run(ctx, model); err != nil {
		t.Fatalf("reconcile model deletion: %v", err)
	}
	if len(api.updates) != 1 {
		t.Fatalf("finalizer updates = %d, want 1", len(api.updates))
	}
	if got := api.updates[0].GetUpdateMask().GetPaths(); len(got) != 1 || got[0] != "metadata.finalizers" {
		t.Fatalf("finalizer update mask = %v, want [metadata.finalizers]", got)
	}
	if got := api.updates[0].GetObject().GetMetadata().GetFinalizers(); len(got) != 0 {
		t.Fatalf("remaining finalizers = %v, want none", got)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head: %v", err)
	}
	index, err := head.Read("catalog/models/index.yaml")
	if err != nil {
		t.Fatalf("read model catalog index: %v", err)
	}
	if strings.Contains(string(index), "granite-3b") {
		t.Fatalf("deleted model remains in catalog index %q", index)
	}
}

func testReconcileModel() *privatev1.Model {
	return privatev1.Model_builder{
		Id: "granite-3b",
		Metadata: privatev1.Metadata_builder{
			Name:       "granite-3b",
			Finalizers: []string{modelcatalog.ModelGitFinalizer},
		}.Build(),
		Spec: privatev1.ModelSpec_builder{
			Model:     privatev1.ModelSource_builder{Uri: "hf://ibm-granite/granite-3b-code-instruct"}.Build(),
			Placement: privatev1.ModelPlacement_builder{}.Build(),
		}.Build(),
		Status: privatev1.ModelStatus_builder{
			Phase: privatev1.ModelPhase_MODEL_PHASE_PENDING,
		}.Build(),
	}.Build()
}

func newModelReconcilerConnection(t *testing.T, models privatev1.ModelsServer, workloadClusters privatev1.WorkloadClustersServer) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	privatev1.RegisterModelsServer(server, models)
	privatev1.RegisterWorkloadClustersServer(server, workloadClusters)
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("create gRPC connection: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}
