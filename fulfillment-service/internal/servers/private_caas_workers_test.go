package servers

import (
	"fmt"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("CaaS worker Create authorization", func() {
	It("requires the controller caller and the owning Cluster attachment contract", func() {
		server, err := NewPrivateBareMetalInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())

		clusterID := uuid.NewString()
		subnetID := uuid.NewString()
		userSecurityGroupID := uuid.NewString()
		autoSecurityGroupID := uuid.NewString()
		seedNetworkClass(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY)
		vnID := seedVirtualNetwork(testTenant, "10.44.0.0/16",
			privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY, nil).GetId()
		_, err = server.subnetsDao.Create().SetObject(privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Name: fmt.Sprintf("worker-subnet-%s", uuid.NewString()[:8]), Tenant: testTenant,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				Ipv4Cidr:       new("10.44.0.0/24"),
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		_, err = server.securityGroupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
			Id: userSecurityGroupID,
			Metadata: privatev1.Metadata_builder{
				Name: fmt.Sprintf("worker-sg-%s", uuid.NewString()[:8]), Tenant: testTenant,
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		_, err = server.securityGroupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
			Id: autoSecurityGroupID,
			Metadata: privatev1.Metadata_builder{
				Name:    caasAutoClusterSecurityGroupPrefix + clusterID,
				Tenant:  testTenant,
				Creator: systemCreator,
				Labels: map[string]string{
					autoCreatedLabel:     "true",
					autoCreatedForLabel:  clusterID,
					autoCreatedKindLabel: "cluster",
				},
				Annotations: map[string]string{tenantAnnotation: testTenant, ownerReferenceAnnotation: clusterID},
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		seedTenantProject(testTenant, auth.SystemProjectName)
		clusterSSHKeyName := "worker-key-" + uuid.NewString()[:8]
		clusterSSHKey, err := server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: uuid.NewString(),
			Metadata: privatev1.Metadata_builder{
				Name: clusterSSHKeyName, Tenant: testTenant, Project: auth.SystemProjectName,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		clusterSSHKeyReference := privatev1.SecretReference_builder{
			Id: clusterSSHKey.GetObject().GetId(), Name: clusterSSHKeyName, Project: auth.SystemProjectName,
			Tenant: testTenant,
		}.Build()

		_, err = server.clustersDao.Create().SetObject(privatev1.Cluster_builder{
			Id:       clusterID,
			Metadata: privatev1.Metadata_builder{Name: "worker-cluster", Tenant: testTenant}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				SupportsAutomaticCaasEndpoints: true,
				SshKey:                         clusterSSHKeyReference,
				NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{Id: userSecurityGroupID}.Build(),
					},
				}.Build(),
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"workers": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType:    privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type"}.Build(),
							FabricInterface: "data-0",
						}.Build(),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		worker := privatev1.BareMetalInstance_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   "worker-bmi",
				Tenant: testTenant,
				Annotations: map[string]string{
					clusterAPIIDAnnotation: clusterID,
				},
			}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type"}.Build(),
				SshKey:       proto.Clone(clusterSSHKeyReference).(*privatev1.SecretReference),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
						Interface: new("data-0"),
						SecurityGroups: []*privatev1.SecurityGroupLocalReference{
							privatev1.SecurityGroupLocalReference_builder{Id: userSecurityGroupID}.Build(),
							privatev1.SecurityGroupLocalReference_builder{Id: autoSecurityGroupID}.Build(),
						},
					}.Build(),
				},
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				Cluster: privatev1.ClusterLocalReference_builder{Id: clusterID}.Build(),
				NodeSet: new("workers"),
			}.Build(),
		}.Build()

		unauthorizedErr := server.validateCaaSWorkerCreate(ctx, protoCloneBareMetalInstance(worker))
		Expect(grpcstatus.Code(unauthorizedErr)).To(Equal(grpccodes.InvalidArgument))

		Expect(server.validateCaaSWorkerCreate(controllerContext(ctx), worker)).To(Succeed())

		wrongGroups := protoCloneBareMetalInstance(worker)
		wrongGroups.GetSpec().GetNetworkAttachments()[0].SetSecurityGroups([]*privatev1.SecurityGroupLocalReference{
			privatev1.SecurityGroupLocalReference_builder{Id: autoSecurityGroupID}.Build(),
			privatev1.SecurityGroupLocalReference_builder{Id: userSecurityGroupID}.Build(),
		})
		Expect(grpcstatus.Code(server.validateCaaSWorkerCreate(controllerContext(ctx), wrongGroups))).
			To(Equal(grpccodes.InvalidArgument))

		// CI templates without automatic endpoint support do not create the
		// server-owned Cluster SecurityGroup, so their worker must carry only
		// the groups from the Cluster's explicit network attachment.
		plainClusterID := uuid.NewString()
		_, err = server.clustersDao.Create().SetObject(privatev1.Cluster_builder{
			Id:       plainClusterID,
			Metadata: privatev1.Metadata_builder{Name: "worker-cluster-without-auto-sg", Tenant: testTenant}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{Id: userSecurityGroupID}.Build(),
					},
				}.Build(),
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"workers": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType:    privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type"}.Build(),
							FabricInterface: "data-0",
						}.Build(),
					}.Build(),
				},
			}.Build(),
			Status: privatev1.ClusterStatus_builder{State: privatev1.ClusterState_CLUSTER_STATE_PROGRESSING}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		workerWithoutAutoSecurityGroup := privatev1.BareMetalInstance_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   "worker-bmi-without-auto-sg",
				Tenant: testTenant,
				Annotations: map[string]string{
					clusterAPIIDAnnotation: plainClusterID,
				},
			}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type"}.Build(),
				NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
					privatev1.BareMetalNetworkAttachment_builder{
						Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
						Interface: new("data-0"),
						SecurityGroups: []*privatev1.SecurityGroupLocalReference{
							privatev1.SecurityGroupLocalReference_builder{Id: userSecurityGroupID}.Build(),
						},
					}.Build(),
				},
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				Cluster: privatev1.ClusterLocalReference_builder{Id: plainClusterID}.Build(),
				NodeSet: new("workers"),
			}.Build(),
		}.Build()
		Expect(server.validateCaaSWorkerCreate(controllerContext(ctx), workerWithoutAutoSecurityGroup)).To(Succeed())

		// Exercise the same ownership metadata through Create, so the server
		// contract the producer relies on is covered end to end.
		Expect(createTestBareMetalInstanceType(ctx, "default-type",
			bareMetalNetworkPort("data-0", "fabric"),
			bareMetalNetworkPort("data-1", "fabric"),
			bareMetalNetworkPort("mgmt-0", "management"),
			bareMetalNetworkPort("bmc-0", "lifecycle"))).To(Succeed())
		createDiskImageWithLifecycle("caas-worker-disk-image",
			privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)
		Expect(seedBareMetalCatalogItemTemplate(ctx, testTenant, "", "caas-worker-template",
			bareMetalInstanceTypeReference("default-type"))).To(Succeed())
		create := protoCloneBareMetalInstance(worker)
		create.Spec.InstanceType = privatev1.BareMetalInstanceTypeReference_builder{
			Id: "default-type", Tenant: "shared",
		}.Build()
		create.Spec.Template = privatev1.BareMetalInstanceTemplateReference_builder{Id: "caas-worker-template"}.Build()
		create.Spec.DiskImage = privatev1.DiskImageReference_builder{Id: "caas-worker-disk-image"}.Build()
		create.Spec.UserDataSource = privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build()
		response, err := server.Create(controllerContext(ctx), privatev1.BareMetalInstancesCreateRequest_builder{
			Object: create,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetMetadata().GetAnnotations()).To(HaveKeyWithValue(clusterAPIIDAnnotation, clusterID))
		Expect(response.GetObject().GetStatus().GetCluster().GetId()).To(Equal(clusterID))
		Expect(proto.Equal(response.GetObject().GetSpec().GetSshKey(), clusterSSHKeyReference)).To(BeTrue(),
			"the worker must retain the stored Cluster key reference")

		By("rejecting a controller's attempt to substitute a protected key")
		forgedWorker := protoCloneBareMetalInstance(create)
		forgedWorker.GetMetadata().SetName("worker-bmi-forged-key")
		forgedWorker.GetSpec().SetSshKey(privatev1.SecretReference_builder{
			Id: "arbitrary-protected-key", Name: "arbitrary", Project: auth.SystemProjectName,
		}.Build())
		_, err = server.Create(controllerContext(ctx), privatev1.BareMetalInstancesCreateRequest_builder{
			Object: forgedWorker,
		}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
		standaloneProtectedReference := protoCloneBareMetalInstance(create)
		standaloneProtectedReference.GetMetadata().SetName("worker-bmi-standalone-protected-key")
		err = server.validateAndResolveSshKey(controllerContext(ctx), standaloneProtectedReference)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied),
			"controller references without trusted Cluster inheritance remain forbidden")

		By("rejecting a worker whose tenant differs from the stored Cluster")
		wrongTenantWorker := protoCloneBareMetalInstance(create)
		wrongTenantWorker.GetMetadata().SetName("worker-bmi-wrong-tenant")
		wrongTenantWorker.GetMetadata().SetTenant("another-tenant")
		_, err = server.Create(controllerContext(ctx), privatev1.BareMetalInstancesCreateRequest_builder{
			Object: wrongTenantWorker,
		}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
	})

	It("rejects a standalone instance that attaches a Cluster's automatic SecurityGroup", func() {
		server, err := NewPrivateBareMetalInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())

		clusterID := uuid.NewString()
		subnetID := uuid.NewString()
		autoSecurityGroupID := uuid.NewString()
		seedNetworkClass(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY)
		vnID := seedVirtualNetwork(testTenant, "10.45.0.0/16",
			privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY, nil).GetId()
		_, err = server.subnetsDao.Create().SetObject(privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Name: fmt.Sprintf("standalone-subnet-%s", uuid.NewString()[:8]), Tenant: testTenant,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				Ipv4Cidr:       new("10.45.0.0/24"),
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = server.securityGroupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
			Id: autoSecurityGroupID,
			Metadata: privatev1.Metadata_builder{
				Name:    caasAutoClusterSecurityGroupPrefix + clusterID,
				Tenant:  testTenant,
				Creator: systemCreator,
				Labels: map[string]string{
					autoCreatedLabel:     "true",
					autoCreatedForLabel:  clusterID,
					autoCreatedKindLabel: "cluster",
				},
				Annotations: map[string]string{tenantAnnotation: testTenant, ownerReferenceAnnotation: clusterID},
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
				Hub:   "network-hub-a",
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		Expect(createTestBareMetalInstanceType(ctx, "standalone-type",
			bareMetalNetworkPort("data-0", "fabric"),
			bareMetalNetworkPort("mgmt-0", "management"),
			bareMetalNetworkPort("bmc-0", "lifecycle"))).To(Succeed())
		createDiskImageWithLifecycle("standalone-disk-image",
			privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE, nil)
		Expect(seedBareMetalCatalogItemTemplate(ctx, testTenant, "", "standalone-template",
			bareMetalInstanceTypeReference("standalone-type"))).To(Succeed())

		standalone := privatev1.BareMetalInstancesCreateRequest_builder{
			Object: privatev1.BareMetalInstance_builder{
				Metadata: privatev1.Metadata_builder{Name: "standalone-bmi", Tenant: testTenant}.Build(),
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "standalone-template"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "standalone-type", Tenant: "shared"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "standalone-disk-image"}.Build(),
					UserDataSource: privatev1.UserDataSource_builder{
						Inline: new("#cloud-config"),
					}.Build(),
					NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
						privatev1.BareMetalNetworkAttachment_builder{
							Subnet:    privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
							Interface: new("data-0"),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{
								privatev1.SecurityGroupLocalReference_builder{Id: autoSecurityGroupID}.Build(),
							},
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build()
		response, err := server.Create(ctx, standalone)
		Expect(response).To(BeNil())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		Expect(err.Error()).To(ContainSubstring("automatic Cluster SecurityGroup"))

		// A worker of a different Cluster must not take over the group either.
		worker := protoCloneBareMetalInstance(standalone.GetObject())
		worker.GetMetadata().SetName("standalone-worker-of-another-cluster")
		worker.GetMetadata().SetAnnotations(map[string]string{
			clusterAPIIDAnnotation: uuid.NewString(),
		})
		Expect(grpcstatus.Code(validateAutomaticClusterSecurityGroupAttachment(
			controllerContext(ctx), worker, &privatev1.SecurityGroup{
				Metadata: privatev1.Metadata_builder{
					Creator: systemCreator,
					Labels: map[string]string{
						autoCreatedLabel:     "true",
						autoCreatedForLabel:  clusterID,
						autoCreatedKindLabel: "cluster",
					},
				}.Build(),
			}))).To(Equal(grpccodes.FailedPrecondition))
	})
})

func protoCloneBareMetalInstance(instance *privatev1.BareMetalInstance) *privatev1.BareMetalInstance {
	return proto.Clone(instance).(*privatev1.BareMetalInstance)
}
