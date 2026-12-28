/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalinstance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"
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

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// testSSHPublicKeyMaterial is a valid OpenSSH public key; registered-key
// resolution validates the fetched material's format.
const testSSHPublicKeyMaterial = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

var _ = Describe("BMaaS registered SSH-key resolution", func() {
	It("loads the current public key by canonical Secret ID", func() {
		ctrl := gomock.NewController(GinkgoT())
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id:   "secret-id",
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKeyMaterial)},
			}.Build()}.Build(), nil)

		key, err := controllers.ResolveSSHKey(context.Background(), secrets,
			privatev1.SecretReference_builder{Id: "secret-id", Name: "login"}.Build(), "tenant-a")
		Expect(err).ToNot(HaveOccurred())
		Expect(key).To(Equal(testSSHPublicKeyMaterial))
	})

	It("uses the consuming tenant when resolving a protected key", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secrets := NewMockSecretsClient(ctrl)
		listCall := secrets.EXPECT().List(gomock.Any(), gomock.Any()).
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
		getCall := secrets.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id: "secret-id", Metadata: privatev1.Metadata_builder{Name: "login", Tenant: "tenant-a", Project: "system"}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKeyMaterial)},
			}.Build()}.Build(), nil)
		gomock.InOrder(listCall, getCall)

		instanceTask := &task{
			r: &function{secretsClient: secrets},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
				Spec: privatev1.BareMetalInstanceSpec_builder{
					SshKey: privatev1.SecretReference_builder{Name: "login", Project: "system"}.Build(),
				}.Build(),
			}.Build(),
		}
		Expect(instanceTask.resolveSSHKey(context.Background(), nil)).To(Succeed())
		Expect(instanceTask.sshPublicKey).To(Equal(testSSHPublicKeyMaterial))
	})

	DescribeTable("rejects unusable registered Secrets", func(secret *privatev1.Secret, expected string) {
		ctrl := gomock.NewController(GinkgoT())
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: "secret-id"}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: secret}.Build(), nil)

		_, err := controllers.ResolveSSHKey(context.Background(), secrets,
			privatev1.SecretReference_builder{Id: "secret-id", Name: "login"}.Build(), "tenant-a")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(expected))
	},
		Entry("wrong type", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_USER_DATA,
			Data: map[string][]byte{"public_key": []byte("ssh-ed25519 AAAA")},
		}.Build(), "expected"),
		Entry("empty public key", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		}.Build(), "non-empty 'public_key'"),
		Entry("malformed public key", privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte("not-an-ssh-key")},
		}.Build(), "invalid OpenSSH public key"),
	)

	It("preserves materialized key material without re-reading a deleted Secret", func() {
		ctrl := gomock.NewController(GinkgoT())
		secrets := NewMockSecretsClient(ctrl)
		t := &task{
			r: &function{secretsClient: secrets},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Spec: privatev1.BareMetalInstanceSpec_builder{
					SshKey: privatev1.SecretReference_builder{Id: "deleted-secret"}.Build(),
				}.Build(),
			}.Build(),
		}
		existing := &bmfov1alpha1.BareMetalInstance{}
		existing.Spec.TemplateParameters = `{"sshPublicKey":"ssh-ed25519 OLD"}`

		Expect(t.resolveSSHKey(context.Background(), existing)).To(Succeed())
		Expect(t.sshPublicKey).To(Equal("ssh-ed25519 OLD"))
	})

	It("classifies a reference without a canonical ID as permanently invalid", func() {
		_, err := controllers.ResolveSSHKey(context.Background(), nil,
			privatev1.SecretReference_builder{Name: "login"}.Build(), "tenant-a")
		var resolutionErr *controllers.SSHKeyResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Reason).To(Equal("SecretInvalid"))
		Expect(controllers.IsRequeueable(err)).To(BeFalse())
	})

	DescribeTable("forwards SSH-key lookup failure reasons", func(code codes.Code, reason string) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), gomock.Any()).
			Return(nil, status.Error(code, "lookup failed"))
		t := &task{
			r: &function{secretsClient: secrets},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Spec: privatev1.BareMetalInstanceSpec_builder{
					SshKey: privatev1.SecretReference_builder{Id: "secret-id"}.Build(),
				}.Build(),
			}.Build(),
		}

		err := t.resolveSSHKey(context.Background(), nil)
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
})

var _ = Describe("run SSH-key failure handling", func() {
	newRunner := func(ctrl *gomock.Controller, secretsErr error) (*function, *privatev1.BareMetalInstance, *MockBareMetalInstancesClient) {
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), gomock.Any()).Return(nil, secretsErr)
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), "hub-1").Return(&controllers.HubEntry{
			Namespace: "hub-ns",
			Client:    fake.NewClientBuilder().WithScheme(newFakeScheme()).Build(),
		}, nil)
		instances := NewMockBareMetalInstancesClient(ctrl)
		f := &function{
			logger:                   logger,
			hubCache:                 hubCache,
			secretsClient:            secrets,
			bareMetalInstancesClient: instances,
			maskCalculator:           masks.NewCalculator().Build(),
		}
		bmi := privatev1.BareMetalInstance_builder{
			Id: "bmi-run-test",
			Metadata: privatev1.Metadata_builder{
				Tenant:     "tenant-a",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{Hub: "hub-1"}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		}.Build()
		return f, bmi, instances
	}

	It("persists only the failure status for a permanent SSH-key resolution failure", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		f, bmi, instances := newRunner(ctrl, status.Error(codes.InvalidArgument, "secret invalid"))

		var updated *privatev1.BareMetalInstancesUpdateRequest
		instances.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, request *privatev1.BareMetalInstancesUpdateRequest, _ ...grpc.CallOption) (
				*privatev1.BareMetalInstancesUpdateResponse, error) {
				updated = request
				return privatev1.BareMetalInstancesUpdateResponse_builder{}.Build(), nil
			})

		Expect(f.run(context.Background(), bmi)).To(Succeed())

		Expect(updated).ToNot(BeNil())
		object := updated.GetObject()
		Expect(object.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))
		provisioned := findProtoCondition(object,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(provisioned.GetReason()).To(Equal("SecretInvalid"))
		Expect(provisioned.GetMessage()).To(Equal(messageFailureSSHKey))
		ready := findProtoCondition(object,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		// The failed reconcile's partial changes are discarded: only the failure
		// status is set, and the reset input keeps its finalizer and hub.
		Expect(object.GetStatus().GetConditions()).To(HaveLen(2))
		Expect(hasFinalizer(object)).To(BeTrue())
		Expect(object.GetStatus().GetHub()).To(Equal("hub-1"))
	})

	It("requeues retryable SSH-key resolution failures without persisting status", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		f, bmi, instances := newRunner(ctrl, status.Error(codes.Unavailable, "api unavailable"))
		instances.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		err := f.run(context.Background(), bmi)
		Expect(err).To(HaveOccurred())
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
		// No update is sent, so the instance keeps its persisted status while
		// the retryable failure is retried.
	})
})

var _ = Describe("run user-data failure handling", func() {
	newRunner := func(ctrl *gomock.Controller, secretsErr error) (*function, *privatev1.BareMetalInstance, *MockBareMetalInstancesClient) {
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), gomock.Any()).Return(nil, secretsErr).AnyTimes()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), "hub-1").Return(&controllers.HubEntry{
			Namespace: "hub-ns",
			Client:    fake.NewClientBuilder().WithScheme(newFakeScheme()).Build(),
		}, nil).AnyTimes()
		instances := NewMockBareMetalInstancesClient(ctrl)
		f := &function{
			logger:                       logger,
			hubCache:                     hubCache,
			secretsClient:                secrets,
			bareMetalInstancesClient:     instances,
			bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			maskCalculator:               masks.NewCalculator().Build(),
		}
		bmi := privatev1.BareMetalInstance_builder{
			Id: "bmi-user-data-test",
			Metadata: privatev1.Metadata_builder{
				Tenant:     "tenant-a",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{Hub: "hub-1"}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
				UserDataSource: privatev1.UserDataSource_builder{
					Secret: privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		return f, bmi, instances
	}

	It("persists only the failure status for a permanent user-data resolution failure", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		f, bmi, instances := newRunner(ctrl, status.Error(codes.NotFound, "secret not found"))

		var updated *privatev1.BareMetalInstancesUpdateRequest
		instances.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, request *privatev1.BareMetalInstancesUpdateRequest, _ ...grpc.CallOption) (
				*privatev1.BareMetalInstancesUpdateResponse, error) {
				updated = request
				return privatev1.BareMetalInstancesUpdateResponse_builder{}.Build(), nil
			})

		Expect(f.run(context.Background(), bmi)).To(Succeed())

		Expect(updated).ToNot(BeNil())
		object := updated.GetObject()
		Expect(object.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))
		provisioned := findProtoCondition(object,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(provisioned.GetReason()).To(Equal(controllers.UserDataResolutionReasonSecretNotFound))
		Expect(provisioned.GetMessage()).To(Equal(messageFailureUserData))
		ready := findProtoCondition(object,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		// The failed reconcile's partial changes are discarded: only the failure
		// status is set, and the reset input keeps its finalizer and hub.
		Expect(object.GetStatus().GetConditions()).To(HaveLen(2))
		Expect(hasFinalizer(object)).To(BeTrue())
		Expect(object.GetStatus().GetHub()).To(Equal("hub-1"))
	})

	It("returns transient user-data resolution failures without persisting status", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		f, bmi, instances := newRunner(ctrl, status.Error(codes.Unavailable, "api unavailable"))
		instances.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		err := f.run(context.Background(), bmi)
		Expect(err).To(HaveOccurred())
		var resolutionErr *controllers.UserDataResolutionError
		Expect(errors.As(err, &resolutionErr)).To(BeTrue())
		Expect(resolutionErr.Permanent()).To(BeFalse())
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})
})

func newBareMetalInstanceCR(id, namespace, name string, deletionTimestamp *metav1.Time) *bmfov1alpha1.BareMetalInstance {
	obj := &bmfov1alpha1.BareMetalInstance{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.BareMetalInstanceUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/baremetalinstance"})
	}
	return obj
}

func hasFinalizer(bmi *privatev1.BareMetalInstance) bool {
	return slices.Contains(bmi.GetMetadata().GetFinalizers(), finalizers.Controller)
}

