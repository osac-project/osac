/*
Copyright 2026.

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

package it

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// TC-REQ4-06 (testplan Amendment 1): the failure update the volume feedback
// controller sends — state FAILED with the DataVolume condition's reason and
// message — persists in real PostgreSQL and renders verbatim through the
// public Volumes.Get. Together with the operator envtest state mapping
// (OSAC-8041, layer 1) this covers the failure-message path on every
// standard run; the full-chain proof with a real CDI is TC-REQ4-02 (e2e,
// regression selection).
var _ = Describe("Volume failure reporting", func() {
	var (
		ctx context.Context

		// Volumes are private-only (no public create), served on the
		// internal endpoint, which is admin-authorized. A regular user
		// token is rejected with PermissionDenied there; admin defaults
		// to the "shared" tenant, which cannot hold tenant-scoped
		// objects. So we use the admin conn and set metadata.tenant
		// explicitly to a real, provisioned tenant — the same pattern as
		// the Volume lifecycle suite.
		privateVolumesClient  privatev1.VolumesClient
		publicVolumesClient   publicv1.VolumesClient
		storageBackendsClient privatev1.StorageBackendsClient
		storageTiersClient    privatev1.StorageTiersClient
		projectsClient        privatev1.ProjectsClient

		backendId string
		tierName  string
	)

	const testTenant = "users"
	const testBackendPassword = "test-password"

	BeforeEach(func() {
		ctx = context.Background()

		privateVolumesClient = privatev1.NewVolumesClient(tool.InternalView().AdminConn())
		publicVolumesClient = publicv1.NewVolumesClient(tool.ExternalView().UserConn())
		storageBackendsClient = privatev1.NewStorageBackendsClient(tool.InternalView().AdminConn())
		storageTiersClient = privatev1.NewStorageTiersClient(tool.InternalView().AdminConn())
		projectsClient = privatev1.NewProjectsClient(tool.InternalView().AdminConn())

		// --- Seed a StorageBackend (global admin resource, no tenant) ---
		backendName := fmt.Sprintf("test-backend-%s", uuid.New()[24:32])
		backendResp, err := storageBackendsClient.Create(ctx,
			privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: privatev1.Metadata_builder{
						Name: backendName,
					}.Build(),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: "vast",
						Endpoint: "https://test-storage:8443",
						Credentials: privatev1.StorageBackendCredentials_builder{
							Username: "admin",
							Password: testBackendPassword,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		backendId = backendResp.GetObject().GetId()

		DeferCleanup(func() {
			_, _ = storageBackendsClient.Delete(ctx,
				privatev1.StorageBackendsDeleteRequest_builder{
					Id: backendId,
				}.Build())
		})

		// --- Seed a StorageTier with backend association ---
		tierName = fmt.Sprintf("test-tier-%s", uuid.New()[24:32])
		tierResp, err := storageTiersClient.Create(ctx,
			privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{
						Name: tierName,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{
								BackendId: backendId,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		tierId := tierResp.GetObject().GetId()

		DeferCleanup(func() {
			_, _ = storageTiersClient.Delete(ctx,
				privatev1.StorageTiersDeleteRequest_builder{
					Id: tierId,
				}.Build())
		})
	})

	It("persists the feedback failure update and renders it verbatim through the public API", func() {
		projectName := fmt.Sprintf("test-volume-failure-project-%s", uuid.New()[24:32])
		projectResp, err := projectsClient.Create(ctx,
			privatev1.ProjectsCreateRequest_builder{
				Object: privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   projectName,
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{
						Title: "Volume failure reporting project",
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			deleteProject(ctx, projectsClient, projectResp.GetObject().GetId())
		})

		volName := fmt.Sprintf("test-failure-vol-%s", uuid.New()[24:32])
		createResp, err := privateVolumesClient.Create(ctx,
			privatev1.VolumesCreateRequest_builder{
				Object: privatev1.Volume_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    volName,
						Tenant:  testTenant,
						Project: projectName,
					}.Build(),
					Spec: privatev1.VolumeSpec_builder{
						StorageTier: tierName,
						SizeGib:     10,
						AccessMode:  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		volId := createResp.GetObject().GetId()

		DeferCleanup(func() {
			_, _ = privateVolumesClient.Delete(ctx,
				privatev1.VolumesDeleteRequest_builder{
					Id: volId,
				}.Build())
		})

		// Every creation flow starts PENDING — the record exists, the
		// operator has not started provisioning (design §4.1).
		Expect(createResp.GetObject().GetStatus().GetState()).To(Equal(
			privatev1.VolumeState_VOLUME_STATE_PENDING))

		// The exact call shape of the operator's volume feedback controller
		// (Save in volume_feedback_controller.go): fetch, set the surfaced
		// failure state and message, save under the controller's update
		// mask. The sentinel is a distinctive string no real DataVolume
		// condition would produce: if any layer truncates, replaces, or
		// genericizes the message, the verbatim assertion below fails.
		getResp, err := privateVolumesClient.Get(ctx,
			privatev1.VolumesGetRequest_builder{
				Id: volId,
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		vol := getResp.GetObject()

		const sentinel = "IT-SENTINEL-93f1 importer exit reason: registry denied (verbatim propagation probe)"
		vol.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_FAILED)
		vol.GetStatus().SetMessage(sentinel)

		_, err = privateVolumesClient.Update(ctx,
			privatev1.VolumesUpdateRequest_builder{
				Object: vol,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.state", "status.message", "status.vendor_volume_id", "status.vendor_context",
					"status.protocol", "status.provider", "status.state_transition_time", "status.provisioned_size_gib",
				}},
			}.Build())
		Expect(err).ToNot(HaveOccurred())

		// The tenant-visible surface: the public Get reports FAILED with
		// the sentinel verbatim — not truncated, not replaced by the
		// generic "volume provisioning failed".
		publicResp, err := publicVolumesClient.Get(ctx,
			publicv1.VolumesGetRequest_builder{
				Id: volId,
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		publicVol := publicResp.GetObject()
		Expect(publicVol.GetStatus().GetState()).To(Equal(
			publicv1.VolumeState_VOLUME_STATE_FAILED))
		Expect(publicVol.GetStatus().GetMessage()).To(Equal(sentinel))
	})
})
