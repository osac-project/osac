/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package computeinstance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const testSSHPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

var _ = Describe("buildSpec", func() {
	Describe("RestartRequestedAt field", func() {
		It("Includes restartRequestedAt in spec map when present", func() {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			requestedAt := time.Date(2026, 1, 28, 13, 27, 0, 0, time.UTC)
			cpuCores, err := anypb.New(wrapperspb.String("2"))
			Expect(err).ToNot(HaveOccurred())
			memory, err := anypb.New(wrapperspb.String("4Gi"))
			Expect(err).ToNot(HaveOccurred())
			template := "osac.templates.ocp_virt_vm"

			// Set up fake client with subnet CR
			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
					}.Build(),
				}.Build(), nil)

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-instance-123",
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
						TemplateParameters: map[string]*anypb.Any{
							"cpu_cores": cpuCores,
							"memory":    memory,
						},
						RestartRequestedAt: timestamppb.New(requestedAt),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			// Call the actual buildSpec function
			spec, err := task.buildSpec(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Verify restartRequestedAt was added with correct format
			Expect(spec.RestartRequestedAt).ToNot(BeNil())
			Expect(spec.RestartRequestedAt.Time).To(Equal(requestedAt))

			// Verify other required fields are present
			Expect(spec.TemplateID).To(Equal(template))
			Expect(spec.TemplateParameters).ToNot(BeEmpty())
		})

		It("Includes explicit fields in spec map when present", func() {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			template := "osac.templates.ocp_virt_vm"

			// Set up fake client with subnet CR
			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Id: "standard-4-8",
						Spec: privatev1.InstanceTypeSpec_builder{
							Vcpus:     4,
							MemoryGib: 8,
						}.Build(),
					}.Build(),
				}.Build(), nil)

			mockDiskImagesClient := NewMockDiskImagesClient(ctrl)
			mockDiskImagesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.DiskImagesGetResponse_builder{
					Object: privatev1.DiskImage_builder{
						Id: "test-disk-image",
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:    privatev1.SourceType_SOURCE_TYPE_REGISTRY,
							SourceRef:     "quay.io/osac/rhel9:latest",
							GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
						}.Build(),
					}.Build(),
				}.Build(), nil)

			mockSecretsClient := NewMockSecretsClient(ctrl)
			mockSecretsClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.SecretsGetResponse_builder{
					Object: privatev1.Secret_builder{
						Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
						Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
					}.Build(),
				}.Build(), nil)

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
					diskImagesClient:    mockDiskImagesClient,
					secretsClient:       mockSecretsClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-explicit-fields",
					Spec: privatev1.ComputeInstanceSpec_builder{
						UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build(),
						Template:       &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType:   &privatev1.InstanceTypeReference{Name: "standard-4-8"},
						RunStrategy:    privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
						SshKey:         privatev1.SecretReference_builder{Id: "test-ssh-key", Name: "login"}.Build(),
						DiskImage:      &privatev1.DiskImageReference{Id: "test-disk-image"},
						BootDisk: privatev1.ComputeInstanceDisk_builder{
							SizeGib:     proto.Int32(20),
							StorageTier: privatev1.StorageTierReference_builder{Name: "fast"}.Build(),
						}.Build(),
						AdditionalDisks: privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
							privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(100),
								StorageTier: privatev1.StorageTierReference_builder{Name: "standard"}.Build(),
							}.Build(),
							privatev1.ComputeInstanceDisk_builder{
								SizeGib:     proto.Int32(50),
								StorageTier: privatev1.StorageTierReference_builder{Name: "archive"}.Build(),
							}.Build(),
						}}.Build(),
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			spec, err := task.buildSpec(ctx)
			Expect(err).ToNot(HaveOccurred())

			Expect(spec.VCPUs).To(Equal(int32(4)))
			Expect(spec.MemoryGiB).To(Equal(int32(8)))
			Expect(spec.RunStrategy).To(Equal(osacv1alpha1.RunStrategyType("Always")))
			Expect(spec.SSHKey).To(Equal(testSSHPublicKey))

			Expect(spec.Image.SourceType).To(Equal(osacv1alpha1.ImageSourceTypeRegistry))
			Expect(spec.Image.SourceRef).To(Equal("quay.io/osac/rhel9:latest"))
			Expect(spec.GuestOSFamily).To(Equal("linux"))

			Expect(spec.BootDisk.SizeGiB).To(Equal(int32(20)))
			Expect(spec.BootDisk.StorageTier).To(Equal("fast"))

			Expect(spec.AdditionalDisks).To(HaveLen(2))
			Expect(spec.AdditionalDisks[0].SizeGiB).To(Equal(int32(100)))
			Expect(spec.AdditionalDisks[0].StorageTier).To(Equal("standard"))
			Expect(spec.AdditionalDisks[1].SizeGiB).To(Equal(int32(50)))
			Expect(spec.AdditionalDisks[1].StorageTier).To(Equal("archive"))

			Expect(spec.UserDataSecretRef).ToNot(BeNil())
			Expect(spec.UserDataSecretRef.Name).To(Equal("test-explicit-fields-user-data"))
		})

		DescribeTable("Projects the resolved DiskImage to the CRD spec", func(sourceType privatev1.SourceType, sourceRef string,
			guestOS privatev1.GuestOSFamily, wantSourceType, wantGuestOS string, digest *string,
		) {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			template := "osac.templates.ocp_virt_vm"

			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Spec: privatev1.InstanceTypeSpec_builder{
							Vcpus:     4,
							MemoryGib: 8,
						}.Build(),
					}.Build(),
				}.Build(), nil)

			mockDiskImagesClient := NewMockDiskImagesClient(ctrl)
			mockDiskImagesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.DiskImagesGetResponse_builder{
					Object: privatev1.DiskImage_builder{
						Id: "resolved-image",
						Spec: privatev1.DiskImageSpec_builder{
							SourceType:    sourceType,
							SourceRef:     sourceRef,
							GuestOsFamily: guestOS,
							Sha256Digest:  digest,
						}.Build(),
					}.Build(),
				}.Build(), nil)

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
					diskImagesClient:    mockDiskImagesClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-guest-image",
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType: &privatev1.InstanceTypeReference{Name: "standard-4-8"},
						DiskImage:    &privatev1.DiskImageReference{Id: "resolved-image"},
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			spec, err := task.buildSpec(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(spec.GuestOSFamily).To(Equal(wantGuestOS))
			Expect(string(spec.Image.SourceType)).To(Equal(wantSourceType))
			Expect(spec.Image.SourceRef).To(Equal(sourceRef))
			if digest == nil {
				Expect(spec.Image.SHA256Digest).To(BeEmpty())
			} else {
				Expect(spec.Image.SHA256Digest).To(Equal(*digest))
			}
		},
			Entry("registry Windows image", privatev1.SourceType_SOURCE_TYPE_REGISTRY, "quay.io/osac/win2022:latest",
				privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS, "registry", "windows", (*string)(nil)),
			Entry("HTTPS Linux image", privatev1.SourceType_SOURCE_TYPE_HTTP_URL, "https://images.example.com/fedora.qcow2",
				privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX, "http-url", "linux",
				new("0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF")),
		)

		It("Returns error when DiskImage Get fails", func() {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			template := "osac.templates.ocp_virt_vm"

			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
					}.Build(),
				}.Build(), nil)

			mockDiskImagesClient := NewMockDiskImagesClient(ctrl)
			mockDiskImagesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(nil, errors.New("not found"))

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
					diskImagesClient:    mockDiskImagesClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-disk-image-error",
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
						DiskImage:    &privatev1.DiskImageReference{Id: "missing-image"},
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			_, err := task.buildSpec(ctx)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to resolve disk image 'missing-image'"))
			Expect(err.Error()).To(ContainSubstring("not found"))
		})

		It("Excludes explicit fields from spec map when not set", func() {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			template := "osac.templates.ocp_virt_vm"

			// Set up fake client with subnet CR
			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
					}.Build(),
				}.Build(), nil)

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-no-explicit-fields",
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			spec, err := task.buildSpec(ctx)
			Expect(err).ToNot(HaveOccurred())

			Expect(spec.VCPUs).To(BeZero())
			Expect(spec.MemoryGiB).To(BeZero())
			Expect(spec.RunStrategy).To(BeEmpty())
			Expect(spec.SSHKey).To(BeEmpty())
			Expect(spec.Image).To(Equal(osacv1alpha1.ImageSpec{}))
			Expect(spec.BootDisk).To(Equal(osacv1alpha1.DiskSpec{}))
			Expect(spec.AdditionalDisks).To(BeEmpty())
			Expect(spec.UserDataSecretRef).To(BeNil())
		})

		It("Excludes restartRequestedAt from spec map when not set", func() {
			ctx := context.Background()
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			cpuCores, err := anypb.New(wrapperspb.String("1"))
			Expect(err).ToNot(HaveOccurred())
			memory, err := anypb.New(wrapperspb.String("2Gi"))
			Expect(err).ToNot(HaveOccurred())
			template := "osac.templates.ocp_virt_vm"

			// Set up fake client with subnet CR
			hubNamespace := "test-hub"
			subnetID := "test-subnet"
			subnetCR := &osacv1alpha1.Subnet{
				Namespace: hubNamespace,
				Name:      "test-sn",
				Labels:    map[string]string{labels.SubnetUuid: subnetID},
			}
			scheme := runtime.NewScheme()
			Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(subnetCR).
				Build()

			mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
			mockInstanceTypesClient.EXPECT().
				Get(gomock.Any(), gomock.Any()).
				Return(privatev1.InstanceTypesGetResponse_builder{
					Object: privatev1.InstanceType_builder{
						Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
					}.Build(),
				}.Build(), nil)

			task := &task{
				r: &function{
					logger:              logger,
					instanceTypesClient: mockInstanceTypesClient,
				},
				computeInstance: privatev1.ComputeInstance_builder{
					Id: "test-instance-456",
					Spec: privatev1.ComputeInstanceSpec_builder{
						Template:     &privatev1.ComputeInstanceTemplateReference{Name: template},
						InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
						TemplateParameters: map[string]*anypb.Any{
							"cpu_cores": cpuCores,
							"memory":    memory,
						},
						NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
							privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
						},
						// No RestartRequestedAt set
					}.Build(),
				}.Build(),
				hubNamespace: hubNamespace,
				hubClient:    fakeClient,
			}

			// Call the actual buildSpec function
			spec, err := task.buildSpec(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Verify restartRequestedAt was NOT added
			Expect(spec.RestartRequestedAt).To(BeNil())

			// Verify other required fields are present
			Expect(spec.TemplateID).To(Equal(template))
			Expect(spec.TemplateParameters).ToNot(BeEmpty())
		})
	})
})

var _ = Describe("registered SSH key resolution", func() {
	const publicKey = testSSHPublicKey

	newTaskWithResponse := func(ctrl *gomock.Controller, response *privatev1.SecretsGetResponse, getErr error) *task {
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{}.Build(),
			}.Build(), nil)
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(response, getErr)
		return &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: instanceTypesClient,
				secretsClient:       secretsClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-id"}.Build(),
					SshKey:       privatev1.SecretReference_builder{Id: "key-id", Name: "login"}.Build(),
				}.Build(),
			}.Build(),
		}
	}
	newTask := func(ctrl *gomock.Controller, secret *privatev1.Secret, getErr error) *task {
		return newTaskWithResponse(ctrl, privatev1.SecretsGetResponse_builder{Object: secret}.Build(), getErr)
	}

	It("hands the registered public key to the operator spec", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		t := newTask(ctrl, privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(publicKey)},
		}.Build(), nil)

		var spec osacv1alpha1.ComputeInstanceSpec
		Expect(t.addExplicitFields(context.Background(), &spec)).To(Succeed())
		Expect(spec.SSHKey).To(Equal(publicKey))
	})

	It("uses the consuming tenant when resolving a protected SSH key", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{}.Build(),
			}.Build(), nil)
		secretsClient := NewMockSecretsClient(ctrl)
		listCall := secretsClient.EXPECT().List(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
				Expect(request.GetFilter()).To(Equal(`this.metadata.tenant == "tenant-a" && this.metadata.project == "system" && this.metadata.name == "login"`))
				return &privatev1.SecretsListResponse{
					Size: 1, Total: 1,
					Items: []*privatev1.Secret{privatev1.Secret_builder{
						Id:       "secret-id",
						Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-a", Project: "system"}.Build(),
					}.Build()},
				}, nil
			})
		getCall := secretsClient.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id: "secret-id", Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-a", Project: "system"}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(publicKey)},
			}.Build()}.Build(), nil)
		gomock.InOrder(listCall, getCall)

		task := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: instanceTypesClient,
				secretsClient:       secretsClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-id"}.Build(),
					SshKey:       privatev1.SecretReference_builder{Name: "login", Project: "system"}.Build(),
				}.Build(),
			}.Build(),
		}

		var spec osacv1alpha1.ComputeInstanceSpec
		Expect(task.addExplicitFields(context.Background(), &spec)).To(Succeed())
		Expect(spec.SSHKey).To(Equal(publicKey))
	})

	It("keeps a running VM healthy when its registered Secret is gone", func() {
		const (
			instanceID   = "running-vm-with-deleted-key"
			hubID        = "ssh-key-hub"
			hubNamespace = "ssh-key-hub-ns"
		)
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		existingCR := &osacv1alpha1.ComputeInstance{
			Namespace: hubNamespace,
			Name:      "running-vm",
			Labels: map[string]string{
				labels.ComputeInstanceUuid: instanceID,
			},
			Spec: osacv1alpha1.ComputeInstanceSpec{
				TemplateID:  "osac.templates.ocp_virt_vm",
				VCPUs:       2,
				MemoryGiB:   4,
				RunStrategy: osacv1alpha1.RunStrategyAlways,
				SSHKey:      publicKey,
			},
		}
		hubClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingCR).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil)
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(), nil)
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			AnyTimes().
			Return(nil, status.Error(codes.NotFound, "Secret is gone"))
		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			AnyTimes().
			DoAndReturn(func(_ context.Context, request *privatev1.ComputeInstancesUpdateRequest, _ ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return privatev1.ComputeInstancesUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
			})

		provisionedReason := "Provisioned"
		provisionedMessage := "The instance is running."
		computeInstance := privatev1.ComputeInstance_builder{
			Id: instanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "tenant-a",
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "osac.templates.ocp_virt_vm"}.Build(),
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "small"}.Build(),
				RunStrategy:  privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				SshKey:       privatev1.SecretReference_builder{Id: "deleted-secret", Name: "login"}.Build(),
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				Hub:   hubID,
				Conditions: []*privatev1.ComputeInstanceCondition{
					privatev1.ComputeInstanceCondition_builder{
						Type:    privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
						Status:  privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						Reason:  &provisionedReason,
						Message: &provisionedMessage,
					}.Build(),
				},
			}.Build(),
		}.Build()
		reconciler := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			instanceTypesClient:    instanceTypesClient,
			secretsClient:          secretsClient,
			maskCalculator:         masks.NewCalculator().Build(),
		}

		Expect(reconciler.run(ctx, computeInstance)).To(Succeed())
		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		provisioned := computeInstance.GetStatus().GetConditions()[0]
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(provisioned.GetReason()).To(Equal(provisionedReason))

		stored := &osacv1alpha1.ComputeInstance{}
		Expect(hubClient.Get(ctx, clnt.ObjectKeyFromObject(existingCR), stored)).To(Succeed())
		Expect(stored.Spec.SSHKey).To(Equal(publicKey))
	})

	DescribeTable("returns a failed status write together with the reconciliation failure", func(writeErr error, expectConflict bool) {
		const (
			instanceID   = "new-vm-with-deleted-key-and-conflict"
			hubID        = "conflict-ssh-key-hub"
			hubNamespace = "conflict-ssh-key-hub-ns"
		)
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil)
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(), nil)
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(codes.NotFound, "Secret is gone"))
		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, writeErr)

		computeInstance := privatev1.ComputeInstance_builder{
			Id: instanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "tenant-a",
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "osac.templates.ocp_virt_vm"}.Build(),
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "small"}.Build(),
				RunStrategy:  privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				SshKey:       privatev1.SecretReference_builder{Id: "deleted-secret", Name: "login"}.Build(),
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   hubID,
			}.Build(),
		}.Build()
		reconciler := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			instanceTypesClient:    instanceTypesClient,
			secretsClient:          secretsClient,
			maskCalculator:         masks.NewCalculator().Build(),
		}

		err := reconciler.run(ctx, computeInstance)
		// The write error must be visible so the loop retries a conflict, and only a conflict.
		Expect(err).To(MatchError(ContainSubstring("Secret is gone")))
		Expect(err).To(MatchError(writeErr))
		Expect(controllers.IsConflict(err)).To(Equal(expectConflict))
		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
	},
		Entry("with a conflict", status.Error(codes.Aborted, "object has been modified"), true),
		Entry("with another error", status.Error(codes.Unavailable, "database unavailable"), false),
	)

	newRunner := func(ctrl *gomock.Controller, secretsErr error) (*function, *privatev1.ComputeInstance, *MockComputeInstancesClient) {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), "ssh-key-hub").
			Return(&controllers.HubEntry{Namespace: "ssh-key-hub-ns", Client: hubClient}, nil)
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(), nil)
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, secretsErr)
		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstance := privatev1.ComputeInstance_builder{
			Id: "ci-ssh-key-run-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "tenant-a",
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "osac.templates.ocp_virt_vm"}.Build(),
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "small"}.Build(),
				RunStrategy:  privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
				SshKey:       privatev1.SecretReference_builder{Id: "secret-id", Name: "login"}.Build(),
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   "ssh-key-hub",
			}.Build(),
		}.Build()
		reconciler := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			instanceTypesClient:    instanceTypesClient,
			secretsClient:          secretsClient,
			maskCalculator:         masks.NewCalculator().Build(),
		}
		return reconciler, computeInstance, computeInstancesClient
	}

	It("marks initial reconciliation failed when the registered Secret is gone", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		reconciler, computeInstance, instances := newRunner(ctrl, status.Error(codes.NotFound, "Secret is gone"))
		instances.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request *privatev1.ComputeInstancesUpdateRequest, _ ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return privatev1.ComputeInstancesUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
			})

		err := reconciler.run(context.Background(), computeInstance)
		Expect(err).To(MatchError(ContainSubstring("Secret is gone")))
		Expect(controllers.IsConflict(err)).To(BeFalse())
		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		var provisioned *privatev1.ComputeInstanceCondition
		for _, condition := range computeInstance.GetStatus().GetConditions() {
			if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
				provisioned = condition
				break
			}
		}
		Expect(provisioned).NotTo(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(provisioned.GetReason()).To(Equal("SecretNotFound"))
	})

	It("requeues retryable SSH-key resolution failures without persisting status", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		reconciler, computeInstance, instances := newRunner(ctrl, status.Error(codes.Unavailable, "api unavailable"))
		instances.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		err := reconciler.run(context.Background(), computeInstance)
		Expect(err).To(MatchError(ContainSubstring("api unavailable")))
		// The wrapped error still carries the resolution failure and its reason.
		var secretErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &secretErr)).To(BeTrue())
		Expect(secretErr.Reason).To(Equal(controllers.SSHKeyResolutionReasonSecretUnavailable))
		// OSAC-7245: run() wraps the retryable failure so the shared
		// reconciler schedules a bounded retry instead of waiting for an
		// unrelated event or the periodic sync.
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(controllers.SSHKeyResolutionRetryDelay))
		// The prior status is preserved while the retryable failure is retried.
		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
	})

	DescribeTable("forwards SSH-key lookup failure reasons", func(code codes.Code, reason string) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		t := newTask(ctrl, privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(publicKey)},
		}.Build(), status.Error(code, "lookup failed"))

		err := t.addExplicitFields(context.Background(), &osacv1alpha1.ComputeInstanceSpec{})
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal(reason))
		// The resolver classifies only; run() decides the retry policy. The
		// full code-to-reason matrix lives in the controllers suite.
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	},
		Entry("not found", codes.NotFound, controllers.SSHKeyResolutionReasonSecretNotFound),
		Entry("unavailable", codes.Unavailable, controllers.SSHKeyResolutionReasonSecretUnavailable),
	)

	DescribeTable("classifies invalid SSH key Secrets as permanent", func(secret *privatev1.Secret) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		t := newTask(ctrl, secret, nil)

		err := t.addExplicitFields(context.Background(), &osacv1alpha1.ComputeInstanceSpec{})
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal("SecretInvalid"))
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	},
		Entry("wrong Secret type", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_VALUE,
			Data: map[string][]byte{"public_key": []byte(publicKey)},
		}.Build()),
		Entry("missing public_key", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		}.Build()),
		Entry("invalid public key", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte("not-an-ssh-key")},
		}.Build()),
	)

	It("classifies a missing Secret ID as permanent", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{}.Build(),
			}.Build(), nil)
		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: instanceTypesClient,
				secretsClient:       NewMockSecretsClient(ctrl),
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Spec: privatev1.ComputeInstanceSpec_builder{
					InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-id"}.Build(),
					SshKey:       privatev1.SecretReference_builder{Name: "login"}.Build(),
				}.Build(),
			}.Build(),
		}

		err := t.addExplicitFields(context.Background(), &osacv1alpha1.ComputeInstanceSpec{})
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal("SecretInvalid"))
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	})
})