func newTaskForDelete(bmiID, hubID string, hubCache controllers.HubCache) *task {
	bmi := privatev1.BareMetalInstance_builder{
		Id: bmiID,
		Metadata: privatev1.Metadata_builder{
			Tenant:     "tenant-a",
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.BareMetalInstanceStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:            logger,
		hubCache:          hubCache,
		networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true},
	}

	return &task{
		r:                 f,
		bareMetalInstance: bmi,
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

func newFakeScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	Expect(bmfov1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	return scheme
}

var _ = Describe("mutateBMI", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	DescribeTable("projects stored Secure Boot policy",
		func(policy privatev1.BareMetalInstanceSecureBootIntention, expected bmfov1alpha1.BareMetalInstanceSecureBoot) {
			var storedPolicy *privatev1.BareMetalInstanceSecureBootIntention
			if policy != privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED {
				storedPolicy = policy.Enum()
			}

			t := &task{
				r: &function{
					logger:                       logger,
					bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				},
				bareMetalInstance: privatev1.BareMetalInstance_builder{
					Id: "bmi-test",
					Spec: privatev1.BareMetalInstanceSpec_builder{
						Template:         privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
						InstanceType:     privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
						SecureBootPolicy: storedPolicy,
					}.Build(),
				}.Build(),
			}
			obj := bmfov1alpha1.BareMetalInstance{
				Spec: bmfov1alpha1.BareMetalInstanceSpec{SecureBoot: bmfov1alpha1.SecureBootRequired},
			}

			Expect(t.mutateBMI(ctx, &obj)).To(Succeed())
			Expect(obj.Spec.SecureBoot).To(Equal(expected))
		},
		Entry("legacy absence", privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED, bmfov1alpha1.SecureBootUnspecified),
		Entry("disabled", privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED, bmfov1alpha1.SecureBootDisabled),
		Entry("preferred", privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED, bmfov1alpha1.SecureBootPreferred),
		Entry("required", privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED, bmfov1alpha1.SecureBootRequired),
	)

	It("does not recalculate stored policy when declarations change", func() {
		policy := privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
		instanceType := privatev1.BareMetalInstanceType_builder{
			Spec: privatev1.BareMetalInstanceTypeSpec_builder{
				Hardware: privatev1.BareMetalHardwareSpec_builder{UefiSecureBootSupported: new(true)}.Build(),
				HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
					MatchLabels: map[string]string{"resourceClass": "compute"},
				}.Build(),
			}.Build(),
		}.Build()
		client := &fakeBareMetalInstanceTypesClient{
			getResponse: privatev1.BareMetalInstanceTypesGetResponse_builder{Object: instanceType}.Build(),
		}
		t := &task{
			r: &function{logger: logger, bareMetalInstanceTypesClient: client},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template:         privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType:     privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					SecureBootPolicy: policy.Enum(),
				}.Build(),
			}.Build(),
		}
		first := bmfov1alpha1.BareMetalInstance{}
		Expect(t.mutateBMI(ctx, &first)).To(Succeed())

		instanceType.GetSpec().GetHardware().SetUefiSecureBootSupported(false)
		second := bmfov1alpha1.BareMetalInstance{}
		Expect(t.mutateBMI(ctx, &second)).To(Succeed())

		Expect(first.Spec.SecureBoot).To(Equal(bmfov1alpha1.SecureBootPreferred))
		Expect(second.Spec.SecureBoot).To(Equal(bmfov1alpha1.SecureBootPreferred))
	})

	It("rejects an unknown stored policy", func() {
		mapped, err := mapSecureBootPolicy(privatev1.BareMetalInstanceSecureBootIntention(99))
		Expect(mapped).To(Equal(bmfov1alpha1.SecureBootUnspecified))
		Expect(err).To(MatchError(ContainSubstring("unknown stored Secure Boot policy")))
	})

	It("should use the materialized Template without fetching catalog provenance", func() {
		catalogItemID := "catalog-item-1"
		templateID := "osac.templates.gpu_host"

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{
						Id: catalogItemID,
					}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: templateID}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.TemplateID).To(Equal(templateID))
	})

	It("should map run_strategy ALWAYS to RunStrategy Always", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{
						Id: "catalog-1",
					}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					RunStrategy:  new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.RunStrategy).To(Equal(bmfov1alpha1.RunStrategyAlways))
	})

	It("should materialize a resolved registered SSH key into the BMFO template parameters", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), gomock.Any()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: "registered-key"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data:     map[string][]byte{"public_key": []byte(testSSHPublicKeyMaterial)},
			}.Build()}.Build(), nil)
		t := &task{
			r: &function{
				logger:                       logger,
				secretsClient:                secrets,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{
						Id: "catalog-1",
					}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					SshKey:       privatev1.SecretReference_builder{Id: "registered-key"}.Build(),
				}.Build(),
			}.Build(),
		}

		Expect(t.resolveSSHKey(ctx, nil)).To(Succeed())

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).To(HaveKeyWithValue("sshPublicKey", testSSHPublicKeyMaterial),
			"the resolved registered key must reach the BMFO CR template parameters")
	})

	It("should map run_strategy HALTED to RunStrategy Halted", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{
						Id: "catalog-1",
					}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					RunStrategy:  new(privatev1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.RunStrategy).To(Equal(bmfov1alpha1.RunStrategyHalted))
	})

	It("should leave RunStrategy empty when run_strategy is not set", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.RunStrategy).To(Equal(bmfov1alpha1.RunStrategyUnspecified))
	})

	It("should propagate restart_trigger to CR spec", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					RestartTrigger: 42,
					InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.RestartTrigger).To(Equal(int64(42)))
	})

	It("should leave restart_trigger as zero when not set", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.RestartTrigger).To(Equal(int64(0)))
	})

	It("should include sshPublicKey and userDataSecret in templateParameters", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey:       "ssh-ed25519 AAAA... test@example.com",
			userDataSecretName: "bmi-test-user-data",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["sshPublicKey"]).To(Equal("ssh-ed25519 AAAA... test@example.com"))
		Expect(params["userDataSecret"]).To(Equal("bmi-test-user-data"))
	})

	It("should include only sshPublicKey when no user data", func() {
		sshPublicKey := "ssh-ed25519 AAAA... test@example.com"

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey: sshPublicKey,
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).To(HaveKey("sshPublicKey"))
		Expect(params["sshPublicKey"]).To(Equal(sshPublicKey))
		Expect(params).ToNot(HaveKey("userDataSecret"))
	})

	It("should leave templateParameters empty when no ssh_public_key or user_data_source.inline", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.TemplateParameters).To(BeEmpty())
	})

	It("should include user-provided template_parameters in CR templateParameters", func() {

		osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
		Expect(err).ToNot(HaveOccurred())
		secretParam, err := anypb.New(wrapperspb.String("template-secret"))
		Expect(err).NotTo(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					TemplateParameters: map[string]*anypb.Any{"os_version": osParam, "userDataSecret": secretParam},
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["os_version"]).To(Equal("rhel9.4"))
		Expect(params).To(HaveKeyWithValue("userDataSecret", "template-secret"))
	})

	It("should merge user template_parameters with system parameters", func() {

		osParam, err := anypb.New(wrapperspb.String("rhel9.4"))
		Expect(err).ToNot(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					TemplateParameters: map[string]*anypb.Any{"os_version": osParam},
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey:       "ssh-ed25519 AAAA... test@example.com",
			userDataSecretName: "bmi-test-user-data",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["os_version"]).To(Equal("rhel9.4"))
		Expect(params["sshPublicKey"]).To(Equal("ssh-ed25519 AAAA... test@example.com"))
		Expect(params["userDataSecret"]).To(Equal("bmi-test-user-data"))
	})

	It("should let system parameters override user-provided ones", func() {

		userSshParam, err := anypb.New(wrapperspb.String("user-provided-key"))
		Expect(err).ToNot(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:        privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					TemplateParameters: map[string]*anypb.Any{"sshPublicKey": userSshParam},
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey: "ssh-ed25519 AAAA... real@example.com",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["sshPublicKey"]).To(Equal("ssh-ed25519 AAAA... real@example.com"),
			"system sshPublicKey must override user-provided template_parameters value")
	})

	It("should reject an instance without a materialized Template", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "missing-catalog"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("materialized template"))
	})

	It("should include imageURL in templateParameters when disk_image is set", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/org/rhel9:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey: "ssh-ed25519 AAAA... test@example.com",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["imageURL"]).To(Equal("quay.io/org/rhel9:latest"))
	})

	It("should return a wrapped error when disk_image resolution fails", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(nil, errors.New("disk image not found"))

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "missing-disk-image"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to resolve disk image"))
		Expect(err.Error()).To(ContainSubstring("missing-disk-image"))
	})

	It("should produce identical templateParameters across repeated reconciliations (idempotency)", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/org/rhel9:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil).
			Times(2)

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
				}.Build(),
			}.Build(),
		}

		var first, second bmfov1alpha1.BareMetalInstance
		Expect(t.mutateBMI(ctx, &first)).To(Succeed())
		Expect(t.mutateBMI(ctx, &second)).To(Succeed())
		Expect(second.Spec.TemplateParameters).To(Equal(first.Spec.TemplateParameters))
	})

	It("should not include imageURL in templateParameters when image is not set", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey: "ssh-ed25519 AAAA... test@example.com",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).ToNot(HaveKey("imageURL"))
	})

	It("should let selected HTTP image parameters override user-provided values", func() {
		const sourceRef = "https://example.com/image.qcow2"
		const digest = "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceType:   privatev1.SourceType_SOURCE_TYPE_HTTP_URL,
						SourceRef:    sourceRef,
						Sha256Digest: new(digest),
						FirstBoot: privatev1.DiskImageFirstBoot_builder{
							Format:  privatev1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION,
							Version: new("3.5.0"),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(), nil)

		userImageParam, err := anypb.New(wrapperspb.String("user-provided-image"))
		Expect(err).ToNot(HaveOccurred())
		userSourceTypeParam, err := anypb.New(wrapperspb.String("registry"))
		Expect(err).ToNot(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					TemplateParameters: map[string]*anypb.Any{
						"imageFirstBoot":  userImageParam,
						"imageURL":        userImageParam,
						"imageChecksum":   userImageParam,
						"checksumType":    userImageParam,
						"imageSourceType": userSourceTypeParam,
					},
					DiskImage: privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey: "ssh-ed25519 AAAA... test@example.com",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["imageURL"]).To(Equal(sourceRef))
		Expect(params["imageChecksum"]).To(Equal("abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"))
		Expect(params["checksumType"]).To(Equal("sha256"))
		Expect(params["imageSourceType"]).To(Equal("http-url"))
		Expect(params["imageFirstBoot"]).To(Equal(map[string]any{"format": "ignition", "version": "3.5.0"}))
	})

	It("should set imageSourceType to registry for registry disk images", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceType: privatev1.SourceType_SOURCE_TYPE_REGISTRY,
						SourceRef:  "quay.io/containerdisks/fedora:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil)

		userSourceTypeParam, err := anypb.New(wrapperspb.String("user-provided-type"))
		Expect(err).ToNot(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:        &privatev1.BareMetalInstanceCatalogItemReference{Id: "catalog-1"},
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					TemplateParameters: map[string]*anypb.Any{"imageSourceType": userSourceTypeParam, "imageFirstBoot": userSourceTypeParam},
					DiskImage:          privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["imageURL"]).To(Equal("quay.io/containerdisks/fedora:latest"))
		Expect(params).NotTo(HaveKey("imageFirstBoot"))
		Expect(params["imageSourceType"]).To(Equal("registry"),
			"registry disk images must announce their source type so the AAP role normalizes the oci:// prefix and skips the checksum branch (OSAC-8743)")
		Expect(params).ToNot(HaveKey("imageChecksum"))
		Expect(params).ToNot(HaveKey("checksumType"))
	})

	It("should preserve user-provided imageSourceType for non-HTTP disk images", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/org/rhel9:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil)

		userSourceTypeParam, err := anypb.New(wrapperspb.String("user-provided-type"))
		Expect(err).ToNot(HaveOccurred())

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:        &privatev1.BareMetalInstanceCatalogItemReference{Id: "catalog-1"},
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					TemplateParameters: map[string]*anypb.Any{"imageSourceType": userSourceTypeParam},
					DiskImage:          privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err = t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["imageSourceType"]).To(Equal("user-provided-type"),
			"non-HTTP disk images preserve user-provided imageSourceType")
	})

	It("should include imageURL alongside sshPublicKey in templateParameters", func() {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/org/fedora:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
			sshPublicKey:       "ssh-ed25519 AAAA... test@example.com",
			userDataSecretName: "bmi-test-user-data",
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]string
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params["imageURL"]).To(Equal("quay.io/org/fedora:latest"))
		Expect(params["sshPublicKey"]).To(Equal("ssh-ed25519 AAAA... test@example.com"))
		Expect(params["userDataSecret"]).To(Equal("bmi-test-user-data"))
	})

	It("should copy single network attachment with all fields", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
						privatev1.BareMetalNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{
								Id: "subnet-1",
							}.Build(),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{
								privatev1.SecurityGroupLocalReference_builder{
									Id: "sg-1",
								}.Build(),
								privatev1.SecurityGroupLocalReference_builder{
									Id: "sg-2",
								}.Build(),
							},
							Interface: new("data-0"),
							Primary:   new(true),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.NetworkAttachments).To(HaveLen(1))
		Expect(obj.Spec.NetworkAttachments[0].SubnetRef).To(Equal("subnet-1"))
		Expect(obj.Spec.NetworkAttachments[0].SecurityGroupRefs).To(Equal([]string{"sg-1", "sg-2"}))
		Expect(obj.Spec.NetworkAttachments[0].Interface).To(Equal("data-0"))
		Expect(obj.Spec.NetworkAttachments[0].Primary).To(BeTrue())
	})

	It("should normalize omitted primary to true on sole network attachment", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
						privatev1.BareMetalNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{
								Id: "subnet-data",
							}.Build(),
							Interface: new("data-0"),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.NetworkAttachments).To(HaveLen(1))
		Expect(obj.Spec.NetworkAttachments[0].SubnetRef).To(Equal("subnet-data"))
		Expect(obj.Spec.NetworkAttachments[0].Interface).To(Equal("data-0"))
		Expect(obj.Spec.NetworkAttachments[0].Primary).To(BeTrue())
	})

	It("should leave NetworkAttachments empty when proto has none", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.NetworkAttachments).To(BeEmpty())
	})

	It("should handle attachment with optional fields omitted", func() {

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
						privatev1.BareMetalNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{
								Id: "subnet-1",
							}.Build(),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.NetworkAttachments).To(HaveLen(1))
		Expect(obj.Spec.NetworkAttachments[0].SubnetRef).To(Equal("subnet-1"))
		Expect(obj.Spec.NetworkAttachments[0].SecurityGroupRefs).To(BeEmpty())
		Expect(obj.Spec.NetworkAttachments[0].Interface).To(BeEmpty())
		Expect(obj.Spec.NetworkAttachments[0].Primary).To(BeTrue())
	})

	DescribeTable("does not promote unspecified disk images to HTTP", func(spoof bool) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		diskImagesClient := NewMockDiskImagesClient(ctrl)
		diskImagesClient.EXPECT().
			Get(gomock.Any(), gomock.Any()).
			Return(privatev1.DiskImagesGetResponse_builder{
				Object: privatev1.DiskImage_builder{
					Id: "disk-image-1",
					Spec: privatev1.DiskImageSpec_builder{
						SourceRef: "quay.io/org/rhel9:latest",
					}.Build(),
				}.Build(),
			}.Build(), nil)

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
				diskImagesClient:             diskImagesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  &privatev1.BareMetalInstanceCatalogItemReference{Id: "catalog-1"},
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					DiskImage:    privatev1.DiskImageReference_builder{Id: "disk-image-1"}.Build(),
				}.Build(),
			}.Build(),
		}

		if spoof {
			source, err := anypb.New(wrapperspb.String("http-url"))
			Expect(err).NotTo(HaveOccurred())
			t.bareMetalInstance.GetSpec().SetTemplateParameters(map[string]*anypb.Any{"imageSourceType": source})
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())

		var params map[string]any
		Expect(json.Unmarshal([]byte(obj.Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).To(HaveKey("imageURL"))
		Expect(params).ToNot(HaveKey("imageSourceType"))
	},
		Entry("without a source parameter", false),
		Entry("with a tenant-supplied http-url source", true),
	)

	It("should resolve instance_type and map host_label_selector to Selector.HostSelector", func() {
		instanceTypesClient := &fakeBareMetalInstanceTypesClient{
			getResponse: privatev1.BareMetalInstanceTypesGetResponse_builder{
				Object: privatev1.BareMetalInstanceType_builder{
					Id: "gpu-large",
					Spec: privatev1.BareMetalInstanceTypeSpec_builder{
						HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
							MatchLabels: map[string]string{
								"accelerator": "gpu",
								"size":        "large",
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: instanceTypesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "gpu-large", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		obj.Spec.Selector.HostSelector = map[string]string{"stale": "old-value"}
		err := t.mutateBMI(ctx, &obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj.Spec.Selector.HostSelector).To(HaveLen(2))
		Expect(obj.Spec.Selector.HostSelector["accelerator"]).To(Equal("gpu"))
		Expect(obj.Spec.Selector.HostSelector["size"]).To(Equal("large"))
	})

	It("should return error when instance_type has empty host_label_selector", func() {
		instanceTypesClient := &fakeBareMetalInstanceTypesClient{
			getResponse: privatev1.BareMetalInstanceTypesGetResponse_builder{
				Object: privatev1.BareMetalInstanceType_builder{
					Spec: privatev1.BareMetalInstanceTypeSpec_builder{}.Build(),
				}.Build(),
			}.Build(),
		}

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: instanceTypesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "empty-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("has no host_label_selector"))
	})

	It("should return error when instance_type lookup fails", func() {
		instanceTypesClient := &fakeBareMetalInstanceTypesClient{
			getError: errors.New("instance type not found"),
		}

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: instanceTypesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "missing-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to get instance type"))
		Expect(err.Error()).To(ContainSubstring("missing-type"))
	})

	It("should handle instance_type with empty host_label_selector", func() {
		instanceTypesClient := &fakeBareMetalInstanceTypesClient{
			getResponse: privatev1.BareMetalInstanceTypesGetResponse_builder{
				Object: privatev1.BareMetalInstanceType_builder{
					Id: "basic-type",
					Spec: privatev1.BareMetalInstanceTypeSpec_builder{
						HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
							MatchLabels: map[string]string{},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}

		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: instanceTypesClient,
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "basic-type", Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("has no host_label_selector"))
	})

	It("returns an error when the materialized instance has no instance_type", func() {
		t := &task{
			r: &function{
				logger:                       logger,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem: privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:    privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
				}.Build(),
			}.Build(),
		}

		var obj bmfov1alpha1.BareMetalInstance
		err := t.mutateBMI(ctx, &obj)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("instance_type"))
	})
})

var _ = Describe("update", func() {
	It("projects the SSH key without staging explicitly empty user data", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		secretParam, err := anypb.New(wrapperspb.String("template-secret"))
		Expect(err).NotTo(HaveOccurred())
		const (
			hubID        = "hub-1"
			hubNamespace = "test-ns"
			sshKeyID     = "ssh-key"
		)

		hubClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: hubClient}, nil)
		secrets := NewMockSecretsClient(ctrl)
		secrets.EXPECT().Get(gomock.Any(), privatev1.SecretsGetRequest_builder{Id: sshKeyID}.Build()).
			Return(privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
				Id:   sshKeyID,
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(testSSHPublicKeyMaterial)},
			}.Build()}.Build(), nil)

		t := &task{
			r: &function{
				logger:                       logger,
				hubCache:                     hubCache,
				secretsClient:                secrets,
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-empty-user-data",
				Metadata: privatev1.Metadata_builder{
					Tenant:     "test-tenant",
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.BareMetalInstanceStatus_builder{Hub: hubID}.Build(),
				Spec: privatev1.BareMetalInstanceSpec_builder{
					Template:           privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType:       privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Shared: true}.Build(),
					SshKey:             privatev1.SecretReference_builder{Id: sshKeyID}.Build(),
					UserDataSource:     &privatev1.UserDataSource{},
					TemplateParameters: map[string]*anypb.Any{"userDataSecret": secretParam},
				}.Build(),
			}.Build(),
		}

		By("reconciling an instance with a registered SSH key and no selected user data source")
		Expect(t.update(ctx)).To(Succeed())

		By("checking what was written to the hub")
		var instances bmfov1alpha1.BareMetalInstanceList
		Expect(hubClient.List(ctx, &instances, clnt.InNamespace(hubNamespace))).To(Succeed())
		Expect(instances.Items).To(HaveLen(1))
		var params map[string]any
		Expect(json.Unmarshal([]byte(instances.Items[0].Spec.TemplateParameters), &params)).To(Succeed())
		Expect(params).To(HaveKeyWithValue("sshPublicKey", testSSHPublicKeyMaterial))
		Expect(params).NotTo(HaveKey("userDataSecret"))

		var stagedSecrets corev1.SecretList
		Expect(hubClient.List(ctx, &stagedSecrets, clnt.InNamespace(hubNamespace))).To(Succeed())
		Expect(stagedSecrets.Items).To(BeEmpty())
	})

	It("should preserve operator-managed spec fields when patching an existing CR", func() {
		ctx := context.Background()

		const (
			bmiID        = "bmi-test-id"
			hubID        = "hub-1"
			hubNamespace = "test-ns"
		)

		existingCR := &bmfov1alpha1.BareMetalInstance{
			Namespace: hubNamespace,
			Name:      "bmi-existing",
			Labels: map[string]string{
				labels.BareMetalInstanceUuid: bmiID,
			},
			Annotations: map[string]string{"osac.openshift.io/owner-reference": "stored-owner-private"},
			Spec: bmfov1alpha1.BareMetalInstanceSpec{
				TemplateID:     "osac.templates.default",
				ExternalHostID: "host-42",
				HostClass:      "openstack",
				RestartTrigger: 1,
				NetworkAttachments: []bmfov1alpha1.BareMetalNetworkAttachment{{
					SubnetRef: "stored-subnet-private", SecurityGroupRefs: []string{"stored-security-group-private"}, Primary: true,
				}},
			},
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				NetworkAttachmentStatuses: []bmfov1alpha1.BareMetalNetworkAttachmentStatus{{
					Interface: "data-0", SubnetRef: "stored-subnet-private", IPAddress: "192.0.2.10", Primary: true,
				}},
			},
		}

		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingCR).
			Build()

		var logOutput bytes.Buffer
		t := &task{
			r: &function{
				logger: slog.New(slog.NewTextHandler(&logOutput, nil)),
				networkingHubReader: &fakeBareMetalNetworkingHubReader{
					resolution: controllers.NetworkingHubResolution{
						NetworkingHub: controllers.NetworkingHub{
							ID:        hubID,
							Namespace: hubNamespace,
							Client:    fakeClient,
						},
						HubID: hubID,
						State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					},
				},
				bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: bmiID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
					Tenant:     "test-tenant",
				}.Build(),
				Spec: privatev1.BareMetalInstanceSpec_builder{
					CatalogItem:    privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
					Template:       privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
					InstanceType:   privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
					RestartTrigger: 42,
					NetworkAttachments: []*privatev1.BareMetalNetworkAttachment{
						privatev1.BareMetalNetworkAttachment_builder{
							Subnet:         &privatev1.SubnetLocalReference{Name: "requested-subnet"},
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{{Name: "requested-security-group"}},
						}.Build(),
					},
				}.Build(),
				Status: privatev1.BareMetalInstanceStatus_builder{
					Hub:   hubID,
					State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
				}.Build(),
			}.Build(),
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())

		var updatedCR bmfov1alpha1.BareMetalInstance
		err = fakeClient.Get(ctx, clnt.ObjectKey{
			Namespace: hubNamespace,
			Name:      "bmi-existing",
		}, &updatedCR)
		Expect(err).ToNot(HaveOccurred())
		Expect(updatedCR.Spec.ExternalHostID).To(Equal("host-42"),
			"ExternalHostID must be preserved — it is managed by the bare-metal-fulfillment-operator")
		Expect(updatedCR.Spec.HostClass).To(Equal("openstack"),
			"HostClass must be preserved — it is managed by the bare-metal-fulfillment-operator")
		Expect(updatedCR.Spec.RestartTrigger).To(Equal(int64(42)))
		Expect(updatedCR.Spec.NetworkAttachments).To(Equal(existingCR.Spec.NetworkAttachments))
		Expect(updatedCR.Annotations).To(HaveKeyWithValue("osac.openshift.io/owner-reference", "stored-owner-private"))
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()).To(HaveLen(1))
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()[0].GetIpAddress()).To(Equal("192.0.2.10"))
		Expect(logOutput.String()).To(ContainSubstring("preserving stored network attachments"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-subnet-private"))
		Expect(logOutput.String()).NotTo(ContainSubstring("stored-security-group-private"))
	})
})

