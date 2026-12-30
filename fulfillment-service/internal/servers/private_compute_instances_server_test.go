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
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func equalComputeInstanceDiskStatus(actual, expected *privatev1.ComputeInstanceStatus) bool {
	actualDiskStatus := privatev1.ComputeInstanceStatus_builder{
		Volumes:            actual.GetVolumes(),
		VolumeRegistration: actual.GetVolumeRegistration(),
	}.Build()
	expectedDiskStatus := privatev1.ComputeInstanceStatus_builder{
		Volumes:            expected.GetVolumes(),
		VolumeRegistration: expected.GetVolumeRegistration(),
	}.Build()
	return proto.Equal(actualDiskStatus, expectedDiskStatus)
}

var _ = DescribeTable("ComputeInstance disk image source validation",
	func(sourceType privatev1.SourceType, sourceRef string, digest *string) {
		const imageID = "selected-image"
		const imageName = "vm-disk-image"
		images, err := dao.NewGenericDAO[*privatev1.DiskImage]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())
		_, err = images.Create().SetObject(privatev1.DiskImage_builder{
			Id:       imageID,
			Metadata: privatev1.Metadata_builder{Name: imageName, Tenant: testTenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				SourceType:   sourceType,
				SourceRef:    sourceRef,
				Sha256Digest: digest,
				Lifecycle:    privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
				Architecture: []privatev1.Architecture{
					privatev1.Architecture_ARCHITECTURE_AMD64,
				},
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				DiskImage: privatev1.DiskImageReference_builder{Id: imageID}.Build(),
			}.Build(),
		}.Build()
		server := &PrivateComputeInstancesServer{diskImagesDao: images}
		image, _, err := server.validateDiskImage(ctx, instance)

		Expect(err).NotTo(HaveOccurred())
		Expect(image.GetId()).To(Equal(imageID))
		Expect(instance.GetSpec().GetDiskImage().GetName()).To(Equal(imageName))
	},
	Entry("accepts an OCI registry image without a digest",
		privatev1.SourceType_SOURCE_TYPE_REGISTRY, "quay.io/containerdisks/fedora:41", (*string)(nil)),
	Entry("accepts an HTTP URL image",
		privatev1.SourceType_SOURCE_TYPE_HTTP_URL, "https://images.example.com/fedora.qcow2",
		new("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")),
)

var _ = DescribeTable("ComputeInstance boot volume minimum",
	func(minimum *int32, sizeGiB int32, message string) {
		image := privatev1.DiskImage_builder{
			Spec: privatev1.DiskImageSpec_builder{MinimumBootVolumeSizeGib: minimum}.Build(),
		}.Build()

		err := validateBootVolumeSize(image, sizeGiB)
		if message == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		Expect(grpcstatus.Convert(err).Message()).To(Equal(message))
	},
	Entry("allows an image without a minimum", (*int32)(nil), int32(20), ""),
	Entry("reports both sizes when below the minimum", new(int32(30)), int32(20),
		"This disk image requires at least 30 GiB. The boot volume is set to 20 GiB."),
	Entry("allows the minimum size", new(int32(30)), int32(30), ""),
	Entry("allows a size above the minimum", new(int32(30)), int32(40), ""),
)