var _ = Describe("disk registration handoff from the reconciler", func() {
	const hubID = "hub-for-disk-registration"
	const hubNamespace = "disk-registration-hub"

	const (
		waitingForVMReason             = "WaitingForVM"
		registrationPendingReason      = "VolumeRegistrationPending"
		initialConfigurationReason     = "InitialConfiguration"
		concurrentChangeReason         = "ConcurrentChange"
		newerConcurrentChangeReason    = "NewerConcurrentChange"
		concurrentProgressReason       = "ConcurrentProgress"
		retryScheduledReason           = "RetryScheduled"
		reconciliationFailedReason     = "ReconciliationFailed"
		feedbackBeforeReadReason       = "FeedbackBeforeRead"
		feedbackDuringSaveReason       = "FeedbackDuringSave"
		feedbackAfterFailureSaveReason = "FeedbackAfterFailureSave"
	)

	newInstance := func() *privatev1.ComputeInstance {
		instance := diskRegistrationTestInstance()
		instance.GetMetadata().SetVersion(1)
		instance.GetStatus().SetHub(hubID)
		instance.GetSpec().SetInstanceType(&privatev1.InstanceTypeReference{Name: "small"})
		return instance
	}
	provisioned := func(instance *privatev1.ComputeInstance) *privatev1.ComputeInstanceCondition {
		for _, condition := range instance.GetStatus().GetConditions() {
			if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
				return condition
			}
		}
		Fail("PROVISIONED condition is missing")
		return nil
	}

	newHarness := func(
		ctrl *gomock.Controller,
		instance *privatev1.ComputeInstance,
		volumesClient *registrationVolumesClient,
		interceptors interceptor.Funcs,
		objects ...clnt.Object,
	) (*function, *registrationComputeInstancesClient, clnt.Client) {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(objects...).
			WithInterceptorFuncs(interceptors).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace,
			Client:    hubClient,
		}, nil).AnyTimes()
		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().List(gomock.Any(), gomock.Any()).Return(
			&privatev1.HubsListResponse{Items: []*privatev1.Hub{{Id: hubID}}}, nil,
		).AnyTimes()
		instanceTypesClient := NewMockInstanceTypesClient(ctrl)
		instanceTypesClient.EXPECT().Get(gomock.Any(), gomock.Any()).Return(
			privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{Spec: privatev1.InstanceTypeSpec_builder{}.Build()}.Build(),
			}.Build(), nil,
		).AnyTimes()
		computeClient := &registrationComputeInstancesClient{
			object: proto.Clone(instance).(*privatev1.ComputeInstance),
		}
		return &function{
			logger:                 logger,
			hubCache:               hubCache,
			hubsClient:             hubsClient,
			computeInstancesClient: computeClient,
			volumesClient:          volumesClient,
			storageTiersClient:     diskRegistrationTestTiersClient{},
			storageBackendsClient: diskRegistrationTestBackendsClient{
				specs: map[string]*privatev1.StorageBackendSpec{
					"boot-tier-id": {Provider: "lvms"}, "fast-tier-id": {Provider: "lvms"}, "capacity-tier-id": {Provider: "lvms"},
				},
			},
			instanceTypesClient: instanceTypesClient,
			maskCalculator:      masks.NewCalculator().Build(),
		}, computeClient, hubClient
	}

	newWorkloadRegistrationTask := func() (*task, *registrationComputeInstancesClient, *registrationVolumesClient) {
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		computeClient := &registrationComputeInstancesClient{object: proto.Clone(instance).(*privatev1.ComputeInstance)}
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		return &task{
			r: &function{
				computeInstancesClient: computeClient,
				volumesClient:          volumesClient,
				storageTiersClient:     diskRegistrationTestTiersClient{},
				storageBackendsClient: diskRegistrationTestBackendsClient{specs: map[string]*privatev1.StorageBackendSpec{
					"boot-tier-id": {Provider: "lvms"},
				}},
			},
			computeInstance: instance,
		}, computeClient, volumesClient
	}

	installHold := func(client clnt.Client, instance *privatev1.ComputeInstance, now *time.Time) (RegistrationHold, clnt.ObjectKey) {
		data, err := json.Marshal(map[string]any{
			"version": 1, "runID": "controller-test", "tenant": instance.GetMetadata().GetTenant(),
			"project": instance.GetMetadata().GetProject(), "vmName": instance.GetMetadata().GetName(),
			"armedAt": now.Add(-time.Second), "expiresAt": now.Add(time.Minute), "vmID": "", "released": false,
		})
		Expect(err).NotTo(HaveOccurred())
		name, err := TestRegistrationHoldName(string(data))
		Expect(err).NotTo(HaveOccurred())
		object := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: name, UID: "lease-test"},
			Data:       map[string]string{"lease.json": string(data)},
		}
		Expect(client.Create(context.Background(), object)).To(Succeed())
		key := clnt.ObjectKeyFromObject(object)
		hold, err := NewTestRegistrationHold(context.Background(), TestRegistrationHoldOptions{
			Client: client, ConfigMap: key, UID: object.UID, Now: func() time.Time { return *now },
		})
		Expect(err).NotTo(HaveOccurred())
		return hold, key
	}

	DescribeTable("holds initial registration before dispatch and resumes without duplicate Volumes", func(expire bool) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{Object: registrationTestVolume(request, "volume-boot", "system")}.Build(), nil
		}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, key := installHold(hubClient, instance, &now)
		f.registrationHold = hold
		for range 3 {
			current := proto.Clone(stored.object).(*privatev1.ComputeInstance)
			err := f.run(context.Background(), current)
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			var retry interface{ UseExponentialBackoff() bool }
			Expect(errors.As(err, &retry)).To(BeTrue())
			Expect(retry.UseExponentialBackoff()).To(BeFalse())
			Expect(provisioned(stored.object).GetReason()).To(Equal(registrationPendingReason))
			Expect(provisioned(stored.object).GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(stored.object.GetStatus().GetVolumes()).To(BeEmpty())
			Expect(stored.object.GetStatus().GetVolumeRegistration()).To(BeEmpty())
			Expect(volumesClient.createRequests).To(BeEmpty())
			Expect(volumesClient.listRequests).To(BeEmpty())
			workloads := &osacv1alpha1.ComputeInstanceList{}
			Expect(hubClient.List(context.Background(), workloads)).To(Succeed())
			Expect(workloads.Items).To(BeEmpty())
		}
		if expire {
			now = now.Add(time.Minute)
		} else {
			object := &corev1.ConfigMap{}
			Expect(hubClient.Get(context.Background(), key, object)).To(Succeed())
			var document map[string]any
			Expect(json.Unmarshal([]byte(object.Data["lease.json"]), &document)).To(Succeed())
			document["released"] = true
			data, err := json.Marshal(document)
			Expect(err).NotTo(HaveOccurred())
			object.Data["lease.json"] = string(data)
			Expect(hubClient.Update(context.Background(), object)).To(Succeed())
		}
		Expect(f.run(context.Background(), proto.Clone(stored.object).(*privatev1.ComputeInstance))).To(Succeed())
		Expect(provisioned(stored.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(stored.object.GetStatus().GetVolumes()).To(HaveLen(1))
		Expect(stored.object.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal("volume-boot"))
		Expect(f.run(context.Background(), proto.Clone(stored.object).(*privatev1.ComputeInstance))).To(Succeed())
		Expect(volumesClient.createRequests).To(HaveLen(1))
	},
		Entry("explicit release", false),
		Entry("automatic expiry", true),
	)

	It("retries hold control errors without publishing them as provisioning failure", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		volumesClient := &registrationVolumesClient{}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, key := installHold(hubClient, instance, &now)
		object := &corev1.ConfigMap{}
		Expect(hubClient.Get(context.Background(), key, object)).To(Succeed())
		object.Data["lease.json"] = "sensitive-control-error"
		Expect(hubClient.Update(context.Background(), object)).To(Succeed())
		f.registrationHold = hold
		err := f.run(context.Background(), instance)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(stored.object.GetStatus().GetState()).NotTo(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(provisioned(stored.object).GetMessage()).NotTo(ContainSubstring("sensitive-control-error"))
		Expect(volumesClient.createRequests).To(BeEmpty())
	})

	It("writes the held condition for a VM that has no status yet", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.ClearStatus()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, _ := installHold(hubClient, instance, &now)
		f.registrationHold = hold
		// A fresh public record has no status; the versioned held write must
		// create it instead of panicking on a nil status.
		err := f.run(context.Background(), proto.Clone(stored.object).(*privatev1.ComputeInstance))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(provisioned(stored.object).GetReason()).To(Equal(registrationPendingReason))
		Expect(provisioned(stored.object).GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(stored.object.GetStatus().GetVolumes()).To(BeEmpty())
		Expect(stored.object.GetStatus().GetVolumeRegistration()).To(BeEmpty())
		Expect(volumesClient.createRequests).To(BeEmpty())
	})

	DescribeTable("does not hold registration that is outside initial fixture scope", func(attempted bool) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{Object: registrationTestVolume(request, "volume-boot", "system")}.Build(), nil
		}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, key := installHold(hubClient, instance, &now)
		f.registrationHold = hold
		if attempted {
			instance.GetStatus().SetVolumeRegistration([]*privatev1.ComputeInstanceVolumeRegistration{
				privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "boot", State: privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN}.Build(),
			})
		} else {
			instance.GetMetadata().SetName("unrelated-vm")
		}
		stored.object = proto.Clone(instance).(*privatev1.ComputeInstance)
		err := f.run(context.Background(), instance)
		if attempted {
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(volumesClient.createRequests).To(BeEmpty())
			Expect(volumesClient.listRequests).NotTo(BeEmpty())
		} else {
			Expect(err).NotTo(HaveOccurred())
			Expect(volumesClient.createRequests).To(HaveLen(1))
		}
		object := &corev1.ConfigMap{}
		Expect(hubClient.Get(context.Background(), key, object)).To(Succeed())
		var document map[string]any
		Expect(json.Unmarshal([]byte(object.Data["lease.json"]), &document)).To(Succeed())
		Expect(document["vmID"]).To(BeEmpty())
	},
		Entry("unrelated VM", false),
		Entry("uncertain Create recovery", true),
	)

	It("keeps registration progress that lands before the held write", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, _ := installHold(hubClient, instance, &now)
		f.registrationHold = hold
		// Another replica completes registration between this reconcile's
		// stale read and the held condition's fresh read.
		stored.beforeGet = func(int) {
			stored.object.GetStatus().SetVolumes([]*privatev1.ComputeInstanceVolume{
				privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build(),
			})
			replica := task{computeInstance: stored.object}
			replica.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE, waitingForVMReason, "Waiting for VM")
			stored.object.GetMetadata().SetVersion(stored.object.GetMetadata().GetVersion() + 1)
		}
		err := f.run(context.Background(), proto.Clone(stored.object).(*privatev1.ComputeInstance))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		// The concurrent progress survives both the held write and the final save.
		Expect(stored.object.GetStatus().GetVolumes()).To(HaveLen(1))
		Expect(provisioned(stored.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(volumesClient.createRequests).To(BeEmpty())
	})

	It("requeues when progress lands between the held read and its versioned write", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetMetadata().SetName("run-owned-vm")
		now := time.Now().UTC()
		instance.GetMetadata().SetCreationTimestamp(timestamppb.New(now))
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		hold, _ := installHold(hubClient, instance, &now)
		f.registrationHold = hold
		// Progress moves the stored version ahead between the held write's
		// fresh read and its versioned update, so the locked write aborts.
		stored.beforeUpdate = func(call int) {
			if call != 1 {
				return
			}
			replica := task{computeInstance: stored.object}
			replica.updateCondition(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
				privatev1.ConditionStatus_CONDITION_STATUS_FALSE, waitingForVMReason, "Waiting for VM")
			stored.object.GetMetadata().SetVersion(stored.object.GetMetadata().GetVersion() + 1)
		}
		err := f.run(context.Background(), proto.Clone(stored.object).(*privatev1.ComputeInstance))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		// The held write was the first, locked update and was rejected.
		Expect(stored.updateRequests).NotTo(BeEmpty())
		Expect(stored.updateRequests[0].GetLock()).To(BeTrue())
		Expect(stored.updateRequests[0].GetUpdateMask().GetPaths()).To(ContainElement("status.conditions"))
		Expect(provisioned(stored.object).GetReason()).To(Equal(waitingForVMReason))
	})

	Describe("routing disk registration by storage backend", func() {
		ctx := context.Background()
		var (
			instance     *privatev1.ComputeInstance
			volumes      *registrationVolumesClient
			f            *function
			stored       *registrationComputeInstancesClient
			hub          clnt.Client
			backendSpecs map[string]*privatev1.StorageBackendSpec
		)

		BeforeEach(func() {
			instance = newInstance()
			instance.GetMetadata().SetProject("project-1")
			volumes = &registrationVolumesClient{}
			f, stored, hub = newHarness(gomock.NewController(GinkgoT()), instance, volumes, interceptor.Funcs{})
			backendSpecs = map[string]*privatev1.StorageBackendSpec{
				"boot-tier-id":     {Provider: "pure"},
				"fast-tier-id":     {Provider: "pure"},
				"capacity-tier-id": {Provider: "pure"},
			}
			f.storageBackendsClient = diskRegistrationTestBackendsClient{specs: backendSpecs}
		})

		DescribeTable("registers only the directly managed boot disk when using mixed backends", func(provider string, cspManaged bool) {
			backendSpecs["boot-tier-id"] = &privatev1.StorageBackendSpec{Provider: provider, CspManaged: cspManaged}
			volumes.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
				Expect(request.GetObject().GetMetadata().GetName()).To(HaveSuffix("-boot"))
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(request, "volume-boot", "system"),
				}.Build(), nil
			}

			Expect(f.run(ctx, instance)).To(Succeed())
			resources := &osacv1alpha1.ComputeInstanceList{}
			Expect(hub.List(ctx, resources)).To(Succeed())
			Expect(resources.Items).To(HaveLen(1))
			Expect(volumes.createRequests).To(HaveLen(1))
			Expect(stored.object.GetStatus().GetVolumes()).To(HaveLen(1))
			Expect(stored.object.GetStatus().GetVolumes()[0].GetDiskKey()).To(Equal("boot"))
			Expect(registrationStates(stored.object)).To(HaveKey("boot"))
			Expect(registrationStates(stored.object)).To(HaveLen(1))
		},
			Entry("CSP-managed tier alongside OSAC CSI tiers", "pure", true),
			Entry("LVMS tier alongside OSAC CSI tiers", "lvms", false),
		)

		It("creates the CR without registering volumes when all disks use OSAC CSI", func() {
			Expect(f.run(ctx, instance)).To(Succeed())
			resources := &osacv1alpha1.ComputeInstanceList{}
			Expect(hub.List(ctx, resources)).To(Succeed())
			Expect(resources.Items).To(HaveLen(1))
			Expect(resources.Items[0].Annotations).To(HaveKeyWithValue(annotations.Project, "project-1"))
			Expect(volumes.createRequests).To(BeEmpty())
			Expect(stored.object.GetStatus().GetVolumes()).To(BeEmpty())
			Expect(stored.object.GetStatus().GetVolumeRegistration()).To(BeEmpty())
		})
	})

	It("refreshes the owned Volume IDs and preserves the registered boot disk mapping", func() {
		By("creating a workload with a CSP-managed boot disk and OSAC CSI additional disks")
		ctx := context.Background()
		instance := newInstance()
		volumes := &registrationVolumesClient{}
		f, stored, _ := newHarness(gomock.NewController(GinkgoT()), instance, volumes, interceptor.Funcs{})
		f.storageBackendsClient = diskRegistrationTestBackendsClient{specs: map[string]*privatev1.StorageBackendSpec{
			"boot-tier-id":     {Provider: "netapp", CspManaged: true},
			"fast-tier-id":     {Provider: "pure"},
			"capacity-tier-id": {Provider: "pure"},
		}}
		volumes.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		Expect(f.run(ctx, instance)).To(Succeed())
		Expect(volumes.createRequests).To(HaveLen(1))

		By("listing the compute instance's volumes across multiple pages without operator feedback")
		owner := privatev1.ComputeInstanceLocalReference_builder{Id: instance.GetId()}.Build()
		csiVolume := privatev1.Volume_builder{
			Id:       "volume-csi",
			Metadata: instance.GetMetadata(),
			Spec:     privatev1.VolumeSpec_builder{ComputeInstance: owner}.Build(),
		}.Build()
		secondCSI := proto.Clone(csiVolume).(*privatev1.Volume)
		secondCSI.SetId("volume-csi-2")
		items := []*privatev1.Volume{
			csiVolume, secondCSI, registrationTestVolume(volumes.createRequests[0], "volume-boot", "system"),
		}
		volumes.list = func(_ context.Context, request *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			Expect(request.GetFilter()).To(Equal(fmt.Sprintf(
				"this.spec.compute_instance.id == %q && this.metadata.tenant == %q && this.metadata.project == %q",
				instance.GetId(), instance.GetMetadata().GetTenant(), instance.GetMetadata().GetProject())))
			if len(items) == 0 {
				return registrationTestListResponse(nil, 0), nil
			}
			offset := int(request.GetOffset())
			Expect(offset).To(BeNumerically("<", len(items)))
			return registrationTestListResponse(items[offset:offset+1], int32(len(items))), nil
		}
		volumeEntry := func(volume *privatev1.ComputeInstanceVolume) [2]string {
			return [2]string{volume.GetDiskKey(), volume.GetVolumeId()}
		}
		bootMapping := WithTransform(volumeEntry, Equal([2]string{"boot", "volume-boot"}))
		Expect(f.run(ctx, proto.Clone(stored.object).(*privatev1.ComputeInstance))).To(Succeed())
		Expect(stored.object.GetStatus().GetVolumes()).To(ConsistOf(
			bootMapping,
			WithTransform(volumeEntry, Equal([2]string{"", "volume-csi"})),
			WithTransform(volumeEntry, Equal([2]string{"", "volume-csi-2"})),
		))

		By("removing the CSI IDs after the list becomes empty and preserving the boot disk mapping")
		items = nil
		Expect(f.run(ctx, proto.Clone(stored.object).(*privatev1.ComputeInstance))).To(Succeed())
		Expect(stored.object.GetStatus().GetVolumes()).To(ConsistOf(bootMapping))
		Expect(volumes.createRequests).To(HaveLen(1))
	})

	It("retries a stale disk registration reread before saving an existing workload's volumes", func() {
		ctx := context.Background()
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumes := &registrationVolumesClient{
			create: func(_ context.Context, req *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(req, "volume-boot", "system"),
				}.Build(), nil
			},
		}
		f, stored, _ := newHarness(gomock.NewController(GinkgoT()), instance, volumes, interceptor.Funcs{})
		var stale *privatev1.ComputeInstance
		stored.beforeUpdate = func(call int) {
			if slices.Contains(stored.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
				stale = proto.Clone(stored.object).(*privatev1.ComputeInstance)
			}
		}
		Expect(f.run(ctx, instance)).To(Succeed())
		stored.beforeUpdate = nil
		Expect(stale).NotTo(BeNil())
		Expect(stale.GetStatus().GetVolumes()).To(BeEmpty())
		Expect(stale.GetMetadata().GetVersion()).To(BeNumerically("<", stored.object.GetMetadata().GetVersion()))
		bootMapping := And(HaveField("DiskKey", "boot"), HaveField("VolumeId", "volume-boot"))
		Expect(stored.object.GetStatus().GetVolumes()).To(ConsistOf(bootMapping))
		volumes.list = func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse([]*privatev1.Volume{
				registrationTestVolume(volumes.createRequests[0], "volume-boot", "system"),
			}, 1), nil
		}

		writes := len(stored.updateRequests)
		Expect(status.Code(f.run(ctx, stale))).To(Equal(codes.Aborted))
		Expect(stored.updateRequests).To(HaveLen(writes))
		Expect(stored.object.GetStatus().GetVolumes()).To(ConsistOf(bootMapping))

		Expect(f.run(ctx, proto.Clone(stored.object).(*privatev1.ComputeInstance))).To(Succeed())
		Expect(stored.object.GetStatus().GetVolumes()).To(ConsistOf(bootMapping))
	})

	It("preserves retry feedback when defaulting conditions after workload creation", func() {
		ctx := context.Background()
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumes := &registrationVolumesClient{
			create: func(_ context.Context, req *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(req, "volume-boot", "system"),
				}.Build(), nil
			},
		}
		f, stored, _ := newHarness(gomock.NewController(GinkgoT()), instance, volumes, interceptor.Funcs{})
		Expect(f.run(ctx, instance)).To(Succeed())
		Expect(provisioned(stored.object).GetReason()).To(Equal(waitingForVMReason))

		// Feedback commits after the next pass reads the handoff but before it
		// saves missing condition defaults.
		stored.beforeUpdate = func(_ int) {
			stored.beforeUpdate = nil
			feedback := proto.Clone(stored.object).(*privatev1.ComputeInstance)
			provisioned(feedback).SetReason(retryScheduledReason)
			_, err := stored.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: feedback, Lock: true,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		runFresh := func() error {
			return f.run(ctx, proto.Clone(stored.object).(*privatev1.ComputeInstance))
		}
		Expect(status.Code(runFresh())).To(Equal(codes.Aborted))
		Expect(provisioned(stored.object).GetReason()).To(Equal(retryScheduledReason))

		Expect(runFresh()).To(Succeed())
		Expect(provisioned(stored.object).GetReason()).To(Equal(retryScheduledReason))
		Expect(stored.object.GetStatus().GetConditions()).To(ContainElement(HaveField(
			"Type", privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY)))
	})

	It("reads the parent once after the last resolution write", func() {
		registrationTask, computeClient, _ := newWorkloadRegistrationTask()
		readsAtResolution := -1
		computeClient.afterUpdate = func(call int) {
			if slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
				readsAtResolution = computeClient.getCalls
			}
		}

		ready, err := registrationTask.reconcileDiskRegistrationForWorkload(context.Background(), true)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		Expect(readsAtResolution).To(BeNumerically(">", 0))
		Expect(computeClient.getCalls - readsAtResolution).To(Equal(1))
		Expect(registrationTask.diskHandoffRead.GetStatus().GetVolumes()).To(HaveLen(1))
		Expect(registrationTask.diskHandoffRead.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal("volume-boot"))
	})

	It("reports a failed final read after persisting the Volume ID", func() {
		registrationTask, computeClient, _ := newWorkloadRegistrationTask()
		computeClient.afterUpdate = func(call int) {
			if slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
				computeClient.getErr = errors.New("final read unavailable")
			}
		}

		ready, err := registrationTask.reconcileDiskRegistrationForWorkload(context.Background(), true)
		Expect(ready).To(BeFalse())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(computeClient.object.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal("volume-boot"))
		Expect(registrationStates(computeClient.object)["boot"]).To(Equal(
			privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))
		Expect(registrationTask.diskHandoffRead.GetStatus().GetVolumes()).To(BeEmpty())
		Expect(provisioned(registrationTask.computeInstance).GetReason()).To(Equal(registrationPendingReason))
	})

	DescribeTable("stops when the final read observes parent cancellation",
		func(removeFinalizer bool) {
			registrationTask, computeClient, _ := newWorkloadRegistrationTask()
			computeClient.afterUpdate = func(call int) {
				if !slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
					return
				}
				if removeFinalizer {
					computeClient.object.GetMetadata().SetFinalizers(nil)
				} else {
					computeClient.object.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
				}
			}

			ready, err := registrationTask.reconcileDiskRegistrationForWorkload(context.Background(), true)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(computeClient.object.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal("volume-boot"))
			Expect(registrationTask.diskHandoffRead.GetStatus().GetVolumes()).To(BeEmpty())
		},
		Entry("finalizer removed", true),
		Entry("deletion started", false),
	)

	It("keeps the workload pending when the resolution write loses its lock", func() {
		registrationTask, computeClient, _ := newWorkloadRegistrationTask()
		computeClient.beforeUpdate = func(call int) {
			if slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
				computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
			}
		}

		ready, err := registrationTask.reconcileDiskRegistrationForWorkload(context.Background(), true)
		Expect(ready).To(BeFalse())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(computeClient.object.GetStatus().GetVolumes()).To(BeEmpty())
		Expect(registrationStates(computeClient.object)["boot"]).To(Equal(
			privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN))
		Expect(registrationTask.diskHandoffRead.GetStatus().GetVolumes()).To(BeEmpty())
		Expect(provisioned(registrationTask.computeInstance).GetReason()).To(Equal(registrationPendingReason))
	})

	DescribeTable("persists every disk ID before creating the first managed ComputeInstance", func(initialStatus bool) {
		By("preparing a CI whose disk IDs must be saved before Kubernetes creation")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		if !initialStatus {
			instance.SetStatus(nil)
		}
		volumesClient := &registrationVolumesClient{}
		var computeClient *registrationComputeInstancesClient
		created := 0
		f, stored, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
			Create: func(ctx context.Context, client clnt.WithWatch, object clnt.Object, options ...clnt.CreateOption) error {
				if _, ok := object.(*osacv1alpha1.ComputeInstance); ok {
					created++
					Expect(computeClient.object.GetStatus().GetVolumes()).To(HaveLen(3))
					Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
					Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
					Expect(computeClient.object.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
					Expect(registrationStates(computeClient.object)).To(Equal(map[string]privatev1.ComputeInstanceVolumeRegistration_State{
						"boot":   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
						"disk-1": privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
						"disk-2": privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
					}))
				}
				return client.Create(ctx, object, options...)
			},
		})
		computeClient = stored
		volumesClient.create = func(ctx context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			Expect(created).To(BeZero())
			name := request.GetObject().GetMetadata().GetName()
			Expect(name).To(HavePrefix("ci-" + diskRegistrationTestID + "-"))
			diskKey := name[len("ci-"+diskRegistrationTestID+"-"):]
			Expect(registrationStates(computeClient.object)[diskKey]).To(Equal(
				privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN))
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(registrationPendingReason))
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-"+diskKey, "system"),
			}.Build(), nil
		}

		By("reconciling registration and checking persisted status at Kubernetes creation")
		Expect(f.run(context.Background(), instance)).To(Succeed())
		By("checking one workload was created without replaying registration status")
		Expect(volumesClient.createRequests).To(HaveLen(3))
		Expect(created).To(Equal(1))
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		for _, request := range computeClient.updateRequests {
			if request.GetLock() {
				continue
			}
			Expect(request.GetUpdateMask().GetPaths()).NotTo(ContainElement("status"))
			Expect(request.GetUpdateMask().GetPaths()).NotTo(ContainElement("status.volumes"))
			Expect(request.GetUpdateMask().GetPaths()).NotTo(ContainElement("status.volume_registration"))
		}
		Expect(computeClient.object.GetStatus().GetHub()).To(Equal(hubID))
	},
		Entry("with an existing status", true),
		Entry("with no initial status", false),
	)

	It("preserves stored status on retryable SSH-key failure with disks already registered", func() {
		const sshLookupUnavailableMessage = "SSH lookup unavailable"
		By("registering the disk before making the SSH-key lookup unavailable")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		instance.GetSpec().SetSshKey(privatev1.SecretReference_builder{Id: "ssh-key"}.Build())
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		Expect(ReconcileDiskRegistrations(context.Background(), computeClient, volumesClient, instance.GetId())).To(Succeed())
		instance = proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
		previousStatus := proto.Clone(instance.GetStatus())
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().Get(gomock.Any(), gomock.Any()).Return(nil, status.Error(codes.Unavailable, sshLookupUnavailableMessage))
		f.secretsClient = secretsClient

		By("reconciling and checking status is unchanged and no workload was created")
		err := f.run(context.Background(), instance)
		Expect(err).To(MatchError(ContainSubstring(sshLookupUnavailableMessage)))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(proto.Equal(computeClient.object.GetStatus(), previousStatus)).To(BeTrue())
		Expect(proto.Equal(instance.GetStatus(), previousStatus)).To(BeTrue())
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())
	})

	It("preserves state observed by the final registration read", func() {
		By("changing the stored state after the Volume ID is persisted")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		f, computeClient, _ := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		observedAt := timestamppb.New(time.Now().Add(time.Minute).Truncate(time.Second))
		computeClient.afterUpdate = func(call int) {
			if slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
				computeClient.object.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				computeClient.object.GetStatus().SetStateTransitionTime(observedAt)
				computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
			}
		}

		By("checking the handoff and outer save preserve the observed state")
		Expect(f.run(context.Background(), instance)).To(Succeed())
		Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		Expect(proto.Equal(computeClient.object.GetStatus().GetStateTransitionTime(), observedAt)).To(BeTrue())
		for _, request := range computeClient.updateRequests {
			Expect(request.GetUpdateMask().GetPaths()).NotTo(ContainElement("status.state"))
			Expect(request.GetUpdateMask().GetPaths()).NotTo(ContainElement("status.state_transition_time"))
		}
	})

	It("preserves concurrent conditions and state when retrying the disk handoff", func() {
		const conflictsBeforeSuccess = 2
		By("preparing an initial condition and concurrent changes during handoff saves")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		instance.GetStatus().SetConditions(append(instance.GetStatus().GetConditions(), privatev1.ComputeInstanceCondition_builder{
			Type:   privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			Reason: proto.String(initialConfigurationReason),
		}.Build()))
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		observedAt := timestamppb.New(time.Now().Add(time.Minute).Truncate(time.Second))
		attempts := 0
		computeClient.beforeUpdate = func(call int) {
			request := computeClient.updateRequests[call-1]
			if !slices.Contains(request.GetUpdateMask().GetPaths(), "status.conditions") ||
				provisioned(request.GetObject()).GetReason() != waitingForVMReason {
				return
			}
			attempts++
			if attempts <= conflictsBeforeSuccess {
				computeClient.object.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				computeClient.object.GetStatus().SetStateTransitionTime(observedAt)
				conditions := computeClient.object.GetStatus().GetConditions()
				for _, condition := range conditions {
					if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED {
						condition.SetReason(concurrentChangeReason)
						condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
						if attempts == conflictsBeforeSuccess {
							condition.SetReason(newerConcurrentChangeReason)
						}
					}
				}
				computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
			}
		}

		By("requeuing each conflicted handoff without creating a Kubernetes CI")
		for range conflictsBeforeSuccess {
			err := f.run(context.Background(), instance)
			Expect(err).To(HaveOccurred())
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(status.Code(err)).To(Equal(codes.Aborted))
			list := &osacv1alpha1.ComputeInstanceList{}
			Expect(hubClient.List(context.Background(), list)).To(Succeed())
			Expect(list.Items).To(BeEmpty())
			instance = proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
		}

		By("saving the handoff on a fresh reconciliation and preserving the newest feedback")
		Expect(f.run(context.Background(), instance)).To(Succeed())
		Expect(attempts).To(Equal(conflictsBeforeSuccess + 1))
		Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		Expect(proto.Equal(computeClient.object.GetStatus().GetStateTransitionTime(), observedAt)).To(BeTrue())
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(computeClient.object.GetStatus().GetConditions()).To(ContainElement(SatisfyAll(
			WithTransform(func(c *privatev1.ComputeInstanceCondition) string { return c.GetReason() }, Equal(newerConcurrentChangeReason)),
			WithTransform(func(c *privatev1.ComputeInstanceCondition) privatev1.ConditionStatus { return c.GetStatus() }, Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)),
		)))
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
	})

	DescribeTable("does not create the managed CI or replay conditions when saving the disk handoff fails", func(failure string, expectedAttempts int) {
		By("preparing a CI with no persisted hub and injecting the handoff failure")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetStatus().SetHub("")
		instance.GetSpec().SetAdditionalDisks(nil)
		if failure == "spec" || failure == "spec-first" {
			instance.GetSpec().SetRunStrategy(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS)
		}
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		observedAt := timestamppb.New(time.Now().Add(time.Minute).Truncate(time.Second))
		attempts := 0
		if failure == "spec-first" {
			computeClient.afterUpdate = func(call int) {
				if slices.Contains(computeClient.updateRequests[call-1].GetUpdateMask().GetPaths(), "status.volumes") {
					// Change intent before the final registration read supplies
					// the version for the first handoff attempt.
					computeClient.object.GetSpec().SetRunStrategy(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)
					computeClient.object.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
					computeClient.object.GetStatus().SetStateTransitionTime(observedAt)
					provisioned(computeClient.object).SetReason(concurrentProgressReason)
					computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
				}
			}
		}
		computeClient.failBeforeUpdateCalls = map[int]error{}
		computeClient.beforeUpdate = func(call int) {
			request := computeClient.updateRequests[call-1]
			if slices.Contains(request.GetUpdateMask().GetPaths(), "status.conditions") &&
				provisioned(request.GetObject()).GetReason() == waitingForVMReason {
				attempts++
				if failure == "spec-first" {
					return
				}
				computeClient.object.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				computeClient.object.GetStatus().SetStateTransitionTime(observedAt)
				provisioned(computeClient.object).SetReason(concurrentProgressReason)
				computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
				switch failure {
				case "write":
					computeClient.failBeforeUpdateCalls[call] = status.Error(codes.Unavailable, "condition save unavailable")
				case "deletion":
					computeClient.object.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
				case "finalizer":
					computeClient.object.GetMetadata().SetFinalizers(nil)
				case "spec":
					computeClient.object.GetSpec().SetRunStrategy(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)
				}
			}
		}

		By("checking the failed handoff requeues without overwriting concurrent status")
		err := f.run(context.Background(), instance)
		Expect(err).To(HaveOccurred())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(attempts).To(Equal(expectedAttempts))
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(concurrentProgressReason))
		Expect(computeClient.object.GetStatus().GetHub()).To(Equal(hubID))
		Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		Expect(proto.Equal(computeClient.object.GetStatus().GetStateTransitionTime(), observedAt)).To(BeTrue())
		for _, request := range computeClient.updateRequests {
			if !request.GetLock() {
				Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf("status.hub"))
			}
		}
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())
		if failure == "spec" || failure == "spec-first" {
			By("reconciling fresh intent and reusing the already registered Volume")
			computeClient.beforeUpdate = nil
			computeClient.afterUpdate = nil
			fresh := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
			Expect(f.run(context.Background(), fresh)).To(Succeed())
			Expect(hubClient.List(context.Background(), list)).To(Succeed())
			Expect(list.Items).To(HaveLen(1))
			Expect(list.Items[0].Spec.RunStrategy).To(Equal(osacv1alpha1.RunStrategyHalted))
			Expect(volumesClient.createRequests).To(HaveLen(1))
		}
	},
		Entry("when the write is unavailable", "write", 1),
		Entry("when the version conflicts", "conflict", 1),
		Entry("when deletion starts before the save", "deletion", 1),
		Entry("when the finalizer is removed before the save", "finalizer", 1),
		Entry("when the spec changes before the save", "spec", 1),
		Entry("when the final registration read already observes a changed spec", "spec-first", 0),
	)

	DescribeTable("preserves operator retry feedback received immediately after managed CI creation", func(initialStatus bool) {
		By("saving operator feedback as soon as the Kubernetes CI becomes visible")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		if !initialStatus {
			instance.SetStatus(nil)
		}
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		var computeClient *registrationComputeInstancesClient
		feedbackSaved := false
		observedAt := timestamppb.New(time.Now().Add(time.Minute).Truncate(time.Second))
		f, stored, _ := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
			Create: func(ctx context.Context, client clnt.WithWatch, object clnt.Object, options ...clnt.CreateOption) error {
				if err := client.Create(ctx, object, options...); err != nil {
					return err
				}
				if _, ok := object.(*osacv1alpha1.ComputeInstance); !ok {
					return nil
				}
				// Feedback can arrive as soon as the Kubernetes CI is visible,
				// before the Fulfillment reconciler performs its outer save.
				response, err := computeClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
					Id: instance.GetId(),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				feedback := response.GetObject()
				feedback.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
				feedback.GetStatus().SetStateTransitionTime(observedAt)
				feedback.GetStatus().SetConditions([]*privatev1.ComputeInstanceCondition{
					privatev1.ComputeInstanceCondition_builder{
						Type:    privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
						Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
						Reason:  proto.String(retryScheduledReason),
						Message: new("Provisioning failed; retry scheduled."),
					}.Build(),
				})
				_, err = computeClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object:     feedback,
					Lock:       true,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions", "status.state", "status.state_transition_time"}},
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				feedbackSaved = true
				return nil
			},
		})
		computeClient = stored

		By("checking the outer save preserves operator feedback and only saves the hub")
		Expect(f.run(context.Background(), instance)).To(Succeed())
		Expect(feedbackSaved).To(BeTrue())
		Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
		Expect(proto.Equal(computeClient.object.GetStatus().GetStateTransitionTime(), observedAt)).To(BeTrue())
		for _, request := range computeClient.updateRequests {
			if !request.GetLock() {
				Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf("status.hub"))
			}
		}
		condition := provisioned(computeClient.object)
		Expect(condition.GetReason()).To(Equal(retryScheduledReason))
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetMessage()).To(Equal("Provisioning failed; retry scheduled."))
	},
		Entry("with an existing status", true),
		Entry("with no initial status", false),
	)

	Context("user-data Secret failure status", func() {
		var instance *privatev1.ComputeInstance
		var f *function
		var computeClient *registrationComputeInstancesClient
		var hubClient clnt.Client
		var failSecret bool
		var secretFailed bool
		var beforeSecretFailure func()

		feedback := func(reason string) {
			computeClient.object.GetStatus().SetConditions([]*privatev1.ComputeInstanceCondition{
				privatev1.ComputeInstanceCondition_builder{
					Type:   privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason: proto.String(retryScheduledReason),
				}.Build(),
				privatev1.ComputeInstanceCondition_builder{
					Type:   privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					Reason: new(reason),
				}.Build(),
			})
			computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
		}
		expectFeedback := func(reason string) {
			Expect(computeClient.object.GetStatus().GetConditions()).To(ContainElement(
				WithTransform(func(c *privatev1.ComputeInstanceCondition) string { return c.GetReason() }, Equal(reason)),
			))
		}

		BeforeEach(func() {
			By("preparing a CI whose user-data Secret creation fails after workload creation")
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			instance = newInstance()
			// Hub selection has not been persisted yet.
			instance.GetStatus().SetHub("")
			instance.GetSpec().SetAdditionalDisks(nil)
			instance.GetSpec().SetUserDataSource(privatev1.UserDataSource_builder{Inline: new("#cloud-config")}.Build())
			volumesClient := &registrationVolumesClient{}
			volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(request, "volume-boot", "system"),
				}.Build(), nil
			}
			failSecret = true
			secretFailed = false
			beforeSecretFailure = nil
			f, computeClient, hubClient = newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, object clnt.Object, options ...clnt.CreateOption) error {
					if _, ok := object.(*corev1.Secret); ok && failSecret {
						feedback(feedbackBeforeReadReason)
						secretFailed = true
						if beforeSecretFailure != nil {
							beforeSecretFailure()
						}
						return apierrors.NewServiceUnavailable("private user-data details")
					}
					return client.Create(ctx, object, options...)
				},
			})
		})

		DescribeTable("preserves fresh feedback and hub placement when recording the failure", func(storedHub string) {
			By("injecting feedback before the failure read and after the failure save")
			beforeSecretFailure = func() {
				if storedHub != "" {
					computeClient.object.GetStatus().SetHub(storedHub)
					computeClient.object.GetMetadata().SetVersion(computeClient.object.GetMetadata().GetVersion() + 1)
				}
			}
			var observedAt *timestamppb.Timestamp
			// A subsequent feedback write must survive the outer save too.
			computeClient.afterUpdate = func(call int) {
				request := computeClient.updateRequests[call-1]
				if secretFailed && request.GetLock() {
					expectedPaths := []string{"status.conditions", "status.state", "status.state_transition_time"}
					if storedHub == "" {
						expectedPaths = append(expectedPaths, "status.hub")
					}
					Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf(expectedPaths))
					expectFeedback(feedbackBeforeReadReason)
					Expect(provisioned(computeClient.object).GetReason()).To(Equal(reconciliationFailedReason))
					failureTime := computeClient.object.GetStatus().GetStateTransitionTime()
					Expect(failureTime).NotTo(BeNil())
					observedAt = timestamppb.New(failureTime.AsTime().Add(time.Second))
					feedback(feedbackAfterFailureSaveReason)
					computeClient.object.GetStatus().SetState(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING)
					computeClient.object.GetStatus().SetStateTransitionTime(observedAt)
				}
			}

			By("checking the outer save preserves the latest feedback and hub placement")
			Expect(f.run(context.Background(), instance)).To(HaveOccurred())
			Expect(secretFailed).To(BeTrue())
			expectFeedback(feedbackAfterFailureSaveReason)
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(retryScheduledReason))
			Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING))
			Expect(proto.Equal(computeClient.object.GetStatus().GetStateTransitionTime(), observedAt)).To(BeTrue())
			expectedHub := hubID
			if storedHub != "" {
				expectedHub = storedHub
			}
			Expect(computeClient.object.GetStatus().GetHub()).To(Equal(expectedHub))
			Expect(computeClient.object.GetStatus().GetVolumes()).To(HaveLen(1))
		},
			Entry("saves the selected hub when missing", ""),
			Entry("preserves a hub observed by the fresh read", "concurrent-hub"),
		)

		It("requeues a conflicted failure save and records the failure on the next reconciliation", func() {
			By("causing a version conflict with feedback during the first failure save")
			conflicted := false
			computeClient.beforeUpdate = func(call int) {
				if secretFailed && !conflicted {
					feedback(feedbackDuringSaveReason)
					conflicted = true
				}
			}

			By("checking the conflict requeues and preserves the concurrent feedback")
			err := f.run(context.Background(), instance)
			Expect(err).To(HaveOccurred())
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(status.Code(err)).To(Equal(codes.Aborted))
			Expect(conflicted).To(BeTrue())
			expectFeedback(feedbackDuringSaveReason)
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(retryScheduledReason))

			By("recording a sanitized failure on a fresh reconciliation if Secret creation still fails")
			computeClient.beforeUpdate = nil
			fresh := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
			Expect(f.run(context.Background(), fresh)).To(HaveOccurred())
			expectFeedback(feedbackBeforeReadReason)
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(reconciliationFailedReason))
			Expect(provisioned(computeClient.object).GetMessage()).NotTo(ContainSubstring("private user-data details"))
			Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
			Expect(computeClient.object.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
		})

		DescribeTable("preserves hub placement without an unguarded failure save", func(failure string, expectedAttempts int) {
			By("injecting the selected persistence failure after Secret creation fails")
			beforeSecretFailure = func() {
				if failure == "read" {
					computeClient.getErr = status.Error(codes.Unavailable, "status read unavailable")
				}
			}
			attempts := 0
			placementSaves := 0
			computeClient.failBeforeUpdateCalls = map[int]error{}
			computeClient.beforeUpdate = func(call int) {
				if !secretFailed {
					return
				}
				request := computeClient.updateRequests[call-1]
				if !request.GetLock() {
					// Only the selected hub may bypass the protected failure write.
					Expect(request.GetUpdateMask().GetPaths()).To(ConsistOf("status.hub"))
					placementSaves++
					if failure == "outer" {
						computeClient.failBeforeUpdateCalls[call] = status.Error(codes.Unavailable, "hub save unavailable")
					}
					return
				}
				attempts++
				switch failure {
				case "write":
					computeClient.failBeforeUpdateCalls[call] = status.Error(codes.Unavailable, "status save unavailable")
				case "conflict":
					feedback(feedbackDuringSaveReason)
				}
			}

			By("checking failure handling preserves placement without replaying stale status")
			err := f.run(context.Background(), instance)
			Expect(err).To(HaveOccurred())
			Expect(computeClient.object.GetStatus().GetHub()).To(Equal(hubID))
			Expect(secretFailed).To(BeTrue())
			Expect(attempts).To(Equal(expectedAttempts))
			expectedPlacementSaves := 1
			expectedReason := retryScheduledReason
			expectedFeedback := feedbackBeforeReadReason
			switch failure {
			case "outer":
				expectedPlacementSaves = 0
				expectedReason = reconciliationFailedReason
			case "conflict":
				Expect(controllers.IsRequeueable(err)).To(BeTrue())
				Expect(status.Code(err)).To(Equal(codes.Aborted))
				expectedFeedback = feedbackDuringSaveReason
			default:
				Expect(controllers.IsRequeueable(err)).To(BeTrue())
				Expect(status.Code(err)).To(Equal(codes.Unavailable))
			}
			Expect(placementSaves).To(Equal(expectedPlacementSaves))
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(expectedReason))
			expectFeedback(expectedFeedback)

			By("offering another hub to verify recovery reuses the original placement")
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			otherHub := fake.NewClientBuilder().WithScheme(hubClient.Scheme()).Build()
			hubs := controllers.NewMockHubsClient(ctrl)
			hubs.EXPECT().List(gomock.Any(), gomock.Any()).Return(
				&privatev1.HubsListResponse{Items: []*privatev1.Hub{{Id: "other-hub"}}}, nil,
			).AnyTimes()
			cache := controllers.NewMockHubCache(ctrl)
			cache.EXPECT().Get(gomock.Any(), hubID).Return(
				&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil,
			).AnyTimes()
			cache.EXPECT().Get(gomock.Any(), "other-hub").Return(
				&controllers.HubEntry{Namespace: hubNamespace, Client: otherHub}, nil,
			).AnyTimes()
			f.hubsClient = hubs
			f.hubCache = cache
			computeClient.getErr = nil
			computeClient.beforeUpdate = nil
			computeClient.failBeforeUpdateCalls = nil
			failSecret = false
			By("retrying successfully and checking no duplicate workload appears on the other hub")
			recovered := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
			Expect(f.run(context.Background(), recovered)).To(Succeed())
			originalInstances := &osacv1alpha1.ComputeInstanceList{}
			Expect(hubClient.List(context.Background(), originalInstances)).To(Succeed())
			Expect(originalInstances.Items).To(HaveLen(1))
			otherInstances := &osacv1alpha1.ComputeInstanceList{}
			Expect(otherHub.List(context.Background(), otherInstances)).To(Succeed())
			Expect(otherInstances.Items).To(BeEmpty())
			secret := &corev1.Secret{}
			Expect(hubClient.Get(context.Background(), clnt.ObjectKey{
				Namespace: hubNamespace, Name: instance.GetId() + userDataSecretSuffix,
			}, secret)).To(Succeed())
		},
			Entry("when the failure save succeeds but a separate hub save would fail", "outer", 1),
			Entry("when the fresh read fails", "read", 0),
			Entry("when the status write fails", "write", 1),
			Entry("when the version conflicts", "conflict", 1),
		)
	})

	DescribeTable("preserves creation failure handling after saving the disk handoff status", func(temporary bool) {
		By("making Kubernetes creation fail after the handoff status is saved")
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}
		var computeClient *registrationComputeInstancesClient
		creationErr := errors.New("Kubernetes is unavailable")
		if !temporary {
			creationErr = apierrors.NewInvalid(schema.GroupKind{Group: osacv1alpha1.GroupVersion.Group, Kind: "ComputeInstance"}, "rejected", field.ErrorList{
				field.Invalid(field.NewPath("spec", "templateID"), "", "template is required"),
			})
		}
		f, stored, _ := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
			Create: func(_ context.Context, _ clnt.WithWatch, _ clnt.Object, _ ...clnt.CreateOption) error {
				Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
				Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
				return creationErr
			},
		})
		computeClient = stored

		By("checking temporary errors preserve STARTING and validation errors save FAILED")
		err := f.run(context.Background(), instance)
		if temporary {
			Expect(errors.Is(err, creationErr)).To(BeTrue())
			Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(computeClient.object.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(computeClient.object.GetStatus().GetConditions()).To(ContainElement(
			SatisfyAll(
				WithTransform(func(c *privatev1.ComputeInstanceCondition) privatev1.ComputeInstanceConditionType { return c.GetType() },
					Equal(privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)),
				WithTransform(func(c *privatev1.ComputeInstanceCondition) string { return c.GetReason() }, Equal("ValidationFailed")),
			),
		))
	},
		Entry("keeps STARTING on a temporary creation error", true),
		Entry("saves FAILED on a validation error", false),
	)

	It("blocks the managed CR during uncertainty and reuses the recovered ID", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		volumesClient := &registrationVolumesClient{}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		var ambiguousRequest *privatev1.VolumesCreateRequest
		createCalls := map[string]int{}
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			name := request.GetObject().GetMetadata().GetName()
			createCalls[name]++
			switch name {
			case "ci-" + diskRegistrationTestID + "-disk-1":
				ambiguousRequest = proto.Clone(request).(*privatev1.VolumesCreateRequest)
				return nil, status.Error(codes.Unavailable, "response lost")
			case "ci-" + diskRegistrationTestID + "-boot":
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(request, "volume-boot", "system"),
				}.Build(), nil
			default:
				return privatev1.VolumesCreateResponse_builder{
					Object: registrationTestVolume(request, "volume-disk-2", "system"),
				}.Build(), nil
			}
		}
		listCalls := 0
		volumesClient.list = func(_ context.Context, _ *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			listCalls++
			if listCalls == 1 {
				return registrationTestListResponse(nil, 0), nil
			}
			return registrationTestListResponse([]*privatev1.Volume{
				registrationTestVolume(ambiguousRequest, "volume-original", "system"),
			}, 1), nil
		}

		Expect(controllers.IsRequeueable(f.run(context.Background(), instance))).To(BeTrue())
		Expect(computeClient.object.GetStatus().GetVolumes()).To(HaveLen(1))
		condition := provisioned(computeClient.object)
		Expect(condition.GetReason()).To(Equal(registrationPendingReason))
		Expect(condition.GetMessage()).To(ContainSubstring("1/3"))
		Expect(condition.GetMessage()).To(ContainSubstring("disk-1"))
		Expect(condition.GetMessage()).To(ContainSubstring("disk-2"))
		Expect(condition.GetMessage()).NotTo(ContainSubstring("response lost"))
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())

		restarted := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
		Expect(f.run(context.Background(), restarted)).To(Succeed())
		Expect(createCalls["ci-"+diskRegistrationTestID+"-boot"]).To(Equal(1))
		Expect(createCalls["ci-"+diskRegistrationTestID+"-disk-1"]).To(Equal(1))
		Expect(createCalls["ci-"+diskRegistrationTestID+"-disk-2"]).To(Equal(1))
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(computeClient.object.GetStatus().GetVolumes()).To(ContainElement(
			WithTransform(func(volume *privatev1.ComputeInstanceVolume) string { return volume.GetVolumeId() }, Equal("volume-original")),
		))
	})

	It("reports a confirmed non-commit safely and switches to Pending on retry claim", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		createCalls := 0
		volumesClient.create = func(_ context.Context, request *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			createCalls++
			Expect(provisioned(computeClient.object).GetReason()).To(Equal(registrationPendingReason))
			if createCalls == 1 {
				return nil, status.Error(codes.InvalidArgument, "private provider detail")
			}
			return privatev1.VolumesCreateResponse_builder{
				Object: registrationTestVolume(request, "volume-boot", "system"),
			}.Build(), nil
		}

		Expect(controllers.IsRequeueable(f.run(context.Background(), instance))).To(BeTrue())
		condition := provisioned(computeClient.object)
		Expect(condition.GetReason()).To(Equal("VolumeRegistrationFailed"))
		Expect(condition.GetMessage()).To(ContainSubstring("boot"))
		Expect(condition.GetMessage()).To(ContainSubstring("0/1"))
		Expect(condition.GetMessage()).To(ContainSubstring("retry"))
		Expect(condition.GetMessage()).NotTo(ContainSubstring("private provider detail"))
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())

		restarted := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
		Expect(f.run(context.Background(), restarted)).To(Succeed())
		Expect(createCalls).To(Equal(2))
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(waitingForVMReason))
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
	})

	It("requeues an uncertain disk after a complete empty recovery lookup", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		volumesClient := &registrationVolumesClient{}
		f, computeClient, hubClient := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{})
		volumesClient.create = func(_ context.Context, _ *privatev1.VolumesCreateRequest) (*privatev1.VolumesCreateResponse, error) {
			return nil, status.Error(codes.Unavailable, "lost response")
		}
		volumesClient.list = func(_ context.Context, _ *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse(nil, 0), nil
		}

		Expect(controllers.IsRequeueable(f.run(context.Background(), instance))).To(BeTrue())
		restarted := proto.Clone(computeClient.object).(*privatev1.ComputeInstance)
		Expect(controllers.IsRequeueable(f.run(context.Background(), restarted))).To(BeTrue())
		Expect(volumesClient.createRequests).To(HaveLen(1))
		Expect(volumesClient.listRequests).To(HaveLen(2))
		Expect(provisioned(computeClient.object).GetReason()).To(Equal(registrationPendingReason))
		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(hubClient.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())
	})

	It("continues an existing workload after all registration IDs are saved", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetStatus().SetVolumes([]*privatev1.ComputeInstanceVolume{
			privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-boot"}.Build(),
			privatev1.ComputeInstanceVolume_builder{DiskKey: "disk-1", VolumeId: "volume-disk-1"}.Build(),
			privatev1.ComputeInstanceVolume_builder{DiskKey: "disk-2", VolumeId: "volume-disk-2"}.Build(),
		})
		instance.GetStatus().SetVolumeRegistration([]*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "boot", State: privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED}.Build(),
			privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "disk-1", State: privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED}.Build(),
			privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "disk-2", State: privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED}.Build(),
		})
		volumesClient := &registrationVolumesClient{}
		patches := 0
		cr := newComputeInstanceCR(diskRegistrationTestID, hubNamespace, "registered", nil)
		f, computeClient, _ := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
			Patch: func(ctx context.Context, client clnt.WithWatch, object clnt.Object, patch clnt.Patch, options ...clnt.PatchOption) error {
				patches++
				return client.Patch(ctx, object, patch, options...)
			},
		}, cr)
		computeClient.getErr = errors.New("completed workloads should not restart registration")

		Expect(f.run(context.Background(), instance)).To(Succeed())
		Expect(patches).To(Equal(1))
		Expect(volumesClient.createRequests).To(BeEmpty())
		Expect(volumesClient.listRequests).To(HaveLen(1))
	})

	It("holds an existing managed CR while its zero-ID intent remains uncertain", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instance := newInstance()
		instance.GetSpec().SetAdditionalDisks(nil)
		instance.GetStatus().SetVolumeRegistration([]*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot", State: privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		volumesClient := &registrationVolumesClient{}
		patches := 0
		cr := newComputeInstanceCR(diskRegistrationTestID, hubNamespace, "unresolved", nil)
		f, _, _ := newHarness(ctrl, instance, volumesClient, interceptor.Funcs{
			Patch: func(_ context.Context, _ clnt.WithWatch, _ clnt.Object, _ clnt.Patch, _ ...clnt.PatchOption) error {
				patches++
				return nil
			},
		}, cr)

		Expect(controllers.IsRequeueable(f.run(context.Background(), instance))).To(BeTrue())
		Expect(patches).To(BeZero())
		Expect(volumesClient.createRequests).To(BeEmpty())
		Expect(volumesClient.listRequests).To(HaveLen(1))
	})
})