var _ = Describe("delete", func() {
	const (
		bmiID        = "test-bmi-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "bmi-test"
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

	It("should remove the finalizer when the operator object is missing and no host is projected", func() {
		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeFalse())
		Expect(t.r.networkingCleanup.(*fakeWorkloadNetworkingCleanup).calls).To(Equal(1))
	})

	It("should keep the finalizer when a projected host is still referenced and the operator object is missing", func() {
		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)
		domains := NewMockFabricDomainsClient(ctrl)
		domains.EXPECT().List(gomock.Any(), gomock.Any()).Return(
			privatev1.FabricDomainsListResponse_builder{
				Items: []*privatev1.FabricDomain{privatev1.FabricDomain_builder{Id: "domain-a"}.Build()},
			}.Build(), nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		t.bareMetalInstance.GetStatus().SetExternalHostName("host-a")
		t.r.fabricDomainsClient = domains

		err := t.delete(ctx)
		Expect(err).To(MatchError(ContainSubstring("domain-a")))
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(time.Second))
		var backoff interface{ UseExponentialBackoff() bool }
		Expect(errors.As(err, &backoff)).To(BeTrue())
		Expect(backoff.UseExponentialBackoff()).To(BeTrue())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
		Expect(t.bareMetalInstance.GetStatus().GetState()).NotTo(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING),
		)
		Expect(t.r.networkingCleanup.(*fakeWorkloadNetworkingCleanup).calls).To(Equal(0))
	})

	It("should wait for networking cleanup before deleting the operator object", func() {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.SetFinalizers(nil)
		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)
		t := newTaskForDelete(bmiID, hubID, hubCache)
		cleanup := &fakeWorkloadNetworkingCleanup{complete: false}
		t.r.networkingCleanup = cleanup

		Expect(t.delete(ctx)).To(MatchError(ContainSubstring("automatic workload networking resources are still terminating")))
		Expect(cleanup.calls).To(Equal(1))
		Expect(cleanup.workloadID).To(Equal(bmiID))
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
		current := &bmfov1alpha1.BareMetalInstance{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(cr), current)).To(Succeed())
		Expect(current.DeletionTimestamp).To(BeNil())
	})

	It("should call hubClient.Delete with a resource-version precondition", func() {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.SetResourceVersion("7")
		deleteCalled := false
		var deletePreconditions *metav1.Preconditions
		cleanup := &fakeWorkloadNetworkingCleanup{complete: true}
		fakeClient := fake.NewClientBuilder().
			WithScheme(newFakeScheme()).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
					deleteCalled = true
					Expect(cleanup.calls).To(BeNumerically(">", 0), "networking cleanup must precede BMI DELETE")
					deleteOptions := (&clnt.DeleteOptions{}).ApplyOptions(opts)
					deletePreconditions = deleteOptions.Preconditions
					return nil
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		t.r.networkingCleanup = cleanup

		err := t.delete(ctx)
		Expect(err).To(MatchError("kubernetes bare metal instance deletion is still in progress"))
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(time.Second))
		Expect(deleteCalled).To(BeTrue())
		Expect(deletePreconditions).ToNot(BeNil())
		Expect(deletePreconditions.ResourceVersion).ToNot(BeNil())
		Expect(*deletePreconditions.ResourceVersion).To(Equal("7"))
		Expect(cleanup.calls).To(Equal(1))
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))
	})

	It("should requeue when the resource-version-fenced delete conflicts", func() {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.SetResourceVersion("7")
		cleanup := &fakeWorkloadNetworkingCleanup{complete: true}
		conflict := apierrors.NewConflict(
			schema.GroupResource{Group: "osac.openshift.io", Resource: "baremetalinstances"},
			crName, errors.New("resource version mismatch"))
		fakeClient := fake.NewClientBuilder().
			WithScheme(newFakeScheme()).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
					return conflict
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		t.r.networkingCleanup = cleanup

		err := t.delete(ctx)
		Expect(err).To(MatchError(conflict))
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(time.Second))
		var backoff interface{ UseExponentialBackoff() bool }
		Expect(errors.As(err, &backoff)).To(BeTrue())
		Expect(backoff.UseExponentialBackoff()).To(BeFalse())
		Expect(cleanup.calls).To(Equal(1))
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
	})

	It("should keep the operator object while a FabricDomain references its live host", func() {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.Spec.ExternalHostName = "host-a"
		fakeClient := fake.NewClientBuilder().
			WithScheme(newFakeScheme()).
			WithObjects(cr).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)
		domains := NewMockFabricDomainsClient(ctrl)
		var filter string
		var requestedLimit int32
		domains.EXPECT().List(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, request *privatev1.FabricDomainsListRequest,
				_ ...grpc.CallOption) (*privatev1.FabricDomainsListResponse, error) {
				filter = request.GetFilter()
				requestedLimit = request.GetLimit()
				return privatev1.FabricDomainsListResponse_builder{
					Size: 1,
					Items: []*privatev1.FabricDomain{
						privatev1.FabricDomain_builder{Id: "domain-a"}.Build(),
					},
				}.Build(), nil
			},
		)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		t.r.fabricDomainsClient = domains
		err := t.delete(ctx)
		Expect(err).To(MatchError(ContainSubstring("domain-a")))
		Expect(filter).To(Equal(
			`this.metadata.tenant == "tenant-a" && this.metadata.project == "" && "host-a" in this.spec.servers`))
		Expect(requestedLimit).To(Equal(int32(1)))
		var backoff interface{ UseExponentialBackoff() bool }
		Expect(errors.As(err, &backoff)).To(BeTrue())
		Expect(backoff.UseExponentialBackoff()).To(BeTrue())
		Expect(t.r.networkingCleanup.(*fakeWorkloadNetworkingCleanup).calls).To(Equal(0))
		Expect(t.bareMetalInstance.GetStatus().GetState()).NotTo(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING),
		)
		Expect(t.bareMetalInstance.GetStatus().GetExternalHostName()).To(Equal("host-a"))
		ready := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready.GetReason()).To(Equal("FabricDomainReference"))
		current := &bmfov1alpha1.BareMetalInstance{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKeyFromObject(cr), current)).To(Succeed())
		Expect(current.DeletionTimestamp).To(BeNil())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, &now)
		deleteCalled := false
		fakeClient := fake.NewClientBuilder().
			WithScheme(newFakeScheme()).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
					deleteCalled = true
					return nil
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		err := t.delete(ctx)
		Expect(err).To(MatchError("kubernetes bare metal instance deletion is still in progress"))
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(time.Second))
		Expect(deleteCalled).To(BeFalse())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(bmiID, hubID, hubCache)
		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		t.bareMetalInstance.GetStatus().SetExternalHostName("host-a")
		domains := NewMockFabricDomainsClient(ctrl)
		domains.EXPECT().List(gomock.Any(), gomock.Any()).Return(
			privatev1.FabricDomainsListResponse_builder{}.Build(), nil)
		t.r.fabricDomainsClient = domains
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeFalse())
	})

	DescribeTable("should delete assigned or unassigned hosts when unreferenced", func(liveHost string) {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.Spec.ExternalHostName = liveHost
		fakeClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).WithObjects(cr).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil).Times(2)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		if liveHost != "" {
			domains := NewMockFabricDomainsClient(ctrl)
			domains.EXPECT().List(gomock.Any(), gomock.Any()).Return(
				privatev1.FabricDomainsListResponse_builder{}.Build(), nil)
			t.r.fabricDomainsClient = domains
		}

		err := t.delete(ctx)
		Expect(err).To(MatchError("kubernetes bare metal instance deletion is still in progress"))
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))

		err = t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeFalse())
	}, Entry("unassigned host", ""), Entry("assigned host before projection", "host-a"))

	It("should project the BMF network cleanup condition during delete", func() {
		cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
		cr.Status.Phase = bmfov1alpha1.BareMetalInstancePhaseDeleting
		cr.Status.Conditions = []metav1.Condition{{
			Type:    string(bmfov1alpha1.HostConditionNetworkOffboardComplete),
			Status:  metav1.ConditionFalse,
			Reason:  "PowerOffFailed",
			Message: "private provider diagnostic",
		}}
		fakeClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).WithObjects(cr).Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace, Client: fakeClient,
		}, nil)

		t := newTaskForDelete(bmiID, hubID, hubCache)
		Expect(t.delete(ctx)).To(MatchError("kubernetes bare metal instance deletion is still in progress"))

		condition := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetReason()).To(Equal("PowerOffFailed"))
		Expect(condition.GetMessage()).To(Equal("Network cleanup did not complete."))
		Expect(condition.GetMessage()).ToNot(ContainSubstring("private provider diagnostic"))
	})

	DescribeTable("should retain only completed provisioning outcomes while deprovisioning is failing",
		func(status privatev1.ConditionStatus, reason, message, expectedReason, expectedMessage string) {
			cr := newBareMetalInstanceCR(bmiID, hubNamespace, crName, nil)
			cr.Status.Phase = bmfov1alpha1.BareMetalInstancePhaseDeleting
			cr.Status.Conditions = []metav1.Condition{{
				Type:    string(bmfov1alpha1.HostConditionDeprovisionTemplateComplete),
				Status:  metav1.ConditionFalse,
				Reason:  bmfov1alpha1.HostConditionReasonTemplateFailed,
				Message: "private provider diagnostic",
			}}
			fakeClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).WithObjects(cr).Build()
			hubCache := controllers.NewMockHubCache(ctrl)
			hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
				Namespace: hubNamespace, Client: fakeClient,
			}, nil)

			t := newTaskForDelete(bmiID, hubID, hubCache)
			t.updateCondition(
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
				status, reason, message)

			Expect(t.delete(ctx)).To(MatchError("kubernetes bare metal instance deletion is still in progress"))

			condition := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
			Expect(condition).ToNot(BeNil())
			Expect(condition.GetStatus()).To(Equal(status))
			Expect(condition.GetReason()).To(Equal(expectedReason))
			Expect(condition.GetMessage()).To(Equal(expectedMessage))
		},
		Entry("clears host allocation progress",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			string(bmfov1alpha1.StageHostAllocation), messageStepHostAllocation, "", ""),
		Entry("clears retrying provisioning progress",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			string(bmfov1alpha1.StageProvisioning), messageStepProvisioningRetrying, "", ""),
		Entry("clears network setup progress",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			string(bmfov1alpha1.StageNetworkSetup), messageStepNetworkSetupAttachment, "", ""),
		Entry("preserves a terminal provisioning failure",
			privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			string(bmfov1alpha1.FailureProvisionJob), messageFailureProvisionJob,
			string(bmfov1alpha1.FailureProvisionJob), messageFailureProvisionJob),
		Entry("preserves successful provisioning",
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			string(bmfov1alpha1.StateProvisioned), messageProvisioned,
			string(bmfov1alpha1.StateProvisioned), messageProvisioned),
	)

	It("should remove finalizer when no hub is assigned", func() {
		bmi := privatev1.BareMetalInstance_builder{
			Id: bmiID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{}.Build(),
		}.Build()

		f := &function{
			logger:            logger,
			networkingCleanup: &fakeWorkloadNetworkingCleanup{complete: true},
		}
		t := &task{r: f, bareMetalInstance: bmi}

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.bareMetalInstance)).To(BeFalse())
	})
})