var _ = Describe("Private compute instances server", func() {
	BeforeEach(func() {
		seedReadyDefaultNetworking(testTenant, 0)
	})

	var defaultTestNetworkClass *privatev1.NetworkClass

	BeforeEach(func() {
		var err error
		networkClassesDao, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_ = networkClassesDao
		fabricManager := "test-strategy"
		k8sManager := "test-k8s-manager"
		class, err := reuseNetworkClassDAO.Create().SetObject(privatev1.NetworkClass_builder{
			FabricManager: fabricManager,
			K8SManager:    &k8sManager,
			Metadata:      privatev1.Metadata_builder{Name: "test-network-class", Tenant: testTenant}.Build(),
			Status: privatev1.NetworkClassStatus_builder{
				State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		defaultTestNetworkClass = class.GetObject()

		// Create a default test virtual network and subnet for tests that don't explicitly create one:
		vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		vn := privatev1.VirtualNetwork_builder{
			Id: "test-vnet",
			Metadata: privatev1.Metadata_builder{
				Name:   "test-vnet",
				Tenant: testTenant,
				Labels: map[string]string{defaultLabel: "true"},
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
		}.Build()

		_, err = vnDao.Create().SetObject(vn).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		subnet := privatev1.Subnet_builder{
			Id: "test-subnet",
			Metadata: privatev1.Metadata_builder{
				Name:   "test-subnet-default",
				Tenant: testTenant,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				Ipv4Cidr:       new("10.0.0.0/24"),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()

		_, err = subnetsDao.Create().SetObject(subnet).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = securityGroupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
			Id: "test-sg-default",
			Metadata: privatev1.Metadata_builder{
				Name:   "test-sg-default",
				Tenant: testTenant,
				Labels: map[string]string{defaultLabel: "true"},
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Create a default DiskImage for tests that reference "test-disk-image" in template spec_defaults:
		diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = diskImagesDao.Create().SetObject(
			privatev1.DiskImage_builder{
				Id: "test-disk-image",
				Metadata: privatev1.Metadata_builder{
					Name:   "test-disk-image",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.DiskImageSpec_builder{
					Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
				}.Build(),
			}.Build(),
		).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	// Helper function to use the NetworkClass created with the default test fixtures.
	createTestNetworkClass := func(_ context.Context) *privatev1.NetworkClass {
		return defaultTestNetworkClass
	}

	// Helper function to create a VirtualNetwork for test setup
	var vnNameSeq int
	createTestVirtualNetwork := func(ctx context.Context, networkClassID string, isDefault ...bool) *privatev1.VirtualNetwork {
		vnNameSeq++
		vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		labels := map[string]string{}
		if len(isDefault) > 0 && isDefault[0] {
			labels[defaultLabel] = "true"
		}
		vn := privatev1.VirtualNetwork_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   fmt.Sprintf("test-vn-%d", vnNameSeq),
				Tenant: testTenant,
				Labels: labels,
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{
				Ipv4Cidr: new("10.0.0.0/16"),
			}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
			}.Build(),
		}.Build()

		response, err := vnDao.Create().SetObject(vn).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	// Helper function to create a Subnet with specified state
	var subnetNameSeq int
	createTestSubnetWithHub := func(ctx context.Context, vnID string, state privatev1.SubnetState, hubID string, isDefault ...bool) *privatev1.Subnet {
		subnetNameSeq++
		subnetDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		labels := map[string]string{}
		name := fmt.Sprintf("test-sn-%d", subnetNameSeq)
		if len(isDefault) > 0 && isDefault[0] {
			labels[defaultLabel] = "true"
			name = defaultSubnetName
		}
		subnet := privatev1.Subnet_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   name,
				Tenant: testTenant,
				Labels: labels,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
				Ipv4Cidr:       new("10.0.1.0/24"),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: state,
				Hub:   hubID,
			}.Build(),
		}.Build()

		response, err := subnetDao.Create().SetObject(subnet).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}
	createTestSubnet := func(ctx context.Context, vnID string, state privatev1.SubnetState, isDefault ...bool) *privatev1.Subnet {
		return createTestSubnetWithHub(ctx, vnID, state, "network-hub-a", isDefault...)
	}

	// Helper function to create a SecurityGroup with specified state
	var sgNameSeq int
	createTestSecurityGroupWithHub := func(ctx context.Context, vnID string, state privatev1.SecurityGroupState, hubID string, isDefault ...bool) *privatev1.SecurityGroup {
		sgNameSeq++
		sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		labels := map[string]string{}
		if len(isDefault) > 0 && isDefault[0] {
			labels[defaultLabel] = "true"
		}
		sg := privatev1.SecurityGroup_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   fmt.Sprintf("test-sg-%d", sgNameSeq),
				Tenant: testTenant,
				Labels: labels,
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: state,
				Hub:   hubID,
			}.Build(),
		}.Build()

		response, err := sgDao.Create().SetObject(sg).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}
	createTestSecurityGroup := func(ctx context.Context, vnID string, state privatev1.SecurityGroupState, isDefault ...bool) *privatev1.SecurityGroup {
		return createTestSecurityGroupWithHub(ctx, vnID, state, "network-hub-a", isDefault...)
	}

	Describe("Builder", func() {
		It("Creates server with logger", func() {
			server, err := NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Doesn't create server without logger", func() {
			server, err := NewPrivateComputeInstancesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateComputeInstancesServer

		BeforeEach(func() {
			var err error

			// Create the server:
			server, err = NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create a default InstanceType for tests that need it:
			instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = instanceTypesDao.Create().SetObject(
				privatev1.InstanceType_builder{
					Id: "standard-4-16",
					Metadata: privatev1.Metadata_builder{
						Name:   "standard-4-16",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 16,
						State:     privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			storageTiersDao, err := dao.NewGenericDAO[*privatev1.StorageTier]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = storageTiersDao.Create().SetObject(
				privatev1.StorageTier_builder{
					Id: "standard",
					Metadata: privatev1.Metadata_builder{
						Name:   "standard",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "Standard storage tier",
					}.Build(),
					Status: privatev1.StorageTierStatus_builder{
						State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		// Helper function to create a template
		createTemplate := func(templateID string) {
			// Create a template DAO to insert a template
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create default values for parameters
			cpuDefault, err := anypb.New(wrapperspb.Int32(1))
			Expect(err).ToNot(HaveOccurred())
			memoryDefault, err := anypb.New(wrapperspb.Int32(2))
			Expect(err).ToNot(HaveOccurred())

			template := privatev1.ComputeInstanceTemplate_builder{
				Id:          templateID,
				Title:       "Test Template",
				Description: "Test template for validation",
				Metadata: privatev1.Metadata_builder{
					Name:   strings.ReplaceAll(templateID, ".", "-"),
					Tenant: testTenant,
				}.Build(),
				Parameters: []*privatev1.ComputeInstanceTemplateParameterDefinition{
					{
						Name:        "cpu_count",
						Title:       "CPU Count",
						Description: "Number of vCPUs",
						Required:    false,
						Type:        "type.googleapis.com/google.protobuf.Int32Value",
						Default:     cpuDefault,
					},
					{
						Name:        "memory_gb",
						Title:       "Memory (GB)",
						Description: "Amount of memory in GB",
						Required:    false,
						Type:        "type.googleapis.com/google.protobuf.Int32Value",
						Default:     memoryDefault,
					},
				},
				SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
					DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
					BootDisk: privatev1.ComputeInstanceDisk_builder{
						SizeGib:     proto.Int32(10),
						StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
					}.Build(),
					RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				}.Build(),
			}.Build()

			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		createComputeInstanceWithStatus := func(name string, status *privatev1.ComputeInstanceStatus,
			additionalDisks ...*privatev1.ComputeInstanceDisk) *privatev1.ComputeInstance {
			templateID := name + "-template"
			createTemplate(templateID)
			spec := privatev1.ComputeInstanceSpec_builder{
				Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
					}.Build(),
				},
			}.Build()
			if len(additionalDisks) > 0 {
				spec.SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{Items: additionalDisks}.Build())
			}
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec:     spec,
					Status:   status,
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}
		additionalDisk := func() *privatev1.ComputeInstanceDisk {
			return privatev1.ComputeInstanceDisk_builder{
				SizeGib:     proto.Int32(20),
				StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
			}.Build()
		}

		createUserDataSecret := func() *privatev1.Secret {
			result, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("userdata-%s", uuid.NewString()[:8]),
					Tenant: testTenant,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_USER_DATA,
				Data: map[string][]byte{userDataSecretDataKey: []byte("#cloud-config")},
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			return result.GetObject()
		}

		It("Rejects a defaulted network attachment when the tenant default networking is not ready", func() {
			createTemplate("gate-not-ready")

			tenantsDao := fixtureDAO[*privatev1.Tenant]()
			tenantResponse, err := tenantsDao.Get().SetId(testTenant).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			tenant := tenantResponse.GetObject()
			tenant.GetStatus().SetConditions([]*privatev1.TenantCondition{
				privatev1.TenantCondition_builder{
					Type:    privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
					Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason:  proto.String("ResourcesPending"),
					Message: proto.String(tenantDefaultNetworkingPendingDetail),
				}.Build(),
			})
			_, err = tenantsDao.Update().SetObject(tenant).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("gate-not-ready-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "gate-not-ready"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(grpcstatus.Convert(err).Message()).To(Equal(tenantDefaultNetworkingPendingMessage))
		})

		Describe("CaaS VM worker creation", func() {
			var cluster *privatev1.Cluster
			var worker *privatev1.ComputeInstance

			BeforeEach(func() {
				createTemplate("vm-worker-template")
				clusterResponse, err := fixtureDAO[*privatev1.Cluster]().Create().SetObject(privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "vm-worker-cluster", Tenant: testTenant}.Build(),
					Spec:     privatev1.ClusterSpec_builder{}.Build(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				cluster = clusterResponse.GetObject()
				worker = privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "vm-worker", Tenant: testTenant}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "vm-worker-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "test-sg-default"}.Build(),
								},
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						Cluster: privatev1.ClusterLocalReference_builder{Id: cluster.GetId()}.Build(),
						NodeSet: proto.String("workers"),
					}.Build(),
				}.Build()
			})

			DescribeTable("authorizes automatic Cluster SecurityGroups", func(sameCluster, workerRequest bool, wantCode grpccodes.Code) {
				groupClusterID := cluster.GetId()
				if !sameCluster {
					groupClusterID = "another-cluster"
				}
				groupResponse, err := fixtureDAO[*privatev1.SecurityGroup]().Create().SetObject(privatev1.SecurityGroup_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "cluster-worker-sg", Tenant: testTenant, Creator: systemCreator,
						Labels: map[string]string{autoCreatedLabel: "true", autoCreatedForLabel: groupClusterID, autoCreatedKindLabel: "cluster"},
					}.Build(),
					Spec: privatev1.SecurityGroupSpec_builder{VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build()}.Build(),
					Status: privatev1.SecurityGroupStatus_builder{
						State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, Hub: "network-hub-a",
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				groupID := groupResponse.GetObject().GetId()
				worker.GetSpec().GetNetworkAttachments()[0].GetSecurityGroups()[0].SetId(groupID)
				if !workerRequest {
					worker.SetStatus(nil)
				}
				_, err = server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(wantCode))
			},
				Entry("owning worker", true, true, grpccodes.OK),
				Entry("another Cluster's worker", false, true, grpccodes.FailedPrecondition),
				Entry("standalone instance", true, false, grpccodes.FailedPrecondition),
			)

			Context("with a protected Cluster SSH key", func() {
				var clusterKeyReference *privatev1.SecretReference

				// createKey stores an SSH public key in this tenant's system project.
				createKey := func(name string) *privatev1.SecretReference {
					GinkgoHelper()
					secret, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant, Project: auth.SystemProjectName}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
					}.Build()).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					return canonicalSSHKeySecretReference(secret.GetObject())
				}

				BeforeEach(func() {
					seedTenantProject(testTenant, auth.SystemProjectName)
					clusterKeyReference = createKey("cluster-worker-key")
					cluster.GetSpec().SetSshKey(clusterKeyReference)
					_, err := fixtureDAO[*privatev1.Cluster]().Update().SetObject(cluster).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					worker.GetSpec().SetSshKey(cloneMessage(clusterKeyReference))
				})

				It("inherits the exact stored key", func() {
					created, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(proto.Equal(created.GetObject().GetSpec().GetSshKey(), clusterKeyReference)).To(BeTrue())
				})

				It("rejects another protected key", func() {
					worker.GetSpec().SetSshKey(createKey("another-key"))
					_, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
				})
			})

			It("requires the controller caller", func() {
				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("requires an existing parent", func() {
				worker.GetStatus().GetCluster().SetId(uuid.NewString())
				_, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			})

			It("rejects a worker from another tenant", func() {
				ensureFixtureTenant("another-tenant")
				worker.GetMetadata().SetTenant("another-tenant")
				_, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("rejects a worker from another project", func() {
				seedTenantProject(testTenant, "another-project")
				worker.GetMetadata().SetProject("another-project")
				_, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("rejects a parent with a deletion timestamp", func() {
				clusters := fixtureDAO[*privatev1.Cluster]()
				cluster.GetMetadata().SetFinalizers([]string{"test-worker"})
				_, err := clusters.Update().SetObject(cluster).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				_, err = clusters.Delete().SetId(cluster.GetId()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				_, err = server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			})

			It("rejects a parent in the deleting state", func() {
				cluster.SetStatus(privatev1.ClusterStatus_builder{
					State: privatev1.ClusterState_CLUSTER_STATE_DELETING, StateTransitionTime: timestamppb.Now(),
				}.Build())
				_, err := fixtureDAO[*privatev1.Cluster]().Update().SetObject(cluster).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				_, err = server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			})

			It("keeps provider-disabled workers attachment-free", func() {
				server.settings.ProvisioningEnabled = false
				worker.GetSpec().SetNetworkAttachments(nil)
				created, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(created.GetObject().GetSpec().GetNetworkAttachments()).To(BeEmpty())
			})

			It("rejects tenant attachments when provider networking is disabled", func() {
				server.settings.ProvisioningEnabled = false
				_, err := server.Create(controllerContext(ctx), privatev1.ComputeInstancesCreateRequest_builder{Object: worker}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})
		})

		It("Creates object", func() {
			// Create a template first
			createTemplate("general.small")

			// Create template parameters
			templateParams := make(map[string]*anypb.Any)
			cpuParam, err := anypb.New(wrapperspb.Int32(2))
			Expect(err).ToNot(HaveOccurred())
			templateParams["cpu_count"] = cpuParam

			memoryParam, err := anypb.New(wrapperspb.Int32(4))
			Expect(err).ToNot(HaveOccurred())
			templateParams["memory_gb"] = memoryParam

			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:           privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						TemplateParameters: templateParams,
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("general.small"))
			Expect(object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
		})

		It("Creates an object from a direct template with a canonical user data Secret", func() {
			createTemplate("secret-template")
			secret := createUserDataSecret()

			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "secret-template"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Name: secret.GetMetadata().GetName()}.Build()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetId()))
			Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetName()).To(Equal(secret.GetMetadata().GetName()))
		})

		It("Creates object with additional disks", func() {
			createTemplate("general.small")

			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
							privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
						}}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetSpec().GetAdditionalDisks().GetItems()).To(HaveLen(1))
			Expect(object.GetSpec().GetAdditionalDisks().GetItems()[0].GetSizeGib()).To(Equal(int32(100)))
			Expect(object.GetSpec().GetAdditionalDisks().GetItems()[0].GetStorageTier().GetName()).To(Equal("standard"))
		})

		It("List objects", func() {
			// Create templates and objects:
			const count = 10
			for i := range count {
				templateID := fmt.Sprintf("template-%d", i)
				createTemplate(templateID)

				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
						Status: privatev1.ComputeInstanceStatus_builder{
							State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			// Create templates and objects:
			const count = 10
			for i := range count {
				templateID := fmt.Sprintf("template-limit-%d", i)
				createTemplate(templateID)

				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
						Status: privatev1.ComputeInstanceStatus_builder{
							State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects with limit:
			response, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{
				Limit: new(int32(5)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(5))
		})

		It("List objects with offset", func() {
			// Create templates and objects:
			const count = 10
			for i := range count {
				templateID := fmt.Sprintf("template-offset-%d", i)
				createTemplate(templateID)

				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
						Status: privatev1.ComputeInstanceStatus_builder{
							State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects with offset:
			response, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{
				Offset: new(int32(5)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(5))
		})

		It("Gets object", func() {
			// Create a template first
			createTemplate("general.small")

			// Create an object:
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())
			createdObject := createResponse.GetObject()
			Expect(createdObject).ToNot(BeNil())
			id := createdObject.GetId()
			Expect(id).ToNot(BeEmpty())

			// Get the object:
			getResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
				Id: id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse).ToNot(BeNil())
			object := getResponse.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).To(Equal(id))
			Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("general.small"))
			Expect(object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
		})

		It("Updates object", func() {
			// Create a template first
			createTemplate("general.small")

			// Create an object:
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-compute-instance",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())
			createdObject := createResponse.GetObject()
			Expect(createdObject).ToNot(BeNil())
			id := createdObject.GetId()
			Expect(id).ToNot(BeEmpty())

			// Update the object (only status, template is immutable):
			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Status: privatev1.ComputeInstanceStatus_builder{
						State:               privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
						StateTransitionTime: timestamppb.Now(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"status.state", "status.state_transition_time"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse).ToNot(BeNil())
			object := updateResponse.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).To(Equal(id))
			Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("general.small"))
			Expect(object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		})

		It("preserves the latest status from the locked row for public-view updates", func() {
			createTemplate("locked-status-update-template")
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Name: "locked-status-update"}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "locked-status-update-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						Volumes: []*privatev1.ComputeInstanceVolume{
							privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-before"}.Build(),
						},
						VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "boot",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()
			_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Version:    createResponse.GetObject().GetMetadata().GetVersion(),
						Finalizers: []string{finalizers.Controller},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
				Lock:       true,
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			staleResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			staleCandidate := proto.Clone(staleResponse.GetObject()).(*privatev1.ComputeInstance)

			latestStatus := privatev1.ComputeInstanceStatus_builder{
				Volumes: []*privatev1.ComputeInstanceVolume{
					privatev1.ComputeInstanceVolume_builder{
						DiskKey:  "boot",
						VolumeId: "volume-after-0123456789abcdef-0123456789abcdef0123456789abcdef",
					}.Build(),
				},
				VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
					privatev1.ComputeInstanceVolumeRegistration_builder{
						DiskKey: "boot",
						State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
					}.Build(),
				},
			}.Build()
			_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{Id: id, Status: latestStatus}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"status.volumes", "status.volume_registration"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			staleCandidate.GetSpec().SetRestartRequestedAt(timestamppb.Now())
			updateResponse, err := server.Update(withPublicAPIView(ctx), privatev1.ComputeInstancesUpdateRequest_builder{
				Object: staleCandidate,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetStatus().GetVolumes()[0].GetVolumeId()).To(
				Equal("volume-after-0123456789abcdef-0123456789abcdef0123456789abcdef"))
			Expect(updateResponse.GetObject().GetStatus().GetVolumeRegistration()[0].GetState()).To(
				Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))

			restartedServer, err := NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			persisted, err := restartedServer.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(persisted.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
			Expect(persisted.GetObject().GetStatus().GetVolumes()[0].GetVolumeId()).To(
				Equal("volume-after-0123456789abcdef-0123456789abcdef0123456789abcdef"))
			Expect(persisted.GetObject().GetStatus().GetVolumeRegistration()[0].GetState()).To(
				Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))
			Expect(persisted.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("locked-status-update-template"))
		})

		DescribeTable("round-trips empty, partial, and complete disk correlation lists",
			func(volumes []*privatev1.ComputeInstanceVolume, registrations []*privatev1.ComputeInstanceVolumeRegistration,
				additionalDiskCount int) {
				additionalDisks := make([]*privatev1.ComputeInstanceDisk, 0, additionalDiskCount)
				for range additionalDiskCount {
					additionalDisks = append(additionalDisks, additionalDisk())
				}
				created := createComputeInstanceWithStatus("disk-correlation-roundtrip", privatev1.ComputeInstanceStatus_builder{
					Volumes:            volumes,
					VolumeRegistration: registrations,
				}.Build(), additionalDisks...)

				computeInstancesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				persisted, err := computeInstancesDao.Get().SetId(created.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(equalComputeInstanceDiskStatus(
					persisted.GetObject().GetStatus(),
					privatev1.ComputeInstanceStatus_builder{
						Volumes:            volumes,
						VolumeRegistration: registrations,
					}.Build(),
				)).To(BeTrue())
			},
			Entry("zero pairs", []*privatev1.ComputeInstanceVolume(nil), []*privatev1.ComputeInstanceVolumeRegistration(nil), 0),
			Entry("partial pairs", []*privatev1.ComputeInstanceVolume{
				privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build(),
			}, []*privatev1.ComputeInstanceVolumeRegistration{
				privatev1.ComputeInstanceVolumeRegistration_builder{
					DiskKey: "boot",
					State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
				}.Build(),
				privatev1.ComputeInstanceVolumeRegistration_builder{
					DiskKey: "disk-1",
					State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
				}.Build(),
			}, 1),
			Entry("complete pairs", []*privatev1.ComputeInstanceVolume{
				privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build(),
				privatev1.ComputeInstanceVolume_builder{DiskKey: "disk-1", VolumeId: "volume-disk-1"}.Build(),
				privatev1.ComputeInstanceVolume_builder{DiskKey: "disk-2", VolumeId: "volume-disk-2"}.Build(),
			}, []*privatev1.ComputeInstanceVolumeRegistration{
				privatev1.ComputeInstanceVolumeRegistration_builder{
					DiskKey: "boot",
					State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
				}.Build(),
				privatev1.ComputeInstanceVolumeRegistration_builder{
					DiskKey: "disk-1",
					State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
				}.Build(),
				privatev1.ComputeInstanceVolumeRegistration_builder{
					DiskKey: "disk-2",
					State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
				}.Build(),
			}, 2),
		)

		DescribeTable("persists each explicit disk registration outcome",
			func(state privatev1.ComputeInstanceVolumeRegistration_State, hasVolumeID bool) {
				status := privatev1.ComputeInstanceStatus_builder{
					VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
						privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "boot", State: state}.Build(),
					},
				}.Build()
				if hasVolumeID {
					status.SetVolumes([]*privatev1.ComputeInstanceVolume{
						privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build(),
					})
				}

				created := createComputeInstanceWithStatus("disk-registration-outcome", nil)
				_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object:     privatev1.ComputeInstance_builder{Id: created.GetId(), Status: status}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volumes", "status.volume_registration"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				persisted, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(equalComputeInstanceDiskStatus(persisted.GetObject().GetStatus(), status)).To(BeTrue())
			},
			Entry("never attempted", privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED, false),
			Entry("confirmed non-committed failure", privatev1.ComputeInstanceVolumeRegistration_STATE_NON_COMMITTED_FAILURE, false),
			Entry("unknown", privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN, false),
			Entry("resolved", privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED, true),
		)

		It("commits a resolved disk ID and registration outcome in one update", func() {
			created := createComputeInstanceWithStatus("disk-registration-atomic", nil)
			updateStatus := privatev1.ComputeInstanceStatus_builder{
				Volumes: []*privatev1.ComputeInstanceVolume{
					privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-atomic"}.Build(),
				},
				VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
					privatev1.ComputeInstanceVolumeRegistration_builder{
						DiskKey: "boot",
						State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
					}.Build(),
				},
			}.Build()
			_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object:     privatev1.ComputeInstance_builder{Id: created.GetId(), Status: updateStatus}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volumes", "status.volume_registration"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil
			verifyTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
			DeferCleanup(func() {
				Expect(verifyTx.End(verifyCtx)).To(Succeed())
			})

			computeInstancesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			persisted, err := computeInstancesDao.Get().SetId(created.GetId()).Do(verifyCtx)
			Expect(err).ToNot(HaveOccurred())
			Expect(equalComputeInstanceDiskStatus(persisted.GetObject().GetStatus(), updateStatus)).To(BeTrue())
		})

		It("allows only one attempted disk claim for a persisted object version", func() {
			created := createComputeInstanceWithStatus("single-disk-registration-claim", nil)
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil

			versionTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			versionCtx := database.TxIntoContext(context.Background(), versionTx)
			current, err := server.Get(versionCtx, privatev1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			staleVersion := current.GetObject().GetMetadata().GetVersion()
			Expect(versionTx.End(context.Background())).To(Succeed())

			staleClaim := privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: created.GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: staleVersion,
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
							privatev1.ComputeInstanceVolumeRegistration_builder{
								DiskKey: "boot",
								State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
							}.Build(),
						},
						Conditions: []*privatev1.ComputeInstanceCondition{
							privatev1.ComputeInstanceCondition_builder{
								Type:    privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
								Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
								Reason:  proto.String("VolumeRegistrationPending"),
								Message: proto.String("Disk Volume IDs persisted: 0/1; blocked disks: boot; recovery pending."),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volume_registration", "status.conditions"}},
				Lock:       true,
			}.Build()

			firstTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			firstCtx := database.TxIntoContext(context.Background(), firstTx)
			_, err = server.Update(firstCtx, staleClaim)
			Expect(err).ToNot(HaveOccurred())
			Expect(firstTx.End(context.Background())).To(Succeed())

			secondTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			secondCtx := database.TxIntoContext(context.Background(), secondTx)
			_, err = server.Update(secondCtx, staleClaim)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted))
			Expect(secondTx.End(context.Background())).To(Succeed())

			verifyTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
			DeferCleanup(func() {
				Expect(verifyTx.End(verifyCtx)).To(Succeed())
			})
			persisted, err := server.Get(verifyCtx, privatev1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(equalComputeInstanceDiskStatus(
				persisted.GetObject().GetStatus(),
				privatev1.ComputeInstanceStatus_builder{
					VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
						privatev1.ComputeInstanceVolumeRegistration_builder{
							DiskKey: "boot",
							State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
						}.Build(),
					},
				}.Build(),
			)).To(BeTrue())
			Expect(persisted.GetObject().GetStatus().GetConditions()).To(ContainElement(WithTransform(
				func(condition *privatev1.ComputeInstanceCondition) string { return condition.GetReason() },
				Equal("VolumeRegistrationPending"))))
		})

		It("preserves both disk status lists across concurrent masked status updates", func() {
			created := createComputeInstanceWithStatus("concurrent-disk-status", nil)
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil

			firstTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			firstCtx := database.TxIntoContext(context.Background(), firstTx)
			var secondTx database.Tx
			var updateDone chan error
			DeferCleanup(func() {
				if firstTx != nil {
					Expect(firstTx.End(context.Background())).To(Succeed())
					firstTx = nil
				}
				if updateDone != nil {
					select {
					case <-updateDone:
					case <-time.After(10 * time.Second):
					}
				}
				if secondTx != nil {
					Expect(secondTx.End(context.Background())).To(Succeed())
					secondTx = nil
				}
			})

			latestDiskStatus := privatev1.ComputeInstanceStatus_builder{
				Volumes: []*privatev1.ComputeInstanceVolume{
					privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-concurrent"}.Build(),
				},
				VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
					privatev1.ComputeInstanceVolumeRegistration_builder{
						DiskKey: "boot",
						State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
					}.Build(),
				},
			}.Build()
			_, err = server.Update(firstCtx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object:     privatev1.ComputeInstance_builder{Id: created.GetId(), Status: latestDiskStatus}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volumes", "status.volume_registration"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			secondTx, err = tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			secondCtx, cancel := context.WithTimeout(database.TxIntoContext(context.Background(), secondTx), 10*time.Second)
			defer cancel()
			updateDone = make(chan error, 1)
			go func() {
				_, updateErr := server.Update(secondCtx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: created.GetId(),
						Status: privatev1.ComputeInstanceStatus_builder{
							State:               privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
							StateTransitionTime: timestamppb.New(time.Now().Add(time.Minute)),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
				}.Build())
				updateDone <- updateErr
			}()

			Eventually(func() (bool, error) {
				var waiting bool
				err := testPool.QueryRow(context.Background(), `
					select exists (
						select 1
						from pg_stat_activity
						where datname = current_database()
						  and pid <> pg_backend_pid()
						  and state = 'active'
						  and wait_event_type = 'Lock'
						  and cardinality(pg_blocking_pids(pid)) > 0
						  and query ilike '%compute_instances%'
					)
				`).Scan(&waiting)
				return waiting, err
			}, 5*time.Second, 10*time.Millisecond).Should(BeTrue())

			Expect(firstTx.End(context.Background())).To(Succeed())
			firstTx = nil
			Expect(<-updateDone).To(Succeed())
			updateDone = nil
			Expect(secondTx.End(context.Background())).To(Succeed())
			secondTx = nil

			verifyTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			verifyCtx := database.TxIntoContext(context.Background(), verifyTx)
			DeferCleanup(func() {
				Expect(verifyTx.End(verifyCtx)).To(Succeed())
			})
			persisted, err := server.Get(verifyCtx, privatev1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(persisted.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
			Expect(equalComputeInstanceDiskStatus(persisted.GetObject().GetStatus(), latestDiskStatus)).To(BeTrue())
		})

		It("reads legacy status JSON without disk registration fields", func() {
			created := createComputeInstanceWithStatus("legacy-disk-status", privatev1.ComputeInstanceStatus_builder{
				Volumes: []*privatev1.ComputeInstanceVolume{
					privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "old-volume"}.Build(),
				},
				VolumeRegistration: []*privatev1.ComputeInstanceVolumeRegistration{
					privatev1.ComputeInstanceVolumeRegistration_builder{
						DiskKey: "boot",
						State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
					}.Build(),
				},
			}.Build())
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `
				update compute_instances
				set data = jsonb_set(
					data,
					'{status}',
					coalesce(data->'status', '{}'::jsonb) - 'volumes' - 'volume_registration'
				)
				where id = $1`, created.GetId())
			Expect(err).ToNot(HaveOccurred())

			persisted, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(persisted.GetObject().GetStatus().GetVolumes()).To(BeEmpty())
			Expect(persisted.GetObject().GetStatus().GetVolumeRegistration()).To(BeEmpty())
		})

		It("Deletes object", func() {
			// Create a template first
			createTemplate("general.small")

			// Create an object:
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())
			createdObject := createResponse.GetObject()
			Expect(createdObject).ToNot(BeNil())
			id := createdObject.GetId()
			Expect(id).ToNot(BeEmpty())

			// Delete the object:
			deleteResponse, err := server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{
				Id: id,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(id))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			// Verify the object is deleted:
			getResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
				Id: id,
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(getResponse).To(BeNil())
		})

		It("keeps a DELETING ComputeInstance unchanged on a repeated delete", func() {
			createTemplate("general.small")

			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						Finalizers: []string{"test/hold"},
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			first, err := server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetId()).To(Equal(id))
			Expect(first.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			before, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())

			second, err := server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(second.GetObject().GetId()).To(Equal(id))
			Expect(second.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(proto.Equal(first.GetObject(), second.GetObject())).To(BeTrue())

			after, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
		})

		It("Handles non-existent object", func() {
			// Try to get a non-existent object:
			getResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
				Id: "non-existent-id",
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(getResponse).To(BeNil())
		})

		It("Handles empty object in create request", func() {
			// Try to create with nil object:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		It("Handles empty object in update request", func() {
			// Try to update with nil object:
			response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		It("Handles empty ID in get request", func() {
			// Try to get with empty ID:
			response, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		It("Handles empty ID in delete request", func() {
			// Try to delete with empty ID:
			response, err := server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		It("Validates template exists on create", func() {
			// Try to create with non-existent template:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "non-existent-template"}.Build(),
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		It("Rejects changing template on update", func() {
			createTemplate("existing-template")

			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-compute-instance",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "existing-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())

			id := createResponse.GetObject().GetId()

			// Try to change the template:
			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "different-template"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(updateResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("template is immutable"))
		})

		It("Rejects changing template_parameters on update", func() {
			createTemplate("params-template")

			// Create with initial parameters:
			cpuParam, err := anypb.New(wrapperspb.Int32(2))
			Expect(err).ToNot(HaveOccurred())

			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-compute-instance",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:           privatev1.ComputeInstanceTemplateReference_builder{Id: "params-template"}.Build(),
						TemplateParameters: map[string]*anypb.Any{"cpu_count": cpuParam},
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())

			id := createResponse.GetObject().GetId()

			// Try to change template_parameters:
			newCpuParam, err := anypb.New(wrapperspb.Int32(8))
			Expect(err).ToNot(HaveOccurred())

			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:           privatev1.ComputeInstanceTemplateReference_builder{Id: "params-template"}.Build(),
						TemplateParameters: map[string]*anypb.Any{"cpu_count": newCpuParam},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template_parameters"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(updateResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("template parameters are immutable"))
		})

		It("Allows update when template in mask but unchanged", func() {
			createTemplate("same-template")

			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-compute-instance",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "same-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse).ToNot(BeNil())

			id := createResponse.GetObject().GetId()

			// Update with template in mask but same value:
			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "same-template"}.Build(),
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State:               privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
						StateTransitionTime: timestamppb.Now(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template", "status.state", "status.state_transition_time"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse).ToNot(BeNil())
			Expect(updateResponse.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("same-template"))
			Expect(updateResponse.GetObject().GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		})

		It("Rejects changing disk_image on update", func() {
			createTemplate("di-immut-template")

			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-compute-instance",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "di-immut-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			id := createResponse.GetObject().GetId()

			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						DiskImage: &privatev1.DiskImageReference{Id: "different-disk-image"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.disk_image"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(updateResponse).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("disk image is immutable"))
		})

		It("Validates template ID is not empty", func() {
			// Try to create with empty template ID:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: ""}.Build(),
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
		})

		DescribeTable("validates final storage tiers for direct-template creation", func(state string, additional, inherited bool, expected grpccodes.Code) {
			createTemplate("storage-validation-template")
			ref := privatev1.StorageTierReference_builder{Name: "missing-tier"}.Build()
			if state != "missing" {
				tier, err := server.storageTiersDao.Create().SetObject(privatev1.StorageTier_builder{
					Metadata: privatev1.Metadata_builder{Name: "validated-tier", Tenant: auth.SharedTenant, Finalizers: []string{"keep"}}.Build(),
					Status:   privatev1.StorageTierStatus_builder{State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE}.Build(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				switch state {
				case "deleted":
					_, err = server.storageTiersDao.Delete().SetId(tier.GetObject().GetId()).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
				case "inactive":
					tier.GetObject().GetStatus().SetState(privatev1.StorageTierState_STORAGE_TIER_STATE_UNSPECIFIED)
					_, err = server.storageTiersDao.Update().SetObject(tier.GetObject()).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
				}
				ref.SetName("validated-tier")
			}
			disk := privatev1.ComputeInstanceDisk_builder{SizeGib: proto.Int32(20), StorageTier: ref}.Build()
			spec := privatev1.ComputeInstanceSpec_builder{
				Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "storage-validation-template"}.Build(),
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build()}.Build(),
				},
			}.Build()
			if inherited {
				template, err := server.templatesDao.Get().SetId("storage-validation-template").Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				template.GetObject().GetSpecDefaults().SetBootDisk(disk)
				_, err = server.templatesDao.Update().SetObject(template.GetObject()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
			} else if additional {
				spec.SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{disk}}.Build())
			} else {
				spec.SetBootDisk(disk)
			}
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{Metadata: privatev1.Metadata_builder{Name: "validate-tier-vm"}.Build(), Spec: spec}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(expected))
			if expected == grpccodes.OK {
				Expect(response.GetObject().GetSpec().GetBootDisk().GetStorageTier().GetId()).NotTo(BeEmpty())
				Expect(response.GetObject().GetSpec().GetBootDisk().GetStorageTier().GetName()).To(Equal("validated-tier"))
			} else {
				stored, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{Filter: new("this.metadata.name == 'validate-tier-vm'")}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			}
		},
			Entry("missing boot tier", "missing", false, false, grpccodes.NotFound),
			Entry("deleted boot tier", "deleted", false, false, grpccodes.InvalidArgument),
			Entry("inactive boot tier", "inactive", false, false, grpccodes.FailedPrecondition),
			Entry("missing additional tier", "missing", true, false, grpccodes.NotFound),
			Entry("deleted additional tier", "deleted", true, false, grpccodes.InvalidArgument),
			Entry("inactive additional tier", "inactive", true, false, grpccodes.FailedPrecondition),
			Entry("missing inherited tier", "missing", false, true, grpccodes.NotFound),
			Entry("deleted inherited tier", "deleted", false, true, grpccodes.InvalidArgument),
			Entry("inactive inherited tier", "inactive", false, true, grpccodes.FailedPrecondition),
			Entry("canonicalizes an active inherited tier", "active", false, true, grpccodes.OK),
		)

		It("Applies template spec defaults when user omits spec fields", func() {
			createTemplate("defaults-template")

			// Create a compute instance without any spec fields — validation should pass
			// because template defaults cover all required fields.
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "defaults-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())

			spec := response.GetObject().GetSpec()
			// Template defaults should be stored:
			Expect(spec.GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(spec.GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
			Expect(spec.GetDiskImage().GetId()).To(Equal("test-disk-image"))
			Expect(spec.GetBootDisk().GetSizeGib()).To(Equal(int32(10)))
			Expect(spec.GetBootDisk().GetStorageTier().GetName()).To(Equal("standard"))
			// Template reference should be preserved:
			Expect(spec.GetTemplate().GetId()).To(Equal("defaults-template"))
		})

		It("User-provided spec fields override template defaults", func() {
			createTemplate("override-template")

			// Create with user-provided run_strategy (overrides template default):
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:    privatev1.ComputeInstanceTemplateReference_builder{Id: "override-template"}.Build(),
						RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED.Enum(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())

			spec := response.GetObject().GetSpec()
			// User-provided values should be stored:
			Expect(spec.GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))
			// Template defaults should be stored:
			Expect(spec.GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(spec.GetDiskImage().GetId()).To(Equal("test-disk-image"))
			Expect(spec.GetBootDisk().GetSizeGib()).To(Equal(int32(10)))
			Expect(spec.GetBootDisk().GetStorageTier().GetName()).To(Equal("standard"))
		})

		It("Rejects creation when the resolved boot disk storage tier is absent or empty", func() {
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			const templateID = "missing-boot-tier-template"
			_, err = templatesDao.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
				Id:          templateID,
				Title:       "Missing Boot Tier Template",
				Description: "Template with a boot disk but no storage tier",
				Metadata: privatev1.Metadata_builder{
					Name:   templateID,
					Tenant: testTenant,
				}.Build(),
				SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
					DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
					BootDisk: privatev1.ComputeInstanceDisk_builder{
						SizeGib: proto.Int32(10),
					}.Build(),
					RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			for _, bootDisk := range []*privatev1.ComputeInstanceDisk{
				nil,
				privatev1.ComputeInstanceDisk_builder{
					SizeGib:     proto.Int32(20),
					StorageTier: privatev1.StorageTierReference_builder{Name: ""}.Build(),
				}.Build(),
			} {
				name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							BootDisk: bootDisk,
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("boot_disk.storage_tier is required"))

				listResponse, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == '%s'", name)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listResponse.GetSize()).To(Equal(int32(0)))
			}
		})

		It("Rejects creation when an additional disk storage tier is absent or empty", func() {
			createTemplate("additional-tier-template")

			for _, storageTier := range []*privatev1.StorageTierReference{nil, privatev1.StorageTierReference_builder{Name: ""}.Build()} {
				name := fmt.Sprintf("test-%s", uuid.NewString()[:8])
				additionalDisk := privatev1.ComputeInstanceDisk_builder{SizeGib: proto.Int32(50)}
				if storageTier != nil {
					additionalDisk.StorageTier = storageTier
				}
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "additional-tier-template"}.Build(),
							AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
								additionalDisk.Build(),
							}}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("additional_disks[0].storage_tier is required"))

				listResponse, err := server.List(ctx, privatev1.ComputeInstancesListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == '%s'", name)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listResponse.GetSize()).To(Equal(int32(0)))
			}
		})

		It("Rejects creation when required spec fields are missing", func() {
			// Create a template WITHOUT spec defaults:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			template := privatev1.ComputeInstanceTemplate_builder{
				Id:          "no-defaults-template",
				Title:       "No Defaults Template",
				Description: "Template without spec defaults",
				Metadata: privatev1.Metadata_builder{
					Name:   "no-defaults-template",
					Tenant: testTenant,
				}.Build(),
			}.Build()
			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a compute instance without user-provided spec fields:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "no-defaults-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())

			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("boot_disk"))
			Expect(status.Message()).To(ContainSubstring("image"))
			Expect(status.Message()).To(ContainSubstring("instance_type"))
			Expect(status.Message()).To(ContainSubstring("run_strategy"))
		})

		It("Accepts creation when user provides all required fields without template defaults", func() {
			// Create a template WITHOUT spec defaults:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			template := privatev1.ComputeInstanceTemplate_builder{
				Id:          "bare-template",
				Title:       "Bare Template",
				Description: "Template without defaults",
				Metadata: privatev1.Metadata_builder{
					Name:   "bare-template",
					Tenant: testTenant,
				}.Build(),
			}.Build()
			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create with all required fields provided by user:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "bare-template"}.Build(),
						InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
						DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
						BootDisk: privatev1.ComputeInstanceDisk_builder{
							SizeGib:     proto.Int32(20),
							StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
						}.Build(),
						RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("standard-4-16"))
		})

		It("Partial defaults plus partial user input satisfies validation", func() {
			// Create a template with only some spec defaults:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			template := privatev1.ComputeInstanceTemplate_builder{
				Id:          "partial-defaults-template",
				Title:       "Partial Defaults Template",
				Description: "Template with partial spec defaults",
				Metadata: privatev1.Metadata_builder{
					Name:   "partial-defaults-template",
					Tenant: testTenant,
				}.Build(),
				SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
					RunStrategy:  privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				}.Build(),
			}.Build()
			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// User provides the remaining required fields:
			response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "partial-defaults-template"}.Build(),
						DiskImage: &privatev1.DiskImageReference{Id: "test-disk-image"},
						BootDisk: privatev1.ComputeInstanceDisk_builder{
							SizeGib:     proto.Int32(20),
							StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
						}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())

			spec := response.GetObject().GetSpec()
			// Template defaults should be stored:
			Expect(spec.GetInstanceType().GetId()).To(Equal("standard-4-16"))
			Expect(spec.GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
			// User-provided fields should be stored:
			Expect(spec.GetDiskImage().GetId()).To(Equal("test-disk-image"))
			Expect(spec.GetBootDisk().GetSizeGib()).To(Equal(int32(20)))
		})

		Describe("Catalog item", func() {
			var catalogItemsDao *dao.GenericDAO[*privatev1.ComputeInstanceCatalogItem]

			BeforeEach(func() {
				var err error
				catalogItemsDao, err = dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				// Backing template for the catalog items created below, with full
				// spec_defaults so catalog-item creation succeeds for the right
				// reason (defaults resolved from the template), not because
				// required-field validation was skipped.
				createTemplate("ci-template-id")
			})

			createCICatalogItem := func(id string, published bool, fields *privatev1.ComputeInstanceCatalogItemFields) {
				_, err := catalogItemsDao.Create().SetObject(
					privatev1.ComputeInstanceCatalogItem_builder{
						Id: id,
						Metadata: privatev1.Metadata_builder{
							Name:   id + "-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Test CI Catalog Item",
						Published: published,
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-id"}.Build(),
						Fields:    fields,
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			It("Creates compute instance with catalog item", func() {
				createCICatalogItem("ci-cat-happy", true, nil)

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-happy"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetId()).ToNot(BeEmpty())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("ci-template-id"))
				Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal("ci-cat-happy"))
			})

			It("applies validated protected SSH-key policies for tenant instance creation", func() {
				seedTenantProject(testTenant, "system")
				secretName := "catalog-tenant-protected-key"
				secretID := "catalog-tenant-protected-key"
				secretDAO, err := dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).NotTo(HaveOccurred())
				_, err = secretDAO.Create().SetObject(privatev1.Secret_builder{
					Id: secretID,
					Metadata: privatev1.Metadata_builder{
						Name: secretName, Tenant: testTenant, Project: "system",
					}.Build(),
					Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				catalogServer, err := NewPrivateComputeInstanceCatalogItemsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).NotTo(HaveOccurred())
				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
					Return(collections.NewSet(testTenant), nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
					Return(testTenant, nil).AnyTimes()
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(auth.TotalVisibility(), nil).AnyTimes()
				secretStore := vault.NewMockSecretStore(ctrl)
				tenantServer, err := NewPrivateComputeInstancesServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					SetSecretStore(secretStore).
					Build()
				Expect(err).NotTo(HaveOccurred())
				tenantUserCtx := jwtSubjectContext(ctx, &auth.Subject{
					User: "tenant-user", Tenants: collections.NewSet(testTenant),
				})

				protectedReference := privatev1.SecretReference_builder{
					Id: secretID, Name: secretName, Project: "system",
					Tenant: testTenant,
				}.Build()
				for _, policyKind := range []string{"locked", "editable default"} {
					var keyPolicy *privatev1.FullSecretReferenceFieldPolicy
					if policyKind == "locked" {
						keyPolicy = privatev1.FullSecretReferenceFieldPolicy_builder{
							Locked: cloneMessage(protectedReference),
						}.Build()
					} else {
						keyPolicy = privatev1.FullSecretReferenceFieldPolicy_builder{
							Editable: privatev1.EditableFullSecretReferenceField_builder{
								DefaultValue: cloneMessage(protectedReference),
							}.Build(),
						}.Build()
					}
					catalogItemID := "ci-cat-protected-key-" + strings.ReplaceAll(policyKind, " ", "-")
					createdCatalogItem, err := catalogServer.Create(ctx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
						Object: privatev1.ComputeInstanceCatalogItem_builder{
							Metadata:  privatev1.Metadata_builder{Name: catalogItemID, Tenant: testTenant}.Build(),
							Title:     "Catalog item with a protected SSH key",
							Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-id"}.Build(),
							Published: true,
							Fields:    privatev1.ComputeInstanceCatalogItemFields_builder{SshKey: keyPolicy}.Build(),
						}.Build(),
					}.Build())
					Expect(err).NotTo(HaveOccurred())

					secretStore.EXPECT().Fetch(gomock.Any(), testTenant, "system", secretName).
						Return(map[string][]byte{"public_key": []byte(testSSHPublicKey)}, nil)
					createdInstance, err := tenantServer.Create(tenantUserCtx, privatev1.ComputeInstancesCreateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Metadata: privatev1.Metadata_builder{Name: "instance-" + catalogItemID}.Build(),
							Spec: privatev1.ComputeInstanceSpec_builder{
								CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{
									Id: createdCatalogItem.GetObject().GetId(),
								}.Build(),
								NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
									privatev1.ComputeNetworkAttachment_builder{
										Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build())
					Expect(err).NotTo(HaveOccurred(), "tenant provisioning should use the key configured by the Catalog Item")
					Expect(createdInstance.GetObject().GetSpec().GetSshKey()).To(Equal(protectedReference))
				}

				// A caller-supplied protected reference does not inherit the Catalog Item's trust.
				editablePolicy := privatev1.FullSecretReferenceFieldPolicy_builder{
					Editable: privatev1.EditableFullSecretReferenceField_builder{
						DefaultValue: cloneMessage(protectedReference),
					}.Build(),
				}.Build()
				catalogItem, err := catalogServer.Create(ctx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.ComputeInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: "ci-cat-protected-key-caller-supplied", Tenant: testTenant}.Build(),
						Title:     "Catalog item with an editable protected SSH key",
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-id"}.Build(),
						Published: true,
						Fields:    privatev1.ComputeInstanceCatalogItemFields_builder{SshKey: editablePolicy}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				_, err = tenantServer.Create(tenantUserCtx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "instance-caller-supplied-protected-key"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: catalogItem.GetObject().GetId()}.Build(),
							SshKey:      cloneMessage(protectedReference),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			})

			It("Materializes a catalog item and user data Secret during dry run without persisting", func() {
				createCICatalogItem("ci-cat-secret", true, nil)
				secret := createUserDataSecret()

				response, err := server.Create(dryRunCtx(), privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem:    privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-secret"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Name: secret.GetMetadata().GetName()}.Build()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetId()))
				_, err = server.generic.dao.Get().SetId(response.GetObject().GetId()).Do(ctx)
				Expect(err).To(HaveOccurred())
			})

			DescribeTable("honors catalog user-data policies and explicit none", func(catalogSource string, editable, explicitNone bool) {
				By("preparing a catalog user-data policy")
				source := privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build()
				switch catalogSource {
				case "inline":
				case "none":
					source = &privatev1.UserDataSource{}
				case "secret":
					secret := createUserDataSecret()
					source = privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()}.Build()
				default:
					Fail("unknown catalog source: " + catalogSource)
				}
				policy := privatev1.UserDataSourceFieldPolicy_builder{Locked: source}.Build()
				if editable {
					policy.SetEditable(privatev1.EditableUserDataSourceField_builder{DefaultValue: source}.Build())
				}
				By("saving the policy through the catalog API")
				catalogs, err := NewPrivateComputeInstanceCatalogItemsServer().SetLogger(logger).
					SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
				Expect(err).NotTo(HaveOccurred())
				catalog, err := catalogs.Create(ctx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.ComputeInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: "ci-cat-explicit-none"}.Build(),
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-id"}.Build(),
						Published: true,
						Fields:    privatev1.ComputeInstanceCatalogItemFields_builder{UserDataSource: policy}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				var callerSource *privatev1.UserDataSource
				if explicitNone {
					callerSource = &privatev1.UserDataSource{}
				}
				By("creating with omitted or explicitly empty user data")
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "catalog-explicit-none"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem:    privatev1.ComputeInstanceCatalogItemReference_builder{Id: catalog.GetObject().GetId()}.Build(),
							UserDataSource: callerSource,
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build()}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				if !editable && explicitNone {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					return
				}
				Expect(err).NotTo(HaveOccurred())
				By("reading the instance back through the API")
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: response.GetObject().GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				for _, instance := range []*privatev1.ComputeInstance{response.GetObject(), stored.GetObject()} {
					actual := instance.GetSpec().GetUserDataSource()
					Expect(actual).NotTo(BeNil())
					if explicitNone || catalogSource == "none" {
						Expect(actual.HasInline()).To(BeFalse())
						Expect(actual.HasSecret()).To(BeFalse())
					} else if catalogSource == "secret" {
						Expect(actual.GetSecret().GetId()).To(Equal(source.GetSecret().GetId()))
					} else {
						Expect(actual.GetInline()).To(Equal("#cloud-config"))
					}
				}
			},
				Entry("inherits omitted inline default", "inline", true, false),
				Entry("inherits omitted Secret default", "secret", true, false),
				Entry("inherits an explicitly empty default", "none", true, false),
				Entry("inherits locked empty user data", "none", false, false),
				Entry("opts out of inline default", "inline", true, true),
				Entry("opts out of Secret default", "secret", true, true),
				Entry("rejects overriding locked inline", "inline", false, true),
				Entry("rejects overriding locked Secret", "secret", false, true),
				Entry("rejects overriding locked empty user data", "none", false, true),
			)

			It("Applies the whole user data source catalog policy to caller Secrets", func() {
				secret := createUserDataSecret()
				for _, editable := range []bool{false, true} {
					source := privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build()
					policy := privatev1.UserDataSourceFieldPolicy_builder{Locked: source}.Build()
					if editable {
						policy.SetEditable(privatev1.EditableUserDataSourceField_builder{DefaultValue: source}.Build())
					}
					catalogItemID := fmt.Sprintf("ci-cat-userdata-%t", editable)
					createCICatalogItem(catalogItemID, true, privatev1.ComputeInstanceCatalogItemFields_builder{
						UserDataSource: policy,
					}.Build())

					response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
							Spec: privatev1.ComputeInstanceSpec_builder{
								CatalogItem:    privatev1.ComputeInstanceCatalogItemReference_builder{Id: catalogItemID}.Build(),
								UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()}.Build(),
								NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
									privatev1.ComputeNetworkAttachment_builder{
										Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build())
					if !editable {
						Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
						Expect(err.Error()).To(ContainSubstring("user_data_source: field is not editable"))
						continue
					}
					Expect(err).ToNot(HaveOccurred())
					Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetId()))
					Expect(response.GetObject().GetSpec().GetUserDataSource().HasInline()).To(BeFalse())
				}
			})

			DescribeTable("checks catalog-provided Secret against the final caller-selected OS", func(
				family privatev1.GuestOSFamily, secretType privatev1.SecretType, sourceLocked, invalid bool,
			) {
				image, err := server.diskImagesDao.Get().SetId("test-disk-image").Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				image.GetObject().GetSpec().SetGuestOsFamily(privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX)
				_, err = server.diskImagesDao.Update().SetObject(image.GetObject()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				selectedImage, err := server.diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
					Id: "caller-selected-image",
					Metadata: privatev1.Metadata_builder{
						Name: "caller-selected-image", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, GuestOsFamily: family,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				secret := createUserDataSecret()
				secret.SetType(secretType)
				secret.SetData(map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
				_, err = server.secretsDao.Update().SetObject(secret).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				source := privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()}.Build()
				policy := privatev1.UserDataSourceFieldPolicy_builder{Locked: source}.Build()
				if !sourceLocked {
					policy = privatev1.UserDataSourceFieldPolicy_builder{
						Editable: privatev1.EditableUserDataSourceField_builder{DefaultValue: source}.Build(),
					}.Build()
				}
				catalogs, err := NewPrivateComputeInstanceCatalogItemsServer().SetLogger(logger).
					SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
				Expect(err).NotTo(HaveOccurred())
				catalog, err := catalogs.Create(ctx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.ComputeInstanceCatalogItem_builder{
						Metadata:  privatev1.Metadata_builder{Name: "secret-only-catalog", Tenant: testTenant}.Build(),
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-id"}.Build(),
						Published: true,
						Fields:    privatev1.ComputeInstanceCatalogItemFields_builder{UserDataSource: policy}.Build(),
					}.Build(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "catalog-secret-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: catalog.GetObject().GetId()}.Build(),
							DiskImage:   privatev1.DiskImageReference_builder{Id: "caller-selected-image"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build()}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				if invalid {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("expected " + userDataSecretTypeForImage(selectedImage.GetObject()).String()))
					return
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetId()))
				Expect(response.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal("caller-selected-image"))
			},
				Entry("Windows with locked Windows Secret", privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS, privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, true, false),
				Entry("Linux with default regular Secret", privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX, privatev1.SecretType_SECRET_TYPE_USER_DATA, false, false),
				Entry("rejects regular default for Windows", privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS, privatev1.SecretType_SECRET_TYPE_USER_DATA, false, true),
				Entry("rejects locked Windows Secret for Linux", privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX, privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, true, true),
			)

			DescribeTable("handles caller user data when a Windows image overrides Linux catalog defaults", func(sourceMode string) {
				image, err := server.diskImagesDao.Get().SetId("test-disk-image").Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				image.GetObject().GetSpec().SetGuestOsFamily(privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX)
				_, err = server.diskImagesDao.Update().SetObject(image.GetObject()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				_, err = server.diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
					Id: "caller-selected-windows-image",
					Metadata: privatev1.Metadata_builder{
						Name: "caller-selected-windows-image", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						Lifecycle:     privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
						GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())

				secret := createUserDataSecret()
				createCICatalogItem("ci-cat-linux-defaults", true, privatev1.ComputeInstanceCatalogItemFields_builder{
					DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
						Editable: privatev1.EditableDiskImageReferenceField_builder{
							DefaultValue: privatev1.DiskImageReference_builder{Id: "test-disk-image"}.Build(),
						}.Build(),
					}.Build(),
					UserDataSource: privatev1.UserDataSourceFieldPolicy_builder{
						Editable: privatev1.EditableUserDataSourceField_builder{
							DefaultValue: privatev1.UserDataSource_builder{
								Secret: privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())

				var callerSource *privatev1.UserDataSource
				var callerSecret *privatev1.Secret
				switch sourceMode {
				case "omitted":
				case "none":
					callerSource = &privatev1.UserDataSource{}
				case "inline":
					callerSource = privatev1.UserDataSource_builder{Inline: new("<unattend><settings/></unattend>")}.Build()
				case "invalid-inline":
					callerSource = privatev1.UserDataSource_builder{Inline: new("<unattend>")}.Build()
				case "secret":
					callerSecret = createUserDataSecret()
					callerSecret.SetType(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA)
					callerSecret.SetData(map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
					_, err = server.secretsDao.Update().SetObject(callerSecret).Do(ctx)
					Expect(err).NotTo(HaveOccurred())
					callerSource = privatev1.UserDataSource_builder{
						Secret: privatev1.SecretLocalReference_builder{Id: callerSecret.GetId()}.Build(),
					}.Build()
				default:
					Fail("unknown caller source mode: " + sourceMode)
				}
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "windows-catalog-override"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem:    privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-linux-defaults"}.Build(),
							DiskImage:      privatev1.DiskImageReference_builder{Id: "caller-selected-windows-image"}.Build(),
							UserDataSource: callerSource,
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				switch sourceMode {
				case "omitted":
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("expected SECRET_TYPE_WINDOWS_USER_DATA"))
					return
				case "invalid-inline":
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("user_data_source.inline is not well-formed XML"))
					return
				}
				Expect(err).NotTo(HaveOccurred())

				stored, err := server.generic.dao.Get().SetId(response.GetObject().GetId()).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				for _, object := range []*privatev1.ComputeInstance{response.GetObject(), stored.GetObject()} {
					source := object.GetSpec().GetUserDataSource()
					switch sourceMode {
					case "none":
						Expect(source).NotTo(BeNil())
						Expect(source.HasInline()).To(BeFalse())
						Expect(source.HasSecret()).To(BeFalse())
					case "inline":
						Expect(source.GetInline()).To(Equal("<unattend><settings/></unattend>"))
					case "secret":
						Expect(source.GetSecret().GetId()).To(Equal(callerSecret.GetId()))
						Expect(source.GetSecret().GetName()).To(Equal(callerSecret.GetMetadata().GetName()))
					}
					Expect(object.GetSpec().GetDiskImage().GetId()).To(Equal("caller-selected-windows-image"))
				}
			},
				Entry("rejects the incompatible inherited Secret when user data is omitted", "omitted"),
				Entry("preserves explicit none for a Windows image", "none"),
				Entry("retains caller-provided inline data instead of the catalog Secret", "inline"),
				Entry("rejects malformed caller-provided inline data", "invalid-inline"),
				Entry("retains a compatible caller-provided Secret instead of the catalog Secret", "secret"),
			)

			It("Creates compute instance with catalog item specified by name", func() {
				createCICatalogItem("ci-cat-byname", true, nil)

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Name: "ci-cat-byname-name"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("ci-template-id"))
			})

			It("Fails when catalog item not found", func() {
				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "nonexistent"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(Equal(
					"catalog item 'nonexistent' not found",
				))
			})

			It("Fails when catalog item is not published", func() {
				createCICatalogItem("ci-cat-unpub", false, nil)

				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-unpub"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(Equal(
					"catalog item 'ci-cat-unpub' is not published",
				))
			})

			It("Fails when catalog item does not reference a template", func() {
				_, err := catalogItemsDao.Create().SetObject(
					privatev1.ComputeInstanceCatalogItem_builder{
						Id: "ci-cat-no-template",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-cat-no-template-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item without template",
						Published: true,
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-no-template"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					"catalog item 'ci-cat-no-template' does not reference a template",
				))
			})

			It("Fails when both catalog_item and template are set", func() {
				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "any-catalog-item"}.Build(),
							Template:    privatev1.ComputeInstanceTemplateReference_builder{Id: "some-template"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("catalog_item and template are mutually exclusive"))
			})

			It("Rejects changing catalog_item on update", func() {
				createCICatalogItem("ci-cat-immut", true, nil)

				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-immut"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: object.GetId(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "different-catalog-item"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.catalog_item"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					"cannot change spec.catalog_item from 'ci-cat-immut' to 'different-catalog-item': catalog item is immutable",
				))
			})

			It("Rejects creation via catalog item when template has no spec defaults", func() {
				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:    "ci-template-no-defaults",
						Title: "Template without spec defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-template-no-defaults",
							Tenant: testTenant,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ComputeInstanceCatalogItem_builder{
						Id: "ci-cat-no-defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-cat-no-defaults-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item without defaults",
						Published: true,
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-no-defaults"}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-no-defaults"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("instance_type"))
				Expect(status.Message()).To(ContainSubstring("image"))
				Expect(status.Message()).To(ContainSubstring("boot_disk"))
				Expect(status.Message()).To(ContainSubstring("run_strategy"))
			})

			It("Validates instance_type from template spec_defaults via catalog item", func() {
				// Create a template with instance_type in spec_defaults:
				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:    "ci-template-with-it",
						Title: "Template with instance type",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-template-with-it",
							Tenant: testTenant,
						}.Build(),
						SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "nonexistent-instance-type"}.Build(),
							DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(10),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item pointing to that template:
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ComputeInstanceCatalogItem_builder{
						Id: "ci-cat-with-it",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-cat-with-it-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item with IT",
						Published: true,
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-with-it"}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create via catalog item — should fail because instance type doesn't exist:
				_, err = server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-with-it"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(ContainSubstring("nonexistent-instance-type"))
			})

			It("Creates compute instance when template spec_defaults has valid instance_type", func() {
				// Create a template with instance_type in spec_defaults
				// (the "standard-4-16" instance type is already created by BeforeEach):
				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:    "ci-template-valid-it",
						Title: "Template with valid instance type",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-template-valid-it",
							Tenant: testTenant,
						}.Build(),
						SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
							DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(10),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item pointing to that template:
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ComputeInstanceCatalogItem_builder{
						Id: "ci-cat-valid-it",
						Metadata: privatev1.Metadata_builder{
							Name:   "ci-cat-valid-it-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item with valid IT",
						Published: true,
						Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: "ci-template-valid-it"}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create via catalog item — should succeed:
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: "ci-cat-valid-it"}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("ci-template-valid-it"))
				Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal("ci-cat-valid-it"))
			})
		})
	})

	Describe("Network validation", func() {
		BeforeEach(func() {
			clearSeededDefaultNetworking(testTenant)
		})

		var (
			server         *PrivateComputeInstancesServer
			template       *privatev1.ComputeInstanceTemplate
			networkClass   *privatev1.NetworkClass
			virtualNetwork *privatev1.VirtualNetwork
		)

		BeforeEach(func() {
			var err error

			// Create network resources
			networkClass = createTestNetworkClass(ctx)
			virtualNetwork = createTestVirtualNetwork(ctx, networkClass.GetId(), true)
			createTestSecurityGroup(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, true)

			// Create test template
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			cpuDefault, err := anypb.New(wrapperspb.Int32(1))
			Expect(err).ToNot(HaveOccurred())
			memoryDefault, err := anypb.New(wrapperspb.Int32(2))
			Expect(err).ToNot(HaveOccurred())

			// Create an InstanceType for network validation tests:
			instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = instanceTypesDao.Create().SetObject(
				privatev1.InstanceType_builder{
					Id: "standard-4-16",
					Metadata: privatev1.Metadata_builder{
						Name:   "standard-4-16",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 16,
						State:     privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			storageTiersDao, err := dao.NewGenericDAO[*privatev1.StorageTier]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = storageTiersDao.Create().SetObject(
				privatev1.StorageTier_builder{
					Id: "standard",
					Metadata: privatev1.Metadata_builder{
						Name:   "standard",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "Standard storage tier",
					}.Build(),
					Status: privatev1.StorageTierStatus_builder{
						State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			template = privatev1.ComputeInstanceTemplate_builder{
				Id:          "test-template",
				Title:       "Test Template",
				Description: "Test template for network validation",
				Metadata: privatev1.Metadata_builder{
					Name:   "test-template",
					Tenant: testTenant,
				}.Build(),
				Parameters: []*privatev1.ComputeInstanceTemplateParameterDefinition{
					{
						Name:        "cpu_count",
						Title:       "CPU Count",
						Description: "Number of vCPUs",
						Required:    false,
						Type:        "type.googleapis.com/google.protobuf.Int32Value",
						Default:     cpuDefault,
					},
					{
						Name:        "memory_gb",
						Title:       "Memory (GB)",
						Description: "Amount of memory in GB",
						Required:    false,
						Type:        "type.googleapis.com/google.protobuf.Int32Value",
						Default:     memoryDefault,
					},
				},
				SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
					DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
					BootDisk: privatev1.ComputeInstanceDisk_builder{
						SizeGib:     proto.Int32(10),
						StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
					}.Build(),
					RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				}.Build(),
			}.Build()

			_, err = templatesDao.Create().SetObject(template).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create the server:
			server, err = NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		Context("network_attachments", func() {
			var (
				defaultSubnet *privatev1.Subnet
				secondarySeq  int
			)

			BeforeEach(func() {
				defaultSubnet = createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)
				secondarySeq = 0
			})

			attach := func(subnet *privatev1.Subnet, groups ...*privatev1.SecurityGroup) *privatev1.ComputeNetworkAttachment {
				result := privatev1.ComputeNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
				}
				for _, group := range groups {
					result.SecurityGroups = append(result.SecurityGroups,
						privatev1.SecurityGroupLocalReference_builder{Id: group.GetId()}.Build())
				}
				return result.Build()
			}
			// inNewNetwork returns an attachment on a new Subnet of a new VirtualNetwork, with a SecurityGroup.
			inNewNetwork := func(vn *privatev1.VirtualNetwork, cidr string) *privatev1.ComputeNetworkAttachment {
				return attach(
					seedSubnet(vn, "", cidr, privatev1.SubnetState_SUBNET_STATE_READY, nil),
					seedSecurityGroup(vn, "", privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, nil),
				)
			}
			vnReady := privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY
			primary := func(cidr string) *privatev1.ComputeNetworkAttachment {
				return inNewNetwork(seedVirtualNetwork(testTenant, cidr, vnReady, nil), cidr)
			}
			secondaryAt := func(cidr string) *privatev1.ComputeNetworkAttachment {
				return inNewNetwork(seedSecondaryVirtualNetwork(testTenant, cidr, vnReady), cidr)
			}
			secondaries := func(count int) []*privatev1.ComputeNetworkAttachment {
				result := make([]*privatev1.ComputeNetworkAttachment, count)
				for i := range result {
					secondarySeq++
					result[i] = secondaryAt(fmt.Sprintf("10.60.%d.0/24", secondarySeq))
				}
				return result
			}
			withoutGroups := func(attachment *privatev1.ComputeNetworkAttachment) *privatev1.ComputeNetworkAttachment {
				attachment.SetSecurityGroups(nil)
				return attachment
			}
			create := func(id string, attachments ...*privatev1.ComputeNetworkAttachment) (*privatev1.ComputeInstance, error) {
				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id:       id,
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:           privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: attachments,
						}.Build(),
					}.Build(),
				}.Build())
				return response.GetObject(), err
			}
			subnetIDs := func(attachments []*privatev1.ComputeNetworkAttachment) []string {
				result := make([]string, len(attachments))
				for i, attachment := range attachments {
					result[i] = attachment.GetSubnet().GetId()
				}
				return result
			}
			expectStored := func(object *privatev1.ComputeInstance, expected ...string) {
				GinkgoHelper()
				Expect(subnetIDs(object.GetSpec().GetNetworkAttachments())).To(Equal(expected))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(subnetIDs(stored.GetObject().GetSpec().GetNetworkAttachments())).To(Equal(expected))
				for _, attachment := range stored.GetObject().GetSpec().GetNetworkAttachments() {
					Expect(attachment.GetSecurityGroups()).ToNot(BeEmpty())
				}
			}

			const (
				missingGroups = "spec.network_attachments[%d].security_groups: at least one SecurityGroup is " +
					"required for a Subnet outside the tenant's default VirtualNetwork"
				onePrimary           = "exactly one network attachment must use a VirtualNetwork with interface role primary"
				onePerVirtualNetwork = "at most one network attachment per VirtualNetwork"
				overlappingCIDRs     = "network attachments have overlapping Subnet CIDRs"
				tooMany              = "at most 8 network attachments are supported"
			)

			DescribeTable("rejects a list with the error of the first rule it breaks and stores nothing",
				func(build func() []*privatev1.ComputeNetworkAttachment, message string) {
					id := uuid.NewString()
					_, err := create(id, build()...)
					expectStatus(err, grpccodes.InvalidArgument, message)
					_, err = server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				},
				Entry("secondary without SecurityGroups", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{withoutGroups(secondaryAt("10.50.0.0/24"))}
				}, fmt.Sprintf(missingGroups, 0)),
				Entry("two primary", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{primary("10.50.0.0/24"), attach(defaultSubnet)}
				}, onePrimary),
				Entry("two Subnets of one VirtualNetwork", func() []*privatev1.ComputeNetworkAttachment {
					vn := seedSecondaryVirtualNetwork(testTenant, "10.50.0.0/16", vnReady)
					return []*privatev1.ComputeNetworkAttachment{
						inNewNetwork(vn, "10.50.0.0/24"), inNewNetwork(vn, "10.50.1.0/24"),
					}
				}, onePerVirtualNetwork),
				Entry("the same Subnet twice", func() []*privatev1.ComputeNetworkAttachment {
					attachment := secondaryAt("10.50.0.0/24")
					return []*privatev1.ComputeNetworkAttachment{attachment, proto.CloneOf(attachment)}
				}, onePerVirtualNetwork),
				Entry("overlapping Subnet CIDRs", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{
						attach(defaultSubnet), secondaryAt("10.50.0.0/16"), secondaryAt("10.50.7.0/24"),
					}
				}, overlappingCIDRs),
				Entry("a Subnet CIDR that overlaps the added default", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{
						secondaryAt(defaultSubnet.GetSpec().GetIpv4Cidr()),
					}
				}, overlappingCIDRs),
				Entry("nine attachments", func() []*privatev1.ComputeNetworkAttachment {
					return append(secondaries(8), attach(defaultSubnet))
				}, tooMany),
				Entry("eight secondary ones and the added default", func() []*privatev1.ComputeNetworkAttachment {
					return secondaries(8)
				}, tooMany),
				Entry("missing SecurityGroups before two primary", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{
						primary("10.50.0.0/24"), attach(defaultSubnet), withoutGroups(secondaryAt("10.51.0.0/24")),
					}
				}, fmt.Sprintf(missingGroups, 2)),
				Entry("two primary before one per VirtualNetwork", func() []*privatev1.ComputeNetworkAttachment {
					return []*privatev1.ComputeNetworkAttachment{attach(defaultSubnet), attach(defaultSubnet)}
				}, onePrimary),
				Entry("one per VirtualNetwork before overlapping CIDRs", func() []*privatev1.ComputeNetworkAttachment {
					vn := seedSecondaryVirtualNetwork(testTenant, "10.50.0.0/16", vnReady)
					return []*privatev1.ComputeNetworkAttachment{
						secondaryAt("10.50.0.0/24"), inNewNetwork(vn, "10.50.0.0/24"), inNewNetwork(vn, "10.50.1.0/24"),
					}
				}, onePerVirtualNetwork),
				Entry("overlapping CIDRs before the maximum", func() []*privatev1.ComputeNetworkAttachment {
					return append(secondaries(8), secondaryAt("10.60.1.0/24"))
				}, overlappingCIDRs),
				Entry("a list rule before the readiness of a Subnet", func() []*privatev1.ComputeNetworkAttachment {
					vn := seedSecondaryVirtualNetwork(testTenant, "10.50.0.0/16", vnReady)
					pending := seedSubnet(vn, "", "10.50.1.0/24", privatev1.SubnetState_SUBNET_STATE_PENDING, nil)
					group := seedSecurityGroup(vn, "", privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, nil)
					return []*privatev1.ComputeNetworkAttachment{attach(pending, group), inNewNetwork(vn, "10.50.2.0/24")}
				}, onePerVirtualNetwork),
			)

			It("stores the primary attachment first and the secondary ones in request order", func() {
				list := append(secondaries(3), attach(defaultSubnet))
				list = append(list, secondaries(4)...)
				ids := subnetIDs(list)
				expected := append([]string{ids[3], ids[0], ids[1], ids[2]}, ids[4:]...)
				object, err := create("", list...)
				Expect(err).ToNot(HaveOccurred())
				expectStored(object, expected...)
			})

			It("adds the tenant defaults as the primary attachment of a list without one", func() {
				list := secondaries(2)
				ids := subnetIDs(list)
				object, err := create("", list...)
				Expect(err).ToNot(HaveOccurred())
				expectStored(object, defaultSubnet.GetId(), ids[0], ids[1])
				groupID := object.GetSpec().GetNetworkAttachments()[0].GetSecurityGroups()[0].GetId()
				group, err := server.securityGroupsDao.Get().SetId(groupID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(group.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue(defaultLabel, "true"))
			})

			DescribeTable("requires every resource of a secondary attachment to be READY",
				func(subnetState privatev1.SubnetState, groupState privatev1.SecurityGroupState, reason string) {
					vn := seedSecondaryVirtualNetwork(testTenant, "10.50.0.0/16", vnReady)
					id := uuid.NewString()
					_, err := create(id, attach(defaultSubnet),
						attach(seedSubnet(vn, "", "10.50.1.0/24", subnetState, nil), seedSecurityGroup(vn, "", groupState, nil)))
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(err).To(MatchError(ContainSubstring(reason)))
					Expect(err).To(MatchError(ContainSubstring("spec.network_attachments[1]")))
					_, err = server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				},
				Entry("Subnet", privatev1.SubnetState_SUBNET_STATE_PENDING,
					privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, "SUBNET_STATE_PENDING"),
				Entry("SecurityGroup", privatev1.SubnetState_SUBNET_STATE_READY,
					privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING, "SECURITY_GROUP_STATE_PENDING"),
			)

			It("rejects the delete of a Subnet or SecurityGroup that only a secondary attachment references", func() {
				list := secondaries(1)
				subnetID, groupID := list[0].GetSubnet().GetId(), list[0].GetSecurityGroups()[0].GetId()
				object, err := create("", list...)
				Expect(err).ToNot(HaveOccurred())

				subnets, err := NewPrivateSubnetsServer().SetLogger(logger).SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = subnets.Delete(ctx, privatev1.SubnetsDeleteRequest_builder{Id: subnetID}.Build())
				expectStatus(err, grpccodes.FailedPrecondition, fmt.Sprintf("cannot delete Subnet '%s': 1 workload(s) still "+
					"reference it (including ComputeInstance '%s')", subnetID, object.GetId()))

				groups, err := NewPrivateSecurityGroupsServer().SetLogger(logger).SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = groups.Delete(ctx, privatev1.SecurityGroupsDeleteRequest_builder{Id: groupID}.Build())
				expectStatus(err, grpccodes.FailedPrecondition, fmt.Sprintf("cannot delete SecurityGroup '%s': 1 workload(s) "+
					"still reference it (including ComputeInstance '%s')", groupID, object.GetId()))
			})

			It("accepts an update with the stored list and rejects one with another list", func() {
				object, err := create("", secondaries(2)...)
				Expect(err).ToNot(HaveOccurred())
				stored := object.GetSpec().GetNetworkAttachments()
				ids := subnetIDs(stored)
				update := func(attachments ...*privatev1.ComputeNetworkAttachment) error {
					_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Id:   object.GetId(),
							Spec: privatev1.ComputeInstanceSpec_builder{NetworkAttachments: attachments}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
					}.Build())
					return err
				}
				Expect(update(stored...)).To(Succeed())
				Expect(grpcstatus.Code(update(stored[0], stored[2], stored[1]))).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Code(update(append(slices.Clone(stored), secondaries(1)...)...))).To(
					Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Code(update(stored[:2]...))).To(Equal(grpccodes.InvalidArgument))
				expectStored(object, ids...)
			})
		})

		Context("Required network fields", func() {
			DescribeTable("classifies an existing non-ready tenant default without storing a VM",
				func(kind, state, reason string) {
					subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)
					if kind == "subnet" {
						switch state {
						case "pending":
							subnet.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_PENDING)
						case "failed":
							subnet.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_FAILED)
						case "deleting":
							subnet.GetMetadata().SetFinalizers([]string{"test-finalizer"})
						}
						subnets := fixtureDAO[*privatev1.Subnet]()
						_, err := subnets.Update().SetObject(subnet).Do(ctx)
						Expect(err).NotTo(HaveOccurred())
						if state == "deleting" {
							_, err = subnets.Delete().SetId(subnet.GetId()).Do(ctx)
							Expect(err).NotTo(HaveOccurred())
						}
					} else {
						group, err := findDefaultSecurityGroup(ctx, logger, fixtureDAO[*privatev1.SecurityGroup](),
							virtualNetwork.GetId(), testTenant, "")
						Expect(err).NotTo(HaveOccurred())
						Expect(group).NotTo(BeNil())
						switch state {
						case "pending":
							group.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING)
						case "failed":
							group.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED)
						case "deleting":
							group.GetMetadata().SetFinalizers([]string{"test-finalizer"})
						}
						groups := fixtureDAO[*privatev1.SecurityGroup]()
						_, err = groups.Update().SetObject(group).Do(ctx)
						Expect(err).NotTo(HaveOccurred())
						if state == "deleting" {
							_, err = groups.Delete().SetId(group.GetId()).Do(ctx)
							Expect(err).NotTo(HaveOccurred())
						}
					}

					id := uuid.NewString()
					response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Id: id,
							Metadata: privatev1.Metadata_builder{
								Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
							}.Build(),
							Spec: privatev1.ComputeInstanceSpec_builder{
								Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							}.Build(),
						}.Build(),
					}.Build())
					Expect(response).To(BeNil())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(reason))
					_, getErr := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
					Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
				},
				Entry("pending Subnet", "subnet", "pending", "SUBNET_STATE_PENDING"),
				Entry("failed Subnet", "subnet", "failed", "SUBNET_STATE_FAILED"),
				Entry("deleting Subnet", "subnet", "deleting", "is being deleted"),
				Entry("pending SecurityGroup", "security group", "pending", "SECURITY_GROUP_STATE_PENDING"),
				Entry("failed SecurityGroup", "security group", "failed", "SECURITY_GROUP_STATE_FAILED"),
				Entry("deleting SecurityGroup", "security group", "deleting", "is being deleted"),
			)

			It("Should reject when network_attachments is missing and no default subnet exists", func() {
				instanceID := uuid.NewString()
				vm := privatev1.ComputeInstance_builder{
					Id: instanceID,
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("network_attachments"))
				Expect(status.Message()).To(ContainSubstring("has no default Subnet"))
				_, getErr := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instanceID}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			})

			It("Should auto-inject default subnet and security group when network_attachments is empty", func() {
				defaultSubnetDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				defaultSubnet := privatev1.Subnet_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   defaultSubnetName,
						Tenant: testTenant,
						Labels: map[string]string{
							"osac.openshift.io/default": "true",
						},
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: virtualNetwork.GetId()}.Build(),
						Ipv4Cidr:       new("10.0.1.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build()

				subnetResponse, err := defaultSubnetDao.Create().SetObject(defaultSubnet).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				attachments := response.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments).To(HaveLen(1))
				Expect(attachments[0].GetSubnet().GetId()).To(Equal(subnetResponse.GetObject().GetId()))
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
				securityGroupResponse, err := server.securityGroupsDao.Get().SetId(attachments[0].GetSecurityGroups()[0].GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(securityGroupResponse.GetObject().GetMetadata().GetLabels()[defaultLabel]).To(Equal("true"))
			})

			It("Should resolve an empty attachment from tenant defaults", func() {
				defaultSubnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := response.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments).To(HaveLen(1))
				Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
			})

			It("Should fill a missing SecurityGroup list for a default Subnet", func() {
				defaultSubnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: defaultSubnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachments()[0]
				Expect(attachment.GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
				Expect(attachment.GetSubnet().GetName()).To(Equal(defaultSubnet.GetMetadata().GetName()))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).ToNot(BeEmpty())
			})

			It("Should preserve a caller SecurityGroup while filling a missing Subnet", func() {
				defaultSubnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)
				callerSecurityGroup := createTestSecurityGroup(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: callerSecurityGroup.GetId()}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachments()[0]
				Expect(attachment.GetSubnet().GetId()).To(Equal(defaultSubnet.GetId()))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal(callerSecurityGroup.GetId()))
			})

			It("Should reject a missing default SecurityGroup on a tenant default VirtualNetwork", func() {
				vnetWithoutGroup := createTestVirtualNetwork(ctx, networkClass.GetId(), true)
				defaultSubnet := createTestSubnet(ctx, vnetWithoutGroup.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, true)
				instanceID := uuid.NewString()

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id:       instanceID,
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: defaultSubnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("default SecurityGroup"))
				_, getErr := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instanceID}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			})

			It("Should require caller SecurityGroups on a non-default VirtualNetwork", func() {
				customVirtualNetwork := createTestVirtualNetwork(ctx, networkClass.GetId())
				subnet := createTestSubnet(ctx, customVirtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
				instanceID := uuid.NewString()

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id:       instanceID,
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("at least one SecurityGroup is required"))
				_, getErr := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instanceID}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			})

			It("Should not auto-inject when default subnet is not READY", func() {
				defaultSubnetDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				defaultSubnet := privatev1.Subnet_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   defaultSubnetName,
						Tenant: testTenant,
						Labels: map[string]string{
							"osac.openshift.io/default": "true",
						},
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: virtualNetwork.GetId()}.Build(),
						Ipv4Cidr:       new("10.0.1.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_PENDING,
					}.Build(),
				}.Build()

				_, err = defaultSubnetDao.Create().SetObject(defaultSubnet).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "pod-network-vm",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("READY"))
			})

			It("Should allow updating VM with empty network_attachments (pod network)", func() {
				// Insert a VM with empty network_attachments directly into database
				// (simulating a migrated VM that uses pod network)
				ciDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				podNetworkVM := privatev1.ComputeInstance_builder{
					Id: "pod-network-vm",
					Metadata: privatev1.Metadata_builder{
						Name:   "pod-network-vm",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						// No network_attachments - pod network
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build()

				_, err = ciDao.Create().
					SetObject(podNetworkVM).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Try to update the VM (e.g., change run strategy)
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: "pod-network-vm",
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:    privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.run_strategy"},
					},
				}.Build())

				// Update should succeed for backward compatibility
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse).ToNot(BeNil())
				Expect(updateResponse.GetObject().GetSpec().GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
			})
		})

		Context("NetworkAttachments validation", func() {
			It("rejects a subnet assigned to a different Hub than the canonical NetworkClass even without a SecurityGroup", func() {
				const canonicalHub = "network-hub-a"
				const subnetHub = "network-hub-b"
				subnet := createTestSubnetWithHub(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, subnetHub)
				name := fmt.Sprintf("test-%s", uuid.NewString()[:8])

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())

				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("Subnet"))
				Expect(err.Error()).To(ContainSubstring("different Hub than the canonical networking Hub"))
				Expect(err.Error()).ToNot(ContainSubstring(subnetHub))
				Expect(err.Error()).ToNot(ContainSubstring(canonicalHub))

				stored, err := server.generic.dao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			It("rejects a ready subnet that has no Hub assignment", func() {
				subnet := createTestSubnetWithHub(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, "")

				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("Subnet"))
				Expect(err.Error()).To(ContainSubstring("Hub assignment"))
			})

			It("rejects an attachment whose subnet and security group are assigned to different Hubs", func() {
				const expectedHub = "network-hub-a"
				const actualHub = "network-hub-b"
				subnet := createTestSubnetWithHub(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY, expectedHub)
				group := createTestSecurityGroupWithHub(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, actualHub)
				name := fmt.Sprintf("test-%s", uuid.NewString()[:8])

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: group.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())

				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("different Hub than the canonical networking Hub"))
				Expect(err.Error()).ToNot(ContainSubstring(expectedHub))
				Expect(err.Error()).ToNot(ContainSubstring(actualHub))

				instancesDao, daoErr := dao.NewGenericDAO[*privatev1.ComputeInstance]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(daoErr).ToNot(HaveOccurred())
				stored, daoErr := instancesDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
				Expect(daoErr).ToNot(HaveOccurred())
				Expect(stored.GetItems()).To(BeEmpty())
			})

			It("Should reject when subnet not found in network_attachments", func() {
				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: "nonexistent-subnet"}.Build()}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("subnet"))
				Expect(status.Message()).To(ContainSubstring("does not exist"))
			})

			It("Should reject when subnet not READY in network_attachments", func() {
				subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_PENDING)

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build()}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("subnet"))
				Expect(status.Message()).To(ContainSubstring("is not in READY state"))
			})

			It("Should reject when security group not found in network_attachments", func() {
				subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "nonexistent-sg"}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("SecurityGroup"))
				Expect(status.Message()).To(ContainSubstring("does not exist"))
			})

			It("stores the tenant defaults referenced by ID from another project", func() {
				defaultNetwork := map[string]string{defaultLabel: "true"}
				defaultVN := seedVirtualNetwork(testTenant, "10.210.0.0/16",
					privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY, defaultNetwork)
				defaultSubnet := seedSubnet(defaultVN, "default-ipv4", "10.210.0.0/24",
					privatev1.SubnetState_SUBNET_STATE_READY, defaultNetwork)
				defaultGroup := seedSecurityGroup(defaultVN, "default",
					privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, defaultNetwork)
				defaults := struct{ subnetID, securityGroupID string }{defaultSubnet.GetId(), defaultGroup.GetId()}
				seedTenantProject(testTenant, "other-project")
				// A group of the workload's project named with the default group's ID must not shadow the default.
				_, err := fixtureDAO[*privatev1.SecurityGroup]().Create().SetObject(privatev1.SecurityGroup_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    defaults.securityGroupID,
						Tenant:  testTenant,
						Project: "other-project",
					}.Build(),
					Spec: defaultGroup.GetSpec(),
					Status: privatev1.SecurityGroupStatus_builder{
						State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name:    fmt.Sprintf("test-%s", uuid.NewString()[:8]),
							Project: "other-project",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: defaults.subnetID}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: defaults.securityGroupID}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				stored, err := server.generic.dao.Get().SetId(response.GetObject().GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				for _, object := range []*privatev1.ComputeInstance{response.GetObject(), stored.GetObject()} {
					attachments := object.GetSpec().GetNetworkAttachments()
					Expect(attachments).To(HaveLen(1))
					Expect(attachments[0].GetSubnet().GetId()).To(Equal(defaults.subnetID))
					Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
					Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(defaults.securityGroupID))
				}
			})

			// A reference resolves only in the tenant and project of the workload: a Subnet or SecurityGroup in another
			// project of the same tenant fails like a missing one.
			DescribeTable("rejects a reference to another project of the tenant like a missing one",
				func(otherProjectSubnet bool) {
					subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
					group := createTestSecurityGroup(ctx, virtualNetwork.GetId(),
						privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)
					// The same kind of record in another project of the same tenant:
					seedTenantProject(testTenant, "other-project")
					if otherProjectSubnet {
						response, err := fixtureDAO[*privatev1.Subnet]().Create().SetObject(privatev1.Subnet_builder{
							Metadata: privatev1.Metadata_builder{
								Name:    "other-project-subnet",
								Tenant:  testTenant,
								Project: "other-project",
							}.Build(),
							Spec: subnet.GetSpec(),
							Status: privatev1.SubnetStatus_builder{
								State: privatev1.SubnetState_SUBNET_STATE_READY,
								Hub:   "network-hub-a",
							}.Build(),
						}.Build()).Do(ctx)
						Expect(err).ToNot(HaveOccurred())
						subnet = response.GetObject()
					} else {
						response, err := fixtureDAO[*privatev1.SecurityGroup]().Create().SetObject(
							privatev1.SecurityGroup_builder{
								Metadata: privatev1.Metadata_builder{
									Name:    "other-project-sg",
									Tenant:  testTenant,
									Project: "other-project",
								}.Build(),
								Spec: group.GetSpec(),
								Status: privatev1.SecurityGroupStatus_builder{
									State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
									Hub:   "network-hub-a",
								}.Build(),
							}.Build()).Do(ctx)
						Expect(err).ToNot(HaveOccurred())
						group = response.GetObject()
					}

					_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
							Spec: privatev1.ComputeInstanceSpec_builder{
								Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
								NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
									privatev1.ComputeNetworkAttachment_builder{
										Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
										SecurityGroups: []*privatev1.SecurityGroupLocalReference{
											privatev1.SecurityGroupLocalReference_builder{Id: group.GetId()}.Build(),
										},
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("does not exist"))
					if otherProjectSubnet {
						Expect(err.Error()).To(ContainSubstring("Subnet '" + subnet.GetId() + "'"))
					} else {
						Expect(err.Error()).To(ContainSubstring("SecurityGroup '" + group.GetId() + "'"))
					}
				},
				Entry("Subnet", true),
				Entry("SecurityGroup", false),
			)

			It("Should reject when security group belongs to wrong VirtualNetwork in network_attachments", func() {
				// Create another virtual network with the same network class
				otherVNet := createTestVirtualNetwork(ctx, networkClass.GetId())
				subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
				wrongSG := createTestSecurityGroup(ctx, otherVNet.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: wrongSG.GetId()}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("SecurityGroup"))
				Expect(status.Message()).To(ContainSubstring("belongs to another VirtualNetwork"))
			})

			It("Should fill empty security_groups from the default VirtualNetwork", func() {
				subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{},
							}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject().GetSpec().GetNetworkAttachments()).To(HaveLen(1))
				Expect(response.GetObject().GetSpec().GetNetworkAttachments()[0].GetSecurityGroups()).To(HaveLen(1))
			})

			It("Should reject when security group not in READY state in network_attachments", func() {
				subnet := createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
				sg := createTestSecurityGroup(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING)

				vm := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg.GetId()}.Build()},
							}.Build(),
						},
					}.Build(),
				}.Build()

				request := &privatev1.ComputeInstancesCreateRequest{}
				request.SetObject(vm)

				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("security group"))
				Expect(status.Message()).To(ContainSubstring("is not in READY state"))
			})
		})

		Context("Update validation with deletion", func() {
		})

		Context("NetworkAttachments immutability", func() {
			var (
				subnet1 *privatev1.Subnet
				subnet2 *privatev1.Subnet
				sg1     *privatev1.SecurityGroup
				sg2     *privatev1.SecurityGroup
			)

			BeforeEach(func() {
				subnet1 = createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
				subnet2 = createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
				sg1 = createTestSecurityGroup(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)
				sg2 = createTestSecurityGroup(ctx, virtualNetwork.GetId(), privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)
			})

			createLegacyComputeInstance := func(attachments []*privatev1.ComputeNetworkAttachment) string {
				id := uuid.NewString()
				instance := privatev1.ComputeInstance_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name:    "legacy-compute-instance",
						Tenant:  testTenant,
						Creator: "system",
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:           privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
						NetworkAttachments: attachments,
					}.Build(),
				}.Build()
				_, err := server.generic.dao.Create().SetObject(instance).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return id
			}

			It("Rejects changing subnet in network_attachments", func() {
				// Create a ComputeInstance with networkAttachments
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Try to change subnet reference
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet2.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachments"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("subnet is immutable"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), createResponse.GetObject().GetSpec())).To(BeTrue())
			})

			It("Rejects changing security groups in network_attachments", func() {
				// Create a ComputeInstance with networkAttachments
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Change only security groups.
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),                                                                                                                      // Same subnet
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build(), privatev1.SecurityGroupLocalReference_builder{Id: sg2.GetId()}.Build()}, // Different SGs
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachments"},
					},
				}.Build())
				Expect(updateResponse).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments).To(HaveLen(1))
				Expect(attachments[0].GetSubnet().GetId()).To(Equal(subnet1.GetId()))
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
				Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
			})

			It("Accepts an identical network attachment", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()
				updated, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetSpec().GetNetworkAttachments()).To(HaveLen(1))
				Expect(updated.GetObject().GetSpec().GetNetworkAttachments()[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
			})

			It("Rejects reordering network attachments", func() {
				first := privatev1.ComputeNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
				}.Build()
				second := privatev1.ComputeNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnet2.GetId()}.Build(),
				}.Build()
				id := createLegacyComputeInstance([]*privatev1.ComputeNetworkAttachment{first, second})
				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{second, first},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
				}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments).To(HaveLen(2))
				Expect(attachments[0].GetSubnet().GetId()).To(Equal(subnet1.GetId()))
				Expect(attachments[1].GetSubnet().GetId()).To(Equal(subnet2.GetId()))
				Expect(proto.Equal(attachments[0], first)).To(BeTrue())
				Expect(proto.Equal(attachments[1], second)).To(BeTrue())
			})

			It("Rejects adding network attachments", func() {
				// Create with 1 attachment
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Try to add second attachment
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
								}.Build(),
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet2.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachments"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("cannot change number of network attachments from 1 to 2"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), createResponse.GetObject().GetSpec())).To(BeTrue())
			})

			It("Rejects removing network attachments", func() {
				// Create with 2 attachments
				id := createLegacyComputeInstance([]*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
					}.Build(),
					privatev1.ComputeNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: subnet2.GetId()}.Build(),
					}.Build(),
				})

				// Try to remove one attachment
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachments"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cannot change number of network attachments"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetNetworkAttachments()).To(HaveLen(2))
			})

			It("Rejects removing security groups in network_attachments", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()

				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
				}.Build())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments).To(HaveLen(1))
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
				Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
			})

			It("Rejects replacing a security group in network_attachments", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()

				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg2.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
				}.Build())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
				Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
			})

			It("Rejects reordering equivalent security groups in network_attachments", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build(),
										privatev1.SecurityGroupLocalReference_builder{Id: sg2.GetId()}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()

				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{
										privatev1.SecurityGroupLocalReference_builder{Id: sg2.GetId()}.Build(),
										privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments"}},
				}.Build())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(2))
				Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
				Expect(attachments[0].GetSecurityGroups()[1].GetId()).To(Equal(sg2.GetId()))
			})

			It("Rejects changing security groups via a nested field mask", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()

				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg2.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachments.security_groups"}},
				}.Build())
				Expect(updateResponse).To(BeNil())
				// A nested mask path through the repeated network_attachments field is
				// rejected by the mask layer itself; the contract is that the request
				// fails without persistence, regardless of the specific error code.
				Expect(grpcstatus.Code(err)).ToNot(Equal(grpccodes.OK))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachments := stored.GetObject().GetSpec().GetNetworkAttachments()
				Expect(attachments[0].GetSecurityGroups()).To(HaveLen(1))
				Expect(attachments[0].GetSecurityGroups()[0].GetId()).To(Equal(sg1.GetId()))
			})

			It("Rejects changing a subnet via a parent spec field mask", func() {
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-compute-instance"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet1.GetId()}.Build(),
									SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: sg1.GetId()}.Build()},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()

				storedResp, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				candidate := proto.Clone(storedResp.GetObject()).(*privatev1.ComputeInstance)
				candidate.GetSpec().GetNetworkAttachments()[0].SetSubnet(
					privatev1.SubnetLocalReference_builder{Id: subnet2.GetId()}.Build(),
				)

				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
				}.Build())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("subnet is immutable"))
				stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetNetworkAttachments()[0].GetSubnet().GetId()).To(Equal(subnet1.GetId()))
			})
		})

		Context("Disk immutability", func() {
			var (
				storageTiersDao *dao.GenericDAO[*privatev1.StorageTier]
				subnet          *privatev1.Subnet
			)

			BeforeEach(func() {
				var err error
				storageTiersDao, err = dao.NewGenericDAO[*privatev1.StorageTier]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				// Create tier1
				_, err = storageTiersDao.Create().SetObject(
					privatev1.StorageTier_builder{
						Id: "tier1",
						Metadata: privatev1.Metadata_builder{
							Name:   "tier1",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Description: "Test storage tier 1",
						}.Build(),
						Status: privatev1.StorageTierStatus_builder{
							State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create tier2
				_, err = storageTiersDao.Create().SetObject(
					privatev1.StorageTier_builder{
						Id: "tier2",
						Metadata: privatev1.Metadata_builder{
							Name:   "tier2",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.StorageTierSpec_builder{
							Description: "Test storage tier 2",
						}.Build(),
						Status: privatev1.StorageTierStatus_builder{
							State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create subnet for network attachments
				subnet = createTestSubnet(ctx, virtualNetwork.GetId(), privatev1.SubnetState_SUBNET_STATE_READY)
			})

			It("Rejects changing boot_disk.storage_tier", func() {
				// Create a ComputeInstance with boot_disk storage tier
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
							}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Try to change boot_disk.storage_tier
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "tier2"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.boot_disk"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("boot disk is immutable"))
			})

			It("Rejects changing additional_disks.storage_tier", func() {
				// Create a ComputeInstance with additional disks
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
							}.Build(),
							AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
								privatev1.ComputeInstanceDisk_builder{
									SizeGib:     proto.Int32(200),
									StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
								}.Build(),
							}}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Try to change additional_disks[0].storage_tier
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
								privatev1.ComputeInstanceDisk_builder{
									SizeGib:     proto.Int32(200),
									StorageTier: privatev1.StorageTierReference_builder{Name: "tier2"}.Build(),
								}.Build(),
							}}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.additional_disks"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("disk is immutable"))
			})

			It("Rejects changing additional_disks.size_gib", func() {
				// Create a ComputeInstance with additional disks
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-compute-instance",
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{Id: template.GetId()}.Build(),
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
							}.Build(),
							AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
								privatev1.ComputeInstanceDisk_builder{
									SizeGib:     proto.Int32(200),
									StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
								}.Build(),
							}}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnet.GetId()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(createResponse).ToNot(BeNil())

				id := createResponse.GetObject().GetId()

				// Try to change additional_disks[0].size_gib
				updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
								privatev1.ComputeInstanceDisk_builder{
									SizeGib:     proto.Int32(300),
									StorageTier: privatev1.StorageTierReference_builder{Name: "tier1"}.Build(),
								}.Build(),
							}}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.additional_disks"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(updateResponse).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("disk is immutable"))
			})
		})

		Context("instance_type validation", func() {
			// Helper to create an InstanceType with a specific state via DAO.
			createInstanceTypeWithState := func(name string, state privatev1.InstanceTypeState) {
				instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = instanceTypesDao.Create().SetObject(
					privatev1.InstanceType_builder{
						Id: name,
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.InstanceTypeSpec_builder{
							Vcpus:     4,
							MemoryGib: 16,
							State:     state,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			createInstanceTypeWithIdentity := func(id, name string, state privatev1.InstanceTypeState, vcpus, memoryGib int32, gpu *privatev1.GpuSpec, deprecation *privatev1.InstanceTypeDeprecation) {
				instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = instanceTypesDao.Create().SetObject(
					privatev1.InstanceType_builder{
						Id: id,
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.InstanceTypeSpec_builder{
							Vcpus:       vcpus,
							MemoryGib:   memoryGib,
							State:       state,
							Gpu:         gpu,
							Deprecation: deprecation,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			createInstanceTypeWithSpec := func(name string, state privatev1.InstanceTypeState, vcpus, memoryGib int32, gpu *privatev1.GpuSpec, deprecation *privatev1.InstanceTypeDeprecation) {
				createInstanceTypeWithIdentity(name, name, state, vcpus, memoryGib, gpu, deprecation)
			}

			setInstanceTypeState := func(instanceTypeName string, state privatev1.InstanceTypeState) {
				instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := instanceTypesDao.Get().SetId(instanceTypeName).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				instanceType := getResponse.GetObject()
				instanceType.GetSpec().SetState(state)
				_, err = instanceTypesDao.Update().SetObject(instanceType).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			// Helper to build a full ComputeInstance create request with all required fields.
			createRequestWithInstanceType := func(instanceTypeName string) *privatev1.ComputeInstancesCreateRequest {
				// Use a bare template without spec defaults so the instance_type
				// on the spec is used directly.
				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				templateID := fmt.Sprintf("bare-template-%s", instanceTypeName)
				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:          templateID,
						Title:       "Bare Template",
						Description: "Template without defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   templateID,
							Tenant: testTenant,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				return privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceTypeName}.Build(),
							DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(20),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()
			}

			createComputeInstanceWithType := func(instanceTypeName string) string {
				response, err := server.Create(ctx, createRequestWithInstanceType(instanceTypeName))
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject().GetId()
			}

			It("Rejects creation when instance_type references a non-existent instance type", func() {
				request := createRequestWithInstanceType("nonexistent-type")
				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(ContainSubstring("nonexistent-type"))
			})

			It("Rejects creation when instance_type references an OBSOLETE instance type", func() {
				createInstanceTypeWithState("obsolete-type",
					privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_OBSOLETE)

				request := createRequestWithInstanceType("obsolete-type")
				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("obsolete"))
			})

			It("Returns warning when instance_type references a DEPRECATED instance type", func() {
				createInstanceTypeWithState("deprecated-type",
					privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_DEPRECATED)

				request := createRequestWithInstanceType("deprecated-type")
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetWarnings()).To(HaveLen(1))
				Expect(response.GetWarnings()[0]).To(ContainSubstring("deprecated"))
			})

			It("Succeeds when instance_type references an ACTIVE instance type", func() {
				createInstanceTypeWithState("active-type",
					privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE)

				request := createRequestWithInstanceType("active-type")
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetWarnings()).To(BeEmpty())
			})

			It("Allows InstanceType changes with more or fewer vCPUs and memory", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				createInstanceTypeWithSpec("resize-large", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 8, 32, nil, nil)
				createInstanceTypeWithSpec("resize-small", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 2, 8, nil, nil)
				id := createComputeInstanceWithType("resize-current")

				update := func(instanceTypeName string) *privatev1.ComputeInstancesUpdateResponse {
					response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Id: id,
							Spec: privatev1.ComputeInstanceSpec_builder{
								InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceTypeName}.Build(),
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					return response
				}

				Expect(update("resize-large").GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-large"))
				Expect(update("resize-small").GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-small"))
			})

			It("Resolves name-only current and target InstanceType references before comparison", func() {
				createInstanceTypeWithIdentity("resize-current-id", "resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				createInstanceTypeWithIdentity("resize-target-id", "resize-target", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 8, 32, nil, nil)
				id := createComputeInstanceWithType("resize-current-id")

				stored, err := server.generic.dao.Get().SetId(id).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				stored.GetObject().GetSpec().SetInstanceType(
					privatev1.InstanceTypeReference_builder{Name: "resize-current"}.Build(),
				)
				_, err = server.generic.dao.Update().SetObject(stored.GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Name: "resize-target"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-target-id"))
			})

			It("Returns a warning when resizing to a DEPRECATED InstanceType", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				createInstanceTypeWithSpec("resize-deprecated", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_DEPRECATED, 8, 32, nil,
					privatev1.InstanceTypeDeprecation_builder{
						Replacement:           privatev1.InstanceTypeLocalReference_builder{Id: "resize-replacement"}.Build(),
						ObsolescenceTimestamp: timestamppb.New(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)),
					}.Build())
				id := createComputeInstanceWithType("resize-current")

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "resize-deprecated"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetWarnings()).To(HaveLen(1))
				Expect(response.GetWarnings()[0]).To(ContainSubstring("resize-replacement"))
				Expect(response.GetWarnings()[0]).To(ContainSubstring("2027"))
			})

			It("Rejects OBSOLETE and missing resize targets before persistence", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				createInstanceTypeWithSpec("resize-obsolete", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_OBSOLETE, 8, 32, nil, nil)
				id := createComputeInstanceWithType("resize-current")

				for _, target := range []struct {
					name string
					code grpccodes.Code
				}{
					{name: "resize-obsolete", code: grpccodes.FailedPrecondition},
					{name: "resize-missing", code: grpccodes.InvalidArgument},
				} {
					response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: privatev1.ComputeInstance_builder{
							Id: id,
							Spec: privatev1.ComputeInstanceSpec_builder{
								InstanceType: privatev1.InstanceTypeReference_builder{Id: target.name}.Build(),
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
					}.Build())
					Expect(response).To(BeNil())
					status, ok := grpcstatus.FromError(err)
					Expect(ok).To(BeTrue())
					Expect(status.Code()).To(Equal(target.code))

					getResponse, getErr := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
					Expect(getErr).ToNot(HaveOccurred())
					Expect(getResponse.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-current"))
				}
			})

			It("Rejects a resize with a different GPU and accepts the same GPU", func() {
				currentGPU := privatev1.GpuSpec_builder{
					PciDeviceSelector: "10DE:20B0",
					ResourceName:      "nvidia.com/A100",
					Count:             1,
				}.Build()
				otherGPU := privatev1.GpuSpec_builder{
					PciDeviceSelector: "10DE:1EB8",
					ResourceName:      "nvidia.com/V100",
					Count:             1,
				}.Build()
				createInstanceTypeWithSpec("resize-gpu-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, currentGPU, nil)
				createInstanceTypeWithSpec("resize-gpu-compatible", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 8, 32, currentGPU, nil)
				createInstanceTypeWithSpec("resize-gpu-incompatible", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 8, 32, otherGPU, nil)
				id := createComputeInstanceWithType("resize-gpu-current")

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "resize-gpu-compatible"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-gpu-compatible"))

				response, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "resize-gpu-incompatible"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
			})

			It("Treats the current OBSOLETE InstanceType as a no-op", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_DEPRECATED, 4, 16, nil, nil)
				id := createComputeInstanceWithType("resize-current")
				setInstanceTypeState("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_OBSOLETE)

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "resize-current"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetWarnings()).To(BeEmpty())
				Expect(response.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal("resize-current"))
			})

			It("Rejects a stale optimistic-lock no-op update", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				id := createComputeInstanceWithType("resize-current")
				getResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())

				staleVersion := getResponse.GetObject().GetMetadata().GetVersion() - 1
				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id:       id,
						Metadata: privatev1.Metadata_builder{Version: staleVersion}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "resize-current"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.instance_type"}},
					Lock:       true,
				}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted))
			})

			It("Does not treat a parent spec mask as an InstanceType-only no-op", func() {
				createInstanceTypeWithSpec("resize-current", privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE, 4, 16, nil, nil)
				id := createComputeInstanceWithType("resize-current")
				getResponse, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				spec := getResponse.GetObject().GetSpec()
				spec.SetRunStrategy(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object:     privatev1.ComputeInstance_builder{Id: id, Spec: spec}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetRunStrategy()).To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))
			})
		})

		Context("disk_image validation", func() {
			createRequestWithDiskImage := func(diskImageKey string) *privatev1.ComputeInstancesCreateRequest {
				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				templateID := fmt.Sprintf("bare-template-di-%s", diskImageKey)
				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:          templateID,
						Title:       "Bare Template",
						Description: "Template without defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   templateID,
							Tenant: testTenant,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				return privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
							DiskImage:    &privatev1.DiskImageReference{Id: diskImageKey, Tenant: "shared"},
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(20),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()
			}

			It("Rejects creation when disk_image references a non-existent image", func() {
				request := createRequestWithDiskImage("nonexistent-disk-image")
				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(ContainSubstring("nonexistent-disk-image"))
			})

			It("Rejects creation when disk_image references an OBSOLETE image", func() {
				createDiskImageWithLifecycle("obsolete-image",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE, nil)

				request := createRequestWithDiskImage("obsolete-image")
				response, err := server.Create(ctx, request)
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("obsolete"))
			})

			It("Returns warning when disk_image references a DEPRECATED image", func() {
				createDiskImageWithLifecycle("deprecated-image",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED,
					privatev1.DiskImageDeprecation_builder{
						ObsolescenceTimestamp: timestamppb.New(
							time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)),
					}.Build())

				request := createRequestWithDiskImage("deprecated-image")
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetWarnings()).To(HaveLen(1))
				Expect(response.GetWarnings()[0]).To(ContainSubstring("deprecated"))
				Expect(response.GetWarnings()[0]).To(ContainSubstring("2027"))
			})

			It("Succeeds when disk_image references an AVAILABLE image", func() {
				createDiskImageWithLifecycle("available-image",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

				request := createRequestWithDiskImage("available-image")
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetWarnings()).To(BeEmpty())
			})

			It("uses a shared ID-only image default from a shared template", func() {
				const imageID = "shared-template-default-image"
				const templateID = "shared-template-with-id-only-image-default"
				createDiskImageWithLifecycle(imageID,
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

				_, err := server.templatesDao.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
					Id:    templateID,
					Title: "Shared template",
					Metadata: privatev1.Metadata_builder{
						Name:   templateID,
						Tenant: auth.SharedTenant,
					}.Build(),
					SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
						DiskImage: &privatev1.DiskImageReference{Id: imageID},
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "vm-from-shared-image-template"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template: privatev1.ComputeInstanceTemplateReference_builder{
								Id: templateID, Tenant: auth.SharedTenant,
							}.Build(),
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(20),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
				Expect(response.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(imageID))
				Expect(response.GetObject().GetSpec().GetDiskImage().GetTenant()).To(Equal(auth.SharedTenant))
			})

			It("Resolves disk_image by name and backfills id+name", func() {
				createDiskImageWithLifecycle("di-by-name",
					privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)

				templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = templatesDao.Create().SetObject(
					privatev1.ComputeInstanceTemplate_builder{
						Id:          "bare-template-di-by-name",
						Title:       "Bare Template",
						Description: "Template without defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   "bare-template-di-by-name",
							Tenant: testTenant,
						}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				request := privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "bare-template-di-by-name"}.Build(),
							InstanceType: privatev1.InstanceTypeReference_builder{Id: "standard-4-16"}.Build(),
							DiskImage:    &privatev1.DiskImageReference{Name: "di-by-name", Tenant: "shared"},
							BootDisk: privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(20),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()

				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				diskImageRef := response.GetObject().GetSpec().GetDiskImage()
				Expect(diskImageRef.GetId()).ToNot(BeEmpty())
				Expect(diskImageRef.GetName()).To(Equal("di-by-name"))
			})
		})
	})

	Context("Auto external IP attachment", func() {
		var server *PrivateComputeInstancesServer
		var externalIPPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool]
		var externalIPDao *dao.GenericDAO[*privatev1.ExternalIP]
		var externalIPAttachmentDao *dao.GenericDAO[*privatev1.ExternalIPAttachment]

		BeforeEach(func() {
			var err error

			server, err = NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create template
			templatesDao, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			cpuDefault, err := anypb.New(wrapperspb.Int32(1))
			Expect(err).ToNot(HaveOccurred())
			memoryDefault, err := anypb.New(wrapperspb.Int32(2))
			Expect(err).ToNot(HaveOccurred())

			_, err = templatesDao.Create().SetObject(
				privatev1.ComputeInstanceTemplate_builder{
					Id:    "auto-eip-template",
					Title: "Auto EIP Template",
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
					}.Build(),
					Parameters: []*privatev1.ComputeInstanceTemplateParameterDefinition{
						{
							Name:    "cpu_count",
							Title:   "CPU",
							Type:    "type.googleapis.com/google.protobuf.Int32Value",
							Default: cpuDefault,
						},
						{
							Name:    "memory_gb",
							Title:   "Memory",
							Type:    "type.googleapis.com/google.protobuf.Int32Value",
							Default: memoryDefault,
						},
					},
					SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
						InstanceType: privatev1.InstanceTypeReference_builder{Id: "auto-eip-it"}.Build(),
						DiskImage:    &privatev1.DiskImageReference{Id: "test-disk-image"},
						BootDisk: privatev1.ComputeInstanceDisk_builder{
							SizeGib:     proto.Int32(10),
							StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
						}.Build(),
						RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create storage tier
			storageTiersDao, err := dao.NewGenericDAO[*privatev1.StorageTier]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = storageTiersDao.Create().SetObject(
				privatev1.StorageTier_builder{
					Id: "standard",
					Metadata: privatev1.Metadata_builder{
						Name:   "standard",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.StorageTierSpec_builder{
						Description: "Standard storage tier",
					}.Build(),
					Status: privatev1.StorageTierStatus_builder{
						State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create instance type
			instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = instanceTypesDao.Create().SetObject(
				privatev1.InstanceType_builder{
					Id: "auto-eip-it",
					Metadata: privatev1.Metadata_builder{
						Name:   "auto-eip-it",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 16,
						State:     privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create DAOs for verification
			externalIPPoolDao, err = dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPDao, err = dao.NewGenericDAO[*privatev1.ExternalIP]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			externalIPAttachmentDao, err = dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		createPool := func(id string, available int64) {
			_, err := externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Total:     available,
						Available: available,
						Allocated: 0,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		createRequest := func(autoEIP bool) *privatev1.ComputeInstancesCreateRequest {
			return privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
						Name:   fmt.Sprintf("auto-eip-test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "auto-eip-template"}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "test-subnet"}.Build(),
							}.Build(),
						},
						AutoExternalIpAttachment: proto.Bool(autoEIP),
					}.Build(),
					Status: privatev1.ComputeInstanceStatus_builder{
						State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					}.Build(),
				}.Build(),
			}.Build()
		}

		It("skips automatic ExternalIPs and pool reservations when provider networking is disabled", func() {
			server.settings.ProvisioningEnabled = false
			createPool("pool-1", 5)

			createWithoutExternalIP := func() string {
				response, err := server.Create(ctx, createRequest(true))
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())

				ciID := response.GetObject().GetId()
				eipList, err := externalIPDao.List().
					SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, ciID)).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(eipList.GetItems()).To(BeEmpty())
				return ciID
			}

			createWithoutExternalIP()
			poolResponse, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(int64(0)))

			// A pool that is not READY must not block workload creation when provider
			// networking is disabled.
			pool := poolResponse.GetObject()
			pool.GetStatus().SetState(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING)
			_, err = externalIPPoolDao.Update().SetObject(pool).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			createWithoutExternalIP()
			poolResponse, err = externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(int64(0)))
		})

		It("creates an auto ExternalIP on ComputeInstance create and defers its attachment", func() {
			createPool("pool-1", 5)
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "compute-auto-ip-actor", Tenant: testTenant}),
				"serviceaccount",
			)

			response, err := server.Create(actorContext, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())

			ciID := response.GetObject().GetId()

			// Verify ExternalIP was created
			eipList, err := externalIPDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, ciID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))

			eip := eipList.GetItems()[0]
			Expect(eip.GetMetadata().GetLabels()[autoCreatedLabel]).To(Equal("true"))
			Expect(eip.GetMetadata().GetLabels()[autoCreatedForLabel]).To(Equal(ciID))
			Expect(eip.GetMetadata().GetLabels()[autoCreatedKindLabel]).To(Equal("compute_instance"))
			Expect(eip.GetSpec().GetPool().GetId()).To(Equal("pool-1"))
			Expect(eip.GetSpec().GetPool().GetTenant()).To(Equal(auth.SharedTenant))
			Expect(eip.GetStatus().GetAttached()).To(BeFalse())

			expectedActor := `{"service_account":{"name":"compute-auto-ip-actor","tenant":"test-tenant"}}`
			eipActors := queryChangeActors(ctx, "external_ips", "INSERT", eip.GetId())
			Expect(eipActors).To(HaveLen(1))
			Expect(eipActors[0]).To(MatchJSON(expectedActor))

			// The workload is still provisioning, so the attachment must be deferred.
			eiaList, err := externalIPAttachmentDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, ciID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())
			Expect(response.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))

			// Verify pool capacity was updated
			poolResp, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResp.GetObject().GetStatus().GetAvailable()).To(Equal(int64(4)))
			Expect(poolResp.GetObject().GetStatus().GetAllocated()).To(Equal(int64(1)))
			poolActors := queryChangeActors(ctx, "external_ip_pools", "UPDATE", "pool-1")
			Expect(poolActors).To(HaveLen(1))
			Expect(poolActors[0]).To(MatchJSON(expectedActor))

		})

		It("rolls back automatic ExternalIP and pool actor writes with the request", func() {
			const poolID = "rollback-auto-eip-pool"
			createPool(poolID, 5)
			const expectedActor = `{"service_account":{"name":"rollback-auto-ip-actor","tenant":"test-tenant"}}`
			rollbackErr := fmt.Errorf("force request rollback after automatic ExternalIP allocation")
			var instanceID, eipID string
			var eipActors, poolActors [][]byte

			err := suiteTx.Savepoint(ctx, func(savepointCtx context.Context) error {
				actorContext := auth.ContextWithAuthenticationMethod(
					auth.ContextWithSubject(savepointCtx, &auth.Subject{
						User: "rollback-auto-ip-actor", Tenant: testTenant,
					}),
					"serviceaccount",
				)
				response, err := server.Create(actorContext, createRequest(true))
				if err != nil {
					return err
				}
				instanceID = response.GetObject().GetId()

				eips, err := externalIPDao.List().SetFilter(fmt.Sprintf(
					"this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, instanceID,
				)).Do(savepointCtx)
				if err != nil {
					return err
				}
				if len(eips.GetItems()) != 1 {
					return fmt.Errorf("expected one automatic ExternalIP in savepoint, got %d", len(eips.GetItems()))
				}
				eipID = eips.GetItems()[0].GetId()
				eipActors = queryChangeActors(savepointCtx, "external_ips", "INSERT", eipID)
				poolActors = queryChangeActors(savepointCtx, "external_ip_pools", "UPDATE", poolID)
				return rollbackErr
			})
			Expect(err).To(MatchError(rollbackErr))
			Expect(eipActors).To(HaveLen(1))
			Expect(eipActors[0]).To(MatchJSON(expectedActor))
			Expect(poolActors).To(HaveLen(1))
			Expect(poolActors[0]).To(MatchJSON(expectedActor))

			var instanceExists bool
			Expect(suiteTx.QueryRow(ctx,
				"select exists (select 1 from compute_instances where id = $1)", instanceID,
			).Scan(&instanceExists)).To(Succeed())
			Expect(instanceExists).To(BeFalse())
			eips, err := externalIPDao.List().SetFilter(fmt.Sprintf(
				"this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, instanceID,
			)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(BeEmpty())
			Expect(queryChangeActors(ctx, "external_ips", "INSERT", eipID)).To(BeEmpty())
			Expect(queryChangeActors(ctx, "external_ip_pools", "UPDATE", poolID)).To(BeEmpty())

			pool, err := externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(pool.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
			Expect(pool.GetObject().GetStatus().GetAllocated()).To(BeZero())
		})

		It("does not infer helper actors when the ComputeInstance request has no identity", func() {
			const poolID = "guest-auto-eip-pool"
			createPool(poolID, 5)
			guestContext := auth.ContextWithSubject(ctx, auth.Guest)

			response, err := server.Create(guestContext, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			instanceID := response.GetObject().GetId()
			eips, err := externalIPDao.List().SetFilter(fmt.Sprintf(
				"this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, instanceID,
			)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(HaveLen(1))

			eipActors := queryChangeActors(ctx, "external_ips", "INSERT", eips.GetItems()[0].GetId())
			Expect(eipActors).To(HaveLen(1))
			Expect(eipActors[0]).To(BeNil())
			poolActors := queryChangeActors(ctx, "external_ip_pools", "UPDATE", poolID)
			Expect(poolActors).To(HaveLen(1))
			Expect(poolActors[0]).To(BeNil())
		})

		It("Defers the automatic attachment until the ComputeInstance is ready", func() {
			createPool("pool-1", 5)

			response, err := server.Create(ctx, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			ciID := response.GetObject().GetId()

			eipList, err := externalIPDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, ciID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			eip := eipList.GetItems()[0]
			Expect(eip.GetMetadata().GetLabels()[autoCreatedLabel]).To(Equal("true"))
			Expect(eip.GetMetadata().GetLabels()[autoCreatedKindLabel]).To(Equal("compute_instance"))
			Expect(eip.GetMetadata().GetAnnotations()[ownerReferenceAnnotation]).To(Equal(ciID))
			Expect(eip.GetMetadata().GetAnnotations()["osac.openshift.io/tenant"]).To(Equal(testTenant))
			Expect(eip.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))

			eiaList, err := externalIPAttachmentDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, ciID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())

		})

		It("Does not auto-provision when auto_external_ip_attachment is false", func() {
			createPool("pool-1", 5)

			response, err := server.Create(ctx, createRequest(false))
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())

			// Verify no ExternalIP was created
			eipList, err := externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(BeEmpty())

			// Verify pool capacity was not changed
			poolResp, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResp.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
		})

		It("Fails with FailedPrecondition when no pool has capacity", func() {
			createPool("empty-pool", 0)

			_, err := server.Create(ctx, createRequest(true))
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
		})

		It("Fails with FailedPrecondition when no pool exists", func() {
			_, err := server.Create(ctx, createRequest(true))
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
		})

		It("Fails with FailedPrecondition when only an IPv6 pool has capacity", func() {
			_, err := externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Id: "ipv6-pool",
					Metadata: privatev1.Metadata_builder{
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						IpFamily: privatev1.IPFamily_IP_FAMILY_IPV6,
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Available: 5,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, createRequest(true))
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			eipList, listErr := externalIPDao.List().Do(ctx)
			Expect(listErr).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(BeEmpty())
		})

		It("retains the ComputeInstance finalizer and auto ExternalIP until asynchronous cleanup", func() {
			createPool("pool-1", 5)

			// Create CI with auto EIP
			response, err := server.Create(ctx, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			ciID := response.GetObject().GetId()

			// Delete the CI
			_, err = server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{
				Id: ciID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// The API request starts deletion; the reconciler removes dependents in order.
			eiaList, err := externalIPAttachmentDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())

			// EIP remains until the asynchronous ComputeInstance cleanup reconciler removes it.
			eipList, err := externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))

			ci, err := server.generic.dao.Get().SetId(ciID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(ci.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(ci.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))

			// Pool capacity is restored only when the ExternalIP controller completes deletion.
			poolResp, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResp.GetObject().GetStatus().GetAvailable()).To(Equal(int64(4)))
			Expect(poolResp.GetObject().GetStatus().GetAllocated()).To(Equal(int64(1)))

		})

		It("blocks ComputeInstance deletion when a manually created attachment targets it", func() {
			createPool("pool-1", 5)
			response, err := server.Create(ctx, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			ciID := response.GetObject().GetId()

			eips, err := externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(HaveLen(1))
			_, err = externalIPAttachmentDao.Create().SetObject(privatev1.ExternalIPAttachment_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
					Name:   "manual-attachment",
				}.Build(),
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:      privatev1.ExternalIPLocalReference_builder{Id: eips.GetItems()[0].GetId()}.Build(),
					ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: ciID}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{Id: ciID}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))

			current, err := server.generic.dao.Get().SetId(ciID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(current.GetObject().GetMetadata().GetDeletionTimestamp()).To(BeNil())
		})

		It("Rejects update to auto_external_ip_attachment", func() {
			createPool("pool-1", 5)

			response, err := server.Create(ctx, createRequest(true))
			Expect(err).ToNot(HaveOccurred())
			ciID := response.GetObject().GetId()

			eipList, err := externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			// Attachment creation is deferred to the reconciler.
			eiaList, err := externalIPAttachmentDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())

			_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: ciID,
					Spec: privatev1.ComputeInstanceSpec_builder{
						AutoExternalIpAttachment: proto.Bool(false),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.auto_external_ip_attachment"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("auto_external_ip_attachment"))

			// The rejected update must not clean up the auto-created resources or restore capacity.
			eipList, err = externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(1))
			// The deferred attachment was never created, and the rejected update must not create one.
			eiaList, err = externalIPAttachmentDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())
			poolResp, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResp.GetObject().GetStatus().GetAvailable()).To(Equal(int64(4)))
			Expect(poolResp.GetObject().GetStatus().GetAllocated()).To(Equal(int64(1)))
			stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: ciID}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
		})

		It("Rejects enabling auto_external_ip_attachment and provisions nothing", func() {
			createPool("pool-1", 5)

			response, err := server.Create(ctx, createRequest(false))
			Expect(err).ToNot(HaveOccurred())
			ciID := response.GetObject().GetId()

			_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: ciID,
					Spec: privatev1.ComputeInstanceSpec_builder{
						AutoExternalIpAttachment: proto.Bool(true),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.auto_external_ip_attachment"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("auto_external_ip_attachment"))

			eipList, err := externalIPDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(BeEmpty())
			eiaList, err := externalIPAttachmentDao.List().Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())
			poolResp, err := externalIPPoolDao.Get().SetId("pool-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResp.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
			Expect(poolResp.GetObject().GetStatus().GetAllocated()).To(Equal(int64(0)))
			stored, err := server.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: ciID}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeFalse())
		})
	})
})