// newComputeInstanceCR creates a typed ComputeInstance CR for use with the fake client.

type diskRegistrationTestTiersClient struct {
	privatev1.StorageTiersClient
}

func (diskRegistrationTestTiersClient) Get(_ context.Context, request *privatev1.StorageTiersGetRequest,
	_ ...grpc.CallOption) (*privatev1.StorageTiersGetResponse, error) {
	return privatev1.StorageTiersGetResponse_builder{
		Object: privatev1.StorageTier_builder{Spec: privatev1.StorageTierSpec_builder{
			Backends: []*privatev1.BackendAssociation{{BackendId: request.GetId()}},
		}.Build()}.Build(),
	}.Build(), nil
}

type diskRegistrationTestBackendsClient struct {
	privatev1.StorageBackendsClient
	specs map[string]*privatev1.StorageBackendSpec
}

func (c diskRegistrationTestBackendsClient) Get(_ context.Context, request *privatev1.StorageBackendsGetRequest,
	_ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
	if spec := c.specs[request.GetId()]; spec != nil {
		return privatev1.StorageBackendsGetResponse_builder{
			Object: privatev1.StorageBackend_builder{Spec: spec}.Build(),
		}.Build(), nil
	}
	return nil, status.Error(codes.NotFound, "fixture backend missing")
}

func newComputeInstanceCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.ComputeInstance {
	obj := &osacv1alpha1.ComputeInstance{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.ComputeInstanceUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/computeinstance"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the compute instance.
func hasFinalizer(ci *privatev1.ComputeInstance) bool {
	return slices.Contains(ci.GetMetadata().GetFinalizers(), finalizers.Controller)
}

// newTaskForDelete creates a task configured for testing delete() with hub-dependent paths.
func newTaskForDelete(ciID, hubID string, hubCache controllers.HubCache) *task {
	ci := privatev1.ComputeInstance_builder{
		Id: ciID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.ComputeInstanceStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:            logger,
		hubCache:          hubCache,
		networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true},
	}

	return &task{
		r:               f,
		computeInstance: ci,
	}
}

type fakeWorkloadNetworkingCleanup struct {
	complete   bool
	calls      int
	workloadID string
	err        error
}

func (f *fakeWorkloadNetworkingCleanup) Cleanup(_ context.Context, workloadID string) (bool, error) {
	f.calls++
	f.workloadID = workloadID
	return f.complete, f.err
}

type volumeCleanupTestClient struct {
	privatev1.VolumesClient
	get            func(context.Context, *privatev1.VolumesGetRequest) (*privatev1.VolumesGetResponse, error)
	delete         func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error)
	list           func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error)
	getRequests    []*privatev1.VolumesGetRequest
	deleteRequests []*privatev1.VolumesDeleteRequest
	listRequests   []*privatev1.VolumesListRequest
	createCalls    int
}

