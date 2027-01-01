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

package controller

import (
	"context"
	"encoding/json"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
	opv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

// mockHTTPImageInventoryClient adds the optional capabilities to the
// suite's mock inventory client.
type mockHTTPImageInventoryClient struct {
	mockInventoryClient
	requiresHTTPImage bool
}

func (m *mockHTTPImageInventoryClient) RequiresHTTPImageSource() bool {
	return m.requiresHTTPImage
}

var _ = Describe("BareMetalInstance image compatibility", func() {
	var (
		ctx               context.Context
		reconciler        *BareMetalInstanceReconciler
		mockK8sClient     *mockClient
		mockInvClient     *mockHTTPImageInventoryClient
		mockProvProvider  *mockProvisioningProvider
		bareMetalInstance *v1alpha1.BareMetalInstance
	)

	const validChecksum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	httpURLParams := func() string {
		params, err := json.Marshal(map[string]any{
			"imageURL":        "https://images.example.test/os.qcow2",
			"imageChecksum":   validChecksum,
			"checksumType":    "sha256",
			"imageSourceType": "http-url",
		})
		Expect(err).NotTo(HaveOccurred())
		return string(params)
	}

	registryParamsWithTenantChecksum := func() string {
		params, err := json.Marshal(map[string]any{
			"imageURL":        "https://registry.example.test/repo/os-image:latest",
			"imageChecksum":   validChecksum,
			"imageSourceType": "registry",
		})
		Expect(err).NotTo(HaveOccurred())
		return string(params)
	}

	BeforeEach(func() {
		ctx = context.Background()
		mockK8sClient = &mockClient{Client: k8sClient}
		mockInvClient = &mockHTTPImageInventoryClient{requiresHTTPImage: true}
		mockProvProvider = &mockProvisioningProvider{}
		reconciler = NewBareMetalInstanceReconciler(
			mockK8sClient,
			k8sClient.Scheme(),
			mockInvClient,
			&mockManagementClient{},
			mockProvProvider,
			false,
			0, 0, 0, 0, 0,
		)
		bareMetalInstance = &v1alpha1.BareMetalInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "image-gate-bareMetalInstance",
				Namespace: "default",
				UID:       types.UID("test-uid-image-gate"),
				Finalizers: []string{
					BareMetalInstanceInventoryFinalizer,
					BareMetalInstanceManagementFinalizer,
				},
			},
			Spec: v1alpha1.BareMetalInstanceSpec{
				Selector: v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{"type": "gpu-node"},
				},
				ExternalHostID: "host-123",
				HostClass:      "nico",
				TemplateID:     "image-provision",
			},
		}
	})

	Describe("validateHTTPImageParameters", func() {
		DescribeTable("validates the resolved image parameters",
			func(templateParameters string, expectedError string) {
				err := validateHTTPImageParameters(templateParameters)
				if expectedError == "" {
					Expect(err).NotTo(HaveOccurred())
					return
				}
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(expectedError))
			},
			Entry("a valid http-url image with a SHA-256 checksum passes",
				httpURLParams(), ""),
			Entry("a declared first-boot format allows an SSH key",
				strings.Replace(httpURLParams(), "{", "{\"sshPublicKey\":\"fixture\",\"imageFirstBoot\":{\"format\":\"cloud-config\"},", 1), ""),
			Entry("empty template parameters are rejected",
				"", "no disk image was resolved for the instance"),
			Entry("a registry source is rejected even with a tenant-supplied checksum",
				registryParamsWithTenantChecksum(),
				`the disk image source "registry" cannot be installed on the requested host class`),
			Entry("a missing image source type is rejected",
				`{"imageURL":"https://images.example.test/os.qcow2","imageChecksum":"`+validChecksum+`"}`,
				`the disk image source "unknown" cannot be installed on the requested host class`),
			Entry("a second key cannot override the resolved source",
				`{"imageSourceType":"registry","imagesourcetype":"http-url"}`, "registry"),
			Entry("a non-HTTP URL scheme is rejected",
				`{"imageURL":"oci://registry.example.test/os","imageChecksum":"`+validChecksum+`","imageSourceType":"http-url"}`,
				"the resolved image URL is not a valid HTTP(S) URL"),
			Entry("an HTTP URL without a host is rejected",
				`{"imageURL":"https:///os.qcow2","imageChecksum":"`+validChecksum+`","imageSourceType":"http-url"}`,
				"the resolved image URL is not a valid HTTP(S) URL"),
			Entry("a checksum shorter than 64 hex characters is rejected",
				`{"imageURL":"https://images.example.test/os.qcow2","imageChecksum":"`+strings.Repeat("a", 63)+`","imageSourceType":"http-url"}`,
				"the resolved image checksum is not a valid SHA-256 digest"),
			Entry("a non-hex checksum is rejected",
				`{"imageURL":"https://images.example.test/os.qcow2","imageChecksum":"`+strings.Repeat("q", 64)+`","imageSourceType":"http-url"}`,
				"the resolved image checksum is not a valid SHA-256 digest"),
			Entry("malformed JSON is rejected",
				"{not-json", "template parameters are not valid JSON"),
		)
	})

	Describe("reconcileProvisioning image gate", func() {
		var triggerCalls int

		BeforeEach(func() {
			triggerCalls = 0
			mockProvProvider.triggerProvisionFunc = func(_ context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
				triggerCalls++
				Expect(resource.(*v1alpha1.BareMetalInstance).Spec.ExternalHostID).To(Equal("host-123"))
				return &provisioning.ProvisionResult{JobID: "job-1"}, nil
			}
			mockK8sClient.updateFunc = func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error { return nil }
			mockK8sClient.statusUpdateFunc = func(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error { return nil }
		})

		DescribeTable("rejects an incompatible image before reserving a Machine", func(params string) {
			bareMetalInstance.Spec.ExternalHostID = ""
			bareMetalInstance.Spec.HostClass = ""
			bareMetalInstance.Spec.TemplateParameters = params
			mockInvClient.findFreeHostFunc = func(context.Context, map[string]string) (*inventory.Host, error) {
				Fail("invalid images cannot consume a host")
				return nil, nil
			}
			_, err := reconciler.handleUpdate(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonUnsupportedDiskImage))
			Expect(triggerCalls).To(BeZero())
		},
			Entry("registry image", registryParamsWithTenantChecksum()),
			Entry("SSH key without a first-boot declaration",
				strings.Replace(httpURLParams(), "{", "{\"sshPublicKey\":\"fixture\",", 1)),
		)

		It("keeps polling a running job after a direct edit to the image", func() {
			bareMetalInstance.Spec.TemplateParameters = registryParamsWithTenantChecksum()
			bareMetalInstance.Status.ProvisioningJobs = []opv1alpha1.JobStatus{{
				JobID: "running", Type: opv1alpha1.JobTypeProvision, State: opv1alpha1.JobStateRunning,
				Timestamp: metav1.Now(), ConfigVersion: "previous",
			}}
			polled := false
			mockProvProvider.getProvisionStatusFunc = func(_ context.Context, _ client.Object, id string) (provisioning.ProvisionStatus, error) {
				Expect(id).To(Equal("running"))
				polled = true
				return provisioning.ProvisionStatus{JobID: id, State: opv1alpha1.JobStateRunning}, nil
			}
			result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(polled).To(BeTrue())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(triggerCalls).To(BeZero())
			Expect(bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete).Reason).
				To(Equal(v1alpha1.HostConditionReasonProgressing))
		})

		It("rejects a registry image before launching the provisioning job", func() {
			bareMetalInstance.Spec.TemplateParameters = registryParamsWithTenantChecksum()

			result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(triggerCalls).To(BeZero(), "no provisioning job is launched for an incompatible image")
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonUnsupportedDiskImage))
			Expect(condition.Message).NotTo(ContainSubstring("nico"), "the rejection is provider-neutral")
		})

		It("stays terminal after the catalog is corrected", func() {
			bareMetalInstance.Spec.TemplateParameters = registryParamsWithTenantChecksum()
			_, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			terminalMessage := condition.Message

			// A later catalog change must not provision the instance on its own.
			bareMetalInstance.Spec.TemplateParameters = httpURLParams()
			_, err = reconciler.reconcileProvisioning(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(triggerCalls).To(BeZero())
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			condition = bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			Expect(condition.Reason).To(Equal(v1alpha1.HostConditionReasonUnsupportedDiskImage))
			Expect(condition.Message).To(Equal(terminalMessage))
		})

		It("launches the provisioning job for a compatible image", func() {
			bareMetalInstance.Spec.TemplateParameters = httpURLParams()

			result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeFalse())
			Expect(triggerCalls).To(Equal(1))
			condition := bareMetalInstance.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete)
			if condition != nil {
				Expect(condition.Reason).NotTo(Equal(v1alpha1.HostConditionReasonUnsupportedDiskImage))
			}
		})

		It("does not gate backends that accept every image source", func() {
			mockInvClient.requiresHTTPImage = false
			bareMetalInstance.Spec.TemplateParameters = registryParamsWithTenantChecksum()

			result, err := reconciler.reconcileProvisioning(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeFalse())
			Expect(triggerCalls).To(Equal(1), "the gate only applies to HTTP-image backends")
		})
	})

	Describe("claim and Machine ID persistence around the provision job launch", func() {
		BeforeEach(func() {
			bareMetalInstance.Spec.TemplateParameters = httpURLParams()
			bareMetalInstance.Spec.ExternalHostID = ""
			mockInvClient.findFreeHostFunc = func(_ context.Context, _ map[string]string) (*inventory.Host, error) {
				return &inventory.Host{
					InventoryHostID: "machine-abc-123",
					Name:            "machine-a",
					HostClass:       "nico",
					Available:       true,
				}, nil
			}
			mockInvClient.assignHostFunc = func(_ context.Context, hostID, _ string, _ map[string]string) (*inventory.Host, error) {
				return &inventory.Host{InventoryHostID: hostID, Name: "machine-a", HostClass: "nico", Available: true}, nil
			}
			mockK8sClient.updateFunc = func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error { return nil }
			mockK8sClient.statusUpdateFunc = func(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error { return nil }
		})

		It("saves the Machine ID before launching the provisioning job", func() {
			_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(bareMetalInstance.Spec.ExternalHostID).To(Equal("machine-abc-123"))
			Expect(bareMetalInstance.IsStatusConditionTrue(v1alpha1.HostConditionAllocated)).To(BeTrue())

			triggeredHostID := ""
			mockProvProvider.triggerProvisionFunc = func(_ context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
				triggeredHostID = resource.(*v1alpha1.BareMetalInstance).Spec.ExternalHostID
				return &provisioning.ProvisionResult{JobID: "job-1"}, nil
			}

			_, err = reconciler.reconcileProvisioning(ctx, bareMetalInstance)
			Expect(err).NotTo(HaveOccurred())
			Expect(triggeredHostID).To(Equal("machine-abc-123"))
		})

		It("reuses the saved Machine ID after a restart without a new host search", func() {
			bareMetalInstance.Spec.ExternalHostID = "machine-abc-123"

			findFreeHostCalls := 0
			assignHostIDs := []string{}
			mockInvClient.findFreeHostFunc = func(_ context.Context, _ map[string]string) (*inventory.Host, error) {
				findFreeHostCalls++
				return nil, nil
			}
			mockInvClient.assignHostFunc = func(_ context.Context, hostID, _ string, _ map[string]string) (*inventory.Host, error) {
				assignHostIDs = append(assignHostIDs, hostID)
				return &inventory.Host{InventoryHostID: hostID, Name: "machine-a", HostClass: "nico", Available: true}, nil
			}

			_, err := reconciler.reconcileInventory(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(findFreeHostCalls).To(BeZero(), "a restart re-verifies the claim instead of searching again")
			Expect(assignHostIDs).To(Equal([]string{"machine-abc-123"}))
			Expect(bareMetalInstance.Spec.ExternalHostID).To(Equal("machine-abc-123"))
		})
	})

	Describe("reconcileManagement with provider networking disabled", func() {
		BeforeEach(func() {
			bareMetalInstance.Spec.TemplateID = shared.OsacNoopTemplate
		})

		It("records MACs and reaches Ready", func() {
			// Recording must not depend on the networking flag: the CaaS
			// worker controller binds Agents by recorded MAC in disabled mode.
			reconciler.NetworkingEnabled = false
			mockInvClient.getHostNICsFunc = func(_ context.Context, _ string) ([]inventory.HostNIC, error) {
				return []inventory.HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}, nil
			}

			result, err := reconciler.reconcileManagement(ctx, bareMetalInstance)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(mockInvClient.getHostNICsCalled).To(Equal(1))
			Expect(bareMetalInstance.Status.Hardware).NotTo(BeNil())
			Expect(bareMetalInstance.Status.Hardware.NICs).To(HaveLen(1))
			Expect(bareMetalInstance.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseReady))
			expectNetworkingProvisioningDisabledConditions(bareMetalInstance)
			Expect(bareMetalInstance.Status.NetworkAttachmentStatuses).To(BeEmpty())
		})
	})
})
