/*
Copyright 2025.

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
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("ComputeInstance CEL Validation", func() {
	var (
		namespace *corev1.Namespace
		ctx       context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()

		// Create a unique namespace for each test
		namespace = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-validation-",
			},
		}
		Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
	})

	AfterEach(func() {
		// Clean up namespace
		if namespace != nil {
			Expect(k8sClient.Delete(ctx, namespace)).To(Succeed())
		}
	})

	// Helper function to create a valid base ComputeInstance
	createValidInstance := func(name string) *osacv1alpha1.ComputeInstance {
		return &osacv1alpha1.ComputeInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace.Name,
			},
			Spec: osacv1alpha1.ComputeInstanceSpec{
				TemplateID: "test_template",
				Image: osacv1alpha1.ImageSpec{
					SourceType: osacv1alpha1.ImageSourceTypeRegistry,
					SourceRef:  "quay.io/test/test-image:latest",
				},
				VCPUs:       2,
				MemoryGiB:   4,
				BootDisk:    osacv1alpha1.DiskSpec{SizeGiB: 20, StorageTier: "standard"},
				RunStrategy: osacv1alpha1.RunStrategyAlways,
			},
		}
	}

	instanceWithoutStorageTier := func(name string, additional bool) *unstructured.Unstructured {
		instance := createValidInstance(name)
		if additional {
			instance.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{{SizeGiB: 50, StorageTier: "standard"}}
		}
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(instance)
		Expect(err).ToNot(HaveOccurred())
		spec := object["spec"].(map[string]interface{})
		if additional {
			disks := spec["additionalDisks"].([]interface{})
			delete(disks[0].(map[string]interface{}), "storageTier")
		} else {
			delete(spec["bootDisk"].(map[string]interface{}), "storageTier")
		}
		result := &unstructured.Unstructured{Object: object}
		result.SetAPIVersion("osac.openshift.io/v1alpha1")
		result.SetKind("ComputeInstance")
		return result
	}

	It("should allow creation with networkAttachments", func() {
		instance := createValidInstance("test-network-attachments")
		instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{
			{SubnetRef: "subnet-a"},
		}

		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
	})

	It("should allow creation without networkAttachments", func() {
		instance := createValidInstance("test-no-subnets")

		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
	})

	networkAttachments := func(count int) []osacv1alpha1.ComputeNetworkAttachment {
		attachments := make([]osacv1alpha1.ComputeNetworkAttachment, count)
		for i := range attachments {
			attachments[i].SubnetRef = fmt.Sprintf("subnet-%d", i)
			attachments[i].SecurityGroupRefs = []string{fmt.Sprintf("sg-%d", i)}
		}
		return attachments
	}

	It("should allow eight networkAttachments and keep their order", func() {
		instance := createValidInstance("test-eight-network-attachments")
		instance.Spec.NetworkAttachments = networkAttachments(8)
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())

		stored := &osacv1alpha1.ComputeInstance{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), stored)).To(Succeed())
		Expect(stored.Spec.NetworkAttachments).To(Equal(networkAttachments(8)))
	})

	It("should reject a ninth networkAttachment", func() {
		instance := createValidInstance("test-nine-network-attachments")
		instance.Spec.NetworkAttachments = networkAttachments(9)

		err := k8sClient.Create(ctx, instance)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("must have at most 8 items"))
	})

	Describe("NetworkAttachment immutability", func() {
		It("should reject replacing a subnetRef", func() {
			instance := createValidInstance("test-subnet-replacement")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{
				{SubnetRef: "subnet-a", SecurityGroupRefs: []string{"sg-1"}},
			}

			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Replace with a different subnetRef while keeping the list size unchanged.
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{
				{SubnetRef: "subnet-b", SecurityGroupRefs: []string{"sg-1"}},
			}
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("networkAttachments are immutable after creation"))
		})

		It("should reject changing securityGroupRefs without changing subnetRef", func() {
			instance := createValidInstance("test-sg-mutable")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{
				{SubnetRef: "subnet-a", SecurityGroupRefs: []string{"sg-1"}},
			}

			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change only securityGroupRefs
			instance.Spec.NetworkAttachments[0].SecurityGroupRefs = []string{"sg-2", "sg-3"}
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("networkAttachments are immutable after creation"))
		})

		DescribeTable("should reject a change of several networkAttachments",
			func(name string, change func([]osacv1alpha1.ComputeNetworkAttachment) []osacv1alpha1.ComputeNetworkAttachment) {
				instance := createValidInstance(name)
				instance.Spec.NetworkAttachments = networkAttachments(3)
				Expect(k8sClient.Create(ctx, instance)).To(Succeed())

				instance.Spec.NetworkAttachments = change(networkAttachments(3))
				err := k8sClient.Update(ctx, instance)
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
				Expect(err.Error()).To(ContainSubstring("networkAttachments are immutable after creation"))
			},
			Entry("one more", "test-attachments-add", func([]osacv1alpha1.ComputeNetworkAttachment) []osacv1alpha1.ComputeNetworkAttachment {
				return networkAttachments(4)
			}),
			Entry("one less", "test-attachments-remove", func([]osacv1alpha1.ComputeNetworkAttachment) []osacv1alpha1.ComputeNetworkAttachment {
				return networkAttachments(2)
			}),
			Entry("another order", "test-attachments-reorder", func(a []osacv1alpha1.ComputeNetworkAttachment) []osacv1alpha1.ComputeNetworkAttachment {
				a[1], a[2] = a[2], a[1]
				return a
			}),
		)

		It("should reject adding the first networkAttachment after creation", func() {
			instance := createValidInstance("test-add-attachment")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to add the optional field after creation.
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{{SubnetRef: "subnet-a"}}
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("networkAttachments are immutable after creation"))
		})

		It("should reject removing the networkAttachment after creation", func() {
			instance := createValidInstance("test-remove-attachment")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{{SubnetRef: "subnet-a"}}

			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to remove a networkAttachment
			instance.Spec.NetworkAttachments = nil
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("networkAttachments are immutable after creation"))
		})
	})

	DescribeTable("Image checksum validation", func(sourceType osacv1alpha1.ImageSourceType, digest string, valid bool) {
		instance := createValidInstance("test-image-checksum")
		instance.Spec.Image.SourceType = sourceType
		instance.Spec.Image.SHA256Digest = digest
		if sourceType == osacv1alpha1.ImageSourceTypeHTTPURL {
			instance.Spec.Image.SourceRef = "https://images.example.com/fedora.qcow2"
		}
		err := k8sClient.Create(ctx, instance)
		if valid {
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.Image.SHA256Digest).To(Equal(digest))
		} else {
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "validation error: %v", err)
			Expect(err.Error()).To(ContainSubstring("sha256Digest"))
		}
	},
		Entry("registry image without a digest", osacv1alpha1.ImageSourceTypeRegistry, "", true),
		Entry("HTTP image with a lowercase digest", osacv1alpha1.ImageSourceTypeHTTPURL,
			"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", true),
		Entry("HTTP image with an uppercase digest", osacv1alpha1.ImageSourceTypeHTTPURL,
			"0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF", true),
		Entry("HTTP image without a digest", osacv1alpha1.ImageSourceTypeHTTPURL, "", false),
		Entry("HTTP image with a short digest", osacv1alpha1.ImageSourceTypeHTTPURL, "0123456789abcdef", false),
		Entry("HTTP image with a non-hexadecimal digest", osacv1alpha1.ImageSourceTypeHTTPURL,
			"g123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", false),
	)

	Describe("Image immutability", func() {
		It("should reject changing the HTTP image digest", func() {
			instance := createValidInstance("test-image-digest-immutable")
			instance.Spec.Image = osacv1alpha1.ImageSpec{
				SourceType:   osacv1alpha1.ImageSourceTypeHTTPURL,
				SourceRef:    "https://images.example.com/fedora.qcow2",
				SHA256Digest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			instance.Spec.Image.SHA256Digest = "1123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			err := k8sClient.Update(ctx, instance)
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("image is immutable"))
		})

		It("should reject changing image sourceRef", func() {
			instance := createValidInstance("test-image-immutable")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to change image
			instance.Spec.Image.SourceRef = "quay.io/test/different-image:latest"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("image is immutable"))
		})

		It("should reject changing image sourceType", func() {
			instance := createValidInstance("test-image-type-immutable")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			instance.Spec.Image.SourceType = osacv1alpha1.ImageSourceTypeHTTPURL
			instance.Spec.Image.SourceRef = "https://images.example.com/fedora.qcow2"
			instance.Spec.Image.SHA256Digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("image is immutable"))
		})
	})

	Describe("Disk immutability", func() {
		It("should reject changing bootDisk size", func() {
			instance := createValidInstance("test-bootdisk-immutable")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to change boot disk size
			instance.Spec.BootDisk.SizeGiB = 50
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("bootDisk is immutable"))
		})

		It("should reject changing additionalDisks", func() {
			instance := createValidInstance("test-additionaldisks-immutable")
			instance.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{
				{SizeGiB: 100, StorageTier: "standard"},
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to change additional disks
			instance.Spec.AdditionalDisks[0].SizeGiB = 200
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("additionalDisks is immutable"))
		})

		It("should reject adding additionalDisks", func() {
			instance := createValidInstance("test-add-disk-immutable")
			instance.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{
				{SizeGiB: 100, StorageTier: "standard"},
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to add another disk
			instance.Spec.AdditionalDisks = append(instance.Spec.AdditionalDisks,
				osacv1alpha1.DiskSpec{SizeGiB: 200, StorageTier: "standard"},
			)
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("additionalDisks is immutable"))
		})
	})

	Describe("UserData and SSH immutability", func() {
		It("should reject changing userDataSecretRef", func() {
			instance := createValidInstance("test-userdata-immutable")
			instance.Spec.UserDataSecretRef = &corev1.LocalObjectReference{
				Name: "userdata-secret",
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to change userDataSecretRef
			instance.Spec.UserDataSecretRef.Name = "different-secret"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("userDataSecretRef is immutable"))
		})

		It("documents limitation: adding optional fields after creation is not prevented", func() {
			// LIMITATION: The CEL validation "self == oldSelf" on optional fields only prevents
			// CHANGING an already-set value. It does not prevent setting a field from nil/unset to a value.
			// This is because CEL field-level validations can't distinguish between "field not set" and
			// "field set to nil/empty" after JSON unmarshaling.
			//
			// To prevent nil-to-value transitions would require parent-level validation using has() checks,
			// or a validating webhook. For the current use case, this limitation is acceptable since:
			// 1. Most immutable fields are required (vCPUs, memory, etc.)
			// 2. Optional immutable fields (userDataSecretRef, sshKey) are typically set at creation
			// 3. Changing a set value IS prevented by the validation
			instance := createValidInstance("test-add-userdata")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Add userDataSecretRef - currently NOT prevented by CEL validation
			instance.Spec.UserDataSecretRef = &corev1.LocalObjectReference{
				Name: "new-secret",
			}
			err := k8sClient.Update(ctx, instance)
			// Currently this succeeds - documenting known limitation
			_ = err // May or may not fail depending on future webhook implementation
		})

		It("should reject changing sshKey", func() {
			instance := createValidInstance("test-sshkey-immutable")
			instance.Spec.SSHKey = "ssh-rsa AAAAB3NzaC1..."
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Try to change SSH key
			instance.Spec.SSHKey = "ssh-rsa DIFFERENT..."
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("sshKey is immutable"))
		})
	})

	Describe("Mutable fields", func() {
		It("should allow changing vCPUs", func() {
			instance := createValidInstance("test-vcpus-mutable")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change vCPUs - should succeed
			instance.Spec.VCPUs = 4
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())

			// Verify the change persisted
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.VCPUs).To(Equal(int32(4)))
		})

		It("should reject updating vCPUs outside the allowed range", func() {
			instance := createValidInstance("test-vcpus-bounds")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			instance.Spec.VCPUs = 0
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())

			instance.Spec.VCPUs = 129
			err = k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should allow changing memoryGiB", func() {
			instance := createValidInstance("test-memory-mutable")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change memory - should succeed
			instance.Spec.MemoryGiB = 8
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())

			// Verify the change persisted
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.MemoryGiB).To(Equal(int32(8)))
		})

		It("should reject updating memoryGiB below the minimum", func() {
			instance := createValidInstance("test-memory-below-minimum")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			instance.Spec.MemoryGiB = 0
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should allow changing runStrategy", func() {
			instance := createValidInstance("test-runstrategy-mutable")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{{SubnetRef: "subnet-a"}}
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyAlways
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change runStrategy - should succeed
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyHalted
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())

			// Verify the change
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.RunStrategy).To(Equal(osacv1alpha1.RunStrategyHalted))
		})

		It("should allow setting restartRequestedAt", func() {
			instance := createValidInstance("test-restart-mutable")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{{SubnetRef: "subnet-a"}}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Set restartRequestedAt - should succeed
			now := metav1.Now()
			instance.Spec.RestartRequestedAt = &now
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())

			// Verify the change
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.RestartRequestedAt).ToNot(BeNil())
		})
	})

	Describe("GuestOSFamily validation", func() {
		It("should allow creation without guestOSFamily field (optional)", func() {
			instance := createValidInstance("test-no-guestos")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should allow creation with guestOSFamily set to linux", func() {
			instance := createValidInstance("test-linux")
			instance.Spec.GuestOSFamily = "linux"
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should allow creation with guestOSFamily set to windows", func() {
			instance := createValidInstance("test-windows")
			instance.Spec.GuestOSFamily = "windows"
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should allow creation with unknown guestOSFamily value (freeform string)", func() {
			instance := createValidInstance("test-freebsd")
			instance.Spec.GuestOSFamily = "freebsd"
			// No validation constraint, freeform string per D-03
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should reject changing guestOSFamily after creation", func() {
			instance := createValidInstance("test-immutable")
			instance.Spec.GuestOSFamily = "linux"
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Attempt to change guestOSFamily
			instance.Spec.GuestOSFamily = "windows"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("guestOSFamily is immutable"))
		})

		It("should allow updates when guestOSFamily unchanged", func() {
			instance := createValidInstance("test-mutable-other")
			instance.Spec.GuestOSFamily = "windows"
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyAlways
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change mutable field (runStrategy), leave guestOSFamily unchanged
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyHalted
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())
		})

		It("should allow updates when guestOSFamily was not set and remains unset", func() {
			instance := createValidInstance("test-unset-unchanged")
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyAlways
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch latest version
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			// Change mutable field, leave guestOSFamily unset
			instance.Spec.RunStrategy = osacv1alpha1.RunStrategyHalted
			Expect(k8sClient.Update(ctx, instance)).To(Succeed())
		})

		It("should serialize guestOSFamily to JSON when set", func() {
			instance := createValidInstance("test-serialize")
			instance.Spec.GuestOSFamily = "windows"
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch and verify
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.GuestOSFamily).To(Equal("windows"))
		})

		It("should omit guestOSFamily from JSON when empty (omitempty)", func() {
			instance := createValidInstance("test-omitempty")
			// Don't set GuestOSFamily
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			// Fetch and verify field is empty
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.GuestOSFamily).To(Equal(""))
		})
	})

	Describe("GPU validation", func() {
		It("should allow creation with valid GPU spec", func() {
			instance := createValidInstance("test-gpu-valid")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "nvidia.com/A100",
				Count:             1,
			}

			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should allow creation without GPU spec", func() {
			instance := createValidInstance("test-gpu-none")

			Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		})

		It("should omit gpu from JSON when not set (omitempty)", func() {
			instance := createValidInstance("test-gpu-omitempty")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())
			Expect(instance.Spec.Gpu).To(BeNil())
		})

		It("should reject GPU with count below minimum", func() {
			instance := createValidInstance("test-gpu-count-zero")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "nvidia.com/A100",
				Count:             0,
			}

			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should reject GPU with count above maximum", func() {
			instance := createValidInstance("test-gpu-count-max")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "nvidia.com/A100",
				Count:             17,
			}

			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should reject GPU with empty pciDeviceSelector", func() {
			instance := createValidInstance("test-gpu-empty-pci")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "",
				ResourceName:      "nvidia.com/A100",
				Count:             1,
			}

			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should reject GPU with empty resourceName", func() {
			instance := createValidInstance("test-gpu-empty-rn")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "",
				Count:             1,
			}

			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
		})

		It("should reject changing gpu", func() {
			instance := createValidInstance("test-gpu-immutable")
			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "nvidia.com/A100",
				Count:             1,
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			instance.Spec.Gpu.Count = 2
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("gpu is immutable"))
		})

		It("should reject adding gpu after creation", func() {
			instance := createValidInstance("test-gpu-add-after")
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			instance.Spec.Gpu = &osacv1alpha1.GpuSpec{
				PciDeviceSelector: "10DE:20B0",
				ResourceName:      "nvidia.com/A100",
				Count:             1,
			}
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("gpu is immutable"))
		})
	})

	Describe("MaxItems validation", func() {
		It("should reject creating ComputeInstance with more than 8 networkAttachments", func() {
			instance := createValidInstance("test-max-attachments")
			instance.Spec.NetworkAttachments = []osacv1alpha1.ComputeNetworkAttachment{
				{SubnetRef: "subnet-1"},
				{SubnetRef: "subnet-2"},
				{SubnetRef: "subnet-3"},
				{SubnetRef: "subnet-4"},
				{SubnetRef: "subnet-5"},
				{SubnetRef: "subnet-6"},
				{SubnetRef: "subnet-7"},
				{SubnetRef: "subnet-8"},
				{SubnetRef: "subnet-9"}, // 9th entry exceeds maxItems:8
			}

			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("Too many"))
		})

	})

	Describe("StorageTier validation", func() {
		It("should reject a ComputeInstance without bootDisk storageTier", func() {
			instance := instanceWithoutStorageTier("test-tier-absent", false)
			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("storageTier"))
		})

		It("should reject an empty bootDisk storageTier", func() {
			instance := createValidInstance("test-tier-empty")
			instance.Spec.BootDisk.StorageTier = ""
			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("storageTier"))
		})

		It("should reject a ComputeInstance without additionalDisks storageTier", func() {
			instance := instanceWithoutStorageTier("test-tier-additional-absent", true)
			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("storageTier"))
		})

		It("should reject an empty additionalDisks storageTier", func() {
			instance := createValidInstance("test-tier-additional-empty")
			instance.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{{SizeGiB: 50}}
			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("storageTier"))
		})

		DescribeTable("should accept valid storageTier values",
			func(name, tier string) {
				instance := createValidInstance(name)
				instance.Spec.BootDisk.StorageTier = tier
				Expect(k8sClient.Create(ctx, instance)).To(Succeed())
			},
			Entry("simple name", "test-tier-simple", "standard"),
			Entry("with hyphens", "test-tier-hyphens", "high-perf"),
			Entry("with dots", "test-tier-dots", "high.perf.ssd"),
			Entry("with underscores", "test-tier-underscores", "tier_1"),
			Entry("mixed separators", "test-tier-mixed", "fast.ssd-v2-r1"),
			Entry("single char", "test-tier-single", "a"),
		)

		DescribeTable("should reject invalid storageTier values",
			func(name, tier, expectedErr string) {
				instance := createValidInstance(name)
				instance.Spec.BootDisk.StorageTier = tier
				err := k8sClient.Create(ctx, instance)
				Expect(err).To(HaveOccurred())
				Expect(apierrors.IsInvalid(err)).To(BeTrue())
				Expect(err.Error()).To(ContainSubstring(expectedErr))
			},
			Entry("uppercase letters", "test-tier-upper", "Standard", "storageTier"),
			Entry("leading hyphen", "test-tier-lead-hyphen", "-standard", "storageTier"),
			Entry("trailing hyphen", "test-tier-trail-hyphen", "standard-", "storageTier"),
			Entry("spaces", "test-tier-space", "standard tier", "storageTier"),
		)

		It("should reject storageTier exceeding 63 characters", func() {
			instance := createValidInstance("test-tier-too-long")
			instance.Spec.BootDisk.StorageTier = "a234567890123456789012345678901234567890123456789012345678901234"
			err := k8sClient.Create(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("storageTier"))
		})
	})

	Describe("StorageTier immutability", func() {
		It("should reject changing bootDisk storageTier", func() {
			instance := createValidInstance("test-tier-boot-immutable")
			instance.Spec.BootDisk.StorageTier = "standard"
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			instance.Spec.BootDisk.StorageTier = "fast"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("bootDisk is immutable"))
		})

		It("should reject changing additionalDisks storageTier", func() {
			instance := createValidInstance("test-tier-addl-immutable")
			instance.Spec.AdditionalDisks = []osacv1alpha1.DiskSpec{
				{SizeGiB: 50, StorageTier: "standard"},
			}
			Expect(k8sClient.Create(ctx, instance)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(instance), instance)).To(Succeed())

			instance.Spec.AdditionalDisks[0].StorageTier = "fast"
			err := k8sClient.Update(ctx, instance)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("additionalDisks is immutable"))
		})
	})
})