func (c *volumeCleanupTestClient) Get(
	ctx context.Context,
	request *privatev1.VolumesGetRequest,
	_ ...grpc.CallOption,
) (*privatev1.VolumesGetResponse, error) {
	c.getRequests = append(c.getRequests, proto.Clone(request).(*privatev1.VolumesGetRequest))
	if c.get == nil {
		return nil, status.Error(codes.Unimplemented, "Get not configured")
	}
	return c.get(ctx, request)
}

func (c *volumeCleanupTestClient) Delete(
	ctx context.Context,
	request *privatev1.VolumesDeleteRequest,
	_ ...grpc.CallOption,
) (*privatev1.VolumesDeleteResponse, error) {
	c.deleteRequests = append(c.deleteRequests, proto.Clone(request).(*privatev1.VolumesDeleteRequest))
	if c.delete == nil {
		return nil, status.Error(codes.Unimplemented, "Delete not configured")
	}
	return c.delete(ctx, request)
}

func (c *volumeCleanupTestClient) List(
	ctx context.Context,
	request *privatev1.VolumesListRequest,
	_ ...grpc.CallOption,
) (*privatev1.VolumesListResponse, error) {
	c.listRequests = append(c.listRequests, proto.Clone(request).(*privatev1.VolumesListRequest))
	if c.list == nil {
		return registrationTestListResponse(nil, 0), nil
	}
	return c.list(ctx, request)
}

func (c *volumeCleanupTestClient) Create(
	context.Context,
	*privatev1.VolumesCreateRequest,
	...grpc.CallOption,
) (*privatev1.VolumesCreateResponse, error) {
	c.createCalls++
	return nil, status.Error(codes.Unimplemented, "Create must not run during deletion")
}

func newVolumeCleanupTask(
	volumes []*privatev1.ComputeInstanceVolume,
	registrationIntents []*privatev1.ComputeInstanceVolumeRegistration,
) (*task, *registrationComputeInstancesClient, *volumeCleanupTestClient) {
	instance := diskRegistrationTestInstance()
	instance.GetMetadata().SetFinalizers([]string{finalizers.Controller})
	instance.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
	instance.GetStatus().SetHub("")
	instance.GetStatus().SetVolumes(volumes)
	// Default to resolved registration intents for the pre-seeded volumes.
	if registrationIntents == nil {
		for _, volume := range volumes {
			registrationIntents = append(registrationIntents, privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: volume.GetDiskKey(),
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
			}.Build())
		}
	}
	instance.GetStatus().SetVolumeRegistration(registrationIntents)
	computeInstancesClient := &registrationComputeInstancesClient{
		object: proto.Clone(instance).(*privatev1.ComputeInstance),
	}
	volumesClient := &volumeCleanupTestClient{}
	f := &function{
		logger:                 logger,
		computeInstancesClient: computeInstancesClient,
		volumesClient:          volumesClient,
		networkingCleanup:      &fakeWorkloadNetworkingCleanup{complete: true},
	}
	return &task{r: f, computeInstance: instance}, computeInstancesClient, volumesClient
}

func computeInstanceVolumesForTest(ids ...string) []*privatev1.ComputeInstanceVolume {
	volumes := make([]*privatev1.ComputeInstanceVolume, 0, len(ids))
	for index, id := range ids {
		diskKey := "boot"
		if index > 0 {
			diskKey = fmt.Sprintf("disk-%d", index)
		}
		volumes = append(volumes, privatev1.ComputeInstanceVolume_builder{
			DiskKey:  diskKey,
			VolumeId: id,
		}.Build())
	}
	return volumes
}

func volumeCleanupRecordForTest(instance *privatev1.ComputeInstance, id string, diskKeys ...string) *privatev1.Volume {
	prepared, err := prepareDiskRegistrations(instance)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	diskKey := "boot"
	if len(diskKeys) > 0 {
		diskKey = diskKeys[0]
	}
	var request *privatev1.VolumesCreateRequest
	for _, candidate := range prepared {
		if candidate.diskKey == diskKey {
			request = candidate.request
			break
		}
	}
	ExpectWithOffset(1, request).NotTo(BeNil())
	volume := registrationTestVolume(request, id, "system")
	volume.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
	return volume
}

func volumeGetResponseForTest(volume *privatev1.Volume) *privatev1.VolumesGetResponse {
	return privatev1.VolumesGetResponse_builder{Object: volume}.Build()
}

type volumeCleanupGetResult struct {
	volume *privatev1.Volume
	err    error
}

func volumeCleanupGetSequence(results ...volumeCleanupGetResult) func(
	context.Context,
	*privatev1.VolumesGetRequest,
) (*privatev1.VolumesGetResponse, error) {
	index := 0
	return func(context.Context, *privatev1.VolumesGetRequest) (*privatev1.VolumesGetResponse, error) {
		if index >= len(results) {
			return nil, status.Error(codes.Internal, "unexpected Volume Get")
		}
		result := results[index]
		index++
		if result.err != nil {
			return nil, result.err
		}
		return volumeGetResponseForTest(result.volume), nil
	}
}

