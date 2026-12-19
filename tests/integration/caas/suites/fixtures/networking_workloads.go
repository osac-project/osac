// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	bmfv1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

const (
	bareMetalInstanceUUIDLabel = "osac.openshift.io/baremetalinstance-uuid"
	standaloneBMICatalogName   = "caas-it-bmi-catalog"
	standaloneBMIDiskImageName = "caas-it-worker-image"
	bmHostTemplateID           = "osac.templates.bm_host_provisioning"
)

// StandaloneBMICatalog holds reusable catalog identities for standalone BMI creates.
type StandaloneBMICatalog struct {
	CatalogItemID    string
	InstanceTypeName string
	DiskImageName    string
	SSHKeyID         string
}

// EnsureStandaloneBMICatalog prepares inventory-backed instance types, the bm_host
// template, a published BMI catalog item, and the tenant SSH key.
func EnsureStandaloneBMICatalog(
	ctx SpecContext,
	admin, user *grpc.ClientConn,
	tenant string,
	groups []InventoryGroup,
) StandaloneBMICatalog {
	GinkgoHelper()

	Expect(groups).NotTo(BeEmpty(), "standalone BMI catalog requires at least one inventory group")
	Expect(ensureWorkerDiskImage(ctx, admin)).To(Succeed())
	Expect(ensureGroupInstanceTypes(ctx, admin, groups)).To(Succeed())
	Expect(ensureBareMetalHostTemplate(ctx, admin)).To(Succeed())

	items := privatev1.NewBareMetalInstanceCatalogItemsClient(admin)
	item, err := ensure(func() ([]*privatev1.BareMetalInstanceCatalogItem, error) {
		r, listErr := items.List(
			ctx,
			privatev1.BareMetalInstanceCatalogItemsListRequest_builder{
				Filter: catalogFilter(standaloneBMICatalogName, tenant),
			}.Build(),
		)

		return r.GetItems(), listErr
	}, func() (*privatev1.BareMetalInstanceCatalogItem, error) {
		r, createErr := items.Create(
			ctx,
			privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{
				Object: privatev1.BareMetalInstanceCatalogItem_builder{
					Metadata: catalogMetadata(standaloneBMICatalogName, tenant),
					Title:    "CaaS IT standalone BareMetalInstance",
					Template: privatev1.BareMetalInstanceTemplateReference_builder{
						Id: bmHostTemplateID,
					}.Build(),
					Published: true,
				}.Build(),
			}.Build(),
		)

		return r.GetObject(), createErr
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(item.GetPublished()).To(BeTrue(), "standalone BMI catalog item must be published")
	Expect(item.GetTemplate().GetId()).To(Equal(bmHostTemplateID))

	sshKey, err := ensureClusterSSHKey(ctx, user, tenant)
	Expect(err).NotTo(HaveOccurred())

	return StandaloneBMICatalog{
		CatalogItemID:    item.GetId(),
		InstanceTypeName: groups[0].InstanceTypeName,
		DiskImageName:    standaloneBMIDiskImageName,
		SSHKeyID:         sshKey.GetId(),
	}
}

// BareMetalNetworkAttachment builds a single primary fabric attachment.
func BareMetalNetworkAttachment(subnetID, securityGroupID string) *publicv1.BareMetalNetworkAttachment {
	attachment := publicv1.BareMetalNetworkAttachment_builder{
		Subnet: publicv1.SubnetLocalReference_builder{Id: subnetID}.Build(),
	}.Build()
	if securityGroupID != "" {
		attachment.SetSecurityGroups([]*publicv1.SecurityGroupLocalReference{
			publicv1.SecurityGroupLocalReference_builder{Id: securityGroupID}.Build(),
		})
	}

	return attachment
}

// CreateBareMetalInstance creates a standalone BareMetalInstance through the public API.
func CreateBareMetalInstance(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	name string,
	catalog StandaloneBMICatalog,
	attachment *publicv1.BareMetalNetworkAttachment,
	autoExternalIP bool,
) *publicv1.BareMetalInstance {
	GinkgoHelper()

	spec := publicv1.BareMetalInstanceSpec_builder{
		CatalogItem: publicv1.BareMetalInstanceCatalogItemReference_builder{
			Id: catalog.CatalogItemID,
		}.Build(),
		InstanceType: publicv1.BareMetalInstanceTypeReference_builder{
			Name:   catalog.InstanceTypeName,
			Shared: true,
		}.Build(),
		DiskImage: publicv1.DiskImageReference_builder{
			Name:   catalog.DiskImageName,
			Shared: true,
		}.Build(),
		UserDataSource: publicv1.UserDataSource_builder{
			Inline: new("#cloud-config\n"),
		}.Build(),
		SshKey:                   publicv1.SecretReference_builder{Id: catalog.SSHKeyID}.Build(),
		AutoExternalIpAttachment: &autoExternalIP,
	}.Build()
	if attachment != nil {
		spec.SetNetworkAttachments([]*publicv1.BareMetalNetworkAttachment{attachment})
	}

	response, err := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn()).Create(
		ctx,
		publicv1.BareMetalInstancesCreateRequest_builder{
			Object: publicv1.BareMetalInstance_builder{
				Metadata: publicv1.Metadata_builder{Name: name}.Build(),
				Spec:     spec,
			}.Build(),
		}.Build(),
	)
	Expect(err).NotTo(HaveOccurred())

	return response.GetObject()
}

// WaitBareMetalInstanceProjected waits for the hub BMF BareMetalInstance CR.
func WaitBareMetalInstanceProjected(
	ctx SpecContext,
	environment *harness.Environment,
	bmiID string,
) *bmfv1.BareMetalInstance {
	GinkgoHelper()

	var resources bmfv1.BareMetalInstanceList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			bareMetalInstanceUUIDLabel: bmiID,
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "BareMetalInstance must project into the BMaaS hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())

	return resources.Items[0].DeepCopy()
}

// WaitNetworkAttachmentForBMI waits for the physical NetworkAttachment and manager jobs.
func WaitNetworkAttachmentForBMI(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	bmiID string,
) *osacv1.NetworkAttachment {
	GinkgoHelper()

	var attachment *osacv1.NetworkAttachment

	Eventually(func(g Gomega) {
		found, err := FindNetworkAttachmentForBMI(ctx, environment, bmiID)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(found).NotTo(BeNil(), "BMF must create a NetworkAttachment for the standalone BMI")
		attachment = found
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

	if executions.NetworkingEnabled {
		deferNetworkAttachmentReadinessReport(environment, attachment)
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
			g.Expect(fresh.Status.DHCPLease).NotTo(BeNil(), "physical NetworkAttachment must record a DHCP lease")
			g.Expect(fresh.Status.DHCPLease.IPAddress).NotTo(BeEmpty())
			attachment = fresh
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())
	} else {
		Eventually(func(g Gomega) {
			fresh := &osacv1.NetworkAttachment{}
			g.Expect(environment.Client.Get(ctx, client.ObjectKeyFromObject(attachment), fresh)).To(Succeed())
			g.Expect(fresh.Status.Jobs).To(BeEmpty(),
				"networking-disabled must not launch NetworkAttachment manager jobs")

			ready := false

			for _, condition := range fresh.Status.Conditions {
				if condition.Type == "Ready" && condition.Reason == "ProvisioningDisabled" {
					ready = true
				}
			}

			g.Expect(ready).To(BeTrue(), "networking-disabled NetworkAttachment must report ProvisioningDisabled")

			attachment = fresh
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
	}

	return attachment
}

// deferNetworkAttachmentReadinessReport captures the latest Ready condition if the spec fails.
func deferNetworkAttachmentReadinessReport(
	environment *harness.Environment,
	attachment *osacv1.NetworkAttachment,
) {
	GinkgoHelper()

	DeferCleanup(func(cleanupCtx SpecContext) {
		if !CurrentSpecReport().Failed() {
			return
		}

		fresh := &osacv1.NetworkAttachment{}
		if err := environment.Client.Get(cleanupCtx, client.ObjectKeyFromObject(attachment), fresh); err != nil {
			AddReportEntry("NetworkAttachment readiness at BMaaS cleanup", map[string]string{
				"lookup_error": err.Error(),
			})
			return
		}

		readiness := map[string]any{
			"name":               fresh.Name,
			"namespace":          fresh.Namespace,
			"dhcp_lease_present": fresh.Status.DHCPLease != nil,
		}

		for _, condition := range fresh.Status.Conditions {
			if condition.Type == "Ready" {
				readiness["ready_status"] = condition.Status
				readiness["ready_reason"] = condition.Reason
				readiness["ready_message"] = condition.Message
				break
			}
		}

		AddReportEntry("NetworkAttachment readiness at BMaaS cleanup", readiness)
	})
}

// WaitBareMetalInstanceNetworkReady waits for public NETWORK_READY=True and a discovered IP.
func WaitBareMetalInstanceNetworkReady(
	ctx SpecContext,
	tool *fulfillmentit.Tool,
	bmiID string,
) *publicv1.BareMetalInstance {
	GinkgoHelper()

	instances := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn())

	var observed *publicv1.BareMetalInstance

	Eventually(func(g Gomega) {
		response, err := instances.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build())
		g.Expect(err).NotTo(HaveOccurred())

		observed = response.GetObject()

		condition := FindBareMetalInstanceCondition(
			observed.GetStatus().GetConditions(),
			publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
		)
		g.Expect(condition).NotTo(BeNil(), "NETWORK_READY must be reported")
		g.Expect(condition.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_TRUE),
			"NETWORK_READY=%s: %s", condition.GetReason(), condition.GetMessage())

		statuses := observed.GetStatus().GetNetworkAttachmentStatuses()
		g.Expect(statuses).NotTo(BeEmpty())
		g.Expect(statuses[0].GetIpAddress()).NotTo(BeEmpty(), "DHCP address must project onto the BMI")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

	return observed
}

// DeleteBareMetalInstance deletes a BareMetalInstance and waits until it is gone.
func DeleteBareMetalInstance(ctx SpecContext, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	instances := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn())
	_, err := instances.Delete(ctx, publicv1.BareMetalInstancesDeleteRequest_builder{Id: id}.Build())

	if err != nil && status.Code(err) != codes.NotFound {
		Expect(err).NotTo(HaveOccurred())
	}

	Eventually(func(g Gomega) {
		_, getErr := instances.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound))
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(8 * time.Minute).Should(Succeed())
}

// WaitNetworkAttachmentAbsent waits until the BMI NetworkAttachment is deleted.
func WaitNetworkAttachmentAbsent(ctx SpecContext, environment *harness.Environment, bmiID string) {
	GinkgoHelper()

	Eventually(func(g Gomega) {
		found, err := FindNetworkAttachmentForBMI(ctx, environment, bmiID)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(found).To(BeNil(), "NetworkAttachment must be removed after BMI delete")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())
}

// WaitBareMetalNetworkAttachmentTeardown verifies manager jobs and removal of
// the BMI NetworkAttachment after the workload is deleted.
func WaitBareMetalNetworkAttachmentTeardown(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	bmiID string,
	attachment *osacv1.NetworkAttachment,
) {
	GinkgoHelper()

	if executions.NetworkingEnabled && attachment != nil {
		expectNetworkDeleteJobs(ctx, executions, attachment, pods)
	}

	WaitNetworkAttachmentAbsent(ctx, environment, bmiID)
}

// CleanupBareMetalInstance deletes a BMI and waits for any NetworkAttachment to disappear.
func CleanupBareMetalInstance(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
	bmiID string,
) {
	GinkgoHelper()

	DeleteBareMetalInstance(ctx, tool, bmiID)
	WaitNetworkAttachmentAbsent(ctx, environment, bmiID)
}

// FindBareMetalInstanceCondition returns the first condition of the requested type.
func FindBareMetalInstanceCondition(
	conditions []*publicv1.BareMetalInstanceCondition,
	conditionType publicv1.BareMetalInstanceConditionType,
) *publicv1.BareMetalInstanceCondition {
	for _, condition := range conditions {
		if condition.GetType() == conditionType {
			return condition
		}
	}

	return nil
}

// FindNetworkAttachmentForBMI returns the hub NetworkAttachment for a BMI ID, if any.
func FindNetworkAttachmentForBMI(
	ctx SpecContext,
	environment *harness.Environment,
	bmiID string,
) (*osacv1.NetworkAttachment, error) {
	var resources osacv1.NetworkAttachmentList

	if err := environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace)); err != nil {
		return nil, err
	}

	var matches []osacv1.NetworkAttachment

	for index := range resources.Items {
		attachment := &resources.Items[index]
		if attachment.Spec.Target.Kind == osacv1.NetworkAttachmentTargetBareMetalInstance &&
			attachment.Spec.Target.ID == bmiID {
			matches = append(matches, *attachment)
		}
	}

	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0].DeepCopy(), nil
	default:
		return nil, fmt.Errorf("expected one NetworkAttachment for BMI %s, found %d", bmiID, len(matches))
	}
}
