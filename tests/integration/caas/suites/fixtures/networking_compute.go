// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"github.com/osac-project/osac/proto/storagebackend"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

const (
	computeInstanceUUIDLabel     = "osac.openshift.io/computeinstance-uuid"
	standaloneComputeCatalogName = "caas-it-compute-catalog"
	standaloneComputeTypeName    = "caas-it-compute-type"
	standaloneComputeTierName    = "caas-it-compute-tier"
	ocpVirtTemplateID            = "osac.templates.ocp_virt_vm"
)

// StandaloneComputeCatalog holds reusable catalog identities for ComputeInstance creates.
type StandaloneComputeCatalog struct {
	CatalogItemID    string
	InstanceTypeName string
	DiskImageName    string
	StorageTierName  string
	SSHKeyID         string
}

// EnsureStandaloneComputeCatalog prepares shared compute types, ocp_virt_vm template,
// storage tier, published catalog item, and the tenant SSH key.
func EnsureStandaloneComputeCatalog(
	ctx SpecContext,
	admin, user *grpc.ClientConn,
	tenant string,
) StandaloneComputeCatalog {
	GinkgoHelper()

	// The VM template needs the shared disk image, not the CaaS ClusterVersion.
	Expect(ensureWorkerDiskImage(ctx, admin)).To(Succeed())

	types := privatev1.NewInstanceTypesClient(admin)
	instanceType, err := ensure(func() ([]*privatev1.InstanceType, error) {
		r, listErr := types.List(
			ctx,
			privatev1.InstanceTypesListRequest_builder{
				Filter: catalogFilter(standaloneComputeTypeName, "shared"),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.InstanceType, error) {
		r, createErr := types.Create(
			ctx,
			privatev1.InstanceTypesCreateRequest_builder{
				Object: privatev1.InstanceType_builder{
					Metadata: catalogMetadata(standaloneComputeTypeName, "shared"),
					Spec:     privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())

	tierName := ensureComputeStorageTier(ctx, admin)

	templates := privatev1.NewComputeInstanceTemplatesClient(admin)
	template, err := ensure(func() ([]*privatev1.ComputeInstanceTemplate, error) {
		r, listErr := templates.List(
			ctx,
			privatev1.ComputeInstanceTemplatesListRequest_builder{
				Filter: catalogFilter("caas-it-ocp-virt-vm", "shared"),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.ComputeInstanceTemplate, error) {
		r, createErr := templates.Create(
			ctx,
			privatev1.ComputeInstanceTemplatesCreateRequest_builder{
				Object: privatev1.ComputeInstanceTemplate_builder{
					Id:       ocpVirtTemplateID,
					Metadata: catalogMetadata("caas-it-ocp-virt-vm", "shared"),
					Title:    "CaaS IT OpenShift Virtualization VM",
					SpecDefaults: privatev1.ComputeInstanceTemplateSpecDefaults_builder{
						InstanceType: privatev1.InstanceTypeReference_builder{
							Id: instanceType.GetId(), Tenant: "shared",
						}.Build(),
						DiskImage: privatev1.DiskImageReference_builder{
							Name: standaloneBMIDiskImageName, Shared: true,
						}.Build(),
						BootDisk: privatev1.ComputeInstanceDisk_builder{
							SizeGib: new(int32(30)),
							StorageTier: privatev1.StorageTierReference_builder{
								Name: tierName,
							}.Build(),
						}.Build(),
						RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
					}.Build(),
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(template.GetId()).To(Equal(ocpVirtTemplateID))

	items := privatev1.NewComputeInstanceCatalogItemsClient(admin)
	item, err := ensure(func() ([]*privatev1.ComputeInstanceCatalogItem, error) {
		r, listErr := items.List(
			ctx,
			privatev1.ComputeInstanceCatalogItemsListRequest_builder{
				Filter: catalogFilter(standaloneComputeCatalogName, tenant),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.ComputeInstanceCatalogItem, error) {
		r, createErr := items.Create(
			ctx,
			privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.ComputeInstanceCatalogItem_builder{
					Metadata: catalogMetadata(standaloneComputeCatalogName, tenant),
					Title:    "CaaS IT standalone ComputeInstance",
					Template: privatev1.ComputeInstanceTemplateReference_builder{
						Id: ocpVirtTemplateID, Tenant: "shared",
					}.Build(),
					Published: true,
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(item.GetPublished()).To(BeTrue())

	sshKey, err := ensureClusterSSHKey(ctx, user, tenant)
	Expect(err).NotTo(HaveOccurred())

	return StandaloneComputeCatalog{
		CatalogItemID:    item.GetId(),
		InstanceTypeName: standaloneComputeTypeName,
		DiskImageName:    standaloneBMIDiskImageName,
		StorageTierName:  tierName,
		SSHKeyID:         sshKey.GetId(),
	}
}

func ensureComputeStorageTier(ctx SpecContext, admin *grpc.ClientConn) string {
	GinkgoHelper()

	backends := privatev1.NewStorageBackendsClient(admin)
	backend, err := ensure(func() ([]*privatev1.StorageBackend, error) {
		r, listErr := backends.List(
			ctx,
			privatev1.StorageBackendsListRequest_builder{
				Filter: catalogFilter("caas-it-compute-backend", "shared"),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.StorageBackend, error) {
		r, createErr := backends.Create(
			ctx,
			privatev1.StorageBackendsCreateRequest_builder{
				Object: privatev1.StorageBackend_builder{
					Metadata: catalogMetadata("caas-it-compute-backend", "shared"),
					Spec: privatev1.StorageBackendSpec_builder{
						Provider: storagebackend.ProviderCSPManaged,
					}.Build(),
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())

	tiers := privatev1.NewStorageTiersClient(admin)
	tier, err := ensure(func() ([]*privatev1.StorageTier, error) {
		r, listErr := tiers.List(
			ctx,
			privatev1.StorageTiersListRequest_builder{
				Filter: catalogFilter(standaloneComputeTierName, "shared"),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.StorageTier, error) {
		r, createErr := tiers.Create(
			ctx,
			privatev1.StorageTiersCreateRequest_builder{
				Object: privatev1.StorageTier_builder{
					Metadata: catalogMetadata(standaloneComputeTierName, "shared"),
					Spec: privatev1.StorageTierSpec_builder{
						Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
						Backends: []*privatev1.BackendAssociation{
							privatev1.BackendAssociation_builder{BackendId: backend.GetId()}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())

	return tier.GetMetadata().GetName()
}

// ComputeNetworkAttachment builds a single ComputeInstance network attachment.
func ComputeNetworkAttachment(subnetID, securityGroupID string) *publicv1.ComputeNetworkAttachment {
	attachment := publicv1.ComputeNetworkAttachment_builder{
		Subnet: publicv1.SubnetLocalReference_builder{Id: subnetID}.Build(),
	}.Build()
	if securityGroupID != "" {
		attachment.SetSecurityGroups([]*publicv1.SecurityGroupLocalReference{
			publicv1.SecurityGroupLocalReference_builder{Id: securityGroupID}.Build(),
		})
	}

	return attachment
}

// CreateComputeInstance creates a ComputeInstance through the public API.
func CreateComputeInstance(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	name string,
	catalog StandaloneComputeCatalog,
	attachment *publicv1.ComputeNetworkAttachment,
	autoExternalIP bool,
) *publicv1.ComputeInstance {
	GinkgoHelper()

	spec := publicv1.ComputeInstanceSpec_builder{
		CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{
			Id: catalog.CatalogItemID,
		}.Build(),
		InstanceType: publicv1.InstanceTypeReference_builder{
			Name: catalog.InstanceTypeName, Tenant: "shared",
		}.Build(),
		DiskImage: publicv1.DiskImageReference_builder{
			Name: catalog.DiskImageName, Shared: true,
		}.Build(),
		BootDisk: publicv1.ComputeInstanceDisk_builder{
			SizeGib: new(int32(30)),
			StorageTier: publicv1.StorageTierReference_builder{
				Name: catalog.StorageTierName,
			}.Build(),
		}.Build(),
		SshKey:                   publicv1.SecretReference_builder{Id: catalog.SSHKeyID}.Build(),
		AutoExternalIpAttachment: &autoExternalIP,
	}.Build()
	if attachment != nil {
		spec.SetNetworkAttachments([]*publicv1.ComputeNetworkAttachment{attachment})
	}

	response, err := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Create(
		ctx,
		publicv1.ComputeInstancesCreateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec:     spec,
			}.Build(),
		}.Build(),
	)
	Expect(err).NotTo(HaveOccurred())

	return response.GetObject()
}

// WaitComputeInstanceProjected waits for the hub ComputeInstance CR.
func WaitComputeInstanceProjected(
	ctx SpecContext,
	environment *harness.Environment,
	id string,
) *osacv1.ComputeInstance {
	GinkgoHelper()

	var resources osacv1.ComputeInstanceList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			computeInstanceUUIDLabel: id,
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "ComputeInstance must project into the VMaaS hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

	return resources.Items[0].DeepCopy()
}

// WaitNetworkAttachmentForCompute waits for the overlay NetworkAttachment and manager jobs.
func WaitNetworkAttachmentForCompute(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	computeID string,
) *osacv1.NetworkAttachment {
	GinkgoHelper()

	var attachment *osacv1.NetworkAttachment

	Eventually(func(g Gomega) {
		found, err := FindNetworkAttachmentForCompute(ctx, environment, computeID)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(found).NotTo(BeNil(), "ComputeInstance must create a NetworkAttachment before the VM")
		attachment = found
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

	if environment.NetworkingEnabled {
		ExpectSuccessfulJobs(ctx, executions, attachment, networkPlaybook, pods)

		Eventually(func(g Gomega) {
			fresh := &osacv1.NetworkAttachment{}
			g.Expect(environment.Client.Get(ctx, client.ObjectKeyFromObject(attachment), fresh)).To(Succeed())

			ready := metav1.Condition{}

			for _, condition := range fresh.Status.Conditions {
				if condition.Type == "Ready" {
					ready = condition
				}
			}

			g.Expect(ready.Status).To(Equal(metav1.ConditionTrue),
				"NetworkAttachment Ready=%s: %s", ready.Reason, ready.Message)
			g.Expect(fresh.Status.VMAttachment).NotTo(BeNil())
			attachment = fresh
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(8 * time.Minute).Should(Succeed())
	}

	return attachment
}

// WaitComputeInstanceNetworkReady waits for public NETWORK_READY=True.
func WaitComputeInstanceNetworkReady(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	id string,
) *publicv1.ComputeInstance {
	GinkgoHelper()

	instances := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())

	var observed *publicv1.ComputeInstance

	Eventually(func(g Gomega) {
		response, err := instances.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		g.Expect(err).NotTo(HaveOccurred())

		observed = response.GetObject()

		condition := FindComputeInstanceCondition(
			observed.GetStatus().GetConditions(),
			publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY,
		)
		g.Expect(condition).NotTo(BeNil(), "NETWORK_READY must be reported")
		g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_TRUE),
			"NETWORK_READY=%s: %s", condition.GetReason(), condition.GetMessage())
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(10 * time.Minute).Should(Succeed())

	return observed
}

// DeleteComputeInstance deletes a ComputeInstance and waits until it is gone.
func DeleteComputeInstance(ctx SpecContext, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	instances := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
	_, err := instances.Delete(ctx, publicv1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())

	if err != nil && status.Code(err) != codes.NotFound {
		Expect(err).NotTo(HaveOccurred())
	}

	Eventually(func(g Gomega) {
		_, getErr := instances.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(10 * time.Minute).Should(Succeed())
}

// WaitComputeNetworkAttachmentTeardown verifies the manager jobs and absence of
// the NetworkAttachment after its ComputeInstance has been deleted.
func WaitComputeNetworkAttachmentTeardown(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	computeID string,
	attachment *osacv1.NetworkAttachment,
) {
	GinkgoHelper()

	if environment.NetworkingEnabled && attachment != nil {
		expectNetworkDeleteJobs(ctx, executions, attachment, pods)
	}

	WaitComputeNetworkAttachmentAbsent(ctx, environment, computeID)
}

// CleanupComputeInstance deletes a ComputeInstance and waits for any NetworkAttachment to disappear.
func CleanupComputeInstance(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
	computeID string,
) {
	GinkgoHelper()

	DeleteComputeInstance(ctx, tool, computeID)
	WaitComputeNetworkAttachmentAbsent(ctx, environment, computeID)
}

// WaitComputeNetworkAttachmentAbsent waits for the workload attachment to disappear.
func WaitComputeNetworkAttachmentAbsent(ctx SpecContext, environment *harness.Environment, computeID string) {
	GinkgoHelper()

	Eventually(func(g Gomega) {
		found, err := FindNetworkAttachmentForCompute(ctx, environment, computeID)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(found).To(BeNil(), "NetworkAttachment must be removed after ComputeInstance delete")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(8 * time.Minute).Should(Succeed())
}

// FindComputeInstanceCondition returns the first condition of the requested type.
func FindComputeInstanceCondition(
	conditions []*publicv1.ComputeInstanceCondition,
	conditionType publicv1.ComputeInstanceConditionType,
) *publicv1.ComputeInstanceCondition {
	for _, condition := range conditions {
		if condition.GetType() == conditionType {
			return condition
		}
	}

	return nil
}

// FindNetworkAttachmentForCompute returns the hub NetworkAttachment for a ComputeInstance ID.
func FindNetworkAttachmentForCompute(
	ctx SpecContext,
	environment *harness.Environment,
	computeID string,
) (*osacv1.NetworkAttachment, error) {
	var resources osacv1.NetworkAttachmentList

	if err := environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace)); err != nil {
		return nil, err
	}

	var matches []osacv1.NetworkAttachment

	for index := range resources.Items {
		attachment := &resources.Items[index]
		if attachment.Spec.Target.Kind == osacv1.NetworkAttachmentTargetComputeInstance &&
			attachment.Spec.Target.ID == computeID {
			matches = append(matches, *attachment)
		}
	}

	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0].DeepCopy(), nil
	default:
		return nil, fmt.Errorf("expected one NetworkAttachment for ComputeInstance %s, found %d", computeID, len(matches))
	}
}