var _ = Describe("delete", func() {
	const (
		ciID         = "test-ci-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "vm-test"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	DescribeTable("requires Get-confirmed absence on every existing finalizer release path",
		func(path string) {
			const volumeID = "volume-recorded"
			t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
			volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{
				err: status.Error(codes.NotFound, "Volume is absent"),
			})

			switch path {
			case "no hub":
			case "decommissioned hub":
				t.computeInstance.GetStatus().SetHub(hubID)
				t.r.hubCache = controllers.NewMockHubCache(ctrl)
				t.r.hubCache.(*controllers.MockHubCache).EXPECT().
					Get(gomock.Any(), hubID).
					Return(nil, controllers.ErrHubNotFound)
			case "missing Kubernetes object":
				t.computeInstance.GetStatus().SetHub(hubID)
				scheme := runtime.NewScheme()
				Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
				Expect(corev1.AddToScheme(scheme)).To(Succeed())
				fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
				hubCache := controllers.NewMockHubCache(ctrl)
				hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
					Namespace: hubNamespace,
					Client:    fakeClient,
				}, nil)
				t.r.hubCache = hubCache
			default:
				Fail("unexpected finalizer release path")
			}

			Expect(t.delete(ctx)).To(Succeed())
			Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
			Expect(volumesClient.getRequests).To(HaveLen(1))
			Expect(volumesClient.getRequests[0].GetId()).To(Equal(volumeID))
			Expect(volumesClient.deleteRequests).To(BeEmpty())
			Expect(volumesClient.createCalls).To(BeZero())
		},
		Entry("no Hub", "no hub"),
		Entry("decommissioned Hub", "decommissioned hub"),
		Entry("missing Kubernetes object", "missing Kubernetes object"),
	)

	It("does not begin Volume cleanup while the Kubernetes ComputeInstance still exists", func() {
		const volumeID = "volume-recorded"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		t.computeInstance.GetStatus().SetHub(hubID)

		cr := newComputeInstanceCR(diskRegistrationTestID, hubNamespace, crName, nil)
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		deleteCalled := false
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					deleteCalled = true
					return nil
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace,
			Client:    fakeClient,
		}, nil)
		t.r.hubCache = hubCache

		Expect(t.delete(ctx)).To(MatchError("kubernetes compute instance deletion is still in progress"))
		Expect(deleteCalled).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(BeEmpty())
		Expect(volumesClient.deleteRequests).To(BeEmpty())
	})

	It("does not begin Volume cleanup while automatic networking resources are terminating", func() {
		const volumeID = "volume-recorded"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		cleanup := &fakeWorkloadNetworkingCleanup{}
		t.r.networkingCleanup = cleanup

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(cleanup.calls).To(Equal(1))
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(BeEmpty())
		Expect(volumesClient.deleteRequests).To(BeEmpty())
	})

	It("deletes a recorded Volume and releases the parent only after Get returns NotFound", func() {
		const volumeID = "volume-recorded"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		volume := volumeCleanupRecordForTest(t.computeInstance, volumeID)
		deleting := proto.Clone(volume).(*privatev1.Volume)
		deleting.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_DELETING)
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: volume},
			volumeCleanupGetResult{volume: deleting},
		)
		volumesClient.delete = func(_ context.Context, request *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			Expect(request.GetId()).To(Equal(volumeID))
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(HaveLen(2))
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
		Expect(volumesClient.deleteRequests[0].GetId()).To(Equal(volumeID))
		Expect(t.computeInstance.GetStatus().GetVolumes()).To(Equal(computeInstanceVolumesForTest(volumeID)))
	})

	DescribeTable("waits while a Volume record is already deleting or deleted",
		func(state privatev1.VolumeState) {
			const volumeID = "volume-recorded"
			t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
			volume := volumeCleanupRecordForTest(t.computeInstance, volumeID)
			volume.GetStatus().SetState(state)
			volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{volume: volume})

			err := t.delete(ctx)
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
			Expect(volumesClient.deleteRequests).To(BeEmpty())
		},
		Entry("DELETING", privatev1.VolumeState_VOLUME_STATE_DELETING),
		Entry("DELETED but still visible", privatev1.VolumeState_VOLUME_STATE_DELETED),
	)

	It("does not treat Delete NotFound as absence when the follow-up Get is inconclusive", func() {
		const volumeID = "volume-recorded"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: volumeCleanupRecordForTest(t.computeInstance, volumeID)},
			volumeCleanupGetResult{err: status.Error(codes.Unavailable, "Get unavailable")},
		)
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return nil, status.Error(codes.NotFound, "already absent")
		}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(HaveLen(2))
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
	})

	It("checks for duplicate Volume IDs before issuing any cleanup calls", func() {
		disks := computeInstanceVolumesForTest("volume-shared", "volume-shared")
		t, _, volumes := newVolumeCleanupTask(disks, nil)
		Expect(controllers.IsRequeueable(t.delete(ctx))).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumes.getRequests).To(BeEmpty())
		Expect(volumes.deleteRequests).To(BeEmpty())
	})

	It("deletes only the Fulfillment-owned record from a mixed VM inventory", func() {
		disks := computeInstanceVolumesForTest("volume-boot", "volume-csi")
		disks[1].SetDiskKey("")
		t, _, volumes := newVolumeCleanupTask(disks, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
			}.Build(),
		})
		volumes.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: volumeCleanupRecordForTest(t.computeInstance, "volume-boot")},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "deleted")},
		)
		volumes.delete = func(_ context.Context, request *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			Expect(request.GetId()).To(Equal("volume-boot"))
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
		Expect(volumes.getRequests).To(HaveLen(2))
		Expect(volumes.deleteRequests).To(HaveLen(1))
	})

	It("requires Get NotFound for every recorded Volume ID", func() {
		firstID, secondID := "volume-boot", "volume-disk-1"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(firstID, secondID), nil)
		volumesClient.get = func(_ context.Context, request *privatev1.VolumesGetRequest) (*privatev1.VolumesGetResponse, error) {
			if request.GetId() == firstID {
				return nil, status.Error(codes.NotFound, "Volume is absent")
			}
			return volumeGetResponseForTest(volumeCleanupRecordForTest(t.computeInstance, secondID, "disk-1")), nil
		}
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(HaveLen(3))
		Expect(volumesClient.getRequests[0].GetId()).To(Equal(firstID))
		Expect(volumesClient.getRequests[1].GetId()).To(Equal(secondID))
		Expect(volumesClient.getRequests[2].GetId()).To(Equal(secondID))
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
		Expect(t.computeInstance.GetStatus().GetVolumes()).To(HaveLen(2))
		Expect(t.computeInstance.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal(firstID))
		Expect(t.computeInstance.GetStatus().GetVolumes()[1].GetVolumeId()).To(Equal(secondID))
	})

	It("releases only after Get reports every recorded Volume ID absent", func() {
		firstID, secondID := "volume-boot", "volume-disk-1"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(firstID, secondID), nil)
		volumesClient.get = func(_ context.Context, request *privatev1.VolumesGetRequest) (*privatev1.VolumesGetResponse, error) {
			Expect(request.GetId()).To(BeElementOf(firstID, secondID))
			return nil, status.Error(codes.NotFound, "Volume is absent")
		}

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
		Expect(volumesClient.getRequests).To(HaveLen(2))
		Expect(volumesClient.getRequests[0].GetId()).To(Equal(firstID))
		Expect(volumesClient.getRequests[1].GetId()).To(Equal(secondID))
		Expect(volumesClient.deleteRequests).To(BeEmpty())
	})

	It("retries a lost Delete response by checking the original ID before retrying", func() {
		const volumeID = "volume-recorded"
		t, computeInstancesClient, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{
			volume: volumeCleanupRecordForTest(t.computeInstance, volumeID),
		})
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return nil, status.Error(codes.Unavailable, "Delete response was lost")
		}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(t.computeInstance.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal(volumeID))

		volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{
			err: status.Error(codes.NotFound, "Volume is absent"),
		})
		restarted := &task{
			r:               t.r,
			computeInstance: proto.Clone(computeInstancesClient.object).(*privatev1.ComputeInstance),
		}
		Expect(restarted.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(restarted.computeInstance)).To(BeFalse())
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
		Expect(volumesClient.getRequests[1].GetId()).To(Equal(volumeID))
	})

	DescribeTable("fails closed when Get returns a record outside the parent scope or attribution",
		func(mutate func(*privatev1.Volume)) {
			const volumeID = "volume-recorded"
			t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
			volume := volumeCleanupRecordForTest(t.computeInstance, volumeID)
			mutate(volume)
			volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{volume: volume})

			err := t.delete(ctx)
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
			Expect(volumesClient.deleteRequests).To(BeEmpty())
		},
		Entry("foreign tenant", func(volume *privatev1.Volume) {
			volume.GetMetadata().SetTenant("tenant-b")
		}),
		Entry("foreign project", func(volume *privatev1.Volume) {
			volume.GetMetadata().SetProject("project-b")
		}),
		Entry("unexpected creator", func(volume *privatev1.Volume) {
			volume.GetMetadata().SetCreator("tenant-user")
		}),
		Entry("name belongs to a different parent or disk", func(volume *privatev1.Volume) {
			volume.GetMetadata().SetName("ci-another-parent-boot")
		}),
	)

	DescribeTable("keeps the parent finalizer when Get is not authoritative",
		func(code codes.Code) {
			const volumeID = "volume-recorded"
			t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
			volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{
				err: status.Error(code, "Volume lookup failed"),
			})

			err := t.delete(ctx)
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
			Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
			Expect(volumesClient.deleteRequests).To(BeEmpty())
		},
		Entry("authorization denied", codes.PermissionDenied),
		Entry("service unavailable", codes.Unavailable),
		Entry("deadline exceeded", codes.DeadlineExceeded),
	)

	It("keeps the parent finalizer when Delete is denied", func() {
		const volumeID = "volume-recorded"
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(volumeID), nil)
		volumesClient.get = volumeCleanupGetSequence(volumeCleanupGetResult{
			volume: volumeCleanupRecordForTest(t.computeInstance, volumeID),
		})
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return nil, status.Error(codes.PermissionDenied, "Delete denied")
		}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(HaveLen(1))
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
	})

	DescribeTable("does not create or block on known non-committed cancellation states",
		func(state privatev1.ComputeInstanceVolumeRegistration_State) {
			t, _, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
				privatev1.ComputeInstanceVolumeRegistration_builder{DiskKey: "boot", State: state}.Build(),
			})

			Expect(t.delete(ctx)).To(Succeed())
			Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
			Expect(volumesClient.listRequests).To(BeEmpty())
			Expect(volumesClient.getRequests).To(BeEmpty())
			Expect(volumesClient.deleteRequests).To(BeEmpty())
			Expect(volumesClient.createCalls).To(BeZero())
		},
		Entry("never attempted", privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED),
		Entry("known non-commit", privatev1.ComputeInstanceVolumeRegistration_STATE_NON_COMMITTED_FAILURE),
	)

	It("preserves legacy deletion when registration state and recorded IDs are absent", func() {
		t, _, volumesClient := newVolumeCleanupTask(nil, nil)

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
		Expect(volumesClient.listRequests).To(BeEmpty())
		Expect(volumesClient.getRequests).To(BeEmpty())
		Expect(volumesClient.deleteRequests).To(BeEmpty())
		Expect(volumesClient.createCalls).To(BeZero())
	})

	It("fails closed on an empty persisted Volume ID", func() {
		t, _, volumesClient := newVolumeCleanupTask(computeInstanceVolumesForTest(""), nil)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.getRequests).To(BeEmpty())
		Expect(volumesClient.deleteRequests).To(BeEmpty())
	})

	It("recovers and deletes the original uncertain registration without creating a replacement", func() {
		const recoveredID = "volume-original"
		t, computeInstancesClient, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		prepared, err := prepareDiskRegistrations(t.computeInstance)
		Expect(err).NotTo(HaveOccurred())
		recovered := registrationTestVolume(prepared[0].request, recoveredID, "system")
		recovered.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		volumesClient.list = func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse([]*privatev1.Volume{recovered}, 1), nil
		}
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: recovered},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "Volume is absent")},
		)
		volumesClient.delete = func(_ context.Context, request *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			Expect(request.GetId()).To(Equal(recoveredID))
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
		Expect(computeInstancesClient.object.GetStatus().GetVolumes()).To(HaveLen(1))
		Expect(computeInstancesClient.object.GetStatus().GetVolumes()[0].GetDiskKey()).To(Equal("boot"))
		Expect(computeInstancesClient.object.GetStatus().GetVolumes()[0].GetVolumeId()).To(Equal(recoveredID))
		Expect(computeInstancesClient.object.GetStatus().GetVolumeRegistration()[0].GetState()).To(
			Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))
		Expect(volumesClient.createCalls).To(BeZero())
		Expect(volumesClient.listRequests).To(HaveLen(1))
		Expect(volumesClient.deleteRequests).To(HaveLen(1))
	})

	It("blocks cleanup when the post-recovery read contains an unknown disk key", func() {
		deleting, computeClient, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		computeClient.beforeGet = func(call int) {
			if call == 3 {
				computeClient.object.GetStatus().GetVolumeRegistration()[0].SetDiskKey("other")
				computeClient.object.GetStatus().GetVolumeRegistration()[0].SetState(
					privatev1.ComputeInstanceVolumeRegistration_STATE_NEVER_ATTEMPTED)
			}
		}

		err := deleting.releaseFinalizerAfterVolumeCleanup(context.Background(), deleting.removeFinalizer)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("unknown disk")))
		Expect(computeClient.getCalls).To(Equal(3))
		Expect(hasFinalizer(deleting.computeInstance)).To(BeTrue())
		Expect(volumesClient.createCalls).To(BeZero())
		Expect(volumesClient.deleteRequests).To(BeEmpty())
	})

	It("retains an uncertain registration when recovery finds no record", func() {
		t, _, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
		Expect(volumesClient.listRequests).To(HaveLen(1))
		Expect(volumesClient.createCalls).To(BeZero())
		Expect(volumesClient.getRequests).To(BeEmpty())
		Expect(t.computeInstance.GetStatus().GetVolumeRegistration()[0].GetState()).To(
			Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN))
	})

	It("should remove finalizer when K8s object doesn't exist", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		t := newTaskForDelete(ciID, hubID, hubCache)
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
	})

	It("should retain the finalizer while automatic networking resources are terminating", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
		}, nil)
		t := newTaskForDelete(ciID, hubID, hubCache)
		cleanup := &fakeWorkloadNetworkingCleanup{}
		t.r.networkingCleanup = cleanup

		Expect(t.delete(ctx)).To(MatchError(ContainSubstring("automatic workload networking resources are still terminating")))
		Expect(cleanup.calls).To(Equal(1))
		Expect(cleanup.workloadID).To(Equal(ciID))
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newComputeInstanceCR(ciID, hubNamespace, crName, nil)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		deleteCalled := false
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
					deleteCalled = true
					return nil
				},
			}).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		t := newTaskForDelete(ciID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(MatchError("kubernetes compute instance deletion is still in progress"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(deleteCalled).To(BeTrue())
		// Finalizer should NOT be removed — K8s object still exists
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newComputeInstanceCR(ciID, hubNamespace, crName, &now)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		deleteCalled := false
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
					deleteCalled = true
					return nil
				},
			}).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil)

		t := newTaskForDelete(ciID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(MatchError("kubernetes compute instance deletion is still in progress"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(deleteCalled).To(BeFalse())
		// Finalizer should NOT be removed — K8s object still being deleted
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(ciID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		// Finalizer should NOT be removed on error
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		// This test verifies the core behavior: when a hub is decommissioned/deleted,
		// the reconciler removes its finalizer to allow the compute instance to be archived.
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(ciID, hubID, hubCache)
		Expect(hasFinalizer(t.computeInstance)).To(BeTrue())

		err := t.delete(ctx)
		// Should return nil (not propagate the error)
		Expect(err).ToNot(HaveOccurred())
		// Finalizer should be removed to allow archiving
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
	})

	It("should remove finalizer when no hub is assigned", func() {
		ci := privatev1.ComputeInstance_builder{
			Id: ciID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				// No hub assigned
			}.Build(),
		}.Build()

		f := &function{
			logger:            logger,
			networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true},
		}

		t := &task{
			r:               f,
			computeInstance: ci,
		}

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.computeInstance)).To(BeFalse())
	})
})

// The pass bumps the version through a registration update before its finalizer write is rejected; the retry must
// converge without repeating the registration write.
var _ = Describe("finalizer removal conflict on delete", func() {
	It("retries a rejected finalizer removal from a fresh read and converges", func() {
		ctx := context.Background()
		const recoveredID = "volume-original"
		t, computeInstancesClient, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		f := t.r
		f.maskCalculator = masks.NewCalculator().Build()

		prepared, err := prepareDiskRegistrations(t.computeInstance)
		Expect(err).NotTo(HaveOccurred())
		recovered := registrationTestVolume(prepared[0].request, recoveredID, "system")
		recovered.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		volumesClient.list = func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse([]*privatev1.Volume{recovered}, 1), nil
		}
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: recovered},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "Volume is absent")},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "Volume is absent")},
		)
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		// Update 1 resolves the registration; update 2, the finalizer removal, is rejected.
		computeInstancesClient.failBeforeUpdateCalls = map[int]error{
			2: status.Error(codes.Aborted, "object has been modified"),
		}

		startVersion := t.computeInstance.GetMetadata().GetVersion()
		err = f.run(ctx, t.computeInstance)
		Expect(err).To(HaveOccurred())
		Expect(controllers.IsConflict(err)).To(BeTrue())
		Expect(computeInstancesClient.updateRequests).To(HaveLen(2))
		Expect(computeInstancesClient.updateRequests[0].GetLock()).To(BeTrue())
		Expect(computeInstancesClient.updateRequests[1].GetUpdateMask().GetPaths()).To(Equal([]string{"metadata.finalizers"}))
		Expect(computeInstancesClient.updateRequests[1].GetObject().GetMetadata().GetVersion()).To(
			Equal(computeInstancesClient.object.GetMetadata().GetVersion()),
			"the removal must carry the version of the read that followed the recovery")
		Expect(computeInstancesClient.updateRequests[1].GetObject().GetMetadata().GetFinalizers()).ToNot(
			ContainElement(finalizers.Controller))

		// The retry starts from a fresh read with the registration already resolved.
		freshResponse, err := computeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{
			Id: t.computeInstance.GetId(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		fresh := freshResponse.GetObject()
		Expect(fresh.GetMetadata().GetVersion()).To(BeNumerically(">", startVersion))
		Expect(fresh.GetStatus().GetVolumeRegistration()[0].GetState()).To(
			Equal(privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED))
		Expect(fresh.GetStatus().GetVolumes()).To(HaveLen(1))

		err = f.run(ctx, fresh)
		Expect(err).NotTo(HaveOccurred())
		Expect(computeInstancesClient.updateRequests).To(HaveLen(3))
		final := computeInstancesClient.updateRequests[2]
		Expect(final.GetUpdateMask().GetPaths()).To(ContainElement("metadata.finalizers"))
		Expect(final.GetUpdateMask().GetPaths()).ToNot(ContainElement(HavePrefix("status.volume")))
		Expect(final.GetObject().GetMetadata().GetFinalizers()).ToNot(ContainElement(finalizers.Controller))
		Expect(final.GetObject().GetMetadata().GetVersion()).To(Equal(fresh.GetMetadata().GetVersion()))
		Expect(volumesClient.createCalls).To(BeZero())
	})

	// The release must use the list and version read after the recovery, so another writer's finalizer is kept.
	It("removes the finalizer in the pass that recovers a registration, from the list read after the recovery", func() {
		ctx := context.Background()
		const (
			recoveredID = "volume-original"
			foreign     = "test.osac.io/foreign"
		)
		t, computeInstancesClient, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		f := t.r
		f.maskCalculator = masks.NewCalculator().Build()
		computeInstancesClient.checkFinalizers = true

		prepared, err := prepareDiskRegistrations(t.computeInstance)
		Expect(err).NotTo(HaveOccurred())
		recovered := registrationTestVolume(prepared[0].request, recoveredID, "system")
		recovered.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		volumesClient.list = func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse([]*privatev1.Volume{recovered}, 1), nil
		}
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: recovered},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "Volume is absent")},
			volumeCleanupGetResult{err: status.Error(codes.NotFound, "Volume is absent")},
		)
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		// Another writer adds a finalizer after the pass read the object.
		stored := computeInstancesClient.object.GetMetadata()
		stored.SetFinalizers([]string{finalizers.Controller, foreign})
		stored.SetVersion(stored.GetVersion() + 1)

		err = f.run(ctx, t.computeInstance)

		Expect(err).NotTo(HaveOccurred())
		Expect(computeInstancesClient.updateRequests).To(HaveLen(2))
		Expect(computeInstancesClient.updateRequests[0].GetLock()).To(BeTrue())
		Expect(computeInstancesClient.updateRequests[1].GetUpdateMask().GetPaths()).To(Equal([]string{"metadata.finalizers"}))
		Expect(computeInstancesClient.object.GetMetadata().GetFinalizers()).To(ConsistOf(foreign))
	})

	// When the Volume record outlives the recovery the pass has nothing to release, so it writes nothing after the
	// recovery itself, even though another writer changed the finalizers and the version in the meantime.
	It("writes nothing after a recovery whose Volume cleanup is still pending", func() {
		ctx := context.Background()
		const (
			recoveredID = "volume-original"
			foreign     = "test.osac.io/foreign"
		)
		t, computeInstancesClient, volumesClient := newVolumeCleanupTask(nil, []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_UNKNOWN,
			}.Build(),
		})
		f := t.r
		f.maskCalculator = masks.NewCalculator().Build()
		computeInstancesClient.checkFinalizers = true

		prepared, err := prepareDiskRegistrations(t.computeInstance)
		Expect(err).NotTo(HaveOccurred())
		recovered := registrationTestVolume(prepared[0].request, recoveredID, "system")
		recovered.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
		volumesClient.list = func(context.Context, *privatev1.VolumesListRequest) (*privatev1.VolumesListResponse, error) {
			return registrationTestListResponse([]*privatev1.Volume{recovered}, 1), nil
		}
		// The record stays visible after Delete, so the cleanup is pending.
		volumesClient.get = volumeCleanupGetSequence(
			volumeCleanupGetResult{volume: recovered},
			volumeCleanupGetResult{volume: recovered},
		)
		volumesClient.delete = func(context.Context, *privatev1.VolumesDeleteRequest) (*privatev1.VolumesDeleteResponse, error) {
			return privatev1.VolumesDeleteResponse_builder{}.Build(), nil
		}

		stored := computeInstancesClient.object.GetMetadata()
		stored.SetFinalizers([]string{finalizers.Controller, foreign})
		stored.SetVersion(stored.GetVersion() + 1)

		err = f.run(ctx, t.computeInstance)

		Expect(err).To(MatchError(ContainSubstring("volume records are still present")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(controllers.IsConflict(err)).To(BeFalse())
		Expect(volumesClient.deleteRequests).To(HaveLen(1), "the cleanup must have asked for the deletion")
		Expect(computeInstancesClient.updateRequests).To(HaveLen(1), "only the recovery may write")
		Expect(computeInstancesClient.updateRequests[0].GetLock()).To(BeTrue())
		Expect(computeInstancesClient.object.GetMetadata().GetFinalizers()).To(ConsistOf(finalizers.Controller, foreign))
		Expect(t.computeInstance.GetMetadata().GetFinalizers()).To(ConsistOf(finalizers.Controller),
			"the pass must not copy another writer's finalizers before a release")
	})
})

