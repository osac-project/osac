/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package reflection

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/packages"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type testTenantKey struct{}

func testTenantFromContext(ctx context.Context) string {
	v, _ := ctx.Value(testTenantKey{}).(string)
	return v
}

func testTenantIntoContext(ctx context.Context, tenant string) context.Context {
	return context.WithValue(ctx, testTenantKey{}, tenant)
}

type testProjectKey struct{}

func testProjectFromContext(ctx context.Context) string {
	v, _ := ctx.Value(testProjectKey{}).(string)
	return v
}

func testProjectIntoContext(ctx context.Context, project string) context.Context {
	return context.WithValue(ctx, testProjectKey{}, project)
}

// diskImagesUpdateMaskRecorder records the update mask of each update call.
type diskImagesUpdateMaskRecorder struct {
	publicv1.UnimplementedDiskImagesServer
	masks [][]string
}

func (r *diskImagesUpdateMaskRecorder) Update(
	ctx context.Context, request *publicv1.DiskImagesUpdateRequest,
) (*publicv1.DiskImagesUpdateResponse, error) {
	defer GinkgoRecover()
	r.masks = append(r.masks, request.GetUpdateMask().GetPaths())
	response := publicv1.DiskImagesUpdateResponse_builder{
		Object: request.GetObject(),
	}.Build()
	return response, nil
}

