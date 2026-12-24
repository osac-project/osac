/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private cluster versions server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateClusterVersionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateClusterVersionsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateClusterVersionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateClusterVersionsServer

		// Shared test helpers:
		var (
			createCV                 func(name, version string) *privatev1.ClusterVersion
			createAvailableDiskImage func(name string) *privatev1.DiskImage
			createWithState          func(name, version string, state privatev1.ClusterVersionState) *privatev1.ClusterVersion
			transitionTo             func(id string, state privatev1.ClusterVersionState)
			expectInvalidArgument    func(err error, substring string)
		)

		BeforeEach(func() {
			var err error

			// ClusterVersions are platform-scoped. Exercise them with a caller whose
			// default tenant is shared; the guard test below rejects explicit tenants.
			sharedTenancy := auth.NewMockTenancyLogic(ctrl)
			sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
				Return(auth.AllTenants, nil).AnyTimes()
			sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
				Return(auth.SharedTenant, nil).AnyTimes()
			sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(auth.TotalVisibility(), nil).AnyTimes()

			// Create the server:
			server, err = NewPrivateClusterVersionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(sharedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			createAvailableDiskImage = func(name string) *privatev1.DiskImage {
				diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				response, err := diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			// Helper to create a cluster version with default image derived from version.
			createCV = func(name, version string) *privatev1.ClusterVersion {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: version,
							Image:   "quay.io/ocp:" + version,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			// Helper to create a cluster version in a specific state.
			createWithState = func(name, version string, state privatev1.ClusterVersionState) *privatev1.ClusterVersion {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: version,
							Image:   "quay.io/ocp:" + version,
							State:   state,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			// Helper to transition a cluster version to a given state.
			transitionTo = func(id string, state privatev1.ClusterVersionState) {
				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id:   id,
						Spec: privatev1.ClusterVersionSpec_builder{State: state}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// Helper to assert a gRPC InvalidArgument error containing a substring.
			expectInvalidArgument = func(err error, substring string) {
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring(substring))
			}
		})

		It("Rejects creation outside the shared tenant", func() {
			_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{Name: "tenant-version", Tenant: testTenant}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.17.0",
						Image:   "quay.io/ocp:4.17.0",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
		})

		It("Creates object", func() {
			object := createCV("4-17-0", "4.17.0")
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetSpec().GetVersion()).To(Equal("4.17.0"))
			Expect(object.GetSpec().GetImage()).To(Equal("quay.io/ocp:4.17.0"))
			Expect(object.GetSpec().GetState()).To(Equal(
				privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
			Expect(object.GetSpec().GetEnabled()).To(BeTrue())
		})

		It("Lists objects", func() {
			const count = 10
			for i := range count {
				createCV(fmt.Sprintf("version-%d", i), fmt.Sprintf("4.17.%d", i))
			}

			response, err := server.List(ctx, privatev1.ClusterVersionsListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(count))
		})

		It("Gets object", func() {
			created := createCV("4-17-0", "4.17.0")

			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(created, getResponse.GetObject())).To(BeTrue())
		})

		It("Updates object", func() {
			object := createCV("4-17-0", "4.17.0")

			// Update enabled using a field mask:
			updateResponse, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Enabled: new(false),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.enabled"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetEnabled()).To(BeFalse())

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetEnabled()).To(BeFalse())
		})

		It("Deletes object", func() {
			response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "4-17-0",
						Finalizers: []string{"a"},
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.17.0",
						Image:   "quay.io/ocp:4.17.0",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()

			deleteResponse, err := server.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Blocks delete when referenced by an active cluster", func() {
			versionName := "del-prot-4-17-0"
			response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{
						Name: versionName,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.17.0",
						Image:   "quay.io/ocp:4.17.0",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			cv := response.GetObject()

			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = clustersDao.Create().SetObject(
				privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "ref-cluster",
						Tenant: "system",
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Version: buildClusterVersionReference(cv),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			deleteResponse, err := server.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: cv.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(deleteResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(status.Message()).To(ContainSubstring(versionName))
		})

		It("Blocks delete when referenced by an active cluster template", func() {
			versionName := "del-prot-4-17-1"
			response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{
						Name: versionName,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.17.1",
						Image:   "quay.io/ocp:4.17.1",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			cv := response.GetObject()

			templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Create().SetObject(
				privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "ref-template",
						Tenant: "system",
					}.Build(),
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						Version: buildClusterVersionReference(cv),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: cv.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(status.Message()).To(ContainSubstring(versionName))
		})

		It("Blocks delete when referenced by an active cluster catalog item", func() {
			versionName := "del-prot-4-17-2"
			response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{
						Name: versionName,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.17.2",
						Image:   "quay.io/ocp:4.17.2",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			cv := response.GetObject()

			catalogItemsDao, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = catalogItemsDao.Create().SetObject(
				privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "ref-catalog-item",
						Tenant: "system",
					}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{Locked: buildClusterVersionReference(cv)}.Build()}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: cv.GetId(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			Expect(status.Message()).To(ContainSubstring(versionName))
		})

		Describe("Field mask merge", func() {
			It("Updating state via mask preserves other spec fields", func() {
				object := createCV("merge-state", "4.17.0")
				Expect(object.GetSpec().GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
				Expect(object.GetSpec().GetEnabled()).To(BeTrue())

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := getResponse.GetObject()
				Expect(updated.GetSpec().GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
				Expect(updated.GetSpec().GetEnabled()).To(BeTrue())
				Expect(updated.GetSpec().GetVersion()).To(Equal("4.17.0"))
				Expect(updated.GetSpec().GetImage()).To(Equal("quay.io/ocp:4.17.0"))
			})

			It("Updating enabled via mask preserves other spec fields", func() {
				object := createCV("merge-enabled", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Enabled: new(false),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.enabled"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := getResponse.GetObject()
				Expect(updated.GetSpec().GetEnabled()).To(BeFalse())
				Expect(updated.GetSpec().GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
				Expect(updated.GetSpec().GetVersion()).To(Equal("4.17.0"))
				Expect(updated.GetSpec().GetImage()).To(Equal("quay.io/ocp:4.17.0"))
			})

		})

		Describe("Create defaults", func() {
			It("Defaults enabled to true when not set", func() {
				object := createCV("default-enabled", "4.17.0")
				Expect(object.GetSpec().GetEnabled()).To(BeTrue())
				Expect(object.GetSpec().HasEnabled()).To(BeTrue())
			})

			It("Respects explicit enabled=false", func() {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "explicit-disabled"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0",
							Image:   "quay.io/ocp:4.17.0",
							Enabled: new(false),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetEnabled()).To(BeFalse())
			})

			It("Defaults state to ACTIVE when unspecified", func() {
				object := createCV("default-state", "4.17.0")
				Expect(object.GetSpec().GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
			})

			It("Creates with DEPRECATED state and sets deprecation timestamp", func() {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "created-deprecated"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.16.0",
							Image:   "quay.io/ocp:4.16.0",
							State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := response.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
				Expect(dep.GetObsolescenceTimestamp()).To(BeNil())
			})

			It("Creates with OBSOLETE state and sets obsolescence timestamp", func() {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "created-obsolete"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.15.0",
							Image:   "quay.io/ocp:4.15.0",
							State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := response.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE))
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
				Expect(dep.GetDeprecationTimestamp()).To(BeNil())
			})
		})

		Describe("SemVer validation", func() {
			DescribeTable("validates version and image",
				func(name, version, image, expectedError string) {
					response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
						Object: privatev1.ClusterVersion_builder{
							Metadata: privatev1.Metadata_builder{Name: name}.Build(),
							Spec: privatev1.ClusterVersionSpec_builder{
								Version: version,
								Image:   image,
							}.Build(),
						}.Build(),
					}.Build())
					if expectedError != "" {
						expectInvalidArgument(err, expectedError)
					} else {
						Expect(err).ToNot(HaveOccurred())
						Expect(response.GetObject().GetSpec().GetVersion()).To(Equal(version))
					}
				},
				Entry("rejects invalid semver", "bad-semver", "not-a-version", "quay.io/ocp:latest", "SemVer"),
				Entry("rejects empty version", "empty-version", "", "quay.io/ocp:latest", "spec.version"),
				Entry("rejects empty image", "empty-image", "4.17.0", "", "spec.image"),
				Entry("rejects image exceeding max length", "long-image", "4.17.0",
					strings.Repeat("a", 513), "image"),
				Entry("rejects version exceeding max length", "long-version",
					strings.Repeat("0", 257), "quay.io/ocp:latest", "version"),
				Entry("accepts prerelease", "prerelease", "4.17.0-rc.1", "quay.io/ocp:4.17.0-rc.1", ""),
			)
		})

		Describe("Name auto-generation", func() {
			DescribeTable("generates name from version",
				func(inputName, version, expectedBase string) {
					cvBuilder := privatev1.ClusterVersion_builder{
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: version,
							Image:   "quay.io/ocp:" + version,
						}.Build(),
					}
					if inputName != "" {
						cvBuilder.Metadata = privatev1.Metadata_builder{
							Name: inputName,
						}.Build()
					}
					response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
						Object: cvBuilder.Build(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					name := response.GetObject().GetMetadata().GetName()
					if inputName != "" {
						Expect(name).To(Equal(inputName))
					} else {
						Expect(name).To(HavePrefix(expectedBase + "-"))
						Expect(name).To(MatchRegexp(`-[0-9a-f]{4}$`))
						Expect(len(name)).To(BeNumerically("<=", 63))
					}
				},
				Entry("simple semver", "", "4.17.0", "4-17-0"),
				Entry("build metadata", "", "4.17.0+build.1", "4-17-0-build-1"),
				Entry("prerelease", "", "4.17.0-rc.1", "4-17-0-rc-1"),
				Entry("caller-provided name", "my-custom-name", "4.17.0", ""),
				Entry("long version truncates to 63 chars",
					"", "1.2.3-alpha.beta.gamma.delta.epsilon.zeta.eta.theta.iota.kappa.lambda",
					"1-2-3-alpha-beta-gamma-delta-epsilon-zeta-eta-theta-iota-k"),
			)
		})

		Describe("Immutability", func() {
			It("Rejects update of spec.version", func() {
				object := createCV("immutable-version", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.18.0",
							Image:   "quay.io/ocp:4.17.0",
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "spec.version")
			})

			It("Rejects update of spec.image", func() {
				object := createCV("immutable-image", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0",
							Image:   "quay.io/ocp:4.17.0-NEW",
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "spec.image")
			})

			It("Rejects update of name", func() {
				object := createCV("original-name", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Metadata: privatev1.Metadata_builder{
							Name: "renamed",
						}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0",
							Image:   "quay.io/ocp:4.17.0",
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "name")
			})
		})

		It("Rejects update with spec field in mask but nil spec", func() {
			object := createCV("nil-spec-guard", "4.17.0")

			_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id: object.GetId(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
			}.Build())
			expectInvalidArgument(err, "object spec is mandatory")
		})

		It("Metadata-only update preserves spec when spec is nil in request", func() {
			object := createWithState("metadata-only", "4.17.0",
				privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
			originalDep := object.GetSpec().GetDeprecation()
			Expect(originalDep).ToNot(BeNil())

			// Update only metadata labels (no spec in request):
			_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id: object.GetId(),
					Metadata: privatev1.Metadata_builder{
						Labels: map[string]string{"env": "prod"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			updated := getResponse.GetObject()
			Expect(updated.GetSpec().GetState()).To(Equal(
				privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
			Expect(proto.Equal(updated.GetSpec().GetDeprecation(), originalDep)).To(BeTrue())
			Expect(updated.GetMetadata().GetLabels()).To(HaveKeyWithValue("env", "prod"))
		})

		Describe("State transitions", func() {
			It("Transitions ACTIVE to DEPRECATED", func() {
				object := createWithState("active-to-deprecated", "4.17.0",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
				Expect(dep.GetObsolescenceTimestamp()).To(BeNil())
			})

			It("Transitions ACTIVE to OBSOLETE", func() {
				object := createWithState("active-to-obsolete", "4.17.1",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE))
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
				// Only target state timestamp is set:
				Expect(dep.GetDeprecationTimestamp()).To(BeNil())
			})

			It("Transitions DEPRECATED to ACTIVE", func() {
				object := createWithState("deprecated-to-active", "4.17.2",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
				originalDepTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
				// Backward transitions retain existing timestamps as historical record:
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(proto.Equal(dep.GetDeprecationTimestamp(), originalDepTimestamp)).To(BeTrue())
			})

			It("Transitions DEPRECATED to OBSOLETE", func() {
				object := createWithState("deprecated-to-obsolete", "4.17.3",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
				originalDepTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE))
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				// Both timestamps should be present: deprecation retained from prior,
				// obsolescence newly set.
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(proto.Equal(dep.GetDeprecationTimestamp(), originalDepTimestamp)).To(BeTrue())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
			})

			It("Transitions OBSOLETE to DEPRECATED", func() {
				object := createWithState("obsolete-to-deprecated", "4.17.4",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)
				originalObsTimestamp := object.GetSpec().GetDeprecation().GetObsolescenceTimestamp()

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
				// Backward transitions retain existing timestamps:
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(proto.Equal(dep.GetObsolescenceTimestamp(), originalObsTimestamp)).To(BeTrue())
				// Deprecation timestamp is newly set because DEPRECATED is the target state:
				Expect(dep.GetDeprecationTimestamp()).ToNot(BeNil())
				Expect(dep.GetDeprecationTimestamp().AsTime()).To(
					BeTemporally("~", time.Now(), time.Second))
			})

			It("Transitions OBSOLETE to ACTIVE", func() {
				object := createWithState("obsolete-to-active", "4.17.5",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)
				originalObsTimestamp := object.GetSpec().GetDeprecation().GetObsolescenceTimestamp()

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
				// Backward transitions retain existing timestamps as historical record:
				dep := spec.GetDeprecation()
				Expect(dep).ToNot(BeNil())
				Expect(dep.GetObsolescenceTimestamp()).ToNot(BeNil())
				Expect(proto.Equal(dep.GetObsolescenceTimestamp(), originalObsTimestamp)).To(BeTrue())
			})

			It("Same-state update is no-op", func() {
				object := createWithState("same-state-noop", "4.17.6",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
				originalDep := object.GetSpec().GetDeprecation()

				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				// Verify no timestamp changes:
				updatedDep := getResponse.GetObject().GetSpec().GetDeprecation()
				Expect(proto.Equal(updatedDep.GetDeprecationTimestamp(),
					originalDep.GetDeprecationTimestamp())).To(BeTrue())
			})

			It("Re-entry updates timestamp", func() {
				object := createWithState("re-entry-timestamp", "4.17.7",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
				t1 := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()

				// Transition DEPRECATED -> ACTIVE:
				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				// Wait to ensure distinct timestamps:
				time.Sleep(10 * time.Millisecond)

				// Transition ACTIVE -> DEPRECATED again:
				transitionTo(object.GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Verify new deprecation timestamp differs from T1:
				t2 := getResponse.GetObject().GetSpec().GetDeprecation().GetDeprecationTimestamp()
				Expect(t2).ToNot(BeNil())
				Expect(proto.Equal(t1, t2)).To(BeFalse())
			})
		})

		Describe("UNSPECIFIED state handling", func() {
			DescribeTable("preserves existing state when state is not explicitly set",
				func(maskPaths []string, specBuilder func(string, string) *privatev1.ClusterVersionSpec) {
					object := createWithState("unspec-guard", "4.17.0",
						privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

					_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
						Object: privatev1.ClusterVersion_builder{
							Id:       object.GetId(),
							Metadata: privatev1.Metadata_builder{Name: object.GetMetadata().GetName()}.Build(),
							Spec:     specBuilder(object.GetSpec().GetVersion(), object.GetSpec().GetImage()),
						}.Build(),
						UpdateMask: func() *fieldmaskpb.FieldMask {
							if maskPaths == nil {
								return nil
							}
							return &fieldmaskpb.FieldMask{Paths: maskPaths}
						}(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())

					getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
						Id: object.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(getResponse.GetObject().GetSpec().GetState()).To(Equal(
						privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE),
						"state must remain ACTIVE, not be corrupted to UNSPECIFIED")
				},
				Entry("parent spec mask without state",
					[]string{"spec"},
					func(version, image string) *privatev1.ClusterVersionSpec {
						return privatev1.ClusterVersionSpec_builder{
							Version: version,
							Image:   image,
							Enabled: new(false),
						}.Build()
					},
				),
				Entry("explicit spec.state mask with zero value",
					[]string{"spec.state"},
					func(_, _ string) *privatev1.ClusterVersionSpec {
						return privatev1.ClusterVersionSpec_builder{}.Build()
					},
				),
				Entry("nil mask (full replacement) without state",
					[]string(nil),
					func(version, image string) *privatev1.ClusterVersionSpec {
						return privatev1.ClusterVersionSpec_builder{
							Version: version,
							Image:   image,
						}.Build()
					},
				),
			)

			It("Does not create spurious deprecation record when state is unchanged", func() {
				object := createWithState("unspec-no-dep", "4.17.1",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)
				Expect(object.GetSpec().GetDeprecation()).To(BeNil())

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: object.GetSpec().GetVersion(),
							Image:   object.GetSpec().GetImage(),
							Enabled: new(false),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				Expect(spec.GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE))
				Expect(spec.GetDeprecation()).To(BeNil())
			})

			It("Rejects an unknown state value", func() {
				object := createWithState("unknown-state", "4.17.2",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE)

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: object.GetSpec().GetVersion(),
							Image:   object.GetSpec().GetImage(),
							State:   privatev1.ClusterVersionState(999),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("unsupported cluster version state"))
			})
		})

		DescribeTable("normalizes shared references consistently in dry-run and real updates", func(legacy bool) {
			current := createCV("reference-preview", "4.18.0")
			image := createAvailableDiskImage("reference-preview-image")
			ref := privatev1.DiskImageReference_builder{Id: image.GetId()}.Build()
			if legacy {
				ref.SetShared(true)
			} else {
				ref.SetTenant(auth.SharedTenant)
			}
			request := privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id:   current.GetId(),
					Spec: privatev1.ClusterVersionSpec_builder{DiskImage: ref}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
			}.Build()
			requestBefore := proto.Clone(request)
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			var changes int
			Expect(tx.QueryRow(ctx, `select count(*) from changes`).Scan(&changes)).To(Succeed())

			preview, err := server.Update(dryRunCtx(), request)
			Expect(err).ToNot(HaveOccurred())
			Expect(preview.GetObject().GetMetadata().GetVersion()).To(Equal(current.GetMetadata().GetVersion()))
			stored, err := server.Get(ctx, &privatev1.ClusterVersionsGetRequest{Id: current.GetId()})
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject(), current)).To(BeTrue())
			var after int
			Expect(tx.QueryRow(ctx, `select count(*) from changes`).Scan(&after)).To(Succeed())
			Expect(after).To(Equal(changes))
			Expect(proto.Equal(request, requestBefore)).To(BeTrue(), "normalization must not mutate the request")

			updated, err := server.Update(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			committedRef := updated.GetObject().GetSpec().GetDiskImage()
			Expect(committedRef.GetTenant()).To(Equal(auth.SharedTenant))
			Expect(committedRef.GetShared()).To(BeTrue())
			Expect(updated.GetObject().GetMetadata().GetVersion()).To(Equal(current.GetMetadata().GetVersion() + 1))
			Expect(proto.Equal(preview.GetObject().GetSpec().GetDiskImage(), committedRef)).To(BeTrue(),
				"preview and real update must return the same canonical reference selectors")
		}, Entry("explicit shared tenant", false), Entry("legacy shared selector", true))

		Describe("Default swap", func() {
			It("previews a dry-run default swap without changing either version", func() {
				first, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "preview-current-default"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0", Image: "quay.io/ocp:4.17.0", IsDefault: new(true),
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("preview-current-image").GetId()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				second := createCV("preview-new-default", "4.18.0")
				image := createAvailableDiskImage("preview-new-image")
				tx, err := database.TxFromContext(ctx)
				Expect(err).ToNot(HaveOccurred())
				var changes int
				Expect(tx.QueryRow(ctx, `select count(*) from changes`).Scan(&changes)).To(Succeed())

				preview, err := server.Update(dryRunCtx(), privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: second.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							IsDefault: new(true), DiskImage: privatev1.DiskImageReference_builder{Id: image.GetId()}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image", "spec.is_default"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(preview.GetObject().GetSpec().GetIsDefault()).To(BeTrue())
				Expect(preview.GetObject().GetMetadata().GetVersion()).To(Equal(second.GetMetadata().GetVersion()))
				for _, before := range []*privatev1.ClusterVersion{first.GetObject(), second} {
					stored, err := server.Get(ctx, &privatev1.ClusterVersionsGetRequest{Id: before.GetId()})
					Expect(err).ToNot(HaveOccurred())
					Expect(proto.Equal(stored.GetObject(), before)).To(BeTrue(), "neither default-swap participant may change")
				}
				var after int
				Expect(tx.QueryRow(ctx, `select count(*) from changes`).Scan(&after)).To(Succeed())
				Expect(after).To(Equal(changes))
			})

			It("Create with is_default clears previous default", func() {
				// Create first version as default:
				first, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "default-first"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("default-first-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(first.GetObject().GetSpec().GetIsDefault()).To(BeTrue())

				// Create second version as default:
				actorContext := auth.ContextWithAuthenticationMethod(
					auth.ContextWithSubject(ctx, &auth.Subject{User: "cluster-version-actor", Tenant: auth.SystemTenant}),
					"serviceaccount",
				)
				second, err := server.Create(actorContext, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "default-second"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.18.0",
							Image:     "quay.io/ocp:4.18.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("default-second-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(second.GetObject().GetSpec().GetIsDefault()).To(BeTrue())
				var actor []byte
				Expect(suiteTx.QueryRow(ctx, `
					select actor from changes
					where "table" = 'cluster_versions' and op = 'UPDATE' and data->>'id' = $1
					order by id desc limit 1
				`, first.GetObject().GetId()).Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(`{"service_account":{"name":"cluster-version-actor","tenant":"system"}}`))

				// Verify first is no longer default:
				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: first.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeFalse())
			})

			It("Update setting is_default clears previous default", func() {
				// Create first version as default:
				first, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "swap-first"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("swap-first-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Create second version (not default):
				second := createCV("swap-second", "4.18.0")
				di := createAvailableDiskImage("swap-second-image")

				// Update second to become default:
				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: second.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							DiskImage: privatev1.DiskImageReference_builder{Id: di.GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image", "spec.is_default"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Verify second is now default:
				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: second.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeTrue())

				// Verify first is no longer default:
				getResponse, err = server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: first.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeFalse())
			})

			It("Updating unrelated field on current default preserves is_default", func() {
				cv, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "keep-default"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("keep-default-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(cv.GetObject().GetSpec().GetIsDefault()).To(BeTrue())

				// Update state to DEPRECATED (is_default not in mask):
				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: cv.GetObject().GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: cv.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeTrue())
				Expect(getResponse.GetObject().GetSpec().GetState()).To(Equal(
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED))
			})
		})

		Describe("Auto-clear is_default", func() {
			It("Clears is_default when transitioning to OBSOLETE", func() {
				// Create as default:
				cv, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "auto-clear-obsolete"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("auto-clear-obsolete-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Transition to OBSOLETE:
				transitionTo(cv.GetObject().GetId(),
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: cv.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeFalse())
			})

			It("Clears is_default when disabling", func() {
				// Create as default:
				cv, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "auto-clear-disabled"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("auto-clear-disabled-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Disable:
				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: cv.GetObject().GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Enabled: new(false),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.enabled"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: cv.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetIsDefault()).To(BeFalse())
			})

			It("Rejects is_default on OBSOLETE update", func() {
				object := createWithState("reject-default-obsolete", "4.17.0",
					privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE)

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							IsDefault: new(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.is_default"}},
				}.Build())
				expectInvalidArgument(err, "obsolete")
			})

			It("Rejects is_default on disabled update", func() {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "reject-default-disabled"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0",
							Image:   "quay.io/ocp:4.17.0",
							Enabled: new(false),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: response.GetObject().GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							IsDefault: new(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.is_default"}},
				}.Build())
				expectInvalidArgument(err, "disabled")
			})

			It("Rejects is_default combined with OBSOLETE transition", func() {
				cv, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "combo-obsolete"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: createAvailableDiskImage("combo-obsolete-image").GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: cv.GetObject().GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
							IsDefault: new(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"spec.state", "spec.is_default",
					}},
				}.Build())
				expectInvalidArgument(err, "obsolete")
			})

			It("Rejects is_default on OBSOLETE create", func() {
				_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "create-default-obsolete"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "obsolete")
			})

			It("Rejects is_default on disabled create", func() {
				_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "create-default-disabled"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							Enabled:   new(false),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "disabled")
			})
		})

		Describe("DiskImage", func() {
			var diskImagesDao *dao.GenericDAO[*privatev1.DiskImage]

			BeforeEach(func() {
				var err error
				diskImagesDao, err = dao.NewGenericDAO[*privatev1.DiskImage]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
			})

			createDiskImage := func(name string, lifecycle privatev1.DiskImageLifecycle) *privatev1.DiskImage {
				response, err := diskImagesDao.Create().SetObject(
					privatev1.DiskImage_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle: lifecycle,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			for _, operation := range []string{"Create", "Update"} {
				DescribeTable(operation+" validates resolved disk image lifecycle",
					func(lifecycle privatev1.DiskImageLifecycle, deleting bool, expectedCode grpccodes.Code) {
						created, err := diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
							Metadata: privatev1.Metadata_builder{
								Name: "lifecycle-image", Tenant: auth.SharedTenant, Finalizers: []string{"test"},
							}.Build(),
							Spec: privatev1.DiskImageSpec_builder{Lifecycle: lifecycle}.Build(),
						}.Build()).Do(ctx)
						Expect(err).ToNot(HaveOccurred())
						image := created.GetObject()
						if deleting {
							_, err = diskImagesDao.Delete().SetId(image.GetId()).Do(ctx)
							Expect(err).ToNot(HaveOccurred())
						}
						ref := privatev1.DiskImageReference_builder{Id: image.GetId(), Name: image.GetMetadata().GetName()}.Build()
						if operation == "Create" {
							_, err = server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
								Object: privatev1.ClusterVersion_builder{
									Metadata: privatev1.Metadata_builder{Name: "lifecycle-version"}.Build(),
									Spec: privatev1.ClusterVersionSpec_builder{
										Version: "4.17.0", Image: "quay.io/ocp:4.17.0", DiskImage: ref,
									}.Build(),
								}.Build(),
							}.Build())
						} else {
							cv := createCV("lifecycle-version", "4.17.0")
							_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
								Object: privatev1.ClusterVersion_builder{
									Id: cv.GetId(), Spec: privatev1.ClusterVersionSpec_builder{DiskImage: ref}.Build(),
								}.Build(),
								UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
							}.Build())
						}
						Expect(grpcstatus.Code(err)).To(Equal(expectedCode))
					},
					Entry("allows deprecated images", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED, false, grpccodes.OK),
					Entry("rejects obsolete images", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, false, grpccodes.FailedPrecondition),
					Entry("rejects deletion-pending images", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, true, grpccodes.InvalidArgument),
				)

				DescribeTable(operation+" validates resolved disk image ownership",
					func(ownerTenant string, ref *privatev1.DiskImageReference, expectedID string, expectedCode grpccodes.Code) {
						createTenant("other-tenant")
						projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
							SetLogger(logger).
							SetTenancyLogic(tenancy).
							Build()
						Expect(err).ToNot(HaveOccurred())
						for _, tenant := range []string{testTenant, auth.SharedTenant} {
							_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
								Metadata: privatev1.Metadata_builder{Name: "images", Tenant: tenant}.Build(),
							}.Build()).Do(ctx)
							Expect(err).ToNot(HaveOccurred())
						}

						images := map[string]*privatev1.DiskImage{}
						for _, fixture := range []struct {
							id, tenant, project string
						}{
							{"local-image", testTenant, ""},
							{"shared-image", auth.SharedTenant, ""},
							{"local-project-image", testTenant, "images"},
							{"shared-project-image", auth.SharedTenant, "images"},
							{"foreign-image", "other-tenant", ""},
						} {
							response, err := diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
								Id: fixture.id,
								Metadata: privatev1.Metadata_builder{
									Name: "rhcos", Tenant: fixture.tenant, Project: fixture.project,
								}.Build(),
								Spec: privatev1.DiskImageSpec_builder{
									Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
								}.Build(),
							}.Build()).Do(ctx)
							Expect(err).ToNot(HaveOccurred())
							images[fixture.id] = response.GetObject()
						}

						var object *privatev1.ClusterVersion
						if operation == "Create" {
							response, createErr := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
								Object: privatev1.ClusterVersion_builder{
									Metadata: privatev1.Metadata_builder{Name: "scoped-version", Tenant: ownerTenant}.Build(),
									Spec: privatev1.ClusterVersionSpec_builder{
										Version: "4.17.0", Image: "quay.io/ocp:4.17.0", DiskImage: proto.Clone(ref).(*privatev1.DiskImageReference),
									}.Build(),
								}.Build(),
							}.Build())
							err = createErr
							object = response.GetObject()
						} else {
							created, createErr := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
								Object: privatev1.ClusterVersion_builder{
									Metadata: privatev1.Metadata_builder{Name: "scoped-version", Tenant: ownerTenant}.Build(),
									Spec: privatev1.ClusterVersionSpec_builder{
										Version: "4.17.0", Image: "quay.io/ocp:4.17.0",
									}.Build(),
								}.Build(),
							}.Build())
							Expect(createErr).ToNot(HaveOccurred())
							cv := created.GetObject()
							response, updateErr := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
								Object: privatev1.ClusterVersion_builder{
									Id: cv.GetId(),
									Spec: privatev1.ClusterVersionSpec_builder{
										DiskImage: proto.Clone(ref).(*privatev1.DiskImageReference),
									}.Build(),
								}.Build(),
								UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
							}.Build())
							err = updateErr
							object = response.GetObject()
						}
						Expect(grpcstatus.Code(err)).To(Equal(expectedCode))
						if expectedCode != grpccodes.OK {
							return
						}
						image := images[expectedID]
						assertReference := func(reference *privatev1.DiskImageReference) {
							Expect(reference.GetId()).To(Equal(image.GetId()))
							Expect(reference.GetName()).To(Equal(image.GetMetadata().GetName()))
							// Compatibility responses may also set the redundant shared selector.
							Expect(reference.GetTenant()).To(Equal(ref.GetTenant()))
							Expect(reference.GetProject()).To(Equal(ref.GetProject()))
						}
						assertReference(object.GetSpec().GetDiskImage())
						stored, err := server.Get(ctx, &privatev1.ClusterVersionsGetRequest{Id: object.GetId()})
						Expect(err).ToNot(HaveOccurred())
						assertReference(stored.GetObject().GetSpec().GetDiskImage())
					},
					Entry("rejects a tenant-private image from the shared owner", auth.SharedTenant, &privatev1.DiskImageReference{Id: "local-image", Name: "rhcos"}, "", grpccodes.InvalidArgument),
					Entry("allows a shared image", auth.SharedTenant, &privatev1.DiskImageReference{Id: "shared-image", Name: "rhcos", Tenant: auth.SharedTenant}, "shared-image", grpccodes.OK),
					Entry("rejects a tenant-private project image from the shared owner", auth.SharedTenant, &privatev1.DiskImageReference{Id: "local-project-image", Name: "rhcos", Project: "images"}, "", grpccodes.InvalidArgument),
					Entry("preserves tenant and project selectors", auth.SharedTenant, &privatev1.DiskImageReference{Id: "shared-project-image", Name: "rhcos", Tenant: auth.SharedTenant, Project: "images"}, "shared-project-image", grpccodes.OK),
					Entry("preserves omitted tenant and project selectors", auth.SharedTenant, &privatev1.DiskImageReference{Id: "shared-project-image", Name: "rhcos"}, "shared-project-image", grpccodes.OK),
					Entry("rejects a foreign tenant even when visible", auth.SharedTenant, &privatev1.DiskImageReference{Id: "foreign-image", Name: "rhcos"}, "", grpccodes.InvalidArgument),
					Entry("allows a shared owner to use a shared image", auth.SharedTenant, &privatev1.DiskImageReference{Id: "shared-image", Name: "rhcos", Tenant: auth.SharedTenant}, "shared-image", grpccodes.OK),
					Entry("rejects a shared owner referencing a tenant-private image", auth.SharedTenant, &privatev1.DiskImageReference{Id: "local-image", Name: "rhcos"}, "", grpccodes.InvalidArgument),
				)
			}

			It("Create with valid disk_image persists and returns the reference", func() {
				di := createDiskImage("rhcos-417", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)

				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "cv-with-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: di.GetId(), Name: di.GetMetadata().GetName()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				ref := response.GetObject().GetSpec().GetDiskImage()
				Expect(ref).ToNot(BeNil())
				Expect(ref.GetId()).To(Equal(di.GetId()))
				Expect(ref.GetName()).To(Equal("rhcos-417"))

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: response.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getResponse.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(di.GetId()))
			})

			It("Create with unknown disk_image returns NotFound", func() {
				_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "cv-unknown-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: "nonexistent-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
			})

			It("Create with obsolete disk_image returns FailedPrecondition", func() {
				di := createDiskImage("rhcos-obsolete", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE)

				_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "cv-obsolete-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: di.GetId()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			})

			It("Rejects a default ClusterVersion without a disk image", func() {
				_, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "default-no-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				expectInvalidArgument(err, "disk image")
			})

			It("Rejects clearing disk_image from a default ClusterVersion", func() {
				di := createDiskImage("rhcos-default", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "default-clear-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version:   "4.17.0",
							Image:     "quay.io/ocp:4.17.0",
							DiskImage: privatev1.DiskImageReference_builder{Id: di.GetId()}.Build(),
							IsDefault: new(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id:   response.GetObject().GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
				}.Build())
				expectInvalidArgument(err, "disk image")
			})

			It("Create without disk_image succeeds", func() {
				response, err := server.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Metadata: privatev1.Metadata_builder{Name: "cv-no-di"}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Version: "4.17.0",
							Image:   "quay.io/ocp:4.17.0",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetDiskImage()).To(BeNil())
			})

			It("Update setting disk_image via mask persists the reference", func() {
				di := createDiskImage("rhcos-update", privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)
				cv := createCV("cv-update-di", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: cv.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							DiskImage: privatev1.DiskImageReference_builder{Id: di.GetId(), Name: di.GetMetadata().GetName()}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
					Id: cv.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ref := getResponse.GetObject().GetSpec().GetDiskImage()
				Expect(ref).ToNot(BeNil())
				Expect(ref.GetId()).To(Equal(di.GetId()))
				Expect(ref.GetName()).To(Equal("rhcos-update"))
			})

			It("Update with unknown disk_image returns NotFound", func() {
				cv := createCV("cv-update-unknown-di", "4.17.0")

				_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
					Object: privatev1.ClusterVersion_builder{
						Id: cv.GetId(),
						Spec: privatev1.ClusterVersionSpec_builder{
							DiskImage: privatev1.DiskImageReference_builder{Id: "nonexistent-id"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.disk_image"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
			})
		})

		It("Same-state update preserves timestamps when request omits deprecation", func() {
			object := createWithState("omitted-dep", "4.17.0",
				privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
			serverTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()
			Expect(serverTimestamp).ToNot(BeNil())

			// Send a same-state update with spec.deprecation in the mask but no deprecation message:
			_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterVersionSpec_builder{
						State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"spec.state", "spec.deprecation",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			dep := getResponse.GetObject().GetSpec().GetDeprecation()
			Expect(dep).ToNot(BeNil())
			Expect(proto.Equal(dep.GetDeprecationTimestamp(), serverTimestamp)).To(BeTrue(),
				"deprecation timestamp must survive when request omits deprecation message")
		})

		It("Same-state update ignores client-supplied OUTPUT_ONLY deprecation timestamps", func() {
			// Create a DEPRECATED version (server sets deprecation_timestamp):
			object := createWithState("output-only-guard", "4.17.0",
				privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED)
			serverTimestamp := object.GetSpec().GetDeprecation().GetDeprecationTimestamp()
			Expect(serverTimestamp).ToNot(BeNil())

			// Send a same-state update with a client-supplied deprecation timestamp:
			fakeTimestamp := timestamppb.New(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
			_, err := server.Update(ctx, privatev1.ClusterVersionsUpdateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterVersionSpec_builder{
						State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
						Deprecation: privatev1.ClusterVersionDeprecation_builder{
							DeprecationTimestamp: fakeTimestamp,
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"spec.state", "spec.deprecation",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Verify the server-set timestamp was preserved, not the client's fake:
			getResponse, err := server.Get(ctx, privatev1.ClusterVersionsGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			dep := getResponse.GetObject().GetSpec().GetDeprecation()
			Expect(dep).ToNot(BeNil())
			Expect(proto.Equal(dep.GetDeprecationTimestamp(), serverTimestamp)).To(BeTrue(),
				"server-set timestamp should be preserved, not overwritten by client")
			Expect(proto.Equal(dep.GetDeprecationTimestamp(), fakeTimestamp)).To(BeFalse(),
				"client-supplied OUTPUT_ONLY timestamp should not be persisted")
		})

	})
})
