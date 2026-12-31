/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// bmiTestSSHPublicKey is a valid OpenSSH public key used to satisfy the
// requirement that a BareMetalInstance provide at least one authentication
// method (ssh_key or user_data) at create time.
const bmiTestSSHPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

const bmiNetworkStatusTestFinalizer = "it.osac.openshift.io/network-status-test"

var _ = Describe("BareMetalInstance lifecycle", Label("area:bmaas"), func() {
	var (
		bareMetalInstancesClient            publicv1.BareMetalInstancesClient
		privateBareMetalInstancesClient     privatev1.BareMetalInstancesClient
		bareMetalInstanceTemplatesClient    privatev1.BareMetalInstanceTemplatesClient
		bareMetalInstanceCatalogItemsClient privatev1.BareMetalInstanceCatalogItemsClient
		bareMetalInstanceTypesClient        privatev1.BareMetalInstanceTypesClient
		diskImagesClient                    privatev1.DiskImagesClient
		templateId                          string
		catalogItemId                       string
		instanceTypeId                      string
		defaultDiskImageId                  string
		defaultDiskImageName                string
		defaultNetworkingFixture            resourceNetworkFixture
		tenantName                          string
		tenantUsername                      string
		tenantPassword                      string
	)

	BeforeEach(func(ctx context.Context) {
		tenantIdentity := createCatalogItemTenantAdminIdentityFixture(ctx)
		tenantName = tenantIdentity.TenantID
		tenantUsername = tenantIdentity.Username
		tenantPassword = tenantIdentity.Password
		defaultNetworkingFixture = ensureTenantDefaultNetworkingFixture(ctx, tenantName, "")

		// Create clients
		bareMetalInstancesClient = publicv1.NewBareMetalInstancesClient(tenantIdentity.Conn)
		privateBareMetalInstancesClient = privatev1.NewBareMetalInstancesClient(tool.InternalView().AdminConn())
		bareMetalInstanceTemplatesClient = privatev1.NewBareMetalInstanceTemplatesClient(tool.InternalView().AdminConn())
		bareMetalInstanceCatalogItemsClient = privatev1.NewBareMetalInstanceCatalogItemsClient(tool.InternalView().AdminConn())
		bareMetalInstanceTypesClient = privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
		diskImagesClient = privatev1.NewDiskImagesClient(tool.InternalView().AdminConn())

		// Create BareMetalInstanceType before the template so the template can
		// provide the effective type for catalog-based instance creation.
		instanceTypeResp, err := bareMetalInstanceTypesClient.Create(ctx, privatev1.BareMetalInstanceTypesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceType_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   fmt.Sprintf("test-instance-type-%s", uuid.New()[24:32]),
					Tenant: auth.SharedTenant,
				}.Build(),
				Spec: privatev1.BareMetalInstanceTypeSpec_builder{
					Hardware: privatev1.BareMetalHardwareSpec_builder{
						Cpu: privatev1.BareMetalCPUSpec_builder{
							Cores:          4,
							Architecture:   "amd64",
							ThreadsPerCore: 2,
						}.Build(),
						Memory: privatev1.BareMetalMemorySpec_builder{
							TotalGb: 16,
						}.Build(),
						NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
							privatev1.BareMetalNetworkPortSpec_builder{
								Name:  "data-0",
								Role:  "fabric",
								Type:  "Ethernet",
								Speed: "25Gbps",
							}.Build(),
							privatev1.BareMetalNetworkPortSpec_builder{
								Name:  "management-0",
								Role:  "management",
								Type:  "Ethernet",
								Speed: "1Gbps",
							}.Build(),
							privatev1.BareMetalNetworkPortSpec_builder{
								Name:  "storage-0",
								Role:  "storage",
								Type:  "Ethernet",
								Speed: "25Gbps",
							}.Build(),
							privatev1.BareMetalNetworkPortSpec_builder{
								Name:  "lifecycle-0",
								Role:  "lifecycle",
								Type:  "Ethernet",
								Speed: "1Gbps",
							}.Build(),
						},
					}.Build(),
					HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
						MatchLabels: map[string]string{
							"osac.openshift.io/host-type": "compute",
						},
					}.Build(),
					Description: "Test bare metal instance type for integration tests.",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		instanceTypeId = instanceTypeResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := bareMetalInstanceTypesClient.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{
				Id: instanceTypeId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Create BareMetalInstanceTemplate with an explicit ID that matches the BMFO CRD
		// validation pattern (^[a-zA-Z_][a-zA-Z0-9._]*$). Auto-generated UUIDs start with
		// a digit and are rejected by the CRD when the controller creates the CR.
		templateResp, err := bareMetalInstanceTemplatesClient.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceTemplate_builder{
				Id:          fmt.Sprintf("test_template_%s", strings.ReplaceAll(uuid.New(), "-", "_")),
				Title:       "Test BMI Template",
				Description: "Template for bare metal instance lifecycle test.",
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-template-%s", uuid.New()[24:32]),
				}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
					Id: instanceTypeId, Tenant: "shared",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		templateId = templateResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := bareMetalInstanceTemplatesClient.Delete(ctx, privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{
				Id: templateId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		diskImageResp, err := diskImagesClient.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
			Object: privatev1.DiskImage_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-default-di-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: privatev1.DiskImageSpec_builder{
					SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
					SourceRef:     "quay.io/test/rhel9:latest",
					GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
					Architecture: []privatev1.Architecture{
						privatev1.Architecture_ARCHITECTURE_AMD64,
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		defaultDiskImageId = diskImageResp.GetObject().GetId()
		defaultDiskImageName = diskImageResp.GetObject().GetMetadata().GetName()
		DeferCleanup(func(ctx context.Context) {
			_, err := diskImagesClient.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{
				Id: defaultDiskImageId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Create a published Catalog Item for provisioning; drafts remain readable.
		catalogResp, err := bareMetalInstanceCatalogItemsClient.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
			Object: privatev1.BareMetalInstanceCatalogItem_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-catalog-item-%s", uuid.New()[24:32]),
				}.Build(),
				Title:     "Test BMI Catalog Item",
				Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
				Published: true,
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		catalogItemId = catalogResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := bareMetalInstanceCatalogItemsClient.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{
				Id: catalogItemId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

	})

	It("Creates a BareMetalInstance with omitted networking and verifies fields", func(ctx context.Context) {
		// Omitted network_attachments request the tenant default Subnet and
		// SecurityGroup; the BeforeEach ensured a ready default fixture.
		network := defaultNetworkingFixture

		// Create BareMetalInstance via public API
		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:      publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := createResp.GetObject()
		Expect(object).ToNot(BeNil())
		bareMetalInstanceId := object.GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		// Omitted network_attachments should resolve to one attachment with the
		// tenant default Subnet/SecurityGroup and the first fabric interface.
		Expect(object.GetSpec().GetNetworkAttachments()).To(HaveLen(1),
			"omitted network_attachments should resolve to one default attachment")
		createAttachment := object.GetSpec().GetNetworkAttachments()[0]
		Expect(createAttachment.GetSubnet().GetId()).To(Equal(network.subnetID),
			"default attachment should reference the tenant default Subnet")
		Expect(createAttachment.GetSecurityGroups()).To(HaveLen(1),
			"default attachment should apply exactly one default SecurityGroup")
		Expect(createAttachment.GetSecurityGroups()[0].GetId()).To(Equal(network.securityGroupID),
			"default attachment should reference the tenant default SecurityGroup")
		Expect(createAttachment.GetInterface()).To(Equal("data-0"),
			"default attachment should select the first fabric-role interface")

		// Verify the BareMetalInstance fields via public Get
		getResp, err := bareMetalInstancesClient.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{
			Id: bareMetalInstanceId,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object = getResp.GetObject()
		metadata := object.GetMetadata()
		Expect(metadata).ToNot(BeNil())
		Expect(metadata.HasCreationTimestamp()).To(BeTrue())
		Expect(metadata.HasDeletionTimestamp()).To(BeFalse())
		Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal(catalogItemId),
			"BareMetalInstance should persist catalog item reference")
		Expect(object.GetSpec().GetTemplate()).ToNot(BeNil(),
			"spec.template should be materialized from catalog item")
		Expect(object.GetSpec().GetTemplate().GetId()).To(Equal(templateId),
			"materialized template should reference the template from the catalog item")
		Expect(object.GetSpec().GetDiskImage().GetId()).To(Equal(defaultDiskImageId),
			"BareMetalInstance should persist the requested disk image")
		// Resolved default networking should survive public persistence.
		Expect(object.GetSpec().GetNetworkAttachments()).To(HaveLen(1),
			"public Get should expose one default network attachment")
		persistedAttachment := object.GetSpec().GetNetworkAttachments()[0]
		Expect(persistedAttachment.GetSubnet().GetId()).To(Equal(network.subnetID),
			"persisted attachment should reference the tenant default Subnet")
		Expect(persistedAttachment.GetSecurityGroups()).To(HaveLen(1),
			"persisted attachment should apply exactly one default SecurityGroup")
		Expect(persistedAttachment.GetSecurityGroups()[0].GetId()).To(Equal(network.securityGroupID),
			"persisted attachment should reference the tenant default SecurityGroup")
		Expect(persistedAttachment.GetInterface()).To(Equal("data-0"),
			"persisted attachment should select the first fabric-role interface")
	})

	It("projects network status without exposing diagnostics and reports deletion", func(ctx context.Context) {
		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-network-status-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:      publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		bmiID := createResp.GetObject().GetId()
		kubeClient := tool.KubeClient()
		bmiList := &bmfov1alpha1.BareMetalInstanceList{}
		var kubeObject *bmfov1alpha1.BareMetalInstance
		deletionRequested := false
		// Register cleanup before waiting for the hub CR so a failed wait still
		// deletes the API instance.
		DeferCleanup(func(cleanupCtx context.Context) {
			if !deletionRequested {
				_, deleteErr := privateBareMetalInstancesClient.Delete(cleanupCtx,
					privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
				if grpcstatus.Code(deleteErr) != grpccodes.NotFound {
					Expect(deleteErr).NotTo(HaveOccurred())
				}
			}

			if kubeObject != nil {
				fresh := &bmfov1alpha1.BareMetalInstance{}
				if getErr := kubeClient.Get(cleanupCtx, crclient.ObjectKeyFromObject(kubeObject), fresh); getErr == nil {
					fresh.Finalizers = removeString(fresh.Finalizers, bmiNetworkStatusTestFinalizer)
					Expect(kubeClient.Update(cleanupCtx, fresh)).To(Succeed())
				} else {
					Expect(apierrors.IsNotFound(getErr)).To(BeTrue())
				}
			}
			_, signalErr := privateBareMetalInstancesClient.Signal(cleanupCtx,
				privatev1.BareMetalInstancesSignalRequest_builder{Id: bmiID}.Build())
			if grpcstatus.Code(signalErr) != grpccodes.NotFound {
				Expect(signalErr).NotTo(HaveOccurred())
			}
			Eventually(func(g Gomega) {
				_, getErr := privateBareMetalInstancesClient.Get(cleanupCtx,
					privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
				g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, bmiList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.BareMetalInstanceUuid: bmiID})).To(Succeed())
			g.Expect(bmiList.Items).To(HaveLen(1))
			kubeObject = &bmiList.Items[0]
		}, time.Minute, time.Second).Should(Succeed())

		By("projecting fixed tenant-safe network failure status")
		diagnostic := "fabric-manager detail; AAP job id 7391; secret sentinel"
		setBMFStatus := func(phase bmfov1alpha1.BareMetalInstancePhaseType, conditions []metav1.Condition) {
			Eventually(func(g Gomega) {
				fresh := &bmfov1alpha1.BareMetalInstance{}
				g.Expect(kubeClient.Get(ctx, crclient.ObjectKeyFromObject(kubeObject), fresh)).To(Succeed())
				fresh.Status.Phase = phase
				fresh.Status.Conditions = conditions
				g.Expect(kubeClient.Status().Update(ctx, fresh)).To(Succeed())
			}).Should(Succeed())
			_, signalErr := privateBareMetalInstancesClient.Signal(ctx,
				privatev1.BareMetalInstancesSignalRequest_builder{Id: bmiID}.Build())
			Expect(signalErr).NotTo(HaveOccurred())
		}
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseFailed, []metav1.Condition{{
			Type:               string(bmfov1alpha1.HostConditionNetworkAttachmentsReady),
			Status:             metav1.ConditionFalse,
			Reason:             "FabricManagerInternalError",
			Message:            diagnostic,
			LastTransitionTime: metav1.Now(),
		}})

		Eventually(func(g Gomega) {
			response, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			condition := findBareMetalInstanceCondition(response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
			g.Expect(condition.GetReason()).To(Equal("NetworkSetupFailed"))
			g.Expect(condition.GetMessage()).To(Equal("Network setup did not complete."))
			g.Expect(condition.GetMessage()).NotTo(ContainSubstring(diagnostic))
		}, time.Minute, time.Second).Should(Succeed())
		fresh := &bmfov1alpha1.BareMetalInstance{}
		Expect(kubeClient.Get(ctx, crclient.ObjectKeyFromObject(kubeObject), fresh)).To(Succeed())
		Expect(fresh.GetStatusCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady).Message).
			To(Equal(diagnostic), "the internal diagnostic should remain on the hub CR")

		By("projecting a terminal power-cycle handoff failure with a curated message")
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseFailed, []metav1.Condition{
			{
				Type:               string(bmfov1alpha1.HostConditionNetworkAttachmentsReady),
				Status:             metav1.ConditionTrue,
				Reason:             "Succeeded",
				Message:            "Fabric apply completed",
				LastTransitionTime: metav1.Now(),
			},
			{
				Type:               string(bmfov1alpha1.HostConditionNetworkHandoffComplete),
				Status:             metav1.ConditionFalse,
				Reason:             bmfov1alpha1.HostConditionReasonNetworkHandoffFailed,
				Message:            "private management diagnostic; job id 9403",
				LastTransitionTime: metav1.Now(),
			},
		})
		Eventually(func(g Gomega) {
			response, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			condition := findBareMetalInstanceCondition(response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
			g.Expect(condition.GetReason()).To(Equal("NetworkHandoffFailed"))
			g.Expect(condition.GetMessage()).To(Equal("Network handoff did not complete."))
			g.Expect(condition.GetMessage()).NotTo(ContainSubstring("private management diagnostic"))
		}, time.Minute, time.Second).Should(Succeed())

		By("reporting disabled networking as NETWORK_READY=True with a stable reason")
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseReady, []metav1.Condition{
			{
				Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue,
				Reason: "Skipped", Message: "Networking provisioning disabled", LastTransitionTime: metav1.Now(),
			},
			{
				Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue,
				Reason: "Skipped", Message: "Networking provisioning disabled", LastTransitionTime: metav1.Now(),
			},
			{
				Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionTrue,
				Reason: "Skipped", Message: "Networking provisioning disabled", LastTransitionTime: metav1.Now(),
			},
		})
		Eventually(func(g Gomega) {
			response, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			condition := findBareMetalInstanceCondition(response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_TRUE))
			g.Expect(condition.GetReason()).To(Equal("ProvisioningDisabled"))
			g.Expect(condition.GetMessage()).To(Equal("Provider networking is disabled; this operation was skipped."))
		}, time.Minute, time.Second).Should(Succeed())

		By("leaving NETWORK_READY unset when provisioning fails before networking")
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseFailed, nil)
		Eventually(func(g Gomega) {
			response, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				publicv1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))
			g.Expect(findBareMetalInstanceCondition(response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)).
				To(BeNil())
		}, time.Minute, time.Second).Should(Succeed())

		By("reporting DELETING while the hub object is held by a finalizer")
		fresh = &bmfov1alpha1.BareMetalInstance{}
		Expect(kubeClient.Get(ctx, crclient.ObjectKeyFromObject(kubeObject), fresh)).To(Succeed())
		fresh.Finalizers = append(fresh.Finalizers, bmiNetworkStatusTestFinalizer)
		Expect(kubeClient.Update(ctx, fresh)).To(Succeed())
		_, err = privateBareMetalInstancesClient.Delete(ctx,
			privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
		Expect(err).NotTo(HaveOccurred())
		deletionRequested = true
		_, err = privateBareMetalInstancesClient.Signal(ctx,
			privatev1.BareMetalInstancesSignalRequest_builder{Id: bmiID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			response, getErr := privateBareMetalInstancesClient.Get(ctx,
				privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
			g.Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))
		}, time.Minute, time.Second).Should(Succeed())

		By("projecting cleanup progress while the instance is deleting")
		cleanupDiagnostic := "private BMC cleanup diagnostic; job id 9402"
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseDeleting, []metav1.Condition{{
			Type:               string(bmfov1alpha1.HostConditionNetworkOffboardComplete),
			Status:             metav1.ConditionFalse,
			Reason:             "PowerOffFailed",
			Message:            cleanupDiagnostic,
			LastTransitionTime: metav1.Now(),
		}})
		expectCleanupStatus := func(g Gomega) {
			response, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(Equal(
				publicv1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))
			condition := findBareMetalInstanceCondition(response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
			g.Expect(condition.GetReason()).To(Equal("PowerOffFailed"))
			g.Expect(condition.GetMessage()).To(Equal("Network cleanup did not complete."))
			g.Expect(condition.GetMessage()).NotTo(ContainSubstring(cleanupDiagnostic))
		}
		Eventually(expectCleanupStatus, time.Minute, time.Second).Should(Succeed())

		By("retaining the last network condition while cleanup retries")
		setBMFStatus(bmfov1alpha1.BareMetalInstancePhaseDeleting, nil)
		Eventually(expectCleanupStatus, time.Minute, time.Second).Should(Succeed())
	})

	It("creates and deletes a BareMetalInstance without allocating an automatic ExternalIP when networking is disabled", func(ctx context.Context) {
		ndSkipIfProviderNetworkingEnabled(ctx, "automatic ExternalIP suppression for a BareMetalInstance")

		name := fmt.Sprintf("test-bmi-disabled-auto-eip-%s", uuid.New()[24:32])
		created, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:              publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:             publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource:           publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:                publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
					AutoExternalIpAttachment: new(true),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		bmiID := created.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			_, deleteErr := privateBareMetalInstancesClient.Delete(cleanupCtx,
				privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
			if grpcstatus.Code(deleteErr) != grpccodes.NotFound {
				Expect(deleteErr).NotTo(HaveOccurred())
			}
			Eventually(func(g Gomega) {
				_, getErr := privateBareMetalInstancesClient.Get(cleanupCtx,
					privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
				g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		persisted, err := privateBareMetalInstancesClient.Get(ctx,
			privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())

		externalIPsClient := privatev1.NewExternalIPsClient(tool.InternalView().AdminConn())
		filter := fmt.Sprintf("this.metadata.labels['osac.openshift.io/auto-created-for'] == %q && this.metadata.labels['osac.openshift.io/auto-created'] == 'true'", bmiID)
		Consistently(func(g Gomega) {
			response, listErr := externalIPsClient.List(ctx, privatev1.ExternalIPsListRequest_builder{
				Filter: &filter,
			}.Build())
			g.Expect(listErr).NotTo(HaveOccurred())
			g.Expect(response.GetItems()).To(BeEmpty(), "disabled networking must not allocate an automatic ExternalIP")
		}, 3*time.Second, time.Second).Should(Succeed())
	})

	It("waits for automatic ExternalIP cleanup before deleting the BMFO CR", func(ctx context.Context) {
		ndSkipUnlessProviderNetworkingEnabled(ctx, "Automatic ExternalIPs of a BareMetalInstance")
		// Keep an automatically created ExternalIP terminating so this test can
		// observe whether the workload CR is deleted before its child is gone.
		Expect(defaultNetworkingFixture.networkClassID).NotTo(BeEmpty(),
			"the BMI lifecycle fixture should provide a ready NetworkClass on its Hub")

		poolsClient := privatev1.NewExternalIPPoolsClient(tool.InternalView().AdminConn())
		externalIPsClient := privatev1.NewExternalIPsClient(tool.InternalView().AdminConn())
		poolID := fmt.Sprintf("test-pool-%s", uuid.New())
		_, err := poolsClient.Create(ctx, privatev1.ExternalIPPoolsCreateRequest_builder{
			Object: privatev1.ExternalIPPool_builder{
				Id:       poolID,
				Metadata: privatev1.Metadata_builder{Name: poolID}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs:    []string{uniqueCIDR()},
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupExternalIPPoolFixture(cleanupCtx, poolsClient, poolID)).To(Succeed())
		})

		Eventually(func(g Gomega) {
			response, getErr := poolsClient.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: poolID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING))
		}).WithTimeout(time.Minute).WithPolling(time.Second).Should(Succeed())
		poolResponse, err := poolsClient.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: poolID}.Build())
		Expect(err).NotTo(HaveOccurred())
		pool := poolResponse.GetObject()
		pool.GetStatus().SetState(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY)
		_, err = poolsClient.Update(ctx, privatev1.ExternalIPPoolsUpdateRequest_builder{
			Object:     pool,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			response, getErr := poolsClient.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: poolID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY))
		}, time.Minute, time.Second).Should(Succeed())

		createResponse, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-auto-eip-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:              publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:             publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource:           publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:                publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
					AutoExternalIpAttachment: new(true),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		bmiID := createResponse.GetObject().GetId()
		externalIPHeld := false
		externalIPID := ""
		DeferCleanup(func(cleanupCtx context.Context) {
			if bmiID != "" {
				_, deleteErr := privateBareMetalInstancesClient.Delete(cleanupCtx,
					privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
				if grpcstatus.Code(deleteErr) != grpccodes.NotFound {
					Expect(deleteErr).NotTo(HaveOccurred())
				}
			}
			if externalIPHeld && externalIPID != "" {
				setExternalIPTestFinalizer(cleanupCtx, externalIPsClient, externalIPID, false)
			}
			if bmiID != "" {
				Eventually(func(g Gomega) {
					_, getErr := privateBareMetalInstancesClient.Get(cleanupCtx,
						privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
					g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
				}, 2*time.Minute, time.Second).Should(Succeed())
			}
		})

		filter := fmt.Sprintf(
			"this.metadata.labels['osac.openshift.io/auto-created-for'] == %q && this.metadata.labels['osac.openshift.io/auto-created'] == 'true'",
			bmiID,
		)
		limit := int32(2)
		var externalIP *privatev1.ExternalIP
		Eventually(func(g Gomega) {
			response, listErr := externalIPsClient.List(ctx, privatev1.ExternalIPsListRequest_builder{
				Filter: &filter,
				Limit:  &limit,
			}.Build())
			g.Expect(listErr).NotTo(HaveOccurred())
			g.Expect(response.GetItems()).To(HaveLen(1))
			externalIP = response.GetItems()[0]
		}, time.Minute, time.Second).Should(Succeed())
		externalIPID = externalIP.GetId()
		setExternalIPTestFinalizer(ctx, externalIPsClient, externalIPID, true)
		externalIPHeld = true

		kubeClient := tool.KubeClient()
		bmiList := &bmfov1alpha1.BareMetalInstanceList{}
		eipList := &osacv1alpha1.ExternalIPList{}
		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, eipList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.ExternalIPUuid: externalIPID})).To(Succeed())
			g.Expect(eipList.Items).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, bmiList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.BareMetalInstanceUuid: bmiID})).To(Succeed())
			g.Expect(bmiList.Items).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())

		_, err = privateBareMetalInstancesClient.Delete(ctx,
			privatev1.BareMetalInstancesDeleteRequest_builder{Id: bmiID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			response, getErr := privateBareMetalInstancesClient.Get(ctx,
				privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
			ipResponse, ipErr := externalIPsClient.Get(ctx,
				privatev1.ExternalIPsGetRequest_builder{Id: externalIPID}.Build())
			g.Expect(ipErr).NotTo(HaveOccurred())
			g.Expect(ipResponse.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
			g.Expect(ipResponse.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(externalIPTestFinalizer))
		}, time.Minute, time.Second).Should(Succeed())

		// Wait until the child Kubernetes object reflects deletion, then verify
		// the BMFO CR remains active while its Fulfillment IP is held by a finalizer.
		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, eipList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.ExternalIPUuid: externalIPID})).To(Succeed())
			g.Expect(eipList.Items).To(BeEmpty())
		}, time.Minute, time.Second).Should(Succeed())
		Eventually(func(g Gomega) {
			ipResponse, ipErr := externalIPsClient.Get(ctx,
				privatev1.ExternalIPsGetRequest_builder{Id: externalIPID}.Build())
			g.Expect(ipErr).NotTo(HaveOccurred())
			g.Expect(ipResponse.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(externalIPTestFinalizer))
		}, time.Minute, time.Second).Should(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, bmiList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.BareMetalInstanceUuid: bmiID})).To(Succeed())
			g.Expect(bmiList.Items).To(HaveLen(1))
			g.Expect(bmiList.Items[0].GetDeletionTimestamp()).To(BeNil())
		}, time.Minute, time.Second).Should(Succeed())

		setExternalIPTestFinalizer(ctx, externalIPsClient, externalIPID, false)
		externalIPHeld = false
		Eventually(func(g Gomega) {
			_, getErr := externalIPsClient.Get(ctx, privatev1.ExternalIPsGetRequest_builder{Id: externalIPID}.Build())
			g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
		}, 2*time.Minute, time.Second).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(kubeClient.List(ctx, bmiList, crclient.InNamespace(hubNamespace),
				crclient.MatchingLabels{labels.BareMetalInstanceUuid: bmiID})).To(Succeed())
			g.Expect(bmiList.Items).To(BeEmpty())
		}, time.Minute, time.Second).Should(Succeed())
		Eventually(func(g Gomega) {
			_, getErr := privateBareMetalInstancesClient.Get(ctx,
				privatev1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
			g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
		}, 2*time.Minute, time.Second).Should(Succeed())
	})

	It("Rejects BareMetalInstance with non-existent catalog item", func(ctx context.Context) {
		_, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: "non-existent-catalog-item"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))
	})

	It("rejects public updates that change network attachments", func(ctx context.Context) {
		// NetworkClass is a deployment singleton. Reuse the tenant-default subnet
		// and security group instead of creating a second NetworkClass.
		network := getTenantDefaultNetworkFixture(ctx, tenantName, "")
		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:        publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:       publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource:     publicv1.UserDataSource_builder{Inline: new("#cloud-config\nssh_pwauth: true")}.Build(),
					DiskImage:          publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
					NetworkAttachments: []*publicv1.BareMetalNetworkAttachment{network.bareMetalInstanceAttachment()},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		object := createResp.GetObject()
		bareMetalInstanceId := object.GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		originalAttachment := proto.Clone(object.GetSpec().GetNetworkAttachments()[0]).(*publicv1.BareMetalNetworkAttachment)
		mask := catalogItemUpdateMask("spec.network_attachments")
		mutations := []struct {
			name   string
			mutate func(*publicv1.BareMetalNetworkAttachment)
		}{
			{name: "subnet", mutate: func(a *publicv1.BareMetalNetworkAttachment) {
				a.SetSubnet(publicv1.SubnetLocalReference_builder{Id: "different-subnet"}.Build())
			}},
			{name: "interface", mutate: func(a *publicv1.BareMetalNetworkAttachment) { a.SetInterface("management-0") }},
			{name: "primary", mutate: func(a *publicv1.BareMetalNetworkAttachment) { a.SetPrimary(false) }},
			{name: "security groups", mutate: func(a *publicv1.BareMetalNetworkAttachment) { a.SetSecurityGroups(nil) }},
		}
		for _, mutation := range mutations {
			By("rejecting a change to the immutable " + mutation.name + " field")
			changed := proto.Clone(originalAttachment).(*publicv1.BareMetalNetworkAttachment)
			mutation.mutate(changed)
			candidate := proto.Clone(object).(*publicv1.BareMetalInstance)
			candidate.GetSpec().SetNetworkAttachments([]*publicv1.BareMetalNetworkAttachment{changed})
			_, err = bareMetalInstancesClient.Update(ctx, publicv1.BareMetalInstancesUpdateRequest_builder{
				Object: candidate, UpdateMask: mask,
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument), mutation.name)

			persisted, getErr := bareMetalInstancesClient.Get(ctx,
				publicv1.BareMetalInstancesGetRequest_builder{Id: bareMetalInstanceId}.Build())
			Expect(getErr).NotTo(HaveOccurred())
			Expect(proto.Equal(persisted.GetObject().GetSpec().GetNetworkAttachments()[0], originalAttachment)).
				To(BeTrue(), "rejected %s update must not change persisted network configuration", mutation.name)
		}

		persisted, err := bareMetalInstancesClient.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{Id: bareMetalInstanceId}.Build())
		Expect(err).NotTo(HaveOccurred())

		_, err = bareMetalInstancesClient.Update(ctx, publicv1.BareMetalInstancesUpdateRequest_builder{
			Object:     persisted.GetObject(),
			UpdateMask: mask,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	})

	It("rejects non-fabric interfaces and primary false before persisting a BareMetalInstance", func(ctx context.Context) {
		cases := []struct {
			name    string
			iface   string
			primary *bool
		}{
			{name: "management", iface: "management-0"},
			{name: "storage", iface: "storage-0"},
			{name: "lifecycle", iface: "lifecycle-0"},
			{name: "primary-false", iface: "data-0", primary: new(false)},
		}
		for _, tc := range cases {
			name := fmt.Sprintf("test-bmi-invalid-network-%s-%s", tc.name, uuid.New()[24:32])
			attachment := defaultNetworkingFixture.bareMetalInstanceAttachment()
			attachment.SetInterface(tc.iface)
			if tc.primary != nil {
				attachment.SetPrimary(*tc.primary)
			}
			_, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
				Object: publicv1.BareMetalInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec: publicv1.BareMetalInstanceSpec_builder{
						CatalogItem:        publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId}.Build(),
						InstanceType:       publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
						UserDataSource:     publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						DiskImage:          publicv1.DiskImageReference_builder{Id: defaultDiskImageId}.Build(),
						NetworkAttachments: []*publicv1.BareMetalNetworkAttachment{attachment},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument), tc.name)

			filter := fmt.Sprintf("this.metadata.name == %q", name)
			listed, listErr := bareMetalInstancesClient.List(ctx,
				publicv1.BareMetalInstancesListRequest_builder{Filter: &filter}.Build())
			Expect(listErr).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(BeEmpty(), "rejected %s request must not persist", tc.name)
		}
	})

	It("Creates BareMetalInstance with disk_image and persists it", func(ctx context.Context) {
		diResp, err := diskImagesClient.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
			Object: privatev1.DiskImage_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-di-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: privatev1.DiskImageSpec_builder{
					SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
					SourceRef:     "quay.io/test/rhel9:latest",
					GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
					Architecture: []privatev1.Architecture{
						privatev1.Architecture_ARCHITECTURE_AMD64,
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		diskImageId := diResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := diskImagesClient.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{
				Id: diskImageId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:      publicv1.DiskImageReference_builder{Id: diskImageId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		bareMetalInstanceId := createResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		getResp, err := bareMetalInstancesClient.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{
			Id: bareMetalInstanceId,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal(diskImageId))

		// Wait for the controller to reconcile (state moves from UNSPECIFIED)
		kubeClient := tool.KubeClient()
		Eventually(func(g Gomega) {
			resp, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			bmi := resp.GetObject()
			state := bmi.GetStatus().GetState()
			hub := bmi.GetStatus().GetHub()
			finalizers := bmi.GetMetadata().GetFinalizers()
			// Debug: print BMI state on each poll so we can see controller progress
			fmt.Fprintf(GinkgoWriter, "[DEBUG] BMI id=%s state=%s hub=%q finalizers=%v\n",
				bareMetalInstanceId, state, hub, finalizers)
			g.Expect(state).ToNot(
				Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_UNSPECIFIED),
				"controller should reconcile the BMI and set state")
		}, time.Minute, time.Second).Should(Succeed())

		// Verify the controller creates a BMFO BareMetalInstance CR on the cluster
		bmiList := &bmfov1alpha1.BareMetalInstanceList{}
		var kubeObject *bmfov1alpha1.BareMetalInstance
		Eventually(
			func(g Gomega) {
				err := kubeClient.List(ctx, bmiList, crclient.MatchingLabels{
					labels.BareMetalInstanceUuid: bareMetalInstanceId,
				})
				g.Expect(err).ToNot(HaveOccurred())
				fmt.Fprintf(GinkgoWriter, "[DEBUG] BMFO CR count=%d\n", len(bmiList.Items))
				g.Expect(bmiList.Items).To(HaveLen(1))
				kubeObject = &bmiList.Items[0]
			},
			time.Minute,
			time.Second,
		).Should(Succeed())

		Expect(kubeObject.GetNamespace()).To(Equal(hubNamespace))

		var params map[string]string
		Expect(json.Unmarshal([]byte(kubeObject.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).To(HaveKeyWithValue("imageURL", "quay.io/test/rhel9:latest"))
		Expect(params).To(HaveKeyWithValue("imageSourceType", "registry"))

		Expect(kubeObject.Spec.TemplateID).To(Equal(templateId),
			"BMFO CR TemplateID should match the materialized template")
	})

	It("Rejects BareMetalInstance without disk_image when the catalog item provides no default", func(ctx context.Context) {
		_, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
	})

	It("Propagates restart_trigger to BMFO CR spec", func(ctx context.Context) {
		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:      publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		bareMetalInstanceId := createResp.GetObject().GetId()
		name := createResp.GetObject().GetMetadata().GetName()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		// Wait for the controller to reconcile (state moves from UNSPECIFIED)
		Eventually(func(g Gomega) {
			resp, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			state := resp.GetObject().GetStatus().GetState()
			fmt.Fprintf(GinkgoWriter, "[DEBUG] BMI id=%s state=%s\n", bareMetalInstanceId, state)
			g.Expect(state).ToNot(
				Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_UNSPECIFIED),
				"controller should reconcile the BMI and set state")
		}, time.Minute, time.Second).Should(Succeed())

		// Verify the BMFO CR was created with restart_trigger=0
		kubeClient := tool.KubeClient()
		var kubeObject *bmfov1alpha1.BareMetalInstance
		Eventually(func(g Gomega) {
			bmiList := &bmfov1alpha1.BareMetalInstanceList{}
			err := kubeClient.List(ctx, bmiList, crclient.MatchingLabels{
				labels.BareMetalInstanceUuid: bareMetalInstanceId,
			})
			g.Expect(err).ToNot(HaveOccurred())
			fmt.Fprintf(GinkgoWriter, "[DEBUG] BMFO CR count=%d\n", len(bmiList.Items))
			g.Expect(bmiList.Items).To(HaveLen(1))
			kubeObject = &bmiList.Items[0]
		}, time.Minute, time.Second).Should(Succeed())

		Expect(kubeObject.Spec.RestartTrigger).To(Equal(int64(0)),
			"newly created BareMetalInstance CR should have RestartTrigger=0")

		// Update restart_trigger via public API
		_, err = bareMetalInstancesClient.Update(ctx, publicv1.BareMetalInstancesUpdateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Id: bareMetalInstanceId,
				Metadata: publicv1.Metadata_builder{
					Name: name,
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
					RestartTrigger: 1,
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.restart_trigger"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Wait for the controller to propagate restart_trigger=1 onto the CR
		Eventually(func(g Gomega) {
			bmiList := &bmfov1alpha1.BareMetalInstanceList{}
			err := kubeClient.List(ctx, bmiList, crclient.MatchingLabels{
				labels.BareMetalInstanceUuid: bareMetalInstanceId,
			})
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(bmiList.Items).To(HaveLen(1))
			trigger := bmiList.Items[0].Spec.RestartTrigger
			fmt.Fprintf(GinkgoWriter, "[DEBUG] BMFO CR RestartTrigger=%d\n", trigger)
			g.Expect(trigger).To(Equal(int64(1)),
				"controller should propagate restart_trigger=1 to CR spec")
		}, time.Minute, time.Second).Should(Succeed())
	})

	It("Rejects Create with both catalog_item and template", func(ctx context.Context) {
		_, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem: publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					Template:    publicv1.BareMetalInstanceTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(ContainSubstring("mutually exclusive"))
	})

	It("Materializes spec.template from catalog item and rejects template mutation", func(ctx context.Context) {
		createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.BareMetalInstanceSpec_builder{
					CatalogItem:    publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
					UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
					DiskImage:      publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		bareMetalInstanceId := createResp.GetObject().GetId()
		name := createResp.GetObject().GetMetadata().GetName()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		// Verify spec.template is materialized from the catalog item at write time
		getResp, err := bareMetalInstancesClient.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{
			Id: bareMetalInstanceId,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		spec := getResp.GetObject().GetSpec()
		Expect(spec.GetCatalogItem().GetId()).To(Equal(catalogItemId),
			"catalog item reference should be persisted")
		Expect(spec.GetTemplate()).ToNot(BeNil(),
			"spec.template should be materialized from catalog item at write time")
		Expect(spec.GetTemplate().GetId()).To(Equal(templateId),
			"materialized template should reference the template from the catalog item")

		// Create a second template so the reference validation interceptor passes,
		// then verify the server's immutability check catches the attempted change.
		otherTemplateResp, err := bareMetalInstanceTemplatesClient.Create(ctx,
			privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
				Object: privatev1.BareMetalInstanceTemplate_builder{
					Id:    fmt.Sprintf("test_other_%s", strings.ReplaceAll(uuid.New(), "-", "_")),
					Title: "Other template for immutability test",
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-other-%s", uuid.New()[24:32]),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		otherTemplateId := otherTemplateResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := bareMetalInstanceTemplatesClient.Delete(ctx,
				privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{Id: otherTemplateId}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Verify spec.template is immutable: update with a different (real) template ID must be rejected
		_, err = privateBareMetalInstancesClient.Update(ctx, privatev1.BareMetalInstancesUpdateRequest_builder{
			Object: privatev1.BareMetalInstance_builder{
				Id: bareMetalInstanceId,
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: otherTemplateId, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.template"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(ContainSubstring("template is immutable"))
	})

	It("Resolves a shared catalog item by name and persists its materialized Template", func(ctx context.Context) {
		// Provider-created catalog items default to shared; name lookup must select that scope.
		catName := fmt.Sprintf("test-named-cat-%s", uuid.New()[24:32])
		catResp, err := bareMetalInstanceCatalogItemsClient.Create(ctx,
			privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata:  privatev1.Metadata_builder{Name: catName}.Build(),
					Template:  privatev1.BareMetalInstanceTemplateReference_builder{Id: templateId, Tenant: "shared"}.Build(),
					Published: true,
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		namedCatId := catResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := bareMetalInstanceCatalogItemsClient.Delete(ctx,
				privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{Id: namedCatId}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// The handler resolves the shared name and persists the canonical reference.
		createResp, err := bareMetalInstancesClient.Create(ctx,
			publicv1.BareMetalInstancesCreateRequest_builder{
				Object: publicv1.BareMetalInstance_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: publicv1.BareMetalInstanceSpec_builder{
						CatalogItem: publicv1.BareMetalInstanceCatalogItemReference_builder{
							Name: catName, Tenant: "shared",
						}.Build(),
						UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						DiskImage:      publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		bareMetalInstanceId := createResp.GetObject().GetId()
		DeferCleanup(func(ctx context.Context) {
			_, err := privateBareMetalInstancesClient.Delete(ctx,
				privatev1.BareMetalInstancesDeleteRequest_builder{Id: bareMetalInstanceId}.Build())
			Expect(err).ToNot(HaveOccurred())
			Eventually(func(g Gomega) {
				_, err := privateBareMetalInstancesClient.Get(ctx,
					privatev1.BareMetalInstancesGetRequest_builder{Id: bareMetalInstanceId}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		getResp, err := bareMetalInstancesClient.Get(ctx,
			publicv1.BareMetalInstancesGetRequest_builder{Id: bareMetalInstanceId}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := getResp.GetObject()
		Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal(namedCatId),
			"persisted catalog item reference should contain the resolved ID")
		Expect(object.GetSpec().GetCatalogItem().GetName()).To(Equal(catName),
			"persisted catalog item reference should preserve the name")
		Expect(object.GetSpec().GetCatalogItem().GetTenant()).To(Equal("shared"), "persisted catalog item reference should preserve shared scope")
		Expect(object.GetSpec().GetTemplate()).ToNot(BeNil(),
			"spec.template should be materialized when catalog item is referenced by name")
		Expect(object.GetSpec().GetTemplate().GetId()).To(Equal(templateId),
			"materialized template should reference the template from the named catalog item")
	})

	Context("Direct template path", func() {
		var directTemplateId string

		BeforeEach(func(ctx context.Context) {
			// Create a template with a BMFO-CRD-compatible ID (must match ^[a-zA-Z_][a-zA-Z0-9._]*$)
			templateResp, err := bareMetalInstanceTemplatesClient.Create(ctx,
				privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
					Object: privatev1.BareMetalInstanceTemplate_builder{
						Id:          fmt.Sprintf("test_direct_%s", strings.ReplaceAll(uuid.New(), "-", "_")),
						Title:       "Direct Template Test",
						Description: "Template for direct-template provisioning tests.",
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-direct-%s", uuid.New()[24:32]),
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			directTemplateId = templateResp.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, err := bareMetalInstanceTemplatesClient.Delete(ctx,
					privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{
						Id: directTemplateId,
					}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
		})

		It("Creates BareMetalInstance with direct template and verifies BMFO CR", func(ctx context.Context) {
			diResp, err := diskImagesClient.Create(ctx, privatev1.DiskImagesCreateRequest_builder{
				Object: privatev1.DiskImage_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-di-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.DiskImageSpec_builder{
						SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:     "quay.io/test/rhel9:latest",
						GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
						Architecture: []privatev1.Architecture{
							privatev1.Architecture_ARCHITECTURE_AMD64,
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			diskImageId := diResp.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, err := diskImagesClient.Delete(ctx, privatev1.DiskImagesDeleteRequest_builder{
					Id: diskImageId,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			createResp, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
				Object: publicv1.BareMetalInstance_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: publicv1.BareMetalInstanceSpec_builder{
						Template:       publicv1.BareMetalInstanceTemplateReference_builder{Id: directTemplateId, Tenant: "shared"}.Build(),
						InstanceType:   publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
						UserDataSource: publicv1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						DiskImage:      publicv1.DiskImageReference_builder{Id: diskImageId, Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			bareMetalInstanceId := createResp.GetObject().GetId()
			DeferCleanup(func(ctx context.Context) {
				_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Eventually(func(g Gomega) {
					_, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
						Id: bareMetalInstanceId,
					}.Build())
					g.Expect(err).To(HaveOccurred())
					status, ok := grpcstatus.FromError(err)
					g.Expect(ok).To(BeTrue())
					g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
				}, 2*time.Minute, time.Second).Should(Succeed())
			})

			// Verify API response fields
			getResp, err := bareMetalInstancesClient.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{
				Id: bareMetalInstanceId,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			spec := getResp.GetObject().GetSpec()
			Expect(spec.GetTemplate().GetId()).To(Equal(directTemplateId),
				"spec.template should be persisted from the direct-template path")
			Expect(spec.HasCatalogItem()).To(BeFalse(),
				"spec.catalog_item should be absent when created via direct template")

			// Wait for the controller to reconcile (state moves from UNSPECIFIED)
			kubeClient := tool.KubeClient()
			Eventually(func(g Gomega) {
				resp, err := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{
					Id: bareMetalInstanceId,
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				state := resp.GetObject().GetStatus().GetState()
				fmt.Fprintf(GinkgoWriter, "[DEBUG] BMI id=%s state=%s\n", bareMetalInstanceId, state)
				g.Expect(state).ToNot(
					Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_UNSPECIFIED),
					"controller should reconcile the BMI and set state")
			}, time.Minute, time.Second).Should(Succeed())

			// Verify the controller creates a BMFO BareMetalInstance CR with the correct TemplateID
			var kubeObject *bmfov1alpha1.BareMetalInstance
			Eventually(func(g Gomega) {
				bmiList := &bmfov1alpha1.BareMetalInstanceList{}
				err := kubeClient.List(ctx, bmiList, crclient.MatchingLabels{
					labels.BareMetalInstanceUuid: bareMetalInstanceId,
				})
				g.Expect(err).ToNot(HaveOccurred())
				fmt.Fprintf(GinkgoWriter, "[DEBUG] BMFO CR count=%d\n", len(bmiList.Items))
				g.Expect(bmiList.Items).To(HaveLen(1))
				kubeObject = &bmiList.Items[0]
			}, time.Minute, time.Second).Should(Succeed())

			Expect(kubeObject.Spec.TemplateID).To(Equal(directTemplateId),
				"BMFO CR TemplateID should match spec.template from the direct-template path")
			Expect(kubeObject.GetNamespace()).To(Equal(hubNamespace))

			var params map[string]string
			Expect(json.Unmarshal([]byte(kubeObject.Spec.TemplateParameters), &params)).To(Succeed())
			Expect(params).To(HaveKeyWithValue("imageURL", "quay.io/test/rhel9:latest"))
			Expect(params).To(HaveKeyWithValue("imageSourceType", "registry"))
		})

		It("Rejects direct template that does not exist", func(ctx context.Context) {
			// Creation-source lookup belongs to the handler and reports missing Templates as NotFound.
			_, err := bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
				Object: publicv1.BareMetalInstance_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: publicv1.BareMetalInstanceSpec_builder{
						Template: publicv1.BareMetalInstanceTemplateReference_builder{Id: "nonexistent_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
			Expect(status.Message()).To(ContainSubstring("not found"))
		})

		Describe("registered SSH-key Secret references", func() {
			var (
				secretsClient  privatev1.SecretsClient
				secretName     string
				secretID       string
				replacementRef *publicv1.SecretReference
			)

			BeforeEach(func(ctx context.Context) {
				secretsClient = privatev1.NewSecretsClient(tool.InternalView().AdminConn())
				createSecret := func(name string) *privatev1.Secret {
					response, createErr := secretsClient.Create(ctx, privatev1.SecretsCreateRequest_builder{
						Object: privatev1.Secret_builder{
							Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenantName}.Build(),
							Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
							Data:     map[string][]byte{"public_key": []byte(bmiTestSSHPublicKey)},
						}.Build(),
					}.Build())
					Expect(createErr).ToNot(HaveOccurred())
					created := response.GetObject()
					DeferCleanup(func(ctx context.Context) {
						_, err := secretsClient.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: created.GetId()}.Build())
						Expect(err).ToNot(HaveOccurred())
					})
					return created
				}
				secretName = fmt.Sprintf("it-bmi-ssh-key-%s", uuid.New()[24:32])
				secret := createSecret(secretName)
				secretID = secret.GetId()
				replacement := createSecret(fmt.Sprintf("it-bmi-ssh-key-replacement-%s", uuid.New()[24:32]))
				replacementRef = &publicv1.SecretReference{Id: replacement.GetId()}
			})

			// deferBareMetalInstanceFixtureDeletion deletes the instance and waits for
			// its asynchronous removal so later fixture cleanups cannot race a
			// deleting instance that still references default networking resources.
			deferBareMetalInstanceFixtureDeletion := func(id string) {
				DeferCleanup(func(ctx context.Context) {
					_, err := privateBareMetalInstancesClient.Delete(ctx, privatev1.BareMetalInstancesDeleteRequest_builder{
						Id: id,
					}.Build())
					if grpcstatus.Code(err) != grpccodes.NotFound {
						Expect(err).ToNot(HaveOccurred())
					}
					Eventually(func(g Gomega) {
						_, getErr := privateBareMetalInstancesClient.Get(ctx, privatev1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
						g.Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
					}, 2*time.Minute, time.Second).Should(Succeed())
				})
			}

			createInstance := func(ctx context.Context, sshKey *publicv1.SecretReference) (*publicv1.BareMetalInstancesCreateResponse, error) {
				return bareMetalInstancesClient.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
					Object: publicv1.BareMetalInstance_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-bmi-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: publicv1.BareMetalInstanceSpec_builder{
							CatalogItem:  publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
							InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: instanceTypeId, Tenant: "shared"}.Build(),
							DiskImage:    publicv1.DiskImageReference_builder{Id: defaultDiskImageId, Tenant: "shared"}.Build(),
							SshKey:       sshKey,
						}.Build(),
					}.Build(),
				}.Build())
			}

			It("canonicalizes a registered SSH-key Secret name at create", func(ctx context.Context) {
				response, err := createInstance(ctx, &publicv1.SecretReference{Name: secretName})
				Expect(err).ToNot(HaveOccurred())
				deferBareMetalInstanceFixtureDeletion(response.GetObject().GetId())

				sshKey := response.GetObject().GetSpec().GetSshKey()
				Expect(sshKey).ToNot(BeNil())
				Expect(sshKey.GetId()).To(Equal(secretID))
				Expect(sshKey.GetName()).To(Equal(secretName))
				Expect(sshKey.GetProject()).To(BeEmpty())
				Expect(sshKey.GetTenant()).ToNot(Equal("shared"))
			})

			It("rejects an unregistered SSH-key Secret name", func(ctx context.Context) {
				_, err := createInstance(ctx, &publicv1.SecretReference{Name: "no-such-ssh-key"})
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
			})

			It("rejects a Secret name that only exists in another tenant", func(ctx context.Context) {
				// SSH public-key Secrets cannot be created in the shared tenant, so the
				// foreign Secret lives in a second regular tenant instead.
				otherTenant, _ := createCatalogItemTenantAdminFixture(ctx)
				foreignName := fmt.Sprintf("it-bmi-foreign-ssh-key-%s", uuid.New()[24:32])
				_, err := secretsClient.Create(ctx, privatev1.SecretsCreateRequest_builder{
					Object: privatev1.Secret_builder{
						Metadata: privatev1.Metadata_builder{Name: foreignName, Tenant: otherTenant}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data:     map[string][]byte{"public_key": []byte(bmiTestSSHPublicKey)},
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func(ctx context.Context) {
					list, listErr := secretsClient.List(ctx, privatev1.SecretsListRequest_builder{
						Filter: new("this.metadata.name == '" + foreignName + "'"),
					}.Build())
					Expect(listErr).ToNot(HaveOccurred())
					for _, item := range list.GetItems() {
						_, err := secretsClient.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: item.GetId()}.Build())
						Expect(err).ToNot(HaveOccurred())
					}
				})

				_, err = createInstance(ctx, &publicv1.SecretReference{Name: foreignName})
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound),
					"Secret-name resolution must stay scoped to the caller's tenant")
			})

			It("rejects updates that change the registered SSH-key Secret", func(ctx context.Context) {
				response, err := createInstance(ctx, &publicv1.SecretReference{Name: secretName})
				Expect(err).ToNot(HaveOccurred())
				deferBareMetalInstanceFixtureDeletion(response.GetObject().GetId())

				_, err = bareMetalInstancesClient.Update(ctx, publicv1.BareMetalInstancesUpdateRequest_builder{
					Object: publicv1.BareMetalInstance_builder{
						Id: response.GetObject().GetId(),
						Spec: publicv1.BareMetalInstanceSpec_builder{
							CatalogItem: publicv1.BareMetalInstanceCatalogItemReference_builder{Id: catalogItemId, Tenant: "shared"}.Build(),
							SshKey:      replacementRef,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}},
				}.Build())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("immutable"))
			})

			It("creates an instance through the CLI --ssh-key Secret name", func(ctx context.Context) {
				homeDir, err := tool.NewCLIHomeDir()
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() {
					Expect(os.RemoveAll(homeDir)).To(Succeed())
				})
				_, stderr, exitCode := tool.LoginCLI(ctx, homeDir, tenantUsername, tenantPassword)
				Expect(exitCode).To(Equal(0), "login failed: %s", stderr)

				name := fmt.Sprintf("it-cli-bmi-%s", uuid.New()[24:32])
				output, stderr, exitCode := tool.RunCLI(ctx, homeDir,
					"create", "baremetalinstance",
					"--name", name,
					"--catalog-item", catalogItemId,
					"--disk-image", defaultDiskImageName,
					"--ssh-key", secretName,
					"--set", "disk_image.tenant=shared",
				)
				Expect(exitCode).To(Equal(0), "create failed: %s%s", output, stderr)

				list, err := bareMetalInstancesClient.List(ctx, publicv1.BareMetalInstancesListRequest_builder{
					Filter: new("this.metadata.name == '" + name + "'"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(list.GetItems()).To(HaveLen(1))
				created := list.GetItems()[0]
				deferBareMetalInstanceFixtureDeletion(created.GetId())
				Expect(created.GetSpec().GetSshKey().GetId()).To(Equal(secretID),
					"the CLI --ssh-key flag must send a registered Secret reference")

				output, stderr, exitCode = tool.RunCLI(ctx, homeDir,
					"create", "baremetalinstance",
					"--name", fmt.Sprintf("it-cli-bmi-%s", uuid.New()[24:32]),
					"--catalog-item", catalogItemId,
					"--disk-image", defaultDiskImageName,
					"--ssh-key", "no-such-ssh-key",
				)
				Expect(exitCode).ToNot(Equal(0), "unregistered Secret name must fail: %s%s", output, stderr)
				Expect(output+stderr).To(ContainSubstring(
					"SSH key Secret was not found or is not visible in the selected project"),
					"the error must stay non-disclosing and not echo the requested name")
			})
		})
	})
})

func findBareMetalInstanceCondition(conditions []*publicv1.BareMetalInstanceCondition,
	conditionType publicv1.BareMetalInstanceConditionType) *publicv1.BareMetalInstanceCondition {
	for _, condition := range conditions {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

func removeString(values []string, value string) []string {
	filtered := values[:0]
	for _, current := range values {
		if current != value {
			filtered = append(filtered, current)
		}
	}
	return filtered
}