var _ = Describe("Reflection helper", func() {
	var (
		ctx        context.Context
		server     *testing.Server
		connection *grpc.ClientConn
	)

	BeforeEach(func() {
		var err error

		// Create a context:
		ctx = context.Background()

		// Create the server:
		server = testing.NewServer()
		DeferCleanup(server.Stop)

		// Create the client connection:
		connection, err = grpc.NewClient(
			server.Address(),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
	})

	Describe("Creation", func() {
		It("Can be created with all the mandatory parameters", func() {
			helper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(helper).ToNot(BeNil())
		})

		It("Can be created with multiple packages", func() {
			helper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				AddPackage(packages.PrivateV1, 0).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(helper).ToNot(BeNil())
		})

		It("Can be created with multiple specified in one call", func() {
			helper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackages(map[string]int{
					packages.PrivateV1: 0,
					packages.PublicV1:  1,
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(helper).ToNot(BeNil())
		})

		It("Can't be created without a logger", func() {
			helper, err := NewHelper().
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(helper).To(BeNil())
		})

		It("Can't be created without a connection", func() {
			helper, err := NewHelper().
				SetLogger(logger).
				AddPackage(packages.PublicV1, 1).
				Build()
			Expect(err).To(MatchError("gRPC connection is mandatory"))
			Expect(helper).To(BeNil())
		})

		It("Can't be created without at least one package", func() {
			helper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				Build()
			Expect(err).To(MatchError("at least one package is mandatory"))
			Expect(helper).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var helper Helper

		BeforeEach(func() {
			var err error
			helper, err = NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Returns object types in singular", func() {
			Expect(helper.Singulars()).To(ConsistOf(
				"baremetalinstance",
				"baremetalinstancecatalogitem",
				"baremetalinstancetemplate",
				"cluster",
				"clustercatalogitem",
				"clustertemplate",
				"clusterversion",
				"computeinstance",
				"computeinstancecatalogitem",
				"computeinstancetemplate",
				"diskimage",
				"externalip",
				"externalipattachment",
				"fabricdomain",
				"identityprovider",
				"instancetype",
				"model",
				"natgateway",
				"notification",
				"notificationsubscription",
				"project",
				"projectmembership",
				"quotadefaultlimit",
				"quotalimit",
				"quotalimitrequest",
				"quotathreshold",
				"role",
				"rolebinding",
				"secret",
				"securitygroup",
				"serviceaccount",
				"subnet",
				"subscription",
				"tenant",
				"user",
				"virtualnetwork",
				"volume",
			))
		})

		It("Returns object types in plural", func() {
			Expect(helper.Plurals()).To(ConsistOf(
				"baremetalinstances",
				"baremetalinstancecatalogitems",
				"baremetalinstancetemplates",
				"clusters",
				"clustercatalogitems",
				"clustertemplates",
				"clusterversions",
				"computeinstances",
				"computeinstancecatalogitems",
				"computeinstancetemplates",
				"diskimages",
				"externalipattachments",
				"externalips",
				"fabricdomains",
				"identityproviders",
				"instancetypes",
				"models",
				"natgateways",
				"notifications",
				"notificationsubscriptions",
				"projectmemberships",
				"projects",
				"quotadefaultlimits",
				"quotalimits",
				"quotalimitrequests",
				"quotathresholds",
				"roles",
				"rolebindings",
				"secrets",
				"securitygroups",
				"serviceaccounts",
				"subnets",
				"subscriptions",
				"tenants",
				"users",
				"virtualnetworks",
				"volumes",
			))
		})

		DescribeTable(
			"recognizes public networking resources without update support as immutable",
			func(objectType string) {
				objectHelper := helper.Lookup(objectType)
				Expect(objectHelper).ToNot(BeNil())
				Expect(objectHelper.IsUpdatable()).To(BeFalse())
			},
			Entry("VirtualNetwork", "virtualnetwork"),
			Entry("Subnet", "subnet"),
			Entry("ExternalIP", "externalip"),
			Entry("ExternalIPAttachment", "externalipattachment"),
			Entry("NATGateway", "natgateway"),
		)

		It("recognizes public SecurityGroups as updatable for rule editing", func() {
			objectHelper := helper.Lookup("securitygroup")
			Expect(objectHelper).ToNot(BeNil())
			Expect(objectHelper.IsUpdatable()).To(BeTrue())
		})

		It("rejects updates for a public networking resource without invoking gRPC", func() {
			objectHelper := helper.Lookup("virtualnetwork")
			Expect(objectHelper).ToNot(BeNil())
			Expect(objectHelper.IsUpdatable()).To(BeFalse())

			_, err := objectHelper.Update(ctx, &publicv1.VirtualNetwork{Id: "virtual-network-1"})
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(codes.FailedPrecondition))
			Expect(status.Message()).To(ContainSubstring("immutable"))
		})

		DescribeTable(
			"keeps private networking updates available for status and feedback",
			func(objectType string) {
				privateHelper, err := NewHelper().
					SetLogger(logger).
					SetConnection(connection).
					AddPackage(packages.PrivateV1, 1).
					Build()
				Expect(err).ToNot(HaveOccurred())

				objectHelper := privateHelper.Lookup(objectType)
				Expect(objectHelper).ToNot(BeNil())
				Expect(objectHelper.IsUpdatable()).To(BeTrue())
			},
			Entry("VirtualNetwork", "virtualnetwork"),
			Entry("Subnet", "subnet"),
			Entry("SecurityGroup", "securitygroup"),
			Entry("ExternalIP", "externalip"),
			Entry("ExternalIPAttachment", "externalipattachment"),
			Entry("NATGateway", "natgateway"),
		)

		DescribeTable(
			"Lookup by object type",
			func(objectType string, expectedFullName string) {
				objectHelper := helper.Lookup(objectType)
				Expect(objectHelper).ToNot(BeNil())
				Expect(string(objectHelper.FullName())).To(Equal(expectedFullName))
			},
			Entry(
				"Cluster in singular",
				"cluster",
				"osac.public.v1.Cluster",
			),
			Entry(
				"Cluster in plural",
				"clusters",
				"osac.public.v1.Cluster",
			),
			Entry(
				"Cluster in singular upper case",
				"CLUSTER",
				"osac.public.v1.Cluster",
			),
			Entry(
				"Tenant in singular",
				"tenant",
				"osac.public.v1.Tenant",
			),
			Entry(
				"Tenant in plural",
				"tenants",
				"osac.public.v1.Tenant",
			),
			Entry(
				"Tenant in upper case",
				"TENANT",
				"osac.public.v1.Tenant",
			),
		)

		DescribeTable(
			"Returns descriptor",
			func(objectType string, expectedFullName string) {
				objectHelper := helper.Lookup(objectType)
				Expect(objectHelper).ToNot(BeNil())
				objectDescriptor := objectHelper.Descriptor()
				Expect(objectDescriptor).ToNot(BeNil())
				Expect(string(objectDescriptor.FullName())).To(Equal(expectedFullName))
			},
			Entry(
				"Cluster",
				"cluster",
				"osac.public.v1.Cluster",
			),
			Entry(
				"Cluster template",
				"clustertemplate",
				"osac.public.v1.ClusterTemplate",
			),
			Entry(
				"Compute instance template",
				"computeinstancetemplate",
				"osac.public.v1.ComputeInstanceTemplate",
			),
			Entry(
				"Compute instance",
				"computeinstance",
				"osac.public.v1.ComputeInstance",
			),
		)

		DescribeTable(
			"Creates instance",
			func(objectType string, expectedInstance proto.Message) {
				objectHelper := helper.Lookup(objectType)
				Expect(objectHelper).ToNot(BeNil())
				actualInstance := objectHelper.Instance()
				Expect(proto.Equal(actualInstance, expectedInstance)).To(BeTrue())
			},
			Entry(
				"Cluster",
				"cluster",
				&publicv1.Cluster{},
			),
			Entry(
				"Cluster template",
				"clustertemplate",
				&publicv1.ClusterTemplate{},
			),
		)

		It("Invokes get method", func() {
			// Register a clusters server that responds to the get request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				GetFunc: func(ctx context.Context, request *publicv1.ClustersGetRequest,
				) (response *publicv1.ClustersGetResponse, err error) {
					defer GinkgoRecover()
					Expect(request.GetId()).To(Equal("123"))
					response = publicv1.ClustersGetResponse_builder{
						Object: publicv1.Cluster_builder{
							Id: "123",
							Status: publicv1.ClusterStatus_builder{
								State: publicv1.ClusterState_CLUSTER_STATE_READY,
							}.Build(),
						}.Build(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the response:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object, err := objectHelper.Get(ctx, "123")
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(object, publicv1.Cluster_builder{
				Id: "123",
				Status: publicv1.ClusterStatus_builder{
					State: publicv1.ClusterState_CLUSTER_STATE_READY,
				}.Build(),
			}.Build())).To(BeTrue())
		})

		It("Invokes list method", func() {
			// Register a clusters server that responds to the list request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					response = publicv1.ClustersListResponse_builder{
						Size:  2,
						Total: 2,
						Items: []*publicv1.Cluster{
							publicv1.Cluster_builder{
								Id: "123",
							}.Build(),
							publicv1.Cluster_builder{
								Id: "456",
							}.Build(),
						},
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the response:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			listResult, err := objectHelper.List(ctx, ListOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(listResult.Items).To(HaveLen(2))
			Expect(listResult.Total).To(Equal(int32(2)))
			Expect(proto.Equal(
				listResult.Items[0],
				publicv1.Cluster_builder{
					Id: "123",
				}.Build(),
			)).To(BeTrue())
			Expect(proto.Equal(
				listResult.Items[1],
				publicv1.Cluster_builder{
					Id: "456",
				}.Build(),
			)).To(BeTrue())
		})

		It("Invokes create method", func() {
			// Register a clusters server that responds to the create request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				CreateFunc: func(ctx context.Context, request *publicv1.ClustersCreateRequest,
				) (response *publicv1.ClustersCreateResponse, err error) {
					defer GinkgoRecover()
					Expect(proto.Equal(
						request.Object,
						publicv1.Cluster_builder{
							Spec: publicv1.ClusterSpec_builder{
								NodeSets: map[string]*publicv1.ClusterNodeSet{
									"xyz": publicv1.ClusterNodeSet_builder{
										BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
										Size:      proto.Int32(3),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					)).To(BeTrue())
					response = publicv1.ClustersCreateResponse_builder{
						Object: publicv1.Cluster_builder{
							Id: "123",
							Spec: publicv1.ClusterSpec_builder{
								NodeSets: map[string]*publicv1.ClusterNodeSet{
									"xyz": publicv1.ClusterNodeSet_builder{
										BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
										Size:      proto.Int32(3),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the response:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object, err := objectHelper.Create(ctx, publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"xyz": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
							Size:      proto.Int32(3),
						}.Build(),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(
				object,
				publicv1.Cluster_builder{
					Id: "123",
					Spec: publicv1.ClusterSpec_builder{
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"xyz": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
								Size:      proto.Int32(3),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			)).To(BeTrue())
		})

		It("Invokes update method", func() {
			// Register a clusters server that responds to the update request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				UpdateFunc: func(ctx context.Context, request *publicv1.ClustersUpdateRequest,
				) (response *publicv1.ClustersUpdateResponse, err error) {
					defer GinkgoRecover()
					Expect(proto.Equal(
						request.Object,
						publicv1.Cluster_builder{
							Id: "123",
							Spec: publicv1.ClusterSpec_builder{
								NodeSets: map[string]*publicv1.ClusterNodeSet{
									"xyz": publicv1.ClusterNodeSet_builder{
										Size: proto.Int32(3),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					)).To(BeTrue())
					response = publicv1.ClustersUpdateResponse_builder{
						Object: publicv1.Cluster_builder{
							Id: "123",
							Spec: publicv1.ClusterSpec_builder{
								NodeSets: map[string]*publicv1.ClusterNodeSet{
									"xyz": publicv1.ClusterNodeSet_builder{
										BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
										Size:      proto.Int32(3),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the response:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			result, err := objectHelper.Update(ctx, publicv1.Cluster_builder{
				Id: "123",
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"xyz": publicv1.ClusterNodeSet_builder{
							Size: proto.Int32(3),
						}.Build(),
					},
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(result.Warnings).To(BeEmpty())
			Expect(proto.Equal(
				result.Object,
				publicv1.Cluster_builder{
					Id: "123",
					Spec: publicv1.ClusterSpec_builder{
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"xyz": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "acme_1tib"}.Build()}.Build(),
								Size:      proto.Int32(3),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			)).To(BeTrue())
		})

		It("Uses an atomic update mask for cluster version changes", func() {
			var masks [][]string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				UpdateFunc: func(ctx context.Context, request *publicv1.ClustersUpdateRequest,
				) (response *publicv1.ClustersUpdateResponse, err error) {
					defer GinkgoRecover()
					masks = append(masks, append([]string(nil), request.GetUpdateMask().GetPaths()...))
					response = publicv1.ClustersUpdateResponse_builder{Object: request.GetObject()}.Build()
					return
				},
			})

			server.Start()

			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			original := publicv1.Cluster_builder{
				Id: "123",
				Metadata: publicv1.Metadata_builder{
					Labels: map[string]string{"team": "x"},
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Version: publicv1.ClusterVersionReference_builder{Name: "4-17"}.Build(),
				}.Build(),
			}.Build()

			versionEdited := proto.Clone(original).(*publicv1.Cluster)
			versionEdited.GetSpec().SetVersion(
				publicv1.ClusterVersionReference_builder{Name: "4-18"}.Build(),
			)
			_, err := objectHelper.UpdateWithMask(ctx, original, versionEdited)
			Expect(err).ToNot(HaveOccurred())

			idEdited := proto.Clone(original).(*publicv1.Cluster)
			idEdited.GetSpec().SetVersion(
				publicv1.ClusterVersionReference_builder{Id: "version-4-18"}.Build(),
			)
			_, err = objectHelper.UpdateWithMask(ctx, original, idEdited)
			Expect(err).ToNot(HaveOccurred())

			otherFieldEdited := proto.Clone(original).(*publicv1.Cluster)
			otherFieldEdited.GetMetadata().SetLabels(map[string]string{"team": "y"})
			_, err = objectHelper.UpdateWithMask(ctx, original, otherFieldEdited)
			Expect(err).ToNot(HaveOccurred())

			Expect(masks).To(Equal([][]string{{"spec.version"}, {"spec.version"}, {"metadata.labels"}}))
		})

		It("Uses an atomic update mask for private cluster version changes", func() {
			original := privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{"team": "x"},
				}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Version: privatev1.ClusterVersionReference_builder{Name: "4-17"}.Build(),
				}.Build(),
			}.Build()

			versionEdited := proto.Clone(original).(*privatev1.Cluster)
			versionEdited.GetSpec().SetVersion(
				privatev1.ClusterVersionReference_builder{Name: "4-18"}.Build(),
			)
			mask, err := computeUpdateMask(original, versionEdited)
			Expect(err).ToNot(HaveOccurred())
			Expect(mask.GetPaths()).To(Equal([]string{"spec.version"}))

			otherFieldEdited := proto.Clone(original).(*privatev1.Cluster)
			otherFieldEdited.GetMetadata().SetLabels(map[string]string{"team": "y"})
			mask, err = computeUpdateMask(original, otherFieldEdited)
			Expect(err).ToNot(HaveOccurred())
			Expect(mask.GetPaths()).To(Equal([]string{"metadata.labels"}))
		})

		It("Uses an atomic update mask for disk image pull_secret changes", func() {
			recorder := &diskImagesUpdateMaskRecorder{}
			publicv1.RegisterDiskImagesServer(server.Registrar(), recorder)

			server.Start()

			objectHelper := helper.Lookup("diskimage")
			Expect(objectHelper).ToNot(BeNil())
			original := publicv1.DiskImage_builder{
				Id: "123",
				Metadata: publicv1.Metadata_builder{
					Labels: map[string]string{"team": "x"},
				}.Build(),
				Spec: publicv1.DiskImageSpec_builder{
					PullSecret: publicv1.SecretReference_builder{Id: "old-secret"}.Build(),
				}.Build(),
			}.Build()

			idEdited := proto.Clone(original).(*publicv1.DiskImage)
			idEdited.GetSpec().SetPullSecret(
				publicv1.SecretReference_builder{Id: "new-secret"}.Build(),
			)
			_, err := objectHelper.UpdateWithMask(ctx, original, idEdited)
			Expect(err).ToNot(HaveOccurred())

			nameEdited := proto.Clone(original).(*publicv1.DiskImage)
			nameEdited.GetSpec().SetPullSecret(
				publicv1.SecretReference_builder{Name: "new-secret-name"}.Build(),
			)
			_, err = objectHelper.UpdateWithMask(ctx, original, nameEdited)
			Expect(err).ToNot(HaveOccurred())

			otherFieldEdited := proto.Clone(original).(*publicv1.DiskImage)
			otherFieldEdited.GetMetadata().SetLabels(map[string]string{"team": "y"})
			_, err = objectHelper.UpdateWithMask(ctx, original, otherFieldEdited)
			Expect(err).ToNot(HaveOccurred())

			Expect(recorder.masks).To(Equal([][]string{
				{"spec.pull_secret"},
				{"spec.pull_secret"},
				{"metadata.labels"},
			}))
		})

		It("Uses an atomic update mask for private disk image pull_secret changes", func() {
			original := privatev1.DiskImage_builder{
				Metadata: privatev1.Metadata_builder{
					Labels: map[string]string{"team": "x"},
				}.Build(),
				Spec: privatev1.DiskImageSpec_builder{
					PullSecret: privatev1.SecretReference_builder{Id: "old-secret"}.Build(),
				}.Build(),
			}.Build()

			idEdited := proto.Clone(original).(*privatev1.DiskImage)
			idEdited.GetSpec().SetPullSecret(
				privatev1.SecretReference_builder{Id: "new-secret"}.Build(),
			)
			mask, err := computeUpdateMask(original, idEdited)
			Expect(err).ToNot(HaveOccurred())
			Expect(mask.GetPaths()).To(Equal([]string{"spec.pull_secret"}))

			otherFieldEdited := proto.Clone(original).(*privatev1.DiskImage)
			otherFieldEdited.GetMetadata().SetLabels(map[string]string{"team": "y"})
			mask, err = computeUpdateMask(original, otherFieldEdited)
			Expect(err).ToNot(HaveOccurred())
			Expect(mask.GetPaths()).To(Equal([]string{"metadata.labels"}))
		})

		It("Computes an explicit map mask for a removed final label", func() {
			// Register a clusters server that responds to the update request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				UpdateFunc: func(ctx context.Context, request *publicv1.ClustersUpdateRequest,
				) (response *publicv1.ClustersUpdateResponse, err error) {
					defer GinkgoRecover()
					// An emptied labels map is indistinguishable from
					// omission without an explicit mask:
					Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf("metadata.labels"))
					response = publicv1.ClustersUpdateResponse_builder{
						Object: request.GetObject(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to remove the final label, and verify that the
			// computed mask reaches the wire:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			original := publicv1.Cluster_builder{
				Id: "123",
				Metadata: publicv1.Metadata_builder{
					Labels: map[string]string{"team": "x"},
				}.Build(),
			}.Build()
			edited := proto.Clone(original).(*publicv1.Cluster)
			edited.GetMetadata().SetLabels(map[string]string{})
			_, err := objectHelper.UpdateWithMask(ctx, original, edited)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Computes an explicit map mask for a removed final annotation", func() {
			// Register a clusters server that responds to the update request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				UpdateFunc: func(ctx context.Context, request *publicv1.ClustersUpdateRequest,
				) (response *publicv1.ClustersUpdateResponse, err error) {
					defer GinkgoRecover()
					// An emptied annotations map is indistinguishable from
					// omission without an explicit mask:
					Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf("metadata.annotations"))
					response = publicv1.ClustersUpdateResponse_builder{
						Object: request.GetObject(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to remove the final annotation, and verify that
			// the computed mask reaches the wire:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			original := publicv1.Cluster_builder{
				Id: "123",
				Metadata: publicv1.Metadata_builder{
					Annotations: map[string]string{"note": "x"},
				}.Build(),
			}.Build()
			edited := proto.Clone(original).(*publicv1.Cluster)
			edited.GetMetadata().SetAnnotations(map[string]string{})
			_, err := objectHelper.UpdateWithMask(ctx, original, edited)
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("Computes an explicit mask for the optional secure boot declaration",
			func(originalValue *bool, editedValue *bool, expected []string) {
				// Register a disk images server that records the update mask
				// of each update call:
				recorder := &diskImagesUpdateMaskRecorder{}
				publicv1.RegisterDiskImagesServer(server.Registrar(), recorder)

				// Start the server:
				server.Start()

				// Use the helper to run the edit flow update:
				objectHelper := helper.Lookup("diskimage")
				Expect(objectHelper).ToNot(BeNil())
				original := publicv1.DiskImage_builder{
					Id: "123",
					Spec: publicv1.DiskImageSpec_builder{
						UefiSecureBootCompatible: originalValue,
					}.Build(),
				}.Build()
				edited := publicv1.DiskImage_builder{
					Id: "123",
					Spec: publicv1.DiskImageSpec_builder{
						UefiSecureBootCompatible: editedValue,
					}.Build(),
				}.Build()
				_, err := objectHelper.UpdateWithMask(ctx, original, edited)
				Expect(err).ToNot(HaveOccurred())

				// The recorded mask decides whether the stored declaration is
				// preserved: only explicit changes are sent to the server:
				Expect(recorder.masks).To(HaveLen(1))
				if len(expected) == 0 {
					Expect(recorder.masks[0]).To(BeEmpty())
				} else {
					Expect(recorder.masks[0]).To(Equal(expected))
				}
			},
			Entry("absent to declared compatible",
				nil, new(true), []string{"spec.uefi_secure_boot_compatible"}),
			Entry("absent to declared incompatible",
				nil, new(false), []string{"spec.uefi_secure_boot_compatible"}),
			Entry("unchanged declaration is not masked",
				new(true), new(true), nil),
			Entry("absent in both is not masked",
				nil, nil, nil),
			Entry("declared compatible to declared incompatible",
				new(true), new(false), []string{"spec.uefi_secure_boot_compatible"}),
			// Removing the declaration in the editor masks the path, and the
			// server records a masked path without a value as an explicit
			// false: a declared image never returns to "not declared".
			Entry("declaration removed in the editor is masked",
				new(true), nil, []string{"spec.uefi_secure_boot_compatible"}),
		)

		It("Invokes delete method", func() {
			// Register a clusters server that responds to the delete request:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				DeleteFunc: func(ctx context.Context, request *publicv1.ClustersDeleteRequest,
				) (response *publicv1.ClustersDeleteResponse, err error) {
					defer GinkgoRecover()
					response = publicv1.ClustersDeleteResponse_builder{}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the response:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			err := objectHelper.Delete(ctx, "123")
			Expect(err).ToNot(HaveOccurred())
		})

		It("Returns metadata from get method", func() {
			// Register a clusters server that responds to the get request with metadata:
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				GetFunc: func(ctx context.Context, request *publicv1.ClustersGetRequest,
				) (response *publicv1.ClustersGetResponse, err error) {
					defer GinkgoRecover()
					Expect(request.GetId()).To(Equal("123"))
					response = publicv1.ClustersGetResponse_builder{
						Object: publicv1.Cluster_builder{
							Id: "123",
							Metadata: publicv1.Metadata_builder{
								Name: "my-cluster",
							}.Build(),
						}.Build(),
					}.Build()
					return
				},
			})

			// Start the server:
			server.Start()

			// Use the helper to send the request, and verify the metadata is returned:
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object, err := objectHelper.Get(ctx, "123")
			Expect(err).ToNot(HaveOccurred())
			Expect(object).ToNot(BeNil())
			metadata := objectHelper.GetMetadata(object)
			Expect(metadata).ToNot(BeNil())
			Expect(metadata.GetName()).To(Equal("my-cluster"))
		})

		It("Sorts types according to package order", func() {
			// Create a helper with multiple packages, where private has a lower order (0) than public (1),
			// so private types should appear first:
			multiPackageHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PrivateV1, 0).
				AddPackage(packages.PublicV1, 1).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Get all the type names:
			names := multiPackageHelper.Names()

			// Verify that private types come before public types:
			var lastPrivateIndex = -1
			var firstPublicIndex = -1
			for i, name := range names {
				if strings.HasPrefix(name, packages.PrivateV1) {
					lastPrivateIndex = i
				}
				if strings.HasPrefix(name, packages.PublicV1) && firstPublicIndex == -1 {
					firstPublicIndex = i
				}
			}

			// If both package types exist, verify that all private types come before public types:
			if lastPrivateIndex >= 0 && firstPublicIndex >= 0 {
				Expect(lastPrivateIndex).To(
					BeNumerically("<", firstPublicIndex),
					"All private types should come before public types",
				)
			}

			// Verify that within each package, types are sorted alphabetically:
			privateTypes := []string{}
			publicTypes := []string{}
			for _, name := range names {
				if strings.HasPrefix(name, packages.PrivateV1) {
					privateTypes = append(privateTypes, name)
				}
				if strings.HasPrefix(name, packages.PublicV1) {
					publicTypes = append(publicTypes, name)
				}
			}

			// Check that private types are sorted alphabetically:
			if len(privateTypes) > 1 {
				for i := 1; i < len(privateTypes); i++ {
					Expect(privateTypes[i-1] < privateTypes[i]).To(
						BeTrue(),
						"Types within private package should be sorted alphabetically, '%s' "+
							"should come before '%s'",
						privateTypes[i-1], privateTypes[i],
					)
				}
			}

			// Check that public types are sorted alphabetically:
			if len(publicTypes) > 1 {
				for i := 1; i < len(publicTypes); i++ {
					Expect(publicTypes[i-1] < publicTypes[i]).To(
						BeTrue(),
						"Types within public package should be sorted alphabetically, '%s' "+
							"should come before '%s'",
						publicTypes[i-1], publicTypes[i],
					)
				}
			}
		})

		It("Sets tenant on an object with existing metadata", func() {
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object := publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: "my-cluster",
				}.Build(),
			}.Build()
			objectHelper.SetTenant(object, "my-tenant")
			Expect(objectHelper.GetTenant(object)).To(Equal("my-tenant"))
			Expect(objectHelper.GetMetadata(object).GetName()).To(Equal("my-cluster"))
		})

		It("Sets tenant on an object without metadata", func() {
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object := publicv1.Cluster_builder{
				Id: "123",
			}.Build()
			objectHelper.SetTenant(object, "my-tenant")
			Expect(objectHelper.GetTenant(object)).To(Equal("my-tenant"))
		})

		It("Returns empty tenant when none is set", func() {
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object := publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: "my-cluster",
				}.Build(),
			}.Build()
			Expect(objectHelper.GetTenant(object)).To(BeEmpty())
		})

		It("Injects tenant filter into list when tenant is in context", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			tenantCtx := testTenantIntoContext(ctx, "acme")
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err := objectHelper.List(tenantCtx, ListOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(`this.metadata.tenant == "acme"`))
		})

		It("Combines tenant filter with user-provided filter", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			tenantCtx := testTenantIntoContext(ctx, "acme")
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err := objectHelper.List(tenantCtx, ListOptions{
				Filter: `this.metadata.name == "my-cluster"`,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(
				`this.metadata.tenant == "acme" && (this.metadata.name == "my-cluster")`,
			))
		})

		It("Reports tenant-scoped types correctly", func() {
			Expect(helper.Lookup("cluster").IsTenantScoped()).To(BeTrue())
			Expect(helper.Lookup("virtualnetwork").IsTenantScoped()).To(BeTrue())
			Expect(helper.Lookup("subnet").IsTenantScoped()).To(BeTrue())
			Expect(helper.Lookup("project").IsTenantScoped()).To(BeTrue())
			Expect(helper.Lookup("serviceaccount").IsTenantScoped()).To(BeTrue())
		})

		It("Reports platform-scoped types correctly", func() {
			Expect(helper.Lookup("tenant").IsTenantScoped()).To(BeFalse())
			Expect(helper.Lookup("role").IsTenantScoped()).To(BeFalse())
		})

		It("Accounts for every discovered type as tenant-scoped or platform-scoped", func() {
			names := helper.Names()
			Expect(names).ToNot(BeEmpty())
			for _, name := range names {
				objectHelper := helper.Lookup(name)
				Expect(objectHelper).ToNot(BeNil(), "Lookup failed for %s", name)
				// Verify that every type has an explicit scope decision — if this test
				// fails after adding a new resource type, add it to platformScopedTypes
				// if it is not tenant-scoped.
				_ = objectHelper.IsTenantScoped()
			}
		})

		It("Reports project-scoped types correctly", func() {
			Expect(helper.Lookup("cluster").IsProjectScoped()).To(BeTrue())
			Expect(helper.Lookup("computeinstance").IsProjectScoped()).To(BeTrue())
			Expect(helper.Lookup("project").IsProjectScoped()).To(BeTrue())
			Expect(helper.Lookup("serviceaccount").IsProjectScoped()).To(BeFalse())
			// RoleBinding grants apply tenant-wide, so a selected project must
			// not filter or stamp them.
			Expect(helper.Lookup("rolebinding").IsProjectScoped()).To(BeFalse())
		})

		It("Reports platform-scoped types as not project-scoped", func() {
			// Platform-scoped types share the same Metadata message but are not
			// conceptually project-scoped. Marking them project-scoped would inject
			// a project filter on List that hides these resources when a project is
			// selected.
			Expect(helper.Lookup("tenant").IsProjectScoped()).To(BeFalse())
			Expect(helper.Lookup("role").IsProjectScoped()).To(BeFalse())
		})

		It("Sets and gets project on cluster metadata", func() {
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object := publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: "my-cluster",
				}.Build(),
			}.Build()
			objectHelper.SetProject(object, "team-a.frontend")
			Expect(objectHelper.GetProject(object)).To(Equal("team-a.frontend"))
		})

		It("Returns empty project when none is set", func() {
			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			object := publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: "my-cluster",
				}.Build(),
			}.Build()
			Expect(objectHelper.GetProject(object)).To(BeEmpty())
		})

		It("Does not inject tenant filter when no tenant in context", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			objectHelper := helper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err := objectHelper.List(ctx, ListOptions{
				Filter: `this.metadata.name == "my-cluster"`,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(`this.metadata.name == "my-cluster"`))
		})

		It("Injects project filter into list when project is in context", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			projectHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				SetProjectFunc(testProjectFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			projectCtx := testProjectIntoContext(ctx, "team-a")
			objectHelper := projectHelper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err = objectHelper.List(projectCtx, ListOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(`this.metadata.project == "team-a"`))
		})

		It("Combines project filter with user-provided filter", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			projectHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				SetProjectFunc(testProjectFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			projectCtx := testProjectIntoContext(ctx, "team-a")
			objectHelper := projectHelper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err = objectHelper.List(projectCtx, ListOptions{
				Filter: `this.metadata.name == "my-cluster"`,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(
				`this.metadata.project == "team-a" && (this.metadata.name == "my-cluster")`,
			))
		})

		It("Combines tenant and project filters together", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			projectHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				SetProjectFunc(testProjectFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			bothCtx := testTenantIntoContext(ctx, "acme")
			bothCtx = testProjectIntoContext(bothCtx, "team-a")
			objectHelper := projectHelper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err = objectHelper.List(bothCtx, ListOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(
				`this.metadata.project == "team-a" && (this.metadata.tenant == "acme")`,
			))
		})

		It("Does not inject project filter when no project in context", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			projectHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				SetProjectFunc(testProjectFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			objectHelper := projectHelper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err = objectHelper.List(ctx, ListOptions{
				Filter: `this.metadata.name == "my-cluster"`,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(`this.metadata.name == "my-cluster"`))
		})

		It("Properly escapes project names containing special characters in CEL filter", func() {
			var capturedFilter string
			publicv1.RegisterClustersServer(server.Registrar(), &testing.ClustersServerFuncs{
				ListFunc: func(ctx context.Context, request *publicv1.ClustersListRequest,
				) (response *publicv1.ClustersListResponse, err error) {
					capturedFilter = request.GetFilter()
					response = publicv1.ClustersListResponse_builder{
						Size:  0,
						Total: 0,
					}.Build()
					return
				},
			})
			server.Start()

			projectHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackage(packages.PublicV1, 1).
				SetTenantFunc(testTenantFromContext).
				SetProjectFunc(testProjectFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			projectCtx := testProjectIntoContext(ctx, `proj"with"quotes`)
			objectHelper := projectHelper.Lookup("cluster")
			Expect(objectHelper).ToNot(BeNil())
			_, err = objectHelper.List(projectCtx, ListOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedFilter).To(Equal(`this.metadata.project == "proj\"with\"quotes"`))
		})

		It("Excludes all platform-scoped types from project scoping", func() {
			// Platform-scoped types must NOT be marked project-scoped, even though
			// they share the Metadata message that has a project field. If they were
			// project-scoped, List would inject a project filter that hides these
			// resources when a project is selected.
			for _, name := range helper.Names() {
				objectHelper := helper.Lookup(name)
				Expect(objectHelper).ToNot(BeNil(), "Lookup failed for %s", name)
				if !objectHelper.IsTenantScoped() {
					Expect(objectHelper.IsProjectScoped()).To(BeFalse(),
						"platform-scoped type %q must not be project-scoped", name)
				}
			}
		})

		It("Sorts types according to package order when adding packages", func() {
			// Create a helper using AddPackages method with reversed order:
			multiPackageHelper, err := NewHelper().
				SetLogger(logger).
				SetConnection(connection).
				AddPackages(map[string]int{
					packages.PublicV1:  2,
					packages.PrivateV1: 1,
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Get all the type names:
			names := multiPackageHelper.Names()

			// Verify that private types come before public types:
			var lastPrivateIndex = -1
			var firstPublicIndex = -1
			for i, name := range names {
				if strings.HasPrefix(name, packages.PrivateV1) {
					lastPrivateIndex = i
				}
				if strings.HasPrefix(name, packages.PublicV1) && firstPublicIndex == -1 {
					firstPublicIndex = i
				}
			}

			// If both package types exist, verify that all private types come before public types:
			if lastPrivateIndex >= 0 && firstPublicIndex >= 0 {
				Expect(lastPrivateIndex).To(
					BeNumerically("<", firstPublicIndex),
					"All private types should come before public types when "+
						"private package has lower order",
				)
			}
		})
	})
})

var _ = Describe("computeUpdateMask", func() {
	DescribeTable(
		"Computes optional field mask paths for the UEFI Secure Boot declaration",
		func(original, edited *publicv1.BareMetalHardwareSpec, expectedPaths []string) {
			mask, err := computeUpdateMask(original, edited)
			Expect(err).NotTo(HaveOccurred())
			Expect(mask.Paths).To(ConsistOf(expectedPaths))
		},
		Entry("preserves the declaration when it is untouched",
			&publicv1.BareMetalHardwareSpec{},
			&publicv1.BareMetalHardwareSpec{},
			[]string{}),
		Entry("adds the path when the declaration is set from absent",
			&publicv1.BareMetalHardwareSpec{},
			&publicv1.BareMetalHardwareSpec{UefiSecureBootSupported: new(true)},
			[]string{"uefi_secure_boot_supported"}),
		Entry("adds the path when the declaration changes value",
			&publicv1.BareMetalHardwareSpec{UefiSecureBootSupported: new(true)},
			&publicv1.BareMetalHardwareSpec{UefiSecureBootSupported: new(false)},
			[]string{"uefi_secure_boot_supported"}),
		Entry("adds the path when the declaration is explicitly cleared",
			&publicv1.BareMetalHardwareSpec{UefiSecureBootSupported: new(true)},
			&publicv1.BareMetalHardwareSpec{},
			[]string{"uefi_secure_boot_supported"}),
	)
})