var _ = Describe("buildSpec network attachments", func() {
	It("copies the API IDs of the Subnet and SecurityGroups to the CR", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		instanceTypes := NewMockInstanceTypesClient(ctrl)
		instanceTypes.EXPECT().Get(gomock.Any(), gomock.Any()).Return(privatev1.InstanceTypesGetResponse_builder{
			Object: privatev1.InstanceType_builder{Spec: privatev1.InstanceTypeSpec_builder{}.Build()}.Build(),
		}.Build(), nil).AnyTimes()
		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: instanceTypes,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-instance",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{
							Subnet: &privatev1.SubnetLocalReference{Id: "subnet-id-1"},
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{
								{Id: "sg-id-1"},
								{Id: "sg-id-2"},
							},
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		spec, err := t.buildSpec(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(spec.NetworkAttachments).To(HaveLen(1))
		Expect(spec.NetworkAttachments[0].SubnetRef).To(Equal("subnet-id-1"))
		Expect(spec.NetworkAttachments[0].SecurityGroupRefs).To(Equal([]string{"sg-id-1", "sg-id-2"}))
	})
})

var _ = Describe("ensureUserDataSecret", func() {
	const (
		ciID         = "test-ci-user-data"
		hubNamespace = "test-ns"
		crName       = "vm-test"
		crUID        = "test-uid-123"
	)

	var (
		ctx   context.Context
		owner *osacv1alpha1.ComputeInstance
	)

	BeforeEach(func() {
		ctx = context.Background()
		owner = &osacv1alpha1.ComputeInstance{
			Namespace: hubNamespace,
			Name:      crName,
			UID:       crUID,
		}
	})

	It("should create a Secret with owner reference, labels, and content", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		t := &task{
			r: &function{logger: logger},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: ciID,
				Spec: privatev1.ComputeInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config\npackages:\n  - vim")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())

		secret := &unstructured.Unstructured{}
		secret.SetGroupVersionKind(gvks.Secret)
		err = fakeClient.Get(ctx, clnt.ObjectKey{
			Namespace: hubNamespace,
			Name:      ciID + userDataSecretSuffix,
		}, secret)
		Expect(err).ToNot(HaveOccurred())

		stringData, _, _ := unstructured.NestedMap(secret.Object, "stringData")
		Expect(stringData[controllers.UserDataSecretKey]).To(Equal("#cloud-config\npackages:\n  - vim"))

		Expect(secret.GetLabels()[labels.ComputeInstanceUuid]).To(Equal(ciID))

		ownerRefs := secret.GetOwnerReferences()
		Expect(ownerRefs).To(HaveLen(1))
		Expect(ownerRefs[0].Name).To(Equal(crName))
		Expect(ownerRefs[0].UID).To(Equal(owner.GetUID()))
		Expect(ownerRefs[0].Kind).To(Equal("ComputeInstance"))
	})

	It("keeps explicit opt-out free of user-data Secrets and references across reconciliations", func() {
		const hubID = "user-data-hub"
		ctrl := gomock.NewController(GinkgoT())
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil).Times(2)
		instanceTypes := NewMockInstanceTypesClient(ctrl)
		instanceTypes.EXPECT().Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(), nil).Times(2)
		t := &task{
			r: &function{logger: logger, hubCache: hubCache, instanceTypesClient: instanceTypes, secretsClient: NewMockSecretsClient(ctrl)},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: ciID,
				Metadata: privatev1.Metadata_builder{
					Tenant:     "tenant-a",
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:       privatev1.ComputeInstanceTemplateReference_builder{Id: "osac.templates.ocp_virt_vm"}.Build(),
					InstanceType:   &privatev1.InstanceTypeReference{Name: "standard-2-4"},
					UserDataSource: privatev1.UserDataSource_builder{}.Build(),
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{Hub: hubID}.Build(),
			}.Build(),
		}
		By("checking initial and repeated reconciliation without user data")
		for range 2 {
			Expect(t.update(ctx)).To(Succeed())
			instances := &osacv1alpha1.ComputeInstanceList{}
			Expect(hubClient.List(ctx, instances, clnt.InNamespace(hubNamespace))).To(Succeed())
			Expect(instances.Items).To(HaveLen(1))
			Expect(instances.Items[0].Spec.UserDataSecretRef).To(BeNil())
			Expect(instances.Items[0].Spec.UserDataFulfillmentSecretRef).To(BeNil())
			secrets := &corev1.SecretList{}
			Expect(hubClient.List(ctx, secrets, clnt.InNamespace(hubNamespace))).To(Succeed())
			Expect(secrets.Items).To(BeEmpty())
			Expect(t.computeInstance.GetSpec().HasUserDataSource()).To(BeTrue())
		}
	})

	It("migrates the projected inline reference to Fulfillment without retrieving or staging its payload", func() {
		const hubID = "user-data-hub"
		ctrl := gomock.NewController(GinkgoT())
		owner.Labels = map[string]string{labels.ComputeInstanceUuid: ciID}
		owner.Spec.UserDataSecretRef = &corev1.LocalObjectReference{Name: ciID + userDataSecretSuffix}
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		hubClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil).Times(2)
		instanceTypes := NewMockInstanceTypesClient(ctrl)
		instanceTypes.EXPECT().Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build(),
			}.Build(), nil).Times(2)
		t := &task{
			r: &function{logger: logger, hubCache: hubCache, instanceTypesClient: instanceTypes, secretsClient: NewMockSecretsClient(ctrl)},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: ciID,
				Metadata: privatev1.Metadata_builder{
					Tenant:     "tenant-a",
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     privatev1.ComputeInstanceTemplateReference_builder{Id: "osac.templates.ocp_virt_vm"}.Build(),
					InstanceType: &privatev1.InstanceTypeReference{Name: "standard-2-4"},
					UserDataSource: privatev1.UserDataSource_builder{
						Secret: privatev1.SecretLocalReference_builder{Id: "source-secret-id"}.Build(),
					}.Build(),
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{Hub: hubID}.Build(),
			}.Build(),
		}
		for range 2 {
			Expect(t.update(ctx)).To(Succeed())
			stored := &osacv1alpha1.ComputeInstance{}
			Expect(hubClient.Get(ctx, clnt.ObjectKeyFromObject(owner), stored)).To(Succeed())
			Expect(stored.Spec.UserDataFulfillmentSecretRef).To(Equal(&osacv1alpha1.FulfillmentSecretReference{ID: "source-secret-id"}))
			Expect(stored.Spec.UserDataSecretRef).To(BeNil())
		}
		stagedSecret := clnt.ObjectKey{Namespace: hubNamespace, Name: ciID + userDataSecretSuffix}
		Expect(apierrors.IsNotFound(hubClient.Get(ctx, stagedSecret, &corev1.Secret{}))).To(BeTrue())
	})

	It("should preserve user data when Secret already exists", func() {
		existingSecret := &corev1.Secret{
			Namespace: hubNamespace, Name: ciID + userDataSecretSuffix,
			StringData: map[string]string{controllers.UserDataSecretKey: "old-data"},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingSecret).
			Build()

		t := &task{
			r: &function{logger: logger},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: ciID,
				Spec: privatev1.ComputeInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("some-data")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
		secret := &corev1.Secret{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKey{Namespace: hubNamespace, Name: ciID + userDataSecretSuffix}, secret)).To(Succeed())
		Expect(secret.StringData[controllers.UserDataSecretKey]).To(Equal("old-data"))
	})

	It("should propagate error when Secret creation fails", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return errors.New("create failed")
				},
			}).
			Build()

		t := &task{
			r: &function{logger: logger},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: ciID,
				Spec: privatev1.ComputeInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("some-data")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("create failed"))
	})

	It("should not create a Secret when user data is absent", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		t := &task{
			r: &function{logger: logger},
			computeInstance: privatev1.ComputeInstance_builder{
				Id:   ciID,
				Spec: privatev1.ComputeInstanceSpec_builder{}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
	})
})

var _ = Describe("setReconciliationFailed", func() {
	It("should set state to FAILED and update PROVISIONED condition", func() {
		ci := privatev1.ComputeInstance_builder{
			Id: "test-ci-fail",
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
			}.Build(),
		}.Build()

		t := &task{
			r:               &function{logger: logger},
			computeInstance: ci,
		}

		reconcileErr := errors.New("spec.runStrategy: Unsupported value: \"\": supported values: \"Always\", \"Halted\"")
		t.setReconciliationFailed(reconcileErr)

		Expect(ci.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(ci.GetStatus().GetStateTransitionTime()).ToNot(BeNil())
		Expect(ci.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally("~", time.Now(), time.Second))

		var provisionedCondition *privatev1.ComputeInstanceCondition
		for _, c := range ci.GetStatus().GetConditions() {
			if c.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
				provisionedCondition = c
				break
			}
		}
		Expect(provisionedCondition).ToNot(BeNil())
		Expect(provisionedCondition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(provisionedCondition.GetReason()).To(Equal("ReconciliationFailed"))
		Expect(provisionedCondition.GetMessage()).To(ContainSubstring("runStrategy"))
	})

	It("should create status if not present", func() {
		ci := privatev1.ComputeInstance_builder{
			Id: "test-ci-no-status",
		}.Build()

		t := &task{
			r:               &function{logger: logger},
			computeInstance: ci,
		}

		t.setReconciliationFailed(errors.New("hub not found"))

		Expect(ci.HasStatus()).To(BeTrue())
		Expect(ci.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(ci.GetStatus().GetStateTransitionTime()).ToNot(BeNil())
	})

	It("should preserve state_transition_time on repeated failures", func() {
		originalTime := timestamppb.New(time.Now().Add(-10 * time.Minute))
		ci := privatev1.ComputeInstance_builder{
			Id: "test-ci-repeated-fail",
			Status: privatev1.ComputeInstanceStatus_builder{
				State:               privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED,
				StateTransitionTime: originalTime,
			}.Build(),
		}.Build()

		t := &task{
			r:               &function{logger: logger},
			computeInstance: ci,
		}

		t.setReconciliationFailed(errors.New("still failing"))

		Expect(ci.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(ci.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(originalTime.AsTime()))
	})

	It("should backfill state_transition_time when FAILED status has nil timestamp", func() {
		ci := privatev1.ComputeInstance_builder{
			Id: "test-ci-failed-nil-timestamp",
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED,
			}.Build(),
		}.Build()

		t := &task{
			r:               &function{logger: logger},
			computeInstance: ci,
		}

		t.setReconciliationFailed(errors.New("failing again"))

		Expect(ci.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))
		Expect(ci.GetStatus().GetStateTransitionTime()).ToNot(BeNil())
		Expect(ci.GetStatus().GetStateTransitionTime().AsTime()).To(BeTemporally("~", time.Now(), time.Second))
	})

	It("should update existing PROVISIONED condition rather than creating duplicate", func() {
		reason := "WaitingForVM"
		message := "initial state"
		ci := privatev1.ComputeInstance_builder{
			Id: "test-ci-existing-condition",
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Conditions: []*privatev1.ComputeInstanceCondition{
					privatev1.ComputeInstanceCondition_builder{
						Type:    privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
						Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
						Reason:  &reason,
						Message: &message,
					}.Build(),
				},
			}.Build(),
		}.Build()

		t := &task{
			r:               &function{logger: logger},
			computeInstance: ci,
		}

		t.setReconciliationFailed(errors.New("create failed"))

		conditions := ci.GetStatus().GetConditions()
		provisionedCount := 0
		for _, c := range conditions {
			if c.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
				provisionedCount++
				Expect(c.GetReason()).To(Equal("ReconciliationFailed"))
				Expect(c.GetMessage()).To(ContainSubstring("create failed"))
			}
		}
		Expect(provisionedCount).To(Equal(1))
	})
})

var _ = Describe("hub persistence", func() {
	const (
		computeInstanceID = "test-ci-hub"
		tenantName        = "test-tenant"
		hubID             = "test-hub-123"
		hubNamespace      = "hub-123-ns"
	)

	var (
		ctx  context.Context
		ctrl *gomock.Controller
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("should not create CR when no hubs available", func() {

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)

		// Mock the hubs list returning empty — no hubs available
		hubsClient := controllers.NewMockHubsClient(ctrl)
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{},
			}, nil)

		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		computeInstance := privatev1.ComputeInstance_builder{
			Id: computeInstanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   "", // Empty - needs hub selection
			}.Build(),
		}.Build()

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			maskCalculator:         nil,
		}

		err := f.run(ctx, computeInstance)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("there are no hubs"))

		// Verify status was set to FAILED with error details
		Expect(computeInstance.GetStatus().GetState()).To(Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED))

		// Verify ComputeInstance was NOT created
		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty(), "ComputeInstance should NOT be created when no hubs available")
	})

	It("skips hub selection and preserves disk status when already set", func() {

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		// Hub selection should NOT be called (status.hub already set)
		// No call to hubsClient.List expected
		hubsClient := controllers.NewMockHubsClient(ctrl)
		volumes := []*privatev1.ComputeInstanceVolume{
			privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-reconcile"}.Build(),
		}
		registrations := []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
			}.Build(),
		}

		// Neither the handoff save nor the final update should change hub or disk IDs.
		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				// Verify status.hub is NOT in the field mask (already set, no update needed)
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.volumes"))
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.volume_registration"))
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
				}.Build(),
			}.Build(), nil).
			AnyTimes()

		computeInstance := privatev1.ComputeInstance_builder{
			Id: computeInstanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
				BootDisk: privatev1.ComputeInstanceDisk_builder{
					SizeGib:     proto.Int32(20),
					StorageTier: privatev1.StorageTierReference_builder{Id: "boot-tier-id", Name: "fast"}.Build(),
				}.Build(),
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State:              privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:                hubID, // Hub already set
				Volumes:            volumes,
				VolumeRegistration: registrations,
			}.Build(),
		}.Build()
		computeInstancesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			AnyTimes().
			Return(privatev1.ComputeInstancesGetResponse_builder{Object: computeInstance}.Build(), nil)

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			volumesClient:          &registrationVolumesClient{},
			storageTiersClient:     diskRegistrationTestTiersClient{},
			storageBackendsClient: diskRegistrationTestBackendsClient{specs: map[string]*privatev1.StorageBackendSpec{
				"boot-tier-id": {Provider: "lvms"},
			}},
			hubsClient:          hubsClient,
			instanceTypesClient: mockInstanceTypesClient,
			maskCalculator:      nil,
		}

		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())
		Expect(computeInstance.GetStatus().GetVolumes()).To(Equal(volumes))
		Expect(computeInstance.GetStatus().GetVolumeRegistration()).To(Equal(registrations))

		// Verify ComputeInstance was created on the existing hub
		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})

	It("should select the hub and create the CR in the same reconcile, then adopt it", func() {

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)
		// First reconcile: select random hub
		hubsClient.EXPECT().
			List(gomock.Any(), gomock.Any()).
			Return(&privatev1.HubsListResponse{
				Items: []*privatev1.Hub{
					privatev1.Hub_builder{Id: hubID}.Build(),
				},
			}, nil)

		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
				}.Build(),
			}.Build(), nil).
			AnyTimes()

		computeInstance := privatev1.ComputeInstance_builder{
			Id: computeInstanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   "", // Empty initially
			}.Build(),
		}.Build()

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			instanceTypesClient:    mockInstanceTypesClient,
			maskCalculator:         nil,
		}

		// First reconcile: hub is empty, selects the hub and creates the CR
		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())
		Expect(computeInstance.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		// Second reconcile: the existing CR is patched, not duplicated
		computeInstance.GetStatus().SetHub(hubID)

		err = f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		// CR should now exist
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})

	It("preserves disk status while persisting the deletion finalizer", func() {
		volumes := []*privatev1.ComputeInstanceVolume{
			privatev1.ComputeInstanceVolume_builder{DiskKey: "boot", VolumeId: "volume-deleting"}.Build(),
		}
		registrations := []*privatev1.ComputeInstanceVolumeRegistration{
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "boot",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_RESOLVED,
			}.Build(),
			privatev1.ComputeInstanceVolumeRegistration_builder{
				DiskKey: "disk-1",
				State:   privatev1.ComputeInstanceVolumeRegistration_STATE_NON_COMMITTED_FAILURE,
			}.Build(),
		}
		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.volumes"))
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.volume_registration"))
				Expect(req.GetObject().GetStatus().GetVolumes()).To(Equal(volumes))
				Expect(req.GetObject().GetStatus().GetVolumeRegistration()).To(Equal(registrations))
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			})

		metadata := privatev1.Metadata_builder{
			Tenant:     tenantName,
			Finalizers: []string{finalizers.Controller},
		}.Build()
		metadata.SetDeletionTimestamp(timestamppb.Now())
		computeInstance := privatev1.ComputeInstance_builder{
			Id:       computeInstanceID,
			Metadata: metadata,
			Spec:     privatev1.ComputeInstanceSpec_builder{}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				Volumes:            volumes,
				VolumeRegistration: registrations,
			}.Build(),
		}.Build()
		f := &function{
			logger:                 logger,
			computeInstancesClient: computeInstancesClient,
			volumesClient: &volumeCleanupTestClient{
				get: volumeCleanupGetSequence(volumeCleanupGetResult{
					err: status.Error(codes.NotFound, "Volume is absent"),
				}),
			},
			networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true},
		}

		Expect(f.run(ctx, computeInstance)).To(Succeed())
		Expect(computeInstance.GetMetadata().GetFinalizers()).To(BeEmpty())
	})
})