var _ = Describe("Compute instance networking reference scope", func() {
	It("allows only same-tenant resources in the instance project or tenant defaults", func() {
		owner := privatev1.Metadata_builder{Tenant: "tenant-a", Project: "project-a"}.Build()
		Expect(computeInstanceNetworkResourceInScope(owner,
			privatev1.Metadata_builder{Tenant: "tenant-a", Project: "project-a"}.Build())).To(BeTrue())
		Expect(computeInstanceNetworkResourceInScope(owner,
			privatev1.Metadata_builder{Tenant: "tenant-a", Project: "project-b"}.Build())).To(BeFalse())
		Expect(computeInstanceNetworkResourceInScope(owner,
			privatev1.Metadata_builder{
				Tenant: "tenant-a", Project: "project-b", Labels: map[string]string{defaultLabel: "true"},
			}.Build())).To(BeFalse())
		Expect(computeInstanceNetworkResourceInScope(owner,
			privatev1.Metadata_builder{
				Tenant: "tenant-a", Project: "", Labels: map[string]string{defaultLabel: "true"},
			}.Build())).To(BeTrue())
		Expect(computeInstanceNetworkResourceInScope(owner,
			privatev1.Metadata_builder{
				Tenant: "tenant-b", Project: "project-b", Labels: map[string]string{defaultLabel: "true"},
			}.Build())).To(BeFalse())
	})
})

