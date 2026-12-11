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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
	opv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

var _ = Describe("BareMetalInstance Secure Boot", func() {
	var (
		ctx              context.Context
		reconciler       *BareMetalInstanceReconciler
		mockK8sClient    *mockClient
		mockInvClient    *mockInventoryClient
		mockMgmtClient   *mockManagementClient
		mockProvProvider *mockProvisioningProvider
		bmi              *v1alpha1.BareMetalInstance

		namespace string
		hostType  string
		hostClass string
	)

	BeforeEach(func() {
		ctx = context.Background()
		mockK8sClient = &mockClient{Client: k8sClient}
		mockInvClient = &mockInventoryClient{}
		mockMgmtClient = &mockManagementClient{}
		mockProvProvider = &mockProvisioningProvider{}

		namespace = "default"
		hostType = "fc430"
		hostClass = "external-mgmt"

		reconciler = NewBareMetalInstanceReconciler(
			mockK8sClient,
			k8sClient.Scheme(),
			mockInvClient,
			mockMgmtClient,
			mockProvProvider,
			false,
			0,
			0,
			0,
			0,
			0,
		)

		bmi = &v1alpha1.BareMetalInstance{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				UID:       "test-uid-secure-boot",
				Finalizers: []string{
					BareMetalInstanceInventoryFinalizer,
				},
			},
			Spec: v1alpha1.BareMetalInstanceSpec{
				Selector: v1alpha1.HostSelectorSpec{
					HostSelector: map[string]string{"type": hostType},
				},
				TemplateID: shared.OsacNoopTemplate,
			},
		}
	})

	Describe("secureBoot CRD schema", func() {
		BeforeEach(func() {
			bmi.GenerateName = "secureboot-schema-"
			bmi.UID = ""
		})

		DescribeTable("accepts the defined values",
			func(requested v1alpha1.BareMetalInstanceSecureBoot) {
				bmi.Spec.SecureBoot = requested
				Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
				DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

				persisted := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
				Expect(persisted.Spec.SecureBoot).To(Equal(requested))
			},
			Entry("Disabled", v1alpha1.SecureBootDisabled),
			Entry("Preferred", v1alpha1.SecureBootPreferred),
			Entry("Required", v1alpha1.SecureBootRequired),
			Entry("absent preserves legacy shape", v1alpha1.SecureBootUnspecified),
		)

		It("rejects out-of-schema values", func() {
			bmi.Spec.SecureBoot = "Enabled"
			err := k8sClient.Create(ctx, bmi)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("secureBoot"))
		})

		It("rejects mutation after set", func() {
			bmi.Spec.SecureBoot = v1alpha1.SecureBootRequired
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			persisted.Spec.SecureBoot = v1alpha1.SecureBootDisabled
			err := k8sClient.Update(ctx, persisted)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("secureBoot is immutable"))
		})

		It("rejects clearing the field after set", func() {
			bmi.Spec.SecureBoot = v1alpha1.SecureBootRequired
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			persisted.Spec.SecureBoot = v1alpha1.SecureBootUnspecified
			err := k8sClient.Update(ctx, persisted)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("secureBoot is immutable"))
		})

		It("rejects setting the field on a legacy instance", func() {
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			Expect(persisted.Spec.SecureBoot).To(Equal(v1alpha1.SecureBootUnspecified))
			persisted.Spec.SecureBoot = v1alpha1.SecureBootPreferred
			err := k8sClient.Update(ctx, persisted)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("secureBoot is immutable"))
		})

		DescribeTable("stores true and false decisions distinctly from absence",
			func(decision bool) {
				Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
				DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

				persisted := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
				Expect(persisted.Status.SecureBootRequested).To(BeNil())
				persisted.Status.SecureBootRequested = ptr.To(decision)
				Expect(k8sClient.Status().Update(ctx, persisted)).To(Succeed())

				stored := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), stored)).To(Succeed())
				Expect(stored.Status.SecureBootRequested).To(HaveValue(Equal(decision)))
			},
			Entry("true", true),
			Entry("false", false),
		)
	})

	Describe("explicit empty string", func() {
		It("does not reject the controller's own update for an instance created with secureBoot \"\"", func() {
			// Create through unstructured so the key is stored present with
			// an empty value; the typed client would omit it.
			raw := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": v1alpha1.GroupVersion.String(),
				"kind":       "BareMetalInstance",
				"metadata": map[string]interface{}{
					"generateName": "secureboot-explicit-empty-",
					"namespace":    namespace,
				},
				"spec": map[string]interface{}{
					"externalHostID": "",
					"selector":       map[string]interface{}{"hostSelector": map[string]string{"type": hostType}},
					"templateID":     shared.OsacNoopTemplate,
					"secureBoot":     "",
				},
			}}
			Expect(k8sClient.Create(ctx, raw)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, raw.GetName()) })

			stored := &unstructured.Unstructured{}
			stored.SetGroupVersionKind(v1alpha1.GroupVersion.WithKind("BareMetalInstance"))
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: raw.GetName()}, stored)).To(Succeed())
			value, found, err := unstructured.NestedString(stored.Object, "spec", "secureBoot")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue(), "the key must be stored present with an empty value")
			Expect(value).To(Equal(""))

			// The first reconcile adds the inventory finalizer through the
			// real API server. The typed update serializes the zero value
			// without the key, which the immutability rule must treat as
			// equivalent to the stored empty string.
			request := ctrl.Request{NamespacedName: client.ObjectKey{Namespace: namespace, Name: raw.GetName()}}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, request.NamespacedName, persisted)).To(Succeed())
			Expect(persisted.Finalizers).To(ContainElement(BareMetalInstanceInventoryFinalizer))
		})

		It("treats an explicit empty string as equivalent to absent", func() {
			bmi.GenerateName = "secureboot-empty-equiv-"
			bmi.UID = ""
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"secureBoot":""}}`))
			Expect(k8sClient.Patch(ctx, persisted, patch)).To(Succeed())
		})
	})

	Describe("provider decision matrix", func() {
		findFreeHostCalls := 0

		BeforeEach(func() {
			bmi.Name = "secureboot-admission-bareMetalInstance"
			findFreeHostCalls = 0
			mockInvClient.findFreeHostFunc = func(_ context.Context, _ map[string]string) (*inventory.Host, error) {
				findFreeHostCalls++
				return &inventory.Host{
					InventoryHostID: "host-admission-1",
					HostClass:       hostClass,
					Available:       true,
				}, nil
			}
			mockK8sClient.updateFunc = func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error {
				return nil
			}
		})

		for _, tt := range secureBootAdmissionCases {
			tt := tt
			It(tt.name, func() {
				bmi.Spec.SecureBoot = tt.policy
				mockMgmtClient.capabilities = management.ProviderCapabilities{SecureBoot: tt.support}

				result, err := reconciler.handleUpdate(ctx, bmi)

				Expect(err).NotTo(HaveOccurred())
				if tt.wantReason != "" {
					Expect(result).To(Equal(ctrl.Result{}))
					Expect(findFreeHostCalls).To(BeZero(), "a rejection must fail before any inventory call")
					Expect(bmi.Spec.ExternalHostID).To(BeEmpty(), "a rejection must not allocate a host")
					Expect(bmi.Status.SecureBootRequested).To(BeNil(), "a rejection must not persist a decision")
					Expect(bmi.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
					cond := bmi.GetStatusCondition(v1alpha1.HostConditionAllocated)
					Expect(cond).NotTo(BeNil())
					Expect(cond.Status).To(Equal(metav1.ConditionFalse))
					Expect(cond.Reason).To(Equal(tt.wantReason))
					Expect(cond.Message).To(ContainSubstring("Secure Boot"))
					return
				}

				if tt.wantDecision == nil {
					Expect(bmi.Status.SecureBootRequested).To(BeNil(), "legacy absence must not be backfilled")
					Expect(findFreeHostCalls).To(Equal(1), "legacy absence proceeds without a status write")
					Expect(bmi.Spec.ExternalHostID).To(Equal("host-admission-1"))
					return
				}

				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bmi.Status.SecureBootRequested).To(HaveValue(Equal(*tt.wantDecision)))
				Expect(findFreeHostCalls).To(BeZero(), "the decision must be persisted before allocation")
				Expect(bmi.Spec.ExternalHostID).To(BeEmpty())

				result, err = reconciler.handleUpdate(ctx, bmi)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				Expect(bmi.Status.SecureBootRequested).To(HaveValue(Equal(*tt.wantDecision)))
				Expect(findFreeHostCalls).To(Equal(1), "the next reconcile may allocate using the persisted decision")
				Expect(bmi.Spec.ExternalHostID).To(Equal("host-admission-1"))
			})
		}
	})

	Describe("decision persistence before allocation", func() {
		It("persists a preferred true decision before allocation and reuses it", func() {
			bmi.GenerateName = "secureboot-persisted-decision-"
			bmi.UID = ""
			bmi.Spec.SecureBoot = v1alpha1.SecureBootPreferred
			mockMgmtClient.capabilities = management.ProviderCapabilities{SecureBoot: management.SecureBootSupportRequestOnly}

			findFreeHostCalls := 0
			mockInvClient.findFreeHostFunc = func(_ context.Context, _ map[string]string) (*inventory.Host, error) {
				findFreeHostCalls++
				return &inventory.Host{InventoryHostID: "host-persisted-1", HostClass: hostClass, Available: true}, nil
			}

			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })
			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bmi)}

			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(findFreeHostCalls).To(BeZero())
			Expect(mockMgmtClient.capabilitiesCalls).To(Equal(1))

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, request.NamespacedName, persisted)).To(Succeed())
			Expect(persisted.Status.SecureBootRequested).To(HaveValue(BeTrue()))
			Expect(persisted.Spec.ExternalHostID).To(BeEmpty())

			mockMgmtClient.capabilities = management.ProviderCapabilities{SecureBoot: management.SecureBootSupportUnsupported}
			result, err = reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(mockMgmtClient.capabilitiesCalls).To(Equal(1), "a persisted decision must not be recomputed")
			Expect(findFreeHostCalls).To(Equal(1))

			Expect(k8sClient.Get(ctx, request.NamespacedName, persisted)).To(Succeed())
			Expect(persisted.Status.SecureBootRequested).To(HaveValue(BeTrue()))
			Expect(persisted.Spec.ExternalHostID).To(Equal("host-persisted-1"))
		})
	})

	Describe("rejection terminality", func() {
		It("rejects a required request with a pre-populated host identity before management", func() {
			bmi.GenerateName = "secureboot-preallocated-"
			bmi.UID = ""
			bmi.Spec.HostClass = hostClass
			bmi.Spec.ExternalHostID = "host-preallocated-1"
			bmi.Spec.SecureBoot = v1alpha1.SecureBootRequired
			mockMgmtClient.capabilities = management.ProviderCapabilities{SecureBoot: management.SecureBootSupportRequestOnly}

			managementCalls := 0
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				managementCalls++
				return &management.PowerStatus{State: management.PowerOff}, nil
			}

			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bmi)}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, request.NamespacedName, persisted)).To(Succeed())
			Expect(persisted.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			cond := persisted.GetStatusCondition(v1alpha1.HostConditionAllocated)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonSecureBootEnforcementUnsupported))
			Expect(persisted.Status.SecureBootRequested).To(BeNil())
			Expect(persisted.Finalizers).NotTo(ContainElement(BareMetalInstanceManagementFinalizer))
			Expect(managementCalls).To(BeZero(), "admission must run before management")
		})

		It("is terminal and stable across repeated reconciles and a fresh reconciler", func() {
			bmi.GenerateName = "secureboot-terminal-"
			bmi.UID = ""
			bmi.Spec.SecureBoot = v1alpha1.SecureBootRequired
			mockMgmtClient.capabilities = management.ProviderCapabilities{SecureBoot: management.SecureBootSupportRequestOnly}
			findFreeHostCalls := 0
			assignCalls := 0
			mockInvClient.findFreeHostFunc = func(_ context.Context, _ map[string]string) (*inventory.Host, error) {
				findFreeHostCalls++
				return nil, nil
			}
			mockInvClient.assignHostFunc = func(_ context.Context, _, _ string, _ map[string]string) (*inventory.Host, error) {
				assignCalls++
				return nil, nil
			}
			managementCalls := 0
			mockMgmtClient.getPowerStateFunc = func(_ context.Context, _ string) (*management.PowerStatus, error) {
				managementCalls++
				return nil, nil
			}
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bmi)}
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}), "the rejection must not schedule a retry")

			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			Expect(persisted.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			Expect(persisted.Spec.SecureBoot).To(Equal(v1alpha1.SecureBootRequired))
			Expect(persisted.Status.SecureBootRequested).To(BeNil())
			cond := persisted.GetStatusCondition(v1alpha1.HostConditionAllocated)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonSecureBootEnforcementUnsupported))
			Expect(cond.Message).To(ContainSubstring("Secure Boot"))
			Expect(persisted.Spec.ExternalHostID).To(BeEmpty(), "no host may be allocated")
			Expect(persisted.Status.ProvisioningJobs).To(BeEmpty(), "no provisioning job may be launched")

			// Repeated reconciles of the same controller keep the identical
			// terminal state and never touch the provider.
			result, err = reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			// A controller restart (fresh reconciler, same persisted CR)
			// reproduces the same terminal state without provider calls.
			restartInvClient := &mockInventoryClient{}
			restartMgmtClient := &mockManagementClient{
				capabilities: management.ProviderCapabilities{SecureBoot: management.SecureBootSupportRequestOnly},
			}
			restartReconciler := NewBareMetalInstanceReconciler(
				k8sClient,
				k8sClient.Scheme(),
				restartInvClient,
				restartMgmtClient,
				mockProvProvider,
				false,
				0,
				0,
				0,
				0,
				0,
			)
			result, err = restartReconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			Expect(findFreeHostCalls).To(BeZero(), "no inventory allocation may be attempted")
			Expect(assignCalls).To(BeZero(), "no host assignment may be attempted")
			Expect(managementCalls).To(BeZero(), "no power management calls")

			restarted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), restarted)).To(Succeed())
			Expect(restarted.Status.Phase).To(Equal(v1alpha1.BareMetalInstancePhaseFailed))
			Expect(restarted.Spec.SecureBoot).To(Equal(v1alpha1.SecureBootRequired),
				"the immutable requested value is preserved")
			Expect(restarted.Status.SecureBootRequested).To(BeNil())
			cond = restarted.GetStatusCondition(v1alpha1.HostConditionAllocated)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal(v1alpha1.HostConditionReasonSecureBootEnforcementUnsupported))
		})
	})

	Describe("legacy desired-config hash stability", func() {
		// da2c393a1ee3b27b is the desired-config hash of the legacy spec
		// below under the pre-feature input set (the eight spec fields the
		// hash has always covered, without secureBoot). If the
		// production hash for this legacy spec ever differs, every existing
		// CR would re-provision after upgrade (an NFR-1 violation), so this
		// constant pins the hash inputs, not just their shape.
		const legacyHash = "da2c393a1ee3b27b"

		BeforeEach(func() {
			bmi.Name = "secureboot-legacy-bareMetalInstance"
			bmi.Spec.ExternalHostID = "host-legacy-1"
			bmi.Spec.ExternalHostName = "host-legacy-a"
			bmi.Spec.HostClass = hostClass
			bmi.Spec.TemplateID = "image-provision"
			bmi.Status.ProvisioningJobs = []opv1alpha1.JobStatus{
				{
					JobID:         "legacy-1",
					Type:          opv1alpha1.JobTypeProvision,
					State:         opv1alpha1.JobStateSucceeded,
					ConfigVersion: legacyHash,
					Message:       "successful",
					Timestamp:     metav1.Now(),
				},
			}
		})

		It("does not reprovision a legacy instance with the field absent", func() {
			triggerCalled := false
			mockProvProvider.triggerProvisionFunc = func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
				triggerCalled = true
				return nil, nil
			}

			result, err := reconciler.reconcileProvisioning(ctx, bmi)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(triggerCalled).To(BeFalse(), "the legacy desired-config hash must not change")
			Expect(bmi.Status.ProvisioningJobs).To(HaveLen(1), "the completed job history is untouched")
			Expect(bmi.Status.DesiredConfigVersion).To(Equal(legacyHash))
			Expect(bmi.Spec.SecureBoot).To(Equal(v1alpha1.SecureBootUnspecified),
				"reconciliation must not synthesize a requested value")
			Expect(bmi.Status.SecureBootRequested).To(BeNil(),
				"reconciliation must not synthesize a legacy decision")
		})
	})

	Describe("provisioning decision input", func() {
		DescribeTable("reuses persisted decisions after provider errors and ignores template parameters",
			func(decision bool, templateParameters string) {
				bmi.GenerateName = "secureboot-provider-error-"
				bmi.UID = ""
				bmi.Spec.TemplateID = "image_provision"
				bmi.Spec.TemplateParameters = templateParameters
				Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
				DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })

				persisted := &v1alpha1.BareMetalInstance{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
				persisted.Status.SecureBootRequested = ptr.To(decision)
				Expect(k8sClient.Status().Update(ctx, persisted)).To(Succeed())
				bmi = persisted

				var received []any
				mockProvProvider.triggerProvisionFunc = func(triggerCtx context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					received = append(received, provisioning.AAPExtraVarsFromContext(triggerCtx)["secure_boot_requested"])
					return nil, errors.New("provider failed")
				}

				for range 2 {
					_, err := reconciler.reconcileProvisioning(ctx, bmi)
					Expect(err).To(MatchError(ContainSubstring("provider failed")))
				}
				Expect(received).To(Equal([]any{decision, decision}))
				Expect(bmi.Status.SecureBootRequested).To(HaveValue(Equal(decision)))
			},
			Entry("true instead of a false template parameter", true, `{"secure_boot_requested":false}`),
			Entry("false instead of a true template parameter", false, `{"secure_boot_requested":true}`),
		)

		It("supplies false for legacy absence without persisting it", func() {
			bmi.GenerateName = "secureboot-legacy-provider-input-"
			bmi.UID = ""
			bmi.Spec.TemplateID = "image_provision"
			Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
			DeferCleanup(func() { cleanupBMIInNS(namespace, bmi.Name) })
			persisted := &v1alpha1.BareMetalInstance{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), persisted)).To(Succeed())
			bmi = persisted

			var received any
			mockProvProvider.triggerProvisionFunc = func(triggerCtx context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
				received = provisioning.AAPExtraVarsFromContext(triggerCtx)["secure_boot_requested"]
				return nil, errors.New("provider failed")
			}

			_, err := reconciler.reconcileProvisioning(ctx, bmi)
			Expect(err).To(MatchError(ContainSubstring("provider failed")))
			Expect(received).To(BeFalse())
			Expect(bmi.Status.SecureBootRequested).To(BeNil())
		})
	})
})