var _ = Describe("ensureUserDataSecret", func() {
	const (
		bmiID        = "test-bmi-user-data"
		hubNamespace = "test-ns"
		crName       = "bmi-test"
		crUID        = "test-uid-123"
	)

	var (
		ctx   context.Context
		owner *bmfov1alpha1.BareMetalInstance
	)

	BeforeEach(func() {
		ctx = context.Background()
		owner = &bmfov1alpha1.BareMetalInstance{
			Namespace: hubNamespace,
			Name:      crName,
			UID:       crUID,
		}
	})

	It("should create a Secret with owner reference, labels, and content", func() {
		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		t := &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: bmiID,
				Spec: privatev1.BareMetalInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("#cloud-config\npackages:\n  - vim")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace:       hubNamespace,
			hubClient:          fakeClient,
			userDataSecretName: bmiID + userDataSecretSuffix,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())

		secret := &unstructured.Unstructured{}
		secret.SetGroupVersionKind(gvks.Secret)
		err = fakeClient.Get(ctx, clnt.ObjectKey{
			Namespace: hubNamespace,
			Name:      bmiID + userDataSecretSuffix,
		}, secret)
		Expect(err).ToNot(HaveOccurred())

		stringData, found, err := unstructured.NestedMap(secret.Object, "stringData")
		Expect(err).ToNot(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(stringData[controllers.UserDataSecretKey]).To(Equal("#cloud-config\npackages:\n  - vim"))

		Expect(secret.GetLabels()[labels.BareMetalInstanceUuid]).To(Equal(bmiID))

		ownerRefs := secret.GetOwnerReferences()
		Expect(ownerRefs).To(HaveLen(1))
		Expect(ownerRefs[0].Name).To(Equal(crName))
		Expect(ownerRefs[0].UID).To(Equal(owner.GetUID()))
		Expect(ownerRefs[0].Kind).To(Equal("BareMetalInstance"))
	})

	It("should create a Secret from a referenced OSAC Secret", func() {
		ctrl := gomock.NewController(GinkgoT())
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().Get(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, request *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
				Expect(request.GetId()).To(Equal("source-secret-id"))
				return privatev1.SecretsGetResponse_builder{Object: privatev1.Secret_builder{
					Data: map[string][]byte{controllers.UserDataSecretKey: []byte("referenced-data")},
				}.Build()}.Build(), nil
			},
		)
		fakeClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).Build()
		t := &task{
			r: &function{logger: logger, secretsClient: secretsClient},
			bareMetalInstance: privatev1.BareMetalInstance_builder{Id: bmiID, Spec: privatev1.BareMetalInstanceSpec_builder{
				UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: "source-secret-id"}.Build()}.Build(),
			}.Build()}.Build(),
			hubNamespace: hubNamespace, hubClient: fakeClient, userDataSecretName: bmiID + userDataSecretSuffix,
		}
		Expect(t.ensureUserDataSecret(ctx, owner)).To(Succeed())
		secret := &corev1.Secret{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKey{Namespace: hubNamespace, Name: bmiID + userDataSecretSuffix}, secret)).To(Succeed())
		Expect(secret.StringData[controllers.UserDataSecretKey]).To(Equal("referenced-data"))
	})

	It("should propagate referenced OSAC Secret fetch errors", func() {
		ctrl := gomock.NewController(GinkgoT())
		secretsClient := NewMockSecretsClient(ctrl)
		secretsClient.EXPECT().Get(gomock.Any(), gomock.Any()).Return(nil, errors.New("fetch failed"))
		t := &task{r: &function{logger: logger, secretsClient: secretsClient},
			bareMetalInstance: privatev1.BareMetalInstance_builder{Spec: privatev1.BareMetalInstanceSpec_builder{
				UserDataSource: privatev1.UserDataSource_builder{Secret: privatev1.SecretLocalReference_builder{Id: "source-secret-id"}.Build()}.Build(),
			}.Build()}.Build(),
			hubNamespace: hubNamespace, hubClient: fake.NewClientBuilder().WithScheme(newFakeScheme()).Build(),
			userDataSecretName: bmiID + userDataSecretSuffix}
		Expect(t.ensureUserDataSecret(ctx, owner)).To(MatchError(ContainSubstring("fetch failed")))
	})

	It("should preserve user data when Secret already exists", func() {
		existingSecret := &corev1.Secret{
			Namespace: hubNamespace, Name: bmiID + userDataSecretSuffix,
			StringData: map[string]string{controllers.UserDataSecretKey: "old-data"},
		}

		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(existingSecret).
			Build()

		t := &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: bmiID,
				Spec: privatev1.BareMetalInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("some-data")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace:       hubNamespace,
			hubClient:          fakeClient,
			userDataSecretName: bmiID + userDataSecretSuffix,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
		secret := &corev1.Secret{}
		Expect(fakeClient.Get(ctx, clnt.ObjectKey{Namespace: hubNamespace, Name: bmiID + userDataSecretSuffix}, secret)).To(Succeed())
		Expect(secret.StringData[controllers.UserDataSecretKey]).To(Equal("old-data"))
	})

	It("should propagate error when Secret creation fails", func() {
		scheme := newFakeScheme()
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
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: bmiID,
				Spec: privatev1.BareMetalInstanceSpec_builder{
					UserDataSource: privatev1.UserDataSource_builder{Inline: new("some-data")}.Build(),
				}.Build(),
			}.Build(),
			hubNamespace:       hubNamespace,
			hubClient:          fakeClient,
			userDataSecretName: bmiID + userDataSecretSuffix,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("create failed"))
	})

	It("should not create a Secret when userDataSecretName is empty", func() {
		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		t := &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id:   bmiID,
				Spec: privatev1.BareMetalInstanceSpec_builder{}.Build(),
			}.Build(),
			hubNamespace: hubNamespace,
			hubClient:    fakeClient,
		}

		err := t.ensureUserDataSecret(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
	})
})

func findProtoCondition(bmi *privatev1.BareMetalInstance, condType privatev1.BareMetalInstanceConditionType) *privatev1.BareMetalInstanceCondition {
	for _, c := range bmi.GetStatus().GetConditions() {
		if c.GetType() == condType {
			return c
		}
	}
	return nil
}