var _ = Describe("Catalog materialized defaults", func() {
	BeforeEach(func() {
		seedReadyDefaultNetworking(testTenant, 0)
	})

	DescribeTable("rechecks catalog disk tiers after authoring", func(additional bool) {
		server, err := NewPrivateComputeInstancesServer().SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		result, err := server.storageTiersDao.Create().SetObject(privatev1.StorageTier_builder{Metadata: privatev1.Metadata_builder{Name: "tier", Tenant: auth.SharedTenant}.Build(), Status: privatev1.StorageTierStatus_builder{State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE}.Build()}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		tier := result.GetObject()
		instance := privatev1.ComputeInstance_builder{Spec: &privatev1.ComputeInstanceSpec{}}.Build()
		disk := privatev1.ComputeInstanceDisk_builder{StorageTier: privatev1.StorageTierReference_builder{Id: tier.GetId()}.Build()}.Build()
		if additional {
			instance.GetSpec().SetAdditionalDisks(privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{disk}}.Build())
		} else {
			instance.GetSpec().SetBootDisk(disk)
		}
		Expect(server.validateStorageTiers(ctx, instance)).To(Succeed())
		tier.GetStatus().SetState(privatev1.StorageTierState_STORAGE_TIER_STATE_UNSPECIFIED)
		_, err = server.storageTiersDao.Update().SetObject(tier).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(server.validateStorageTiers(ctx, instance)).ToNot(Succeed())
		tier.GetStatus().SetState(privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE)
		_, err = server.storageTiersDao.Update().SetObject(tier).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	},
		Entry("boot disk", false),
		Entry("additional disk", true),
	)

	Describe("Windows user_data_source validation on update", func() {
		var (
			server   *PrivateComputeInstancesServer
			subnetID string
		)

		BeforeEach(func() {
			var err error
			server, err = NewPrivateComputeInstancesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			k8sManager := "test-k8s-manager"
			_, err = reuseNetworkClassDAO.Create().SetObject(privatev1.NetworkClass_builder{
				FabricManager: "test-strategy",
				K8SManager:    &k8sManager,
				Metadata:      privatev1.Metadata_builder{Name: "win-network-class", Tenant: testTenant}.Build(),
				Status: privatev1.NetworkClassStatus_builder{
					State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a VirtualNetwork and Subnet for network validation.
			vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
				Id: "win-vnet",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-vnet",
					Tenant: testTenant,
					Labels: map[string]string{defaultLabel: "true"},
				}.Build(),
				Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			snResult, err := server.subnetsDao.Create().SetObject(privatev1.Subnet_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "win-subnet",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "win-vnet"}.Build(),
					Ipv4Cidr:       new("10.1.0.0/24"),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			subnetID = snResult.GetObject().GetId()

			// Create a default SecurityGroup for the Windows VirtualNetwork.
			sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Id: "win-sg-default",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-sg-default",
					Tenant: testTenant,
					Labels: map[string]string{defaultLabel: "true"},
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "win-vnet"}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create an instance type for the template spec defaults.
			_, err = server.instanceTypesDao.Create().SetObject(privatev1.InstanceType_builder{
				Id: "win-it",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-it",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.InstanceTypeSpec_builder{
					Vcpus:     4,
					MemoryGib: 16,
					State:     privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a storage tier for boot disk.
			_, err = server.storageTiersDao.Create().SetObject(privatev1.StorageTier_builder{
				Id: "win-tier",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-tier",
					Tenant: auth.SharedTenant,
				}.Build(),
				Status: privatev1.StorageTierStatus_builder{
					State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a Windows disk image.
			_, err = server.diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
				Id: "win-disk-image",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-disk-image",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.DiskImageSpec_builder{
					Lifecycle:     privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
					GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a template that references the Windows disk image.
			_, err = server.templatesDao.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
				Id:          "win-template",
				Title:       "Windows Template",
				Description: "Template for Windows VM tests",
				Metadata: privatev1.Metadata_builder{
					Name:   "win-template",
					Tenant: testTenant,
				}.Build(),
				SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "win-it"}.Build(),
					DiskImage:    &privatev1.DiskImageReference{Id: "win-disk-image"},
					BootDisk: privatev1.ComputeInstanceDisk_builder{
						SizeGib:     proto.Int32(50),
						StorageTier: privatev1.StorageTierReference_builder{Name: "win-tier"}.Build(),
					}.Build(),
					RunStrategy: privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("rejects a user-data Secret outside the ComputeInstance project",
			func(byName bool) {
				seedTenantProject(testTenant, "other-project")
				secretResult, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    fmt.Sprintf("win-cross-project-%s", uuid.NewString()[:8]),
						Tenant:  testTenant,
						Project: "other-project",
					}.Build(),
					Type: privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					Data: map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				secret := secretResult.GetObject()

				ref := privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()
				if byName {
					ref = privatev1.SecretLocalReference_builder{
						Name: secret.GetMetadata().GetName(),
					}.Build()
				}

				_, err = server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   fmt.Sprintf("win-cross-project-%s", uuid.NewString()[:8]),
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Secret: ref}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("there is no secret"))
			},
			Entry("by ID", false),
			Entry("by name", true),
		)

		DescribeTable("uses the stored ComputeInstance scope when validating an updated Secret",
			func(tenant, project string, byName bool) {
				ensureFixtureTenant(tenant)
				if project != "" {
					seedTenantProject(tenant, project)
				}
				secretResult, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    fmt.Sprintf("win-scope-%s", uuid.NewString()[:8]),
						Tenant:  tenant,
						Project: project,
					}.Build(),
					Type: privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					Data: map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				secret := secretResult.GetObject()

				validXML := `<?xml version="1.0" encoding="utf-8"?><unattend><settings/></unattend>`
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   fmt.Sprintf("win-scope-%s", uuid.NewString()[:8]),
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: &validXML}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				ref := privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()
				if byName {
					ref = privatev1.SecretLocalReference_builder{
						Name: secret.GetMetadata().GetName(),
					}.Build()
				}
				_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: created.GetObject().GetId(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							UserDataSource: privatev1.UserDataSource_builder{Secret: ref}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("there is no secret"))

				stored, err := server.generic.dao.Get().SetId(created.GetObject().GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), created.GetObject().GetSpec())).To(BeTrue())
			},
			Entry("other project by ID", testTenant, "other-project", false),
			Entry("other project by name", testTenant, "other-project", true),
			Entry("shared Secret", auth.SharedTenant, "", false),
			Entry("other tenant", "other-tenant", "", false),
		)

		DescribeTable("rejects invalid XML user_data_source.inline on create for a Windows instance",
			func(invalidXML, expectedMessage string) {
				_, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{Name: "win-invalid-xml"}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: &invalidXML}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(Equal("user_data_source.inline " + expectedMessage))
				Expect(err.Error()).NotTo(ContainSubstring("xml-content-sentinel"))
			},
			Entry("empty inline", "", "is not well-formed XML"),
			Entry("malformed XML", "<root>xml-content-sentinel", "is not well-formed XML"),
			Entry("prohibited directive", "<!DOCTYPE root><root>xml-content-sentinel</root>", "contains a prohibited XML directive"),
			Entry("UTF-16 declaration", `<?xml version="1.0" encoding="UTF-16"?><root>xml-content-sentinel</root>`, "has an unsupported encoding; UTF-8 is required"),
		)

		DescribeTable("rejects invalid XML user_data_source.inline on update for a Windows instance",
			func(invalidXML, expectedMessage string) {
				// Create a Windows instance with valid XML user_data_source.inline.
				validXML := `<?xml version="1.0" encoding="utf-8"?><unattend><settings/></unattend>`
				createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("win-test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: &validXML}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := createResponse.GetObject().GetId()
				before, err := server.generic.dao.Get().SetId(id).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Update with invalid XML user_data_source.inline — should be rejected.
				_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: id,
						Spec: privatev1.ComputeInstanceSpec_builder{
							UserDataSource: privatev1.UserDataSource_builder{Inline: &invalidXML}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.user_data_source"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(st.Message()).To(Equal("user_data_source.inline " + expectedMessage))
				Expect(st.Message()).NotTo(ContainSubstring("xml-content-sentinel"))
				after, err := server.generic.dao.Get().SetId(id).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(after.GetObject(), before.GetObject())).To(BeTrue())
			},
			Entry("empty inline", "", "is not well-formed XML"),
			Entry("plain text", "not xml at all", "is not well-formed XML"),
			Entry("forbidden literal character", "<!--xml-content-sentinel\x00--><root/>", "is not well-formed XML"),
			Entry("prohibited directive", "<!DOCTYPE root><root>xml-content-sentinel</root>", "contains a prohibited XML directive"),
			Entry("UTF-16 declaration", `<?xml version="1.0" encoding="UTF-16"?><root>xml-content-sentinel</root>`, "has an unsupported encoding; UTF-8 is required"),
		)

		It("accepts valid XML user_data_source.inline on update for a Windows instance", func() {
			// Create a Windows instance with valid XML user_data_source.inline.
			validXML := "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"utf-8\" ?><unattend><settings/></unattend>"
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("win-test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: &validXML}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal(validXML))
			id := createResponse.GetObject().GetId()

			// Update with valid XML user_data_source.inline — should succeed.
			updatedXML := `<?xml version="1.0" ?><unattend><a:b:c pass="oobeSystem"/></unattend>`
			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						UserDataSource: privatev1.UserDataSource_builder{Inline: &updatedXML}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.user_data_source"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal(updatedXML))
		})

		It("allows user_data_source.inline update when the Windows disk image becomes OBSOLETE", func() {
			// Create a Windows instance with valid XML user_data_source.inline while the image is AVAILABLE.
			validXML := `<?xml version="1.0" encoding="utf-8"?><unattend><settings/></unattend>`
			createResponse, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("win-test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{Inline: &validXML}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			id := createResponse.GetObject().GetId()

			// Transition the disk image to OBSOLETE after the instance was created.
			getResponse, err := server.diskImagesDao.Get().SetId("win-disk-image").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			diskImage := getResponse.GetObject()
			diskImage.GetSpec().SetLifecycle(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE)
			_, err = server.diskImagesDao.Update().SetObject(diskImage).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Updating user_data_source.inline should succeed despite the OBSOLETE image; the
			// update path resolves the image without lifecycle checks because
			// disk_image is immutable.
			updatedXML := `<?xml version="1.0" encoding="utf-8"?><unattend><settings pass="oobeSystem"/></unattend>`
			updateResponse, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						UserDataSource: privatev1.UserDataSource_builder{Inline: &updatedXML}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.user_data_source"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetUserDataSource().GetInline()).To(Equal(updatedXML))

			// XML validation still applies: invalid XML must still be rejected.
			invalidXML := "this is not xml"
			_, err = server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: privatev1.ComputeInstance_builder{
					Id: id,
					Spec: privatev1.ComputeInstanceSpec_builder{
						UserDataSource: privatev1.UserDataSource_builder{Inline: &invalidXML}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.user_data_source"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			st, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(st.Message()).To(ContainSubstring("not well-formed XML"))

			// Restore the image lifecycle so BeforeEach-created state is not polluted.
			getResponse, err = server.diskImagesDao.Get().SetId("win-disk-image").Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			diskImage = getResponse.GetObject()
			diskImage.GetSpec().SetLifecycle(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)
			_, err = server.diskImagesDao.Update().SetObject(diskImage).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		})

		Context("Secret-backed Windows updates", func() {
			createSecret := func(secretType privatev1.SecretType, tenant string,
				data map[string][]byte) *privatev1.Secret {
				result, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("win-userdata-%s", uuid.NewString()[:8]),
						Tenant: tenant,
					}.Build(),
					Type: secretType,
					Data: data,
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return result.GetObject()
			}
			createSecretRef := func(secret *privatev1.Secret) *privatev1.SecretLocalReference {
				return privatev1.SecretLocalReference_builder{
					Id:   secret.GetId(),
					Name: secret.GetMetadata().GetName(),
				}.Build()
			}
			createInstance := func(secret *privatev1.Secret, templateID,
				diskImageID string) *privatev1.ComputeInstance {
				result, err := server.generic.dao.Create().SetObject(privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("win-secret-%s", uuid.NewString()[:8]),
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: templateID}.Build(),
						DiskImage:    privatev1.DiskImageReference_builder{Id: diskImageID}.Build(),
						InstanceType: privatev1.InstanceTypeReference_builder{Id: "win-it"}.Build(),
						UserDataSource: privatev1.UserDataSource_builder{
							Secret: createSecretRef(secret),
						}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
							}.Build(),
						},
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return result.GetObject()
			}
			createWindowsInstance := func(secret *privatev1.Secret) *privatev1.ComputeInstance {
				return createInstance(secret, "win-template", "win-disk-image")
			}
			updateSecret := func(instanceID string, ref *privatev1.SecretLocalReference) (
				*privatev1.ComputeInstancesUpdateResponse, error) {
				return server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: instanceID,
						Spec: privatev1.ComputeInstanceSpec_builder{
							UserDataSource: privatev1.UserDataSource_builder{Secret: ref}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.user_data_source"},
					},
				}.Build())
			}
			fetchInstance := func(instanceID string) *privatev1.ComputeInstance {
				stored, err := server.generic.dao.Get().SetId(instanceID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return stored.GetObject()
			}
			newWindowsSecret := func() *privatev1.Secret {
				return createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, testTenant,
					map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
			}

			DescribeTable("accepts an unchanged Windows Secret reference",
				func(byName bool) {
					secret := newWindowsSecret()
					instance := createWindowsInstance(secret)
					ref := privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()
					if byName {
						ref = privatev1.SecretLocalReference_builder{Name: secret.GetMetadata().GetName()}.Build()
					}

					response, err := updateSecret(instance.GetId(), ref)
					Expect(err).ToNot(HaveOccurred())
					resolved := response.GetObject().GetSpec().GetUserDataSource().GetSecret()
					Expect(resolved.GetId()).To(Equal(secret.GetId()))
					Expect(resolved.GetName()).To(Equal(secret.GetMetadata().GetName()))
				},
				Entry("by ID", false),
				Entry("by name", true),
			)

			DescribeTable("rejects a conflicting name for the stored Windows Secret",
				func(maskPath string) {
					secret := newWindowsSecret()
					instance := createWindowsInstance(secret)
					before := fetchInstance(instance.GetId())
					ref := privatev1.SecretLocalReference_builder{Name: "conflicting-secret-name"}.Build()
					if maskPath == "spec.user_data_source" {
						ref.SetId(secret.GetId())
					}
					candidate := proto.Clone(before).(*privatev1.ComputeInstance)
					candidate.GetSpec().GetUserDataSource().SetSecret(ref)

					_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: candidate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{maskPath}},
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("user_data_source.secret is immutable"))
					Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
				},
				Entry("ID and conflicting name", "spec.user_data_source"),
				Entry("name child retaining the stored ID", "spec.user_data_source.secret.name"),
			)

			DescribeTable("validates switching from inline Windows user data to a Secret", func(secretType privatev1.SecretType) {
				inline := "<unattend/>"
				created, err := server.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("win-inline-secret-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "win-template"}.Build(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: &inline}.Build(),
							NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{
									Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				before := fetchInstance(created.GetObject().GetId())
				secret := createSecret(secretType, testTenant,
					map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
				response, err := updateSecret(created.GetObject().GetId(), createSecretRef(secret))
				if secretType != privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("expected SECRET_TYPE_WINDOWS_USER_DATA"))
					Expect(proto.Equal(fetchInstance(created.GetObject().GetId()), before)).To(BeTrue())
					return
				}
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).
					To(Equal(secret.GetId()))
				Expect(fetchInstance(created.GetObject().GetId()).GetSpec().GetUserDataSource().GetSecret().GetId()).
					To(Equal(secret.GetId()))
			},
				Entry("accepts WINDOWS_USER_DATA", privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA),
				Entry("rejects USER_DATA without persistence", privatev1.SecretType_SECRET_TYPE_USER_DATA),
			)

			It("accepts userdata of exactly the maximum size on a Windows Secret reference", func() {
				secret := createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, testTenant,
					map[string][]byte{
						userDataSecretDataKey: []byte("<root>" + strings.Repeat("x", bareMetalInstanceUserDataMaxBytes-13) + "</root>"),
					})
				instance := createWindowsInstance(secret)

				response, err := updateSecret(instance.GetId(), createSecretRef(secret))
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).
					To(Equal(secret.GetId()))
			})

			DescribeTable("rejects selected removal of the Windows Secret source without persistence",
				func(mask *fieldmaskpb.FieldMask, source *privatev1.UserDataSource) {
					instance := createWindowsInstance(newWindowsSecret())
					before := fetchInstance(instance.GetId())
					candidate := proto.Clone(before).(*privatev1.ComputeInstance)
					candidate.GetSpec().SetUserDataSource(source)

					_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object: candidate, UpdateMask: mask,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
				},
				Entry("nil-mask replacement omits the source", nil, nil),
				Entry("parent spec omits the source", &fieldmaskpb.FieldMask{Paths: []string{"spec"}}, nil),
				Entry("exact source is absent", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source"}}, nil),
				Entry("Secret child is absent", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source.secret"}}, nil),
				Entry("exact source is empty", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source"}},
					&privatev1.UserDataSource{}),
				Entry("Secret reference is empty", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source.secret"}},
					privatev1.UserDataSource_builder{Secret: &privatev1.SecretLocalReference{}}.Build()),
			)

			It("rejects changing the reference to a missing Secret without mutating the instance",
				func() {
					secret := newWindowsSecret()
					instance := createWindowsInstance(secret)

					_, err := updateSecret(instance.GetId(),
						privatev1.SecretLocalReference_builder{Id: uuid.NewString()}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(fetchInstance(instance.GetId()).GetSpec().GetUserDataSource().
						GetSecret().GetId()).To(Equal(secret.GetId()))
				})

			It("allows updating an unrelated field", func() {
				secret := newWindowsSecret()
				instance := createWindowsInstance(secret)
				before := proto.Clone(fetchInstance(instance.GetId()).GetSpec().GetUserDataSource()).(*privatev1.UserDataSource)
				unselectedInline := "not XML"

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: instance.GetId(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							RunStrategy:    privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
							UserDataSource: privatev1.UserDataSource_builder{Inline: &unselectedInline}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.run_strategy"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetRunStrategy()).
					To(Equal(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
				Expect(proto.Equal(fetchInstance(instance.GetId()).GetSpec().GetUserDataSource(), before)).To(BeTrue())
				Expect(response.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secret.GetId()))
			})

			It("treats an explicit empty mask as a no-op without resolving Windows user data", func() {
				secret := newWindowsSecret()
				instance := createWindowsInstance(secret)
				before := fetchInstance(instance.GetId())
				_, err := server.secretsDao.Delete().SetId(secret.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				unselectedInline := "not XML"

				response, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: privatev1.ComputeInstance_builder{
						Id: instance.GetId(),
						Spec: privatev1.ComputeInstanceSpec_builder{
							UserDataSource: privatev1.UserDataSource_builder{Inline: &unselectedInline}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(response.GetObject(), before)).To(BeTrue())
				Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
			})

			It("rejects an unchanged Windows Secret outside the ComputeInstance project", func() {
				seedTenantProject(testTenant, "other-project")
				result, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    fmt.Sprintf("win-secret-other-project-%s", uuid.NewString()[:8]),
						Tenant:  testTenant,
						Project: "other-project",
					}.Build(),
					Type: privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA,
					Data: map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")},
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				secret := result.GetObject()
				instance := createWindowsInstance(secret)

				_, err = updateSecret(instance.GetId(), createSecretRef(secret))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("there is no secret"))
				Expect(fetchInstance(instance.GetId()).GetSpec().GetUserDataSource().GetSecret().GetId()).
					To(Equal(secret.GetId()))
			})

			DescribeTable("rejects an invalid unchanged Windows Secret selected by the update mask",
				func(mask *fieldmaskpb.FieldMask) {
					secret := createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, testTenant,
						map[string][]byte{"other": []byte("value")})
					instance := createWindowsInstance(secret)
					before := fetchInstance(instance.GetId())

					_, err := server.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
						Object:     proto.Clone(before).(*privatev1.ComputeInstance),
						UpdateMask: mask,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("non-empty 'userdata' entry"))
					Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
				},
				Entry("nil mask", nil),
				Entry("parent spec", &fieldmaskpb.FieldMask{Paths: []string{"spec"}}),
				Entry("exact source", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source"}}),
				Entry("Secret child", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source.secret"}}),
				Entry("Secret ID child", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source.secret.id"}}),
				Entry("Secret name child", &fieldmaskpb.FieldMask{Paths: []string{"spec.user_data_source.secret.name"}}),
			)

			It("rejects changing the Secret reference", func() {
				secret := newWindowsSecret()
				instance := createWindowsInstance(secret)
				replacement := createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, testTenant,
					map[string][]byte{userDataSecretDataKey: []byte("replacement")})

				_, err := updateSecret(instance.GetId(), createSecretRef(replacement))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("user_data_source.secret is immutable"))
			})

			DescribeTable("rejects an unchanged Secret with the wrong type for Windows",
				func(secretType privatev1.SecretType, byName bool) {
					secret := createSecret(secretType, testTenant,
						map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
					instance := createWindowsInstance(secret)
					before := proto.Clone(fetchInstance(instance.GetId())).(*privatev1.ComputeInstance)
					ref := privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build()
					if byName {
						ref = privatev1.SecretLocalReference_builder{Name: secret.GetMetadata().GetName()}.Build()
					}

					_, err := updateSecret(instance.GetId(), ref)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("expected SECRET_TYPE_WINDOWS_USER_DATA"))
					Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
				},
				Entry("USER_DATA by ID", privatev1.SecretType_SECRET_TYPE_USER_DATA, false),
				Entry("USER_DATA by name", privatev1.SecretType_SECRET_TYPE_USER_DATA, true),
				Entry("SSH public key", privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, false),
				Entry("opaque", privatev1.SecretType_SECRET_TYPE_OPAQUE, false),
			)

			It("rejects an unchanged reference when the Secret no longer exists", func() {
				secret := newWindowsSecret()
				instance := createWindowsInstance(secret)
				_, err := server.secretsDao.Delete().SetId(secret.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = updateSecret(instance.GetId(), createSecretRef(secret))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("there is no secret"))
			})

			DescribeTable("validates Secret scope and content",
				func(tenant string, data map[string][]byte, expected string) {
					secret := createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, tenant, data)
					instance := createWindowsInstance(secret)
					before := fetchInstance(instance.GetId())

					_, err := updateSecret(instance.GetId(), createSecretRef(secret))
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring(expected))
					Expect(proto.Equal(fetchInstance(instance.GetId()), before)).To(BeTrue())
				},
				Entry("empty userdata entry",
					testTenant,
					map[string][]byte{userDataSecretDataKey: {}},
					"non-empty 'userdata' entry"),
				Entry("oversized userdata entry",
					testTenant,
					map[string][]byte{userDataSecretDataKey: []byte(strings.Repeat("x", bareMetalInstanceUserDataMaxBytes+1))},
					"exceeds the maximum"),
				Entry("shared tenant Secret",
					auth.SharedTenant,
					map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")},
					"there is no secret"),
			)

			DescribeTable("rejects a WINDOWS_USER_DATA Secret without a Windows image",
				func(family privatev1.GuestOSFamily) {
					_, err := server.diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
						Id: "userdata-linux-disk-image",
						Metadata: privatev1.Metadata_builder{
							Name:   "userdata-linux-disk-image",
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.DiskImageSpec_builder{
							Lifecycle:     privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
							GuestOsFamily: family,
						}.Build(),
					}.Build()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					_, err = server.templatesDao.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
						Id: "userdata-linux-template",
						Metadata: privatev1.Metadata_builder{
							Name:   "userdata-linux-template",
							Tenant: testTenant,
						}.Build(),
						SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
							DiskImage: &privatev1.DiskImageReference{Id: "userdata-linux-disk-image"},
						}.Build(),
					}.Build()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())

					secret := createSecret(privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, testTenant,
						map[string][]byte{userDataSecretDataKey: []byte("<unattend/>")})
					instance := createInstance(secret, "userdata-linux-template", "userdata-linux-disk-image")

					_, err = updateSecret(instance.GetId(), createSecretRef(secret))
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err.Error()).To(ContainSubstring("expected SECRET_TYPE_USER_DATA"))
				},
				Entry("Linux", privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX),
				Entry("unspecified family", privatev1.GuestOSFamily_GUEST_OS_FAMILY_UNSPECIFIED),
			)
		})
	})
})