var _ = Describe("instance_type resolution in reconciler", func() {
	const (
		hubNamespace = "test-ns"
		subnetID     = "test-subnet"
	)

	var (
		ctx        context.Context
		ctrl       *gomock.Controller
		fakeClient clnt.Client
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		subnetCR := &osacv1alpha1.Subnet{
			Namespace: hubNamespace,
			Name:      "test-sn",
			Labels:    map[string]string{labels.SubnetUuid: subnetID},
		}

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		fakeClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(subnetCR).
			Build()
	})

	It("resolves instance_type to vCPUs/memory_gib on CR spec", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "test-type",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 8,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: mockInstanceTypesClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-instance-it",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		spec, err := t.buildSpec(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(spec.VCPUs).To(Equal(int32(4)))
		Expect(spec.MemoryGiB).To(Equal(int32(8)))
	})

	It("resolves instance_type gpu fields onto CR spec", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "gpu-a100-8core",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     8,
						MemoryGib: 64,
						Gpu: privatev1.GpuSpec_builder{
							PciDeviceSelector: "10DE:20B0",
							ResourceName:      "nvidia.com/A100",
							Count:             1,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: mockInstanceTypesClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-gpu-instance",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "gpu-a100-8core"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		spec, err := t.buildSpec(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(spec.VCPUs).To(Equal(int32(8)))
		Expect(spec.MemoryGiB).To(Equal(int32(64)))
		Expect(spec.Gpu).ToNot(BeNil())
		Expect(spec.Gpu.PciDeviceSelector).To(Equal("10DE:20B0"))
		Expect(spec.Gpu.ResourceName).To(Equal("nvidia.com/A100"))
		Expect(spec.Gpu.Count).To(Equal(int32(1)))
	})

	It("leaves gpu nil when InstanceType has no gpu", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "standard-4-8",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 8,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: mockInstanceTypesClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-no-gpu-instance",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "standard-4-8"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		spec, err := t.buildSpec(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(spec.VCPUs).To(Equal(int32(4)))
		Expect(spec.MemoryGiB).To(Equal(int32(8)))
		Expect(spec.Gpu).To(BeNil())
	})

	It("gpu stamping is idempotent", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "gpu-a100-8core",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     8,
						MemoryGib: 64,
						Gpu: privatev1.GpuSpec_builder{
							PciDeviceSelector: "10DE:20B0",
							ResourceName:      "nvidia.com/A100",
							Count:             2,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(), nil).
			Times(2)

		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: mockInstanceTypesClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-idempotent-gpu",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "gpu-a100-8core"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		spec1, err := t.buildSpec(ctx)
		Expect(err).ToNot(HaveOccurred())

		spec2, err := t.buildSpec(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(spec1.Gpu).ToNot(BeNil())
		Expect(spec2.Gpu).ToNot(BeNil())
		Expect(*spec1.Gpu).To(Equal(*spec2.Gpu))
	})

	It("returns error when instance_type is empty", func() {
		t := &task{
			r: &function{
				logger: logger,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-empty-it",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template: &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		_, err := t.buildSpec(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no instance_type set"))
	})

	It("sets osac.io/instance-type-name label on CR when instance_type is set", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "test-type",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 8,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), "test-hub").
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)

		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		computeInstance := privatev1.ComputeInstance_builder{
			Id: "test-instance-label",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
				InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
				},
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   "test-hub",
			}.Build(),
		}.Build()

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			networkingHubReader:    readyComputeNetworkingHubReader("test-hub", hubNamespace, fakeClient),
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			instanceTypesClient:    mockInstanceTypesClient,
			maskCalculator:         nil,
		}

		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		// Verify the CR was created with the label
		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.InstanceTypeName, "test-type"))
	})

	It("updates osac.io/instance-type-name label on CR when instance_type changes", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "test-type",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 8,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), "test-hub").
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)

		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		// Seed an existing CR reconciled toward the previous type:
		existingCR := &osacv1alpha1.ComputeInstance{
			Namespace: hubNamespace,
			Name:      "existing-vm",
			Labels: map[string]string{
				labels.ComputeInstanceUuid: "test-instance-label-update",
				labels.InstanceTypeName:    "old-type",
			},
			Spec: osacv1alpha1.ComputeInstanceSpec{
				TemplateID: "osac.templates.ocp_virt_vm",
				VCPUs:      2,
				MemoryGiB:  4,
				NetworkAttachments: []osacv1alpha1.ComputeNetworkAttachment{
					{SubnetRef: "test-sn"},
				},
			},
		}
		Expect(fakeClient.Create(ctx, existingCR)).To(Succeed())

		computeInstance := privatev1.ComputeInstance_builder{
			Id: "test-instance-label-update",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
				InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
				},
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   "test-hub",
			}.Build(),
		}.Build()

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			networkingHubReader:    readyComputeNetworkingHubReader("test-hub", hubNamespace, fakeClient),
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			instanceTypesClient:    mockInstanceTypesClient,
			maskCalculator:         nil,
		}

		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		// Verify the CR spec was patched and the label follows the new type
		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.VCPUs).To(Equal(int32(4)))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.InstanceTypeName, "test-type"))
	})

	It("moves only the instance-type-name label on a name-only resize", func() {
		// Two instance type names can resolve to identical vCPUs, memory, and
		// GPU specs. The resize then changes nothing the CR spec hashes: the
		// desired config version stays put and the operator's provisioning job
		// has nothing to do, so only the label moves. The label is what the
		// operator gates the running-type stamp on, so it must move even though
		// the spec does not.
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Id: "test-type",
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 8,
					}.Build(),
				}.Build(),
			}.Build(), nil).
			AnyTimes()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), "test-hub").
			Return(&controllers.HubEntry{
				Namespace: hubNamespace,
				Client:    fakeClient,
			}, nil).
			AnyTimes()

		hubsClient := controllers.NewMockHubsClient(ctrl)

		computeInstancesClient := NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		instanceWith := func(typeName string) *privatev1.ComputeInstance {
			return privatev1.ComputeInstance_builder{
				Id: "test-instance-name-only-resize",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
					Tenant:     "test-tenant",
				}.Build(),
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: typeName},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
				Status: privatev1.ComputeInstanceStatus_builder{
					State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
					Hub:   "test-hub",
				}.Build(),
			}.Build()
		}

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			networkingHubReader:    readyComputeNetworkingHubReader("test-hub", hubNamespace, fakeClient),
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			instanceTypesClient:    mockInstanceTypesClient,
			maskCalculator:         nil,
		}

		// The first reconcile creates the CR toward the previous type.
		Expect(f.run(ctx, instanceWith("old-type"))).ToNot(HaveOccurred())

		list := &osacv1alpha1.ComputeInstanceList{}
		Expect(fakeClient.List(ctx, list)).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.InstanceTypeName, "old-type"))
		specBefore := list.Items[0].Spec

		// The second reconcile applies a type whose name differs but whose
		// resolved resources are identical.
		Expect(f.run(ctx, instanceWith("new-type"))).ToNot(HaveOccurred())

		list = &osacv1alpha1.ComputeInstanceList{}
		Expect(fakeClient.List(ctx, list)).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		// The spec the config version hashes is unchanged...
		Expect(list.Items[0].Spec).To(Equal(specBefore))
		// ...while the label names the new type.
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.InstanceTypeName, "new-type"))
	})

	It("returns error when InstanceType lookup fails (triggers requeue)", func() {
		mockInstanceTypesClient := NewMockInstanceTypesClient(ctrl)
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, errors.New("connection refused"))

		t := &task{
			r: &function{
				logger:              logger,
				instanceTypesClient: mockInstanceTypesClient,
			},
			computeInstance: privatev1.ComputeInstance_builder{
				Id: "test-instance-fail",
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
					InstanceType: &privatev1.InstanceTypeReference{Name: "failing-type"},
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
						privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
					},
				}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		_, err := t.buildSpec(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to resolve instance type 'failing-type'"))
		Expect(err.Error()).To(ContainSubstring("connection refused"))
	})

})

var _ = Describe("Kubernetes validation error handling", func() {
	const (
		computeInstanceID = "test-ci-validation"
		tenantName        = "test-tenant"
		hubID             = "test-hub"
		hubNamespace      = "test-ns"
		subnetID          = "test-subnet"
	)

	var (
		ctx                     context.Context
		ctrl                    *gomock.Controller
		scheme                  *runtime.Scheme
		subnetCR                *osacv1alpha1.Subnet
		hubsClient              *controllers.MockHubsClient
		mockInstanceTypesClient *MockInstanceTypesClient
		computeInstancesClient  *MockComputeInstancesClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme = runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		subnetCR = &osacv1alpha1.Subnet{
			Namespace: hubNamespace,
			Name:      "test-sn",
			Labels:    map[string]string{labels.SubnetUuid: subnetID},
		}

		hubsClient = controllers.NewMockHubsClient(ctrl)
		mockInstanceTypesClient = NewMockInstanceTypesClient(ctrl)

		computeInstancesClient = NewMockComputeInstancesClient(ctrl)
		computeInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ComputeInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
				return &privatev1.ComputeInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)
	})

	newComputeInstance := func() *privatev1.ComputeInstance {
		return privatev1.ComputeInstance_builder{
			Id: computeInstanceID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template:     &privatev1.ComputeInstanceTemplateReference{Name: "osac.templates.ocp_virt_vm"},
				InstanceType: &privatev1.InstanceTypeReference{Name: "test-type"},
				NetworkAttachments: []*privatev1.ComputeNetworkAttachment{
					privatev1.ComputeNetworkAttachment_builder{Subnet: &privatev1.SubnetLocalReference{Id: subnetID}}.Build(),
				},
			}.Build(),
			Status: privatev1.ComputeInstanceStatus_builder{
				State: privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
				Hub:   hubID,
			}.Build(),
		}.Build()
	}

	newTestHarness := func(interceptorFuncs interceptor.Funcs, extraObjects ...clnt.Object) (*function, clnt.Client) {
		objects := append([]clnt.Object{subnetCR}, extraObjects...)
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(objects...).
			WithInterceptorFuncs(interceptorFuncs).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()

		f := &function{
			logger:                 logger,
			hubCache:               hubCache,
			networkingHubReader:    readyComputeNetworkingHubReader(hubID, hubNamespace, fakeClient),
			computeInstancesClient: computeInstancesClient,
			hubsClient:             hubsClient,
			instanceTypesClient:    mockInstanceTypesClient,
			maskCalculator:         nil,
		}
		return f, fakeClient
	}

	It("should set state to FAILED when K8s Create returns Invalid error", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     150,
						MemoryGib: 2,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		f, _ := newTestHarness(interceptor.Funcs{
			Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
				if _, ok := obj.(*osacv1alpha1.ComputeInstance); ok {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ComputeInstance"},
						"vm-test",
						field.ErrorList{
							field.Invalid(
								field.NewPath("spec", "vcpus"),
								150,
								"spec.vcpus in body should be less than or equal to 128",
							),
						},
					)
				}
				return client.Create(ctx, obj, opts...)
			},
		})

		computeInstance := newComputeInstance()
		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED),
		)

		conditions := computeInstance.GetStatus().GetConditions()
		var configCondition *privatev1.ComputeInstanceCondition
		for _, c := range conditions {
			if c.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED {
				configCondition = c
				break
			}
		}
		Expect(configCondition).ToNot(BeNil())
		Expect(configCondition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(configCondition.GetReason()).To(Equal("ValidationFailed"))
		Expect(configCondition.GetMessage()).To(ContainSubstring("spec.vcpus"))
		Expect(configCondition.GetMessage()).To(ContainSubstring("128"))
	})

	It("should set state to FAILED when K8s Patch returns Invalid error", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     200,
						MemoryGib: 2,
					}.Build(),
				}.Build(),
			}.Build(), nil)

		existingCR := &osacv1alpha1.ComputeInstance{
			Namespace: hubNamespace,
			Name:      "vm-existing",
			Labels: map[string]string{
				labels.ComputeInstanceUuid: computeInstanceID,
			},
		}

		f, _ := newTestHarness(interceptor.Funcs{
			Patch: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, patch clnt.Patch, opts ...clnt.PatchOption) error {
				if _, ok := obj.(*osacv1alpha1.ComputeInstance); ok {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ComputeInstance"},
						"vm-existing",
						field.ErrorList{
							field.Invalid(
								field.NewPath("spec", "vcpus"),
								200,
								"spec.vcpus in body should be less than or equal to 128",
							),
						},
					)
				}
				return client.Patch(ctx, obj, patch, opts...)
			},
		}, existingCR)

		computeInstance := newComputeInstance()
		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED),
		)
	})

	It("preserves existing network attachments while patching a lifecycle update", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 8}.Build(),
				}.Build(),
			}.Build(), nil).Times(2)

		existingAttachments := []osacv1alpha1.ComputeNetworkAttachment{{
			SubnetRef:         "stored-subnet-private",
			SecurityGroupRefs: []string{"stored-security-group-private"},
		}}
		existingCR := &osacv1alpha1.ComputeInstance{
			Namespace:   hubNamespace,
			Name:        "vm-existing-network",
			Labels:      map[string]string{labels.ComputeInstanceUuid: computeInstanceID},
			Annotations: map[string]string{"osac.openshift.io/tenant": tenantName},
			Spec:        osacv1alpha1.ComputeInstanceSpec{NetworkAttachments: existingAttachments},
		}

		f, hubClient := newTestHarness(interceptor.Funcs{}, existingCR)
		var logOutput bytes.Buffer
		f.logger = slog.New(slog.NewTextHandler(&logOutput, nil))

		computeInstance := newComputeInstance()
		restartAt := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
		computeInstance.GetSpec().SetRestartRequestedAt(timestamppb.New(restartAt))
		Expect(f.run(ctx, computeInstance)).To(Succeed())

		key := clnt.ObjectKeyFromObject(existingCR)
		persisted := &osacv1alpha1.ComputeInstance{}
		Expect(hubClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.Spec.NetworkAttachments).To(Equal(existingAttachments))
		Expect(persisted.Spec.RestartRequestedAt).NotTo(BeNil())
		Expect(persisted.Spec.RestartRequestedAt.Time).To(BeTemporally("==", restartAt))
		Expect(logOutput.String()).To(ContainSubstring("preserving stored network attachments"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-subnet-private"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-security-group-private"))

		By("removing the projected restart signal on Stop")
		computeInstance.GetSpec().SetRunStrategy(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)
		computeInstance.GetSpec().ClearRestartRequestedAt()
		Expect(f.run(ctx, computeInstance)).To(Succeed())
		persisted = &osacv1alpha1.ComputeInstance{}
		Expect(hubClient.Get(ctx, key, persisted)).To(Succeed())
		Expect(persisted.Spec.RunStrategy).To(Equal(osacv1alpha1.RunStrategyHalted))
		Expect(persisted.Spec.RestartRequestedAt).To(BeNil())
	})

	It("copies resolved network attachments into a newly created CR", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 8}.Build(),
				}.Build(),
			}.Build(), nil)

		f, fakeClient := newTestHarness(interceptor.Funcs{})
		Expect(f.run(ctx, newComputeInstance())).To(Succeed())

		created := &osacv1alpha1.ComputeInstanceList{}
		Expect(fakeClient.List(ctx, created)).To(Succeed())
		Expect(created.Items).To(HaveLen(1))
		Expect(created.Items[0].Spec.NetworkAttachments).To(HaveLen(1))
		Expect(created.Items[0].Spec.NetworkAttachments[0].SubnetRef).To(Equal("test-subnet"))
	})

	It("copies every network attachment into the CR in stored order", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 4, MemoryGib: 8}.Build(),
				}.Build(),
			}.Build(), nil)
		computeInstance := newComputeInstance()
		attachment := func(subnet string, groups ...string) *privatev1.ComputeNetworkAttachment {
			references := make([]*privatev1.SecurityGroupLocalReference, len(groups))
			for i, group := range groups {
				references[i] = &privatev1.SecurityGroupLocalReference{Id: group, Name: group + "-name"}
			}
			return privatev1.ComputeNetworkAttachment_builder{
				Subnet: &privatev1.SubnetLocalReference{Id: subnet, Name: subnet + "-name"}, SecurityGroups: references,
			}.Build()
		}
		computeInstance.GetSpec().SetNetworkAttachments([]*privatev1.ComputeNetworkAttachment{
			attachment("subnet-z", "sg-1"), attachment("subnet-a", "sg-3", "sg-2"), attachment("subnet-m", "sg-4"),
		})

		f, fakeClient := newTestHarness(interceptor.Funcs{})
		Expect(f.run(ctx, computeInstance)).To(Succeed())

		created := &osacv1alpha1.ComputeInstanceList{}
		Expect(fakeClient.List(ctx, created)).To(Succeed())
		Expect(created.Items).To(HaveLen(1))
		Expect(created.Items[0].Spec.NetworkAttachments).To(Equal([]osacv1alpha1.ComputeNetworkAttachment{
			{SubnetRef: "subnet-z", SecurityGroupRefs: []string{"sg-1"}},
			{SubnetRef: "subnet-a", SecurityGroupRefs: []string{"sg-3", "sg-2"}},
			{SubnetRef: "subnet-m", SecurityGroupRefs: []string{"sg-4"}},
		}))
	})

	It("should still return transient errors from K8s Create", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{}.Build(),
				}.Build(),
			}.Build(), nil)

		f, _ := newTestHarness(interceptor.Funcs{
			Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
				if _, ok := obj.(*osacv1alpha1.ComputeInstance); ok {
					return errors.New("connection refused")
				}
				return client.Create(ctx, obj, opts...)
			},
		})

		computeInstance := newComputeInstance()
		err := f.run(ctx, computeInstance)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("connection refused"))

		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING),
		)
	})

	It("should recover from FAILED state when spec is corrected and Create succeeds", func() {
		mockInstanceTypesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.InstanceTypesGetResponse_builder{
				Object: privatev1.InstanceType_builder{
					Spec: privatev1.InstanceTypeSpec_builder{
						Vcpus:     4,
						MemoryGib: 2,
					}.Build(),
				}.Build(),
			}.Build(), nil).
			AnyTimes()

		rejectCreate := true
		f, fakeClient := newTestHarness(interceptor.Funcs{
			Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
				if _, ok := obj.(*osacv1alpha1.ComputeInstance); ok && rejectCreate {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ComputeInstance"},
						"vm-test",
						field.ErrorList{
							field.Invalid(
								field.NewPath("spec", "vcpus"),
								150,
								"spec.vcpus in body should be less than or equal to 128",
							),
						},
					)
				}
				return client.Create(ctx, obj, opts...)
			},
		})

		computeInstance := newComputeInstance()

		// First reconcile: K8s rejects Create with Invalid error → FAILED
		err := f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())
		Expect(computeInstance.GetStatus().GetState()).To(
			Equal(privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED),
		)

		// Second reconcile: spec corrected, Create succeeds → CR created
		rejectCreate = false
		err = f.run(ctx, computeInstance)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ComputeInstanceList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})
})