var _ = Describe("syncStatus", func() {
	networkReadyType := privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY
	boolPtr := func(value bool) *bool { return &value }
	networkCondition := func(conditionType bmfov1alpha1.BareMetalInstanceConditionType,
		status metav1.ConditionStatus, reason, message string) metav1.Condition {
		return metav1.Condition{Type: string(conditionType), Status: status, Reason: reason, Message: message}
	}
	findNetworkReady := func(t *task) *privatev1.BareMetalInstanceCondition {
		return findProtoCondition(t.bareMetalInstance, networkReadyType)
	}
	newTask := func(specRestartTrigger int64) *task {
		return &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-sync-test",
				Spec: privatev1.BareMetalInstanceSpec_builder{
					RestartTrigger: specRestartTrigger,
				}.Build(),
				Status: privatev1.BareMetalInstanceStatus_builder{
					State: privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
				}.Build(),
			}.Build(),
		}
	}

	DescribeTable("synchronizes the Secure Boot provider decision",
		func(bmfoDecision *bool, initiallySet bool, expectedSet bool, expected bool) {
			t := newTask(0)
			if initiallySet {
				t.bareMetalInstance.GetStatus().SetSecureBootRequested(true)
			}
			t.syncStatus(&bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{SecureBootRequested: bmfoDecision},
			})
			Expect(t.bareMetalInstance.GetStatus().HasSecureBootRequested()).To(Equal(expectedSet))
			if expectedSet {
				Expect(t.bareMetalInstance.GetStatus().GetSecureBootRequested()).To(Equal(expected))
			}
		},
		Entry("true", boolPtr(true), false, true, true),
		Entry("false", boolPtr(false), false, true, false),
		Entry("absence clears a prior decision", nil, true, false, false),
	)

	It("preserves private policy and unrelated status while synchronizing the decision", func() {
		policy := privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
		t := newTask(0)
		t.bareMetalInstance.GetSpec().SetSecureBootPolicy(policy)
		t.bareMetalInstance.GetStatus().SetHub("hub-1")
		t.bareMetalInstance.GetStatus().SetSecureBootRequested(false)

		t.syncStatus(&bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{SecureBootRequested: boolPtr(true)},
		})

		Expect(t.bareMetalInstance.GetSpec().GetSecureBootPolicy()).To(Equal(policy))
		Expect(t.bareMetalInstance.GetStatus().GetHub()).To(Equal("hub-1"))
		Expect(t.bareMetalInstance.GetStatus().GetSecureBootRequested()).To(BeTrue())
	})

	It("includes only the boolean decision in the status update mask", func() {
		policy := privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
		before := privatev1.BareMetalInstance_builder{
			Spec: privatev1.BareMetalInstanceSpec_builder{SecureBootPolicy: policy.Enum()}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				SecureBootRequested: boolPtr(false),
			}.Build(),
		}.Build()
		after := privatev1.BareMetalInstance_builder{
			Spec: privatev1.BareMetalInstanceSpec_builder{SecureBootPolicy: policy.Enum()}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				SecureBootRequested: boolPtr(true),
			}.Build(),
		}.Build()

		mask := masks.NewCalculator().Build().Calculate(before, after)
		Expect(mask.GetPaths()).To(ContainElement("status.secure_boot_requested"))
		Expect(mask.GetPaths()).ToNot(ContainElement("spec.secure_boot_policy"))
	})

	It("captures the decision in the real reconciliation update mask", func() {
		const (
			bmiID        = "bmi-secure-boot-mask"
			hubID        = "hub-1"
			hubNamespace = "hub-ns"
		)
		operatorObject := &bmfov1alpha1.BareMetalInstance{
			Namespace: hubNamespace,
			Name:      "bmi-existing",
			Labels:    map[string]string{labels.BareMetalInstanceUuid: bmiID},
			Spec:      bmfov1alpha1.BareMetalInstanceSpec{TemplateID: "osac.templates.default"},
			Status:    bmfov1alpha1.BareMetalInstanceStatus{SecureBootRequested: boolPtr(true)},
		}
		fakeClient := fake.NewClientBuilder().WithScheme(newFakeScheme()).WithObjects(operatorObject).Build()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{
			Namespace: hubNamespace,
			Client:    fakeClient,
		}, nil)
		instances := NewMockBareMetalInstancesClient(ctrl)
		var updated *privatev1.BareMetalInstancesUpdateRequest
		instances.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, request *privatev1.BareMetalInstancesUpdateRequest, _ ...grpc.CallOption) (
				*privatev1.BareMetalInstancesUpdateResponse, error) {
				updated = request
				return privatev1.BareMetalInstancesUpdateResponse_builder{}.Build(), nil
			})

		policy := privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
		bmi := privatev1.BareMetalInstance_builder{
			Id: bmiID,
			Metadata: privatev1.Metadata_builder{
				Tenant:     "tenant-a",
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				Template:         privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
				InstanceType:     privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
				SecureBootPolicy: policy.Enum(),
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				Hub:                 hubID,
				State:               privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
				SecureBootRequested: boolPtr(false),
			}.Build(),
		}.Build()
		f := &function{
			logger:                       logger,
			hubCache:                     hubCache,
			bareMetalInstancesClient:     instances,
			bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			maskCalculator:               masks.NewCalculator().Build(),
		}

		Expect(f.run(context.Background(), bmi)).To(Succeed())
		Expect(updated).ToNot(BeNil())
		Expect(updated.GetUpdateMask().GetPaths()).To(ContainElement("status.secure_boot_requested"))
		Expect(updated.GetUpdateMask().GetPaths()).ToNot(ContainElement("spec.secure_boot_policy"))
		Expect(updated.GetObject().GetSpec().GetSecureBootPolicy()).To(Equal(policy))
		Expect(updated.GetObject().GetStatus().GetSecureBootRequested()).To(BeTrue())
	})

	It("selects the first incomplete network phase in design order, regardless of slice order", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
				Conditions: []metav1.Condition{
					networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionFalse,
						bmfov1alpha1.HostConditionReasonIPDiscoveryFailed, "raw AAP job 81234 diagnostics"),
					networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionFalse,
						bmfov1alpha1.HostConditionReasonNetworkHandoffFailed, "raw handoff diagnostic"),
					networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue,
						"Succeeded", ""),
					networkCondition(bmfov1alpha1.HostConditionNetworkOffboardComplete, metav1.ConditionFalse,
						bmfov1alpha1.HostConditionReasonProgressing, "raw offboard diagnostic"),
				},
			},
		}

		t.syncStatus(object)

		condition := findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetReason()).To(Equal(bmfov1alpha1.HostConditionReasonProgressing))
		Expect(condition.GetMessage()).To(Equal("Network cleanup is in progress."))
	})

	DescribeTable("projects fixed tenant-safe network messages", func(conditionType bmfov1alpha1.BareMetalInstanceConditionType,
		reason, expectedReason, expectedMessage string, status metav1.ConditionStatus, expectedStatus privatev1.ConditionStatus) {
		t := newTask(0)
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
			Conditions: []metav1.Condition{networkCondition(conditionType, status, reason,
				"manager-private detail; AAP job 81234")},
		}})

		condition := findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(expectedStatus))
		Expect(condition.GetReason()).To(Equal(expectedReason))
		Expect(condition.GetMessage()).To(Equal(expectedMessage))
		Expect(condition.GetMessage()).ToNot(ContainSubstring("manager-private"))
		Expect(condition.GetMessage()).ToNot(ContainSubstring("81234"))
	},
		Entry("attachment failure", bmfov1alpha1.HostConditionNetworkAttachmentsReady,
			bmfov1alpha1.HostConditionReasonNetworkAttachmentFailed, bmfov1alpha1.HostConditionReasonNetworkAttachmentFailed,
			"Network attachment did not complete.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("handoff failure", bmfov1alpha1.HostConditionNetworkHandoffComplete,
			bmfov1alpha1.HostConditionReasonNetworkHandoffFailed, bmfov1alpha1.HostConditionReasonNetworkHandoffFailed,
			"Network handoff did not complete.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("IP discovery failure", bmfov1alpha1.HostConditionIPDiscoveryComplete,
			bmfov1alpha1.HostConditionReasonIPDiscoveryFailed, bmfov1alpha1.HostConditionReasonIPDiscoveryFailed,
			"IP address discovery did not complete.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("attachment progress", bmfov1alpha1.HostConditionNetworkAttachmentsReady,
			bmfov1alpha1.HostConditionReasonProgressing, bmfov1alpha1.HostConditionReasonProgressing,
			"Network attachment is in progress.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("powering off", bmfov1alpha1.HostConditionNetworkHandoffComplete,
			bmfov1alpha1.HostConditionReasonPoweringOff, bmfov1alpha1.HostConditionReasonPoweringOff,
			"Network handoff is in progress.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("powering on", bmfov1alpha1.HostConditionNetworkHandoffComplete,
			bmfov1alpha1.HostConditionReasonPoweringOn, bmfov1alpha1.HostConditionReasonPoweringOn,
			"Network handoff is in progress.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("lease pending", bmfov1alpha1.HostConditionIPDiscoveryComplete,
			bmfov1alpha1.HostConditionReasonLeasePending, bmfov1alpha1.HostConditionReasonLeasePending,
			"IP address discovery is in progress.", metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("offboarding", bmfov1alpha1.HostConditionNetworkOffboardComplete,
			"Offboarding", "Offboarding", "Network cleanup is in progress.",
			metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("network detaching", bmfov1alpha1.HostConditionNetworkOffboardComplete,
			"NetworkDetaching", "NetworkDetaching", "Network cleanup is in progress.",
			metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("power off failure", bmfov1alpha1.HostConditionNetworkOffboardComplete,
			"PowerOffFailed", "PowerOffFailed", "Network cleanup did not complete.",
			metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("unknown failure", bmfov1alpha1.HostConditionNetworkAttachmentsReady,
			"ManagerFailureWithSensitiveDetails", "NetworkSetupFailed", "Network setup did not complete.",
			metav1.ConditionFalse, privatev1.ConditionStatus_CONDITION_STATUS_FALSE),
		Entry("unknown status", bmfov1alpha1.HostConditionNetworkAttachmentsReady,
			"ManagerFailureWithSensitiveDetails", "NetworkSetupFailed", "Network setup did not complete.",
			metav1.ConditionUnknown, privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED),
	)

	It("reports disabled networking and successful completion with fixed messages", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Conditions: []metav1.Condition{
				networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue,
					"Skipped", "Networking provisioning disabled"),
				networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionTrue,
					"Skipped", "Networking provisioning disabled"),
				networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionTrue,
					"Skipped", "Networking provisioning disabled"),
			},
		}}
		t.syncStatus(object)
		condition := findNetworkReady(t)
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(condition.GetReason()).To(Equal("ProvisioningDisabled"))
		Expect(condition.GetMessage()).To(Equal("Provider networking is disabled; this operation was skipped."))

		// The current BMF shape: reason ProvisioningDisabled on each network condition.
		t = newTask(0)
		object.Status.Conditions = []metav1.Condition{
			networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue,
				bmfov1alpha1.HostConditionReasonProvisioningDisabled,
				"Network attachment provisioning is disabled; no attachment was created"),
			networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionTrue,
				bmfov1alpha1.HostConditionReasonProvisioningDisabled,
				"Network handoff is disabled; no host power cycle was requested"),
			networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionTrue,
				bmfov1alpha1.HostConditionReasonProvisioningDisabled,
				"IP lease discovery is disabled; no lease was queried"),
		}
		t.syncStatus(object)
		condition = findNetworkReady(t)
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(condition.GetReason()).To(Equal("ProvisioningDisabled"))
		Expect(condition.GetMessage()).To(Equal("Provider networking is disabled; this operation was skipped."))
		// The public BMI omits a tenant IP in the disabled mode.
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()).To(BeEmpty())

		t = newTask(0)
		object.Status.Conditions = []metav1.Condition{
			networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue,
				"Skipped", "No network attachments configured"),
			networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionTrue,
				"Skipped", "No network attachments configured"),
			networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionTrue,
				"Skipped", "No network attachments configured"),
		}
		t.syncStatus(object)
		condition = findNetworkReady(t)
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(condition.GetReason()).To(Equal("IPDiscovered"))
		Expect(condition.GetMessage()).To(Equal("Network setup is complete."))

		t = newTask(0)
		object.Status.Conditions = []metav1.Condition{
			networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue,
				"Succeeded", "Network attachment is ready"),
			networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionTrue,
				"Succeeded", "Network handoff completed"),
			networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionTrue,
				"Succeeded", "DHCP lease discovery completed"),
		}
		t.syncStatus(object)
		condition = findNetworkReady(t)
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(condition.GetReason()).To(Equal("IPDiscovered"))
		Expect(condition.GetMessage()).To(Equal("Network setup is complete."))
	})

	It("only synthesizes setup progress while the BMF instance is progressing", func() {
		t := newTask(0)
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
		}})
		condition := findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetReason()).To(Equal("Progressing"))
		Expect(condition.GetMessage()).To(Equal("Network setup is in progress."))

		t = newTask(0)
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
			Conditions: []metav1.Condition{
				networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady,
					metav1.ConditionTrue, "Succeeded", ""),
			},
		}})
		condition = findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetReason()).To(Equal("Progressing"))
		Expect(condition.GetMessage()).To(Equal("Network setup is in progress."))

		t = newTask(0)
		t.updateCondition(networkReadyType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "stale", "stale")
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseFailed,
		}})
		Expect(findNetworkReady(t)).To(BeNil())
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))

		t = newTask(0)
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseFailed,
			Conditions: []metav1.Condition{
				networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady,
					metav1.ConditionTrue, "Succeeded", ""),
			},
		}})
		Expect(findNetworkReady(t)).To(BeNil())
	})

	It("retains the last network condition during deletion when BMF has no current network condition", func() {
		t := newTask(0)
		t.updateCondition(networkReadyType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"PowerOffFailed", "Network cleanup did not complete.")

		t.syncStatus(&bmfov1alpha1.BareMetalInstance{Status: bmfov1alpha1.BareMetalInstanceStatus{
			Phase: bmfov1alpha1.BareMetalInstancePhaseDeleting,
		}})

		condition := findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetReason()).To(Equal("PowerOffFailed"))
		Expect(condition.GetMessage()).To(Equal("Network cleanup did not complete."))
	})

	It("reports an accepted deletion as DELETING while network cleanup is pending", func() {
		t := newTask(0)
		deletionTimestamp := metav1.NewTime(time.Now())
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{
			DeletionTimestamp: &deletionTimestamp,
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					networkCondition(bmfov1alpha1.HostConditionNetworkOffboardComplete, metav1.ConditionFalse,
						bmfov1alpha1.HostConditionReasonProgressing, "host is powering off"),
					networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady, metav1.ConditionTrue, "Succeeded", ""),
					networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete, metav1.ConditionTrue, "Succeeded", ""),
					networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete, metav1.ConditionTrue, "Succeeded", ""),
				},
			},
		})

		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))
		condition := findNetworkReady(t)
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetMessage()).To(Equal("Network cleanup is in progress."))
	})

	It("keeps network readiness false after offboarding completes during deletion", func() {
		t := newTask(0)
		deletionTimestamp := metav1.NewTime(time.Now())
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{
			DeletionTimestamp: &deletionTimestamp,
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					networkCondition(bmfov1alpha1.HostConditionNetworkOffboardComplete,
						metav1.ConditionTrue, "Succeeded", "host is powered off"),
					networkCondition(bmfov1alpha1.HostConditionNetworkAttachmentsReady,
						metav1.ConditionTrue, "Succeeded", ""),
					networkCondition(bmfov1alpha1.HostConditionNetworkHandoffComplete,
						metav1.ConditionTrue, "Succeeded", ""),
					networkCondition(bmfov1alpha1.HostConditionIPDiscoveryComplete,
						metav1.ConditionTrue, "Succeeded", ""),
				},
			},
		})

		condition := findNetworkReady(t)
		Expect(condition).ToNot(BeNil())
		Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(condition.GetReason()).To(Equal("Deleting"))
		Expect(condition.GetMessage()).To(Equal("Network cleanup is in progress."))
	})

	It("should not change state when object is nil", func() {
		t := newTask(0)
		t.syncStatus(nil)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING))
	})

	It("should project assigned host names and keep the last value if the CR is briefly empty", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Spec: bmfov1alpha1.BareMetalInstanceSpec{ExternalHostName: "host-a"},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetExternalHostName()).To(Equal("host-a"))

		object.Spec.ExternalHostName = ""
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetExternalHostName()).To(Equal("host-a"))
	})

	It("should not change state when phase is empty", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING))
	})

	It("should map Allocating phase to PROVISIONING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseAllocating,
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING))
	})

	It("should map Progressing phase to PROVISIONING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING))
	})

	It("should map Ready phase with PowerOn condition to RUNNING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOn,
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING))
	})

	It("should set state_transition_time when the state changes", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOn,
					},
				},
			},
		}

		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetStateTransitionTime()).ToNot(BeNil())
		Expect(t.bareMetalInstance.GetStatus().GetStateTransitionTime().AsTime()).To(
			BeTemporally("~", time.Now(), time.Second))
	})

	It("should use the backend transition time when it is available", func() {
		transitionTime := time.Date(2026, time.January, 15, 12, 30, 45, 0, time.UTC)
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:               string(bmfov1alpha1.HostConditionPowerSynced),
						Status:             metav1.ConditionTrue,
						Reason:             bmfov1alpha1.HostConditionReasonPowerOn,
						LastTransitionTime: metav1.NewTime(transitionTime),
					},
				},
			},
		}

		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(transitionTime))
	})

	It("should preserve state_transition_time when the state is unchanged", func() {
		transitionTime := timestamppb.New(time.Unix(123, 456))
		t := &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-sync-test",
				Status: privatev1.BareMetalInstanceStatus_builder{
					State:               privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING,
					StateTransitionTime: transitionTime,
				}.Build(),
			}.Build(),
		}
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOn,
					},
				},
			},
		}

		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetStateTransitionTime().AsTime()).To(Equal(transitionTime.AsTime()))
	})

	It("should map Ready phase with PowerOff condition to STOPPED state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOff,
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPED))
	})

	It("should map Progressing phase with PowerSynced Progressing and RunStrategy Always to STARTING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Spec: bmfov1alpha1.BareMetalInstanceSpec{
				RunStrategy: bmfov1alpha1.RunStrategyAlways,
			},
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonProgressing,
						Message: "node power state is transitioning",
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STARTING))
	})

	It("should map Progressing phase with PowerSynced Progressing and RunStrategy Halted to STOPPING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Spec: bmfov1alpha1.BareMetalInstanceSpec{
				RunStrategy: bmfov1alpha1.RunStrategyHalted,
			},
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonProgressing,
						Message: "node power state is transitioning",
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPING))
	})

	It("should map PowerSynced=False with non-Progressing reason to FAILED state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionFalse,
						Reason: bmfov1alpha1.HostConditionReasonIronicAPIFailure,
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))
	})

	It("should map Failed phase to FAILED state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseFailed,
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED))
	})

	It("should map Deleting phase to DELETING state", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseDeleting,
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING))
	})

	It("should set PROVISIONED reason=NetworkSetup when ProvisionTemplateComplete is True but network absent", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status: metav1.ConditionTrue,
						Reason: "Succeeded",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(cond).ToNot(BeNil())
		Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(cond.GetReason()).To(Equal(string(bmfov1alpha1.StageNetworkSetup)))
		Expect(cond.GetMessage()).To(Equal("Network attachment is in progress."))
	})

	It("should not set PROVISIONED=True when ProvisionTemplateComplete is absent", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(cond.GetStatus()).ToNot(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("should not set PROVISIONED=True when ProvisionTemplateComplete=False", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status: metav1.ConditionFalse,
						Reason: "Progressing",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(cond.GetStatus()).ToNot(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("should reflect the current stage when conditions advance (no ratchet)", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionAllocated),
						Status: metav1.ConditionTrue,
						Reason: "Allocated",
					},
					{
						Type:   string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status: metav1.ConditionFalse,
						Reason: bmfov1alpha1.HostConditionReasonProgressing,
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(cond).ToNot(BeNil())
		Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(cond.GetReason()).To(Equal(string(bmfov1alpha1.StageProvisioning)))
	})

	It("should map ProvisionTemplateComplete condition to CONFIGURATION_APPLIED with sanitized message", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status:  metav1.ConditionTrue,
						Reason:  "Complete",
						Message: "Provision template completed",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		Expect(cond).ToNot(BeNil())
		Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(cond.GetMessage()).To(Equal("Configuration successfully applied"))
	})

	DescribeTable("should set READY=False when state is PROVISIONING, DELETING, or FAILED",
		func(phase bmfov1alpha1.BareMetalInstancePhaseType) {
			t := newTask(0)
			object := &bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{Phase: phase},
			}
			t.syncStatus(object)
			cond := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
			Expect(cond).ToNot(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		},
		Entry("Allocating → PROVISIONING", bmfov1alpha1.BareMetalInstancePhaseAllocating),
		Entry("Progressing → PROVISIONING", bmfov1alpha1.BareMetalInstancePhaseProgressing),
		Entry("Deleting → DELETING", bmfov1alpha1.BareMetalInstancePhaseDeleting),
		Entry("Failed → FAILED", bmfov1alpha1.BareMetalInstancePhaseFailed),
	)

	DescribeTable("should set READY=True when state is RUNNING or STOPPED",
		func(phase bmfov1alpha1.BareMetalInstancePhaseType, cond metav1.Condition) {
			t := newTask(0)
			object := &bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{
					Phase:      phase,
					Conditions: []metav1.Condition{cond},
				},
			}
			t.syncStatus(object)
			ready := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
			Expect(ready).ToNot(BeNil())
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		},
		Entry("Ready+PowerOn → RUNNING", bmfov1alpha1.BareMetalInstancePhaseReady,
			metav1.Condition{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionTrue, Reason: bmfov1alpha1.HostConditionReasonPowerOn}),
		Entry("Ready+PowerOff → STOPPED", bmfov1alpha1.BareMetalInstancePhaseReady,
			metav1.Condition{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionTrue, Reason: bmfov1alpha1.HostConditionReasonPowerOff}),
	)

	It("should set RESTART_IN_PROGRESS when PowerSynced is False with Progressing reason and restart is pending", func() {
		t := newTask(42)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonProgressing,
						Message: "Power cycle in progress",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(cond).ToNot(BeNil())
		Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(cond.GetMessage()).To(Equal("Restart in progress"))
	})

	It("should not set RESTART_IN_PROGRESS when PowerSynced is False with Progressing reason but no restart pending", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonProgressing,
						Message: "node power state is transitioning",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(cond).To(BeNil())
	})

	DescribeTable("should set RESTART_FAILED with PowerSyncFailed reason for any failure when restart is pending",
		func(reason string) {
			t := newTask(42)
			object := &bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{
					Conditions: []metav1.Condition{
						{
							Type:    string(bmfov1alpha1.HostConditionPowerSynced),
							Status:  metav1.ConditionFalse,
							Reason:  reason,
							Message: "something went wrong",
						},
					},
				},
			}
			t.syncStatus(object)
			cond := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
			Expect(cond).ToNot(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			Expect(cond.GetReason()).To(Equal("PowerSyncFailed"))
		},
		Entry("IronicAPIFailure", bmfov1alpha1.HostConditionReasonIronicAPIFailure),
		Entry("unknown failure reason", "SomeOtherFailure"),
	)

	It("should not set RESTART_FAILED when PowerSynced fails but no restart pending", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonIronicAPIFailure,
						Message: "backend API call failed",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(cond).To(BeNil())
	})

	It("should clear RESTART_FAILED when RESTART_IN_PROGRESS becomes True", func() {
		t := newTask(42)
		t.updateCondition(
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE, "PowerSyncFailed", "Restart failed")

		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionFalse,
						Reason: bmfov1alpha1.HostConditionReasonProgressing,
					},
				},
			},
		}
		t.syncStatus(object)

		inProgress := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(inProgress.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		failed := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(failed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("should clear RESTART_IN_PROGRESS when RESTART_FAILED becomes True", func() {
		t := newTask(42)
		t.updateCondition(
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE, "Progressing", "Restart in progress")

		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionFalse,
						Reason: bmfov1alpha1.HostConditionReasonIronicAPIFailure,
					},
				},
			},
		}
		t.syncStatus(object)

		failed := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(failed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		inProgress := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(inProgress.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("should clear restart conditions and sync restart trigger when PowerSynced is True", func() {
		t := newTask(42)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionTrue,
						Reason:  bmfov1alpha1.HostConditionReasonPowerOn,
						Message: "Power on complete",
					},
				},
			},
		}
		t.syncStatus(object)

		inProgress := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(inProgress).ToNot(BeNil())
		Expect(inProgress.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		failed := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(failed).ToNot(BeNil())
		Expect(failed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		Expect(t.bareMetalInstance.GetStatus().GetRestartTrigger()).To(Equal(int64(42)))
	})

	It("should not echo restart trigger when operator has not completed restart", func() {
		t := newTask(42)
		object := &bmfov1alpha1.BareMetalInstance{
			Spec: bmfov1alpha1.BareMetalInstanceSpec{
				RestartTrigger: 42,
			},
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				RestartTrigger: 0,
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionTrue,
						Reason:  bmfov1alpha1.HostConditionReasonPowerOn,
						Message: "Power on complete",
					},
				},
			},
		}
		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetRestartTrigger()).To(Equal(int64(0)))

		inProgress := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(inProgress).ToNot(BeNil())
		Expect(inProgress.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		failed := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(failed).ToNot(BeNil())
		Expect(failed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("should not set restart conditions when PowerSynced is False with unhandled reason", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionPowerSynced),
						Status:  metav1.ConditionFalse,
						Reason:  "UnknownReason",
						Message: "Something unexpected",
					},
				},
			},
		}
		t.syncStatus(object)

		inProgress := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS)
		Expect(inProgress).To(BeNil())

		failed := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_RESTART_FAILED)
		Expect(failed).To(BeNil())
	})

	It("should map multiple conditions in a single call", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionAllocated),
						Status: metav1.ConditionTrue,
						Reason: "HostAllocated",
					},
					{
						Type:   string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status: metav1.ConditionTrue,
						Reason: "Complete",
					},
					{
						Type:   string(bmfov1alpha1.HostConditionAvailable),
						Status: metav1.ConditionTrue,
						Reason: "HostAvailable",
					},
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOn,
					},
				},
			},
		}
		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING))

		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		configApplied := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		Expect(configApplied).ToNot(BeNil())
		Expect(configApplied.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))

		ready := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("should leave network attachment statuses empty when K8s CR has none", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{
						Type:   string(bmfov1alpha1.HostConditionPowerSynced),
						Status: metav1.ConditionTrue,
						Reason: bmfov1alpha1.HostConditionReasonPowerOn,
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()).To(BeEmpty())
	})

	It("should clear previously synced network attachment statuses when K8s CR has none", func() {
		t := newTask(0)
		t.bareMetalInstance.GetStatus().SetNetworkAttachmentStatuses([]*privatev1.BareMetalNetworkAttachmentStatus{
			privatev1.BareMetalNetworkAttachmentStatus_builder{
				Interface: "stale-nic",
				SubnetRef: "stale-subnet",
				IpAddress: "10.99.99.99",
				Primary:   true,
			}.Build(),
		})
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()).To(HaveLen(1))

		object := &bmfov1alpha1.BareMetalInstance{}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()).To(BeEmpty())
	})

	It("should sync a single network attachment status from K8s CR", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				NetworkAttachmentStatuses: []bmfov1alpha1.BareMetalNetworkAttachmentStatus{
					{
						Interface:  "data-0",
						SubnetRef:  "subnet-abc",
						IPAddress:  "10.0.1.5",
						MACAddress: "AA:BB:CC:DD:EE:FF",
						Primary:    true,
					},
				},
			},
		}
		t.syncStatus(object)
		statuses := t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()
		Expect(statuses).To(HaveLen(1))
		Expect(statuses[0].GetInterface()).To(Equal("data-0"))
		Expect(statuses[0].GetSubnetRef()).To(Equal("subnet-abc"))
		Expect(statuses[0].GetIpAddress()).To(Equal("10.0.1.5"))
		Expect(statuses[0].GetMacAddress()).To(Equal("aa:bb:cc:dd:ee:ff"))
		Expect(statuses[0].GetPrimary()).To(BeTrue())
	})

	It("should project networking stage completion times from K8s CR conditions", func() {
		t := newTask(0)
		handoff := metav1.NewTime(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
		discovered := metav1.NewTime(handoff.Add(2 * time.Minute))
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:               string(bmfov1alpha1.HostConditionNetworkHandoffComplete),
						Status:             metav1.ConditionTrue,
						LastTransitionTime: handoff,
					},
					{
						Type:               string(bmfov1alpha1.HostConditionIPDiscoveryComplete),
						Status:             metav1.ConditionTrue,
						LastTransitionTime: discovered,
					},
				},
			},
		}
		t.syncStatus(object)
		status := t.bareMetalInstance.GetStatus()
		Expect(status.GetNetworkHandoffCompleteAt()).NotTo(BeNil())
		Expect(status.GetNetworkHandoffCompleteAt().AsTime()).To(Equal(handoff.Time))
		Expect(status.GetIpDiscoveryCompleteAt()).NotTo(BeNil())
		Expect(status.GetIpDiscoveryCompleteAt().AsTime()).To(Equal(discovered.Time))
	})

	It("should keep the reported transition time on a mirrored condition", func() {
		t := newTask(0)
		transition := metav1.NewTime(time.Date(2026, 11, 17, 11, 30, 0, 0, time.UTC))
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{{
					Type:               string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
					Status:             metav1.ConditionTrue,
					LastTransitionTime: transition,
				}},
			},
		}
		t.syncStatus(object)
		condition := conditionOf(t,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		Expect(condition).NotTo(BeNil())
		Expect(condition.GetLastTransitionTime()).NotTo(BeNil())
		Expect(condition.GetLastTransitionTime().AsTime()).To(Equal(transition.Time))
	})

	It("should take a newer source transition time while the mirrored status is unchanged", func() {
		stale := timestamppb.New(time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC))
		reprovisioned := metav1.NewTime(time.Date(2026, 11, 17, 11, 30, 0, 0, time.UTC))
		t := &task{
			r: &function{logger: logger},
			bareMetalInstance: privatev1.BareMetalInstance_builder{
				Id: "bmi-sync-test",
				Status: privatev1.BareMetalInstanceStatus_builder{
					Conditions: []*privatev1.BareMetalInstanceCondition{
						privatev1.BareMetalInstanceCondition_builder{
							Type:               privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED,
							Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
							LastTransitionTime: stale,
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{{
					Type:               string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
					Status:             metav1.ConditionTrue,
					LastTransitionTime: reprovisioned,
				}},
			},
		}
		t.syncStatus(object)
		condition := conditionOf(t,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		Expect(condition).NotTo(BeNil())
		Expect(condition.GetLastTransitionTime()).NotTo(BeNil())
		Expect(condition.GetLastTransitionTime().AsTime()).To(Equal(reprovisioned.Time))
	})

	It("should sync multiple network attachment statuses preserving order", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				NetworkAttachmentStatuses: []bmfov1alpha1.BareMetalNetworkAttachmentStatus{
					{
						Interface: "data-0",
						SubnetRef: "subnet-data",
						IPAddress: "10.0.1.5",
						Primary:   true,
					},
					{
						Interface: "data-1",
						SubnetRef: "subnet-storage",
						IPAddress: "10.0.2.10",
						Primary:   false,
					},
				},
			},
		}
		t.syncStatus(object)
		statuses := t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()
		Expect(statuses).To(HaveLen(2))
		Expect(statuses[0].GetInterface()).To(Equal("data-0"))
		Expect(statuses[0].GetSubnetRef()).To(Equal("subnet-data"))
		Expect(statuses[0].GetIpAddress()).To(Equal("10.0.1.5"))
		Expect(statuses[0].GetPrimary()).To(BeTrue())
		Expect(statuses[1].GetInterface()).To(Equal("data-1"))
		Expect(statuses[1].GetSubnetRef()).To(Equal("subnet-storage"))
		Expect(statuses[1].GetIpAddress()).To(Equal("10.0.2.10"))
		Expect(statuses[1].GetPrimary()).To(BeFalse())
	})

	It("should sync network attachment status with empty ip_address (pre-DHCP)", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				NetworkAttachmentStatuses: []bmfov1alpha1.BareMetalNetworkAttachmentStatus{
					{
						Interface: "data-0",
						SubnetRef: "subnet-abc",
						Primary:   true,
					},
				},
			},
		}
		t.syncStatus(object)
		statuses := t.bareMetalInstance.GetStatus().GetNetworkAttachmentStatuses()
		Expect(statuses).To(HaveLen(1))
		Expect(statuses[0].GetIpAddress()).To(BeEmpty())
	})

	It("should not set PROVISIONED when only Allocated is True (template not yet complete)", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{
						Type:    string(bmfov1alpha1.HostConditionAllocated),
						Status:  metav1.ConditionTrue,
						Reason:  "Allocated",
						Message: "BareMetalInstance allocated a host (osac/fake-bm-host-2) from metal3",
					},
				},
			},
		}
		t.syncStatus(object)
		cond := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(cond.GetStatus()).ToNot(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("should propagate hardware.nics when CRD Hardware is non-nil and lowercase MACs", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Hardware: &bmfov1alpha1.BareMetalHardware{
					NICs: []bmfov1alpha1.BareMetalNICStatus{
						{MAC: "AA:BB:CC:DD:EE:01"}, // uppercase input — must be lowercased
					},
				},
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().HasHardware()).To(BeTrue())
		Expect(t.bareMetalInstance.GetStatus().GetHardware().GetNics()).To(HaveLen(1))
		Expect(t.bareMetalInstance.GetStatus().GetHardware().GetNics()[0].GetMac()).To(Equal("aa:bb:cc:dd:ee:01"))
	})

	It("should omit hardware field when CRD Hardware is nil", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Hardware: nil,
			},
		}
		t.syncStatus(object)
		Expect(t.bareMetalInstance.GetStatus().HasHardware()).To(BeFalse())
	})

	// --- provisioning-progress (DeriveProvisioningProgress integration) ---

	DescribeTable("should stamp PROVISIONED with the furthest-advanced in-progress stage",
		func(conditions []metav1.Condition, expectedReason string, expectedMsg string) {
			t := newTask(0)
			object := &bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{Conditions: conditions},
			}
			t.syncStatus(object)
			cond := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
			Expect(cond).ToNot(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(cond.GetReason()).To(Equal(expectedReason))
			Expect(cond.GetMessage()).To(Equal(expectedMsg))
			ready := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
			Expect(ready).ToNot(BeNil())
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		},
		Entry("no conditions → HostAllocation stage",
			[]metav1.Condition{},
			string(bmfov1alpha1.StageHostAllocation), "Host allocation is in progress."),
		Entry("Allocated=True → Provisioning stage",
			[]metav1.Condition{
				{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue, Reason: "Allocated"},
			},
			string(bmfov1alpha1.StageProvisioning), "OS provisioning is in progress."),
		Entry("ProvisionTemplateComplete=True → NetworkSetup/attachment step",
			[]metav1.Condition{
				{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue, Reason: "Allocated"},
				{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionTrue, Reason: "Succeeded"},
			},
			string(bmfov1alpha1.StageNetworkSetup), "Network attachment is in progress."),
		Entry("NetworkAttachmentsReady=True → NetworkSetup/handoff step",
			[]metav1.Condition{
				{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue, Reason: "Ready"},
			},
			string(bmfov1alpha1.StageNetworkSetup), "Network handoff is in progress."),
		Entry("NetworkHandoffComplete=True → NetworkSetup/IP-discovery step",
			[]metav1.Condition{
				{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
			},
			string(bmfov1alpha1.StageNetworkSetup), "IP address discovery is in progress."),
	)

	It("should select the furthest-advanced stage regardless of condition slice order", func() {
		// Allocated first (earlier stage), ProvisionTemplateComplete second — but order must not matter.
		condsFwd := []metav1.Condition{
			{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue, Reason: "Allocated"},
			{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionTrue, Reason: "Succeeded"},
		}
		condsRev := []metav1.Condition{
			{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionTrue, Reason: "Succeeded"},
			{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue, Reason: "Allocated"},
		}
		for _, conds := range [][]metav1.Condition{condsFwd, condsRev} {
			t := newTask(0)
			t.syncStatus(&bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{Conditions: conds},
			})
			cond := findProtoCondition(t.bareMetalInstance,
				privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
			Expect(cond).ToNot(BeNil())
			Expect(cond.GetReason()).To(Equal(string(bmfov1alpha1.StageNetworkSetup)))
		}
	})

	It("should set PROVISIONED=True/Provisioned when all network conditions are satisfied", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue, Reason: "Allocated"},
					{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionTrue, Reason: "Succeeded"},
					{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue, Reason: "Ready"},
					{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
					{Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
				},
			},
		}
		t.syncStatus(object)
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(provisioned.GetReason()).To(Equal(string(bmfov1alpha1.StateProvisioned)))
		Expect(provisioned.GetMessage()).To(Equal("Infrastructure has been allocated and provisioned."))
		ready := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(ready.GetReason()).To(Equal(string(bmfov1alpha1.StageReady)))
		Expect(ready.GetMessage()).To(Equal("Power synchronization is in progress."))
	})

	It("should set READY=True/Ready when PowerSynced is True", func() {
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseReady,
				Conditions: []metav1.Condition{
					{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionTrue, Reason: bmfov1alpha1.HostConditionReasonPowerOn},
				},
			},
		}
		t.syncStatus(object)
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(provisioned.GetReason()).To(Equal(string(bmfov1alpha1.StateProvisioned)))
		ready := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(ready.GetReason()).To(Equal(string(bmfov1alpha1.StateReady)))
		Expect(ready.GetMessage()).To(Equal("The instance is ready."))
	})

	It("should advance past network-setup when all network conditions are trivially satisfied", func() {
		// Represents an instance with no network attachment: operator sets all three
		// network conditions True trivially. The derivation must reach Provisioned.
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue, Reason: "Ready"},
					{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
					{Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
				},
			},
		}
		t.syncStatus(object)
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(provisioned.GetReason()).To(Equal(string(bmfov1alpha1.StateProvisioned)))
	})

	DescribeTable("should stamp the IC-5 failure message on the carrier condition",
		func(conditions []metav1.Condition, carrier privatev1.BareMetalInstanceConditionType,
			expectedReason string, expectedMsg string) {
			t := newTask(0)
			object := &bmfov1alpha1.BareMetalInstance{
				Status: bmfov1alpha1.BareMetalInstanceStatus{Conditions: conditions},
			}
			t.syncStatus(object)
			cond := findProtoCondition(t.bareMetalInstance, carrier)
			Expect(cond).ToNot(BeNil())
			Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(cond.GetReason()).To(Equal(expectedReason))
			Expect(cond.GetMessage()).To(Equal(expectedMsg))
		},
		Entry("NoMatchingHosts → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonNoMatchingHosts}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureNoMatchingHosts), "No bare metal host matched the requested profile."),
		Entry("HostAllocationFailed → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionFalse, Reason: "SomeAllocationError"}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureHostAllocation), "Host allocation failed."),
		Entry("SecureBootEnforcementUnsupported → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonSecureBootEnforcementUnsupported}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureSecureBootEnforcement), messageFailureSecureBootEnforcement),
		Entry("SecureBootUnsupported → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonSecureBootUnsupported}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureSecureBootEnforcement), messageFailureSecureBootEnforcement),
		Entry("ProvisionJobFailed → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionFalse, Reason: "ProvisionFailed"}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureProvisionJob), "OS installation and configuration did not complete; the provisioning job failed."),
		Entry("ImageUnsupported → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionProvisionTemplateComplete), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonUnsupportedDiskImage}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureImageUnsupported), messageFailureImageUnsupported),
		Entry("NetworkAttachmentFailed → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionFalse, Reason: "AttachmentFailed"}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureNetworkAttachment), "Network attachment did not complete."),
		Entry("NetworkHandoffFailed → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionFalse, Reason: "HandoffFailed"}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureNetworkHandoff), "Network handoff (reboot) did not complete."),
		Entry("IPDiscoveryFailed → PROVISIONED",
			[]metav1.Condition{{Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionFalse, Reason: "DiscoveryFailed"}},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			string(bmfov1alpha1.FailureIPDiscovery), "IP address discovery did not complete."),
		Entry("ReadyTimeout → READY",
			[]metav1.Condition{
				{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue, Reason: "Ready"},
				{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
				{Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
				{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonPowerSyncFailed},
			},
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY,
			string(bmfov1alpha1.FailureReadyTimeout), "The instance did not reach its powered-on ready state."),
	)

	It("should keep PROVISIONED=True/Provisioned when the ready-axis fails (ReadyTimeout)", func() {
		// The DescribeTable above asserts the READY carrier for ReadyTimeout.
		// This locks the other side: PROVISIONED must stay True (provisioning completed).
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					{Type: string(bmfov1alpha1.HostConditionNetworkAttachmentsReady), Status: metav1.ConditionTrue, Reason: "Ready"},
					{Type: string(bmfov1alpha1.HostConditionNetworkHandoffComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
					{Type: string(bmfov1alpha1.HostConditionIPDiscoveryComplete), Status: metav1.ConditionTrue, Reason: "Complete"},
					{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionFalse, Reason: bmfov1alpha1.HostConditionReasonPowerSyncFailed},
				},
			},
		}
		t.syncStatus(object)
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(provisioned.GetReason()).To(Equal(string(bmfov1alpha1.StateProvisioned)))
		Expect(provisioned.GetMessage()).To(Equal(messageProvisioned))
	})

	It("should not surface raw operator error text in any condition (TC-FR5-02)", func() {
		const rawError = "internal: ironic returned HTTP 503 with body: <stack-trace-xyz>"
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Conditions: []metav1.Condition{
					// The operator condition Message carries raw internal text; only Reason is classified.
					{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionFalse,
						Reason: bmfov1alpha1.HostConditionReasonNoMatchingHosts, Message: rawError},
				},
			},
		}
		t.syncStatus(object)
		for _, c := range t.bareMetalInstance.GetStatus().GetConditions() {
			Expect(c.GetReason()).NotTo(ContainSubstring(rawError))
			Expect(c.GetMessage()).NotTo(ContainSubstring(rawError))
		}
	})

	It("should present a retrying provision attempt as sanitized in-progress provisioning", func() {
		const rawError = "AAP HTTP 500: internal inventory traceback"
		t := newTask(0)
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseProgressing,
				Conditions: []metav1.Condition{
					{Type: string(bmfov1alpha1.HostConditionAllocated), Status: metav1.ConditionTrue},
					{
						Type:    string(bmfov1alpha1.HostConditionProvisionTemplateComplete),
						Status:  metav1.ConditionFalse,
						Reason:  bmfov1alpha1.HostConditionReasonRetrying,
						Message: "Provisioning retry scheduled after failed attempt: " + rawError,
					},
				},
			},
		}

		t.syncStatus(object)

		Expect(t.bareMetalInstance.GetStatus().GetState()).To(Equal(
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING))
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).NotTo(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(provisioned.GetReason()).To(Equal(string(bmfov1alpha1.StageProvisioning)))
		Expect(provisioned.GetMessage()).To(Equal("Provisioning is retrying after an unsuccessful attempt."))
		for _, condition := range t.bareMetalInstance.GetStatus().GetConditions() {
			Expect(condition.GetReason()).NotTo(ContainSubstring(rawError))
			Expect(condition.GetMessage()).NotTo(ContainSubstring(rawError))
		}
	})

	It("should set READY=False and leave PROVISIONED unchanged for Deleting phase", func() {
		t := newTask(0)
		// Pre-populate PROVISIONED=True to verify it is not touched during deletion.
		t.updateCondition(
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED,
			privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			string(bmfov1alpha1.StateProvisioned), "Infrastructure has been allocated and provisioned.")
		object := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Phase: bmfov1alpha1.BareMetalInstancePhaseDeleting,
				Conditions: []metav1.Condition{
					// PowerSynced=True would yield StateReady via derivation; the Deleting guard must prevent that.
					{Type: string(bmfov1alpha1.HostConditionPowerSynced), Status: metav1.ConditionTrue, Reason: bmfov1alpha1.HostConditionReasonPowerOn},
				},
			},
		}
		t.syncStatus(object)
		provisioned := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_PROVISIONED)
		Expect(provisioned).ToNot(BeNil())
		Expect(provisioned.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		ready := findProtoCondition(t.bareMetalInstance,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
		Expect(ready).ToNot(BeNil())
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	// --- end provisioning-progress ---

	It("should clear previously-set hardware when CRD Hardware becomes nil", func() {
		t := newTask(0)
		// First sync: hardware present
		withHardware := &bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{
				Hardware: &bmfov1alpha1.BareMetalHardware{
					NICs: []bmfov1alpha1.BareMetalNICStatus{{MAC: "aa:bb:cc:dd:ee:01"}},
				},
			},
		}
		t.syncStatus(withHardware)
		Expect(t.bareMetalInstance.GetStatus().HasHardware()).To(BeTrue())

		// Second sync: hardware nil — must clear stale data
		t.syncStatus(&bmfov1alpha1.BareMetalInstance{
			Status: bmfov1alpha1.BareMetalInstanceStatus{Hardware: nil},
		})
		Expect(t.bareMetalInstance.GetStatus().HasHardware()).To(BeFalse())
	})
})

var _ = Describe("sanitizeConditionMessage", func() {
	It("should return tenant-facing message for Allocated condition when True", func() {
		msg := sanitizeConditionMessage(bmfov1alpha1.HostConditionAllocated, metav1.ConditionTrue)
		Expect(msg).To(Equal("BareMetalInstance successfully provisioned"))
	})

	It("should return tenant-facing message for ProvisionTemplateComplete condition when True", func() {
		msg := sanitizeConditionMessage(bmfov1alpha1.HostConditionProvisionTemplateComplete, metav1.ConditionTrue)
		Expect(msg).To(Equal("Configuration successfully applied"))
	})

	It("should return tenant-facing message for Available condition when True", func() {
		msg := sanitizeConditionMessage(bmfov1alpha1.HostConditionAvailable, metav1.ConditionTrue)
		Expect(msg).To(Equal("BareMetalInstance is ready"))
	})

	It("should return empty message for conditions with False status", func() {
		msg := sanitizeConditionMessage(bmfov1alpha1.HostConditionAllocated, metav1.ConditionFalse)
		Expect(msg).To(BeEmpty())
	})
})

var _ = Describe("mapConditionStatus", func() {
	It("should map ConditionTrue to CONDITION_STATUS_TRUE", func() {
		Expect(mapConditionStatus(metav1.ConditionTrue)).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("should map ConditionFalse to CONDITION_STATUS_FALSE", func() {
		Expect(mapConditionStatus(metav1.ConditionFalse)).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("should map ConditionUnknown to CONDITION_STATUS_UNSPECIFIED", func() {
		Expect(mapConditionStatus(metav1.ConditionUnknown)).To(
			Equal(privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED))
	})
})

var _ = Describe("stepMessage", func() {
	DescribeTable("returns the curated in-progress message per step",
		func(step bmfov1alpha1.ProvisioningStep, expectedMsg string) {
			Expect(stepMessage(step)).To(Equal(expectedMsg))
		},
		Entry("HostAllocation", bmfov1alpha1.StepHostAllocation, "Host allocation is in progress."),
		Entry("Provisioning", bmfov1alpha1.StepProvisioning, "OS provisioning is in progress."),
		Entry("NetworkSetupAttachment", bmfov1alpha1.StepNetworkSetupAttachment, "Network attachment is in progress."),
		Entry("NetworkSetupHandoff", bmfov1alpha1.StepNetworkSetupHandoff, "Network handoff is in progress."),
		Entry("NetworkSetupIPDiscovery", bmfov1alpha1.StepNetworkSetupIPDiscovery, "IP address discovery is in progress."),
		Entry("ReadyPowerSync", bmfov1alpha1.StepReadyPowerSync, "Power synchronization is in progress."),
	)

	It("returns empty string for an unrecognized step", func() {
		Expect(stepMessage(bmfov1alpha1.ProvisioningStep("Unknown"))).To(BeEmpty())
	})
})

var _ = Describe("failureMessage", func() {
	DescribeTable("returns the IC-5 curated message per failure classification",
		func(failure bmfov1alpha1.FailureClassification, expectedMsg string) {
			Expect(failureMessage(failure)).To(Equal(expectedMsg))
		},
		Entry("NoMatchingHosts", bmfov1alpha1.FailureNoMatchingHosts, "No bare metal host matched the requested profile."),
		Entry("HostAllocationFailed", bmfov1alpha1.FailureHostAllocation, "Host allocation failed."),
		Entry("SecureBootEnforcementFailed", bmfov1alpha1.FailureSecureBootEnforcement, "The provider cannot satisfy the requested Secure Boot policy."),
		Entry("ImageUnsupported", bmfov1alpha1.FailureImageUnsupported, "The selected disk image is not compatible with the requested instance type."),
		Entry("ProvisionJobFailed", bmfov1alpha1.FailureProvisionJob, "OS installation and configuration did not complete; the provisioning job failed."),
		Entry("NetworkAttachmentFailed", bmfov1alpha1.FailureNetworkAttachment, "Network attachment did not complete."),
		Entry("NetworkHandoffFailed", bmfov1alpha1.FailureNetworkHandoff, "Network handoff (reboot) did not complete."),
		Entry("IPDiscoveryFailed", bmfov1alpha1.FailureIPDiscovery, "IP address discovery did not complete."),
		Entry("ReadyTimeout", bmfov1alpha1.FailureReadyTimeout, "The instance did not reach its powered-on ready state."),
	)

	It("returns empty string for an unrecognized classification", func() {
		Expect(failureMessage(bmfov1alpha1.FailureClassification("Unknown"))).To(BeEmpty())
	})
})

var _ = Describe("Kubernetes validation error handling", func() {
	It("should set state to FAILED when K8s Create returns Invalid error", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		const (
			bmiID        = "bmi-invalid-test"
			hubID        = "hub-1"
			hubNamespace = "test-ns"
		)

		scheme := newFakeScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "bmfo.osac.openshift.io", Kind: "BareMetalInstance"},
						"bmi-test",
						field.ErrorList{field.Invalid(field.NewPath("spec", "templateID"), "", "invalid template")},
					)
				},
			}).
			Build()

		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(&controllers.HubEntry{Namespace: hubNamespace, Client: fakeClient}, nil).
			AnyTimes()

		bareMetalInstancesClient := NewMockBareMetalInstancesClient(ctrl)
		bareMetalInstancesClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.BareMetalInstancesUpdateRequest, opts ...grpc.CallOption) (*privatev1.BareMetalInstancesUpdateResponse, error) {
				return &privatev1.BareMetalInstancesUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		bmi := privatev1.BareMetalInstance_builder{
			Id: bmiID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.BareMetalInstanceSpec_builder{
				CatalogItem:  privatev1.BareMetalInstanceCatalogItemReference_builder{Id: "catalog-1"}.Build(),
				Template:     privatev1.BareMetalInstanceTemplateReference_builder{Id: "osac.templates.default"}.Build(),
				InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "default-type", Tenant: "shared"}.Build(),
			}.Build(),
			Status: privatev1.BareMetalInstanceStatus_builder{
				Hub: hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:                       logger,
			hubCache:                     hubCache,
			bareMetalInstancesClient:     bareMetalInstancesClient,
			bareMetalInstanceTypesClient: defaultFakeBareMetalInstanceTypesClient(),
			maskCalculator:               masks.NewCalculator().Build(),
		}

		err := f.run(ctx, bmi)
		Expect(err).ToNot(HaveOccurred())

		Expect(bmi.GetStatus().GetState()).To(
			Equal(privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED),
		)

		cond := findProtoCondition(bmi,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		Expect(cond).ToNot(BeNil())
		Expect(cond.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(cond.GetReason()).To(Equal("ValidationFailed"))
		Expect(cond.GetMessage()).To(ContainSubstring("invalid template"))
	})
})

func defaultFakeBareMetalInstanceTypesClient() *fakeBareMetalInstanceTypesClient {
	return &fakeBareMetalInstanceTypesClient{
		getResponse: privatev1.BareMetalInstanceTypesGetResponse_builder{
			Object: privatev1.BareMetalInstanceType_builder{
				Spec: privatev1.BareMetalInstanceTypeSpec_builder{
					HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
						MatchLabels: map[string]string{
							"resourceClass": "compute",
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build(),
	}
}

// fakeBareMetalInstanceTypesClient is a test double for the BareMetalInstanceTypesClient.
type fakeBareMetalInstanceTypesClient struct {
	privatev1.BareMetalInstanceTypesClient
	getResponse *privatev1.BareMetalInstanceTypesGetResponse
	getError    error
}

func (c *fakeBareMetalInstanceTypesClient) Get(ctx context.Context, req *privatev1.BareMetalInstanceTypesGetRequest, opts ...grpc.CallOption) (*privatev1.BareMetalInstanceTypesGetResponse, error) {
	return c.getResponse, c.getError
}

func conditionOf(t *task, conditionType privatev1.BareMetalInstanceConditionType) *privatev1.BareMetalInstanceCondition {
	for _, condition := range t.bareMetalInstance.GetStatus().GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}
