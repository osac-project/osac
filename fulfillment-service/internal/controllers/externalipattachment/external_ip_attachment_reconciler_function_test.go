/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package externalipattachment

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type fakeNetworkingHubReader struct {
	result controllers.NetworkingHubResolution
	err    error
	calls  int
}

func (f *fakeNetworkingHubReader) Resolve(context.Context) (controllers.NetworkingHubResolution, error) {
	f.calls++
	return f.result, f.err
}

func readyNetworkingHubReader(id, namespace string, client clnt.Client) *fakeNetworkingHubReader {
	return &fakeNetworkingHubReader{result: controllers.NetworkingHubResolution{
		NetworkingHub: controllers.NetworkingHub{ID: id, Namespace: namespace, Client: client},
		HubID:         id,
		State:         privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
	}}
}

// newAttachmentCR creates a typed ExternalIPAttachment CR for use with the fake client.
func newAttachmentCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.ExternalIPAttachment {
	obj := &osacv1alpha1.ExternalIPAttachment{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.ExternalIPAttachmentUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/externalipattachment"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the attachment.
func hasFinalizer(attachment *privatev1.ExternalIPAttachment) bool {
	return slices.Contains(attachment.GetMetadata().GetFinalizers(), finalizers.Controller)
}

func expectDeletionRetry(err error) {
	var retryable interface{ RequeueAfter() time.Duration }
	Expect(errors.As(err, &retryable)).To(BeTrue())
	Expect(retryable.RequeueAfter()).To(Equal(time.Second))
	var backoff interface{ UseExponentialBackoff() bool }
	Expect(errors.As(err, &backoff)).To(BeTrue())
	Expect(backoff.UseExponentialBackoff()).To(BeFalse())
}

// newTaskForDelete creates a task configured for testing delete() with hub-dependent paths.
func newTaskForDelete(attachmentID, hubID string, hubCache controllers.HubCache) *task {
	attachment := privatev1.ExternalIPAttachment_builder{
		Id: attachmentID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.ExternalIPAttachmentStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:   logger,
		hubCache: hubCache,
	}

	return &task{
		r:                    f,
		externalIPAttachment: attachment,
	}
}

var _ = Describe("buildSpec", func() {
	It("Includes externalIP and computeInstance in spec", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-1",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:      privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-abc123"}.Build(),
					ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-uuid-abc123"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.ExternalIP).To(Equal("eip-uuid-abc123"))
		Expect(spec.ComputeInstance).ToNot(BeNil())
		Expect(*spec.ComputeInstance).To(Equal("ci-uuid-abc123"))
	})

	It("Handles nil computeInstance", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-2",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-abc456"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.ExternalIP).To(Equal("eip-uuid-abc456"))
		Expect(spec.ComputeInstance).To(BeNil())
	})

	It("Includes cluster and targetEndpoint in spec", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-cluster",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-cluster"}.Build(),
					Cluster:        privatev1.ClusterLocalReference_builder{Id: "cluster-uuid-abc123"}.Build(),
					TargetEndpoint: privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API,
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.ExternalIP).To(Equal("eip-uuid-cluster"))
		Expect(spec.Cluster).ToNot(BeNil())
		Expect(*spec.Cluster).To(Equal("cluster-uuid-abc123"))
		Expect(spec.TargetEndpoint).ToNot(BeNil())
		Expect(*spec.TargetEndpoint).To(Equal(osacv1alpha1.ExternalIPAttachmentTargetEndpointAPI))
		Expect(spec.ComputeInstance).To(BeNil())
		Expect(spec.BaremetalInstance).To(BeNil())
	})

	It("Includes cluster with ingress endpoint in spec", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-ingress",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-ingress"}.Build(),
					Cluster:        privatev1.ClusterLocalReference_builder{Id: "cluster-uuid-ingress"}.Build(),
					TargetEndpoint: privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_INGRESS,
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.TargetEndpoint).ToNot(BeNil())
		Expect(*spec.TargetEndpoint).To(Equal(osacv1alpha1.ExternalIPAttachmentTargetEndpointIngress))
	})

	It("Includes baremetalInstance in spec", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-bmi",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:        privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-bmi"}.Build(),
					BaremetalInstance: privatev1.BareMetalInstanceLocalReference_builder{Id: "bmi-uuid-abc123"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.ExternalIP).To(Equal("eip-uuid-bmi"))
		Expect(spec.BaremetalInstance).ToNot(BeNil())
		Expect(*spec.BaremetalInstance).To(Equal("bmi-uuid-abc123"))
		Expect(spec.ComputeInstance).To(BeNil())
		Expect(spec.Cluster).To(BeNil())
		Expect(spec.TargetEndpoint).To(BeNil())
	})

	It("Does not include status fields", func() {
		t := &task{
			externalIPAttachment: privatev1.ExternalIPAttachment_builder{
				Id: "eia-uuid-test-3",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:      privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-abc789"}.Build(),
					ComputeInstance: privatev1.ComputeInstanceLocalReference_builder{Id: "ci-uuid-xyz"}.Build(),
				}.Build(),
				Status: privatev1.ExternalIPAttachmentStatus_builder{
					State:             privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY,
					Hub:               "hub-1",
					ExternalIpAddress: "10.0.0.5",
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.ExternalIP).To(Equal("eip-uuid-abc789"))
	})
})

var _ = Describe("delete", func() {
	const (
		attachmentID = "eia-uuid-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "externalipattachment-test"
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

	It("should remove finalizer when K8s object doesn't exist", func() {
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
			}, nil)

		t := newTaskForDelete(attachmentID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newAttachmentCR(attachmentID, hubNamespace, crName, nil)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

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

		t := newTaskForDelete(attachmentID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeTrue())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newAttachmentCR(attachmentID, hubNamespace, crName, &now)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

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

		t := newTaskForDelete(attachmentID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeFalse())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(attachmentID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(attachmentID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())
	})

	It("keeps the finalizer when no hub is assigned and resolution fails transiently", func() {
		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			attachment := privatev1.ExternalIPAttachment_builder{
				Id: attachmentID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.ExternalIPAttachmentStatus_builder{}.Build(),
			}.Build()

			f := &function{
				logger:              logger,
				networkingHubReader: &fakeNetworkingHubReader{err: resolutionErr},
			}

			t := &task{
				r:                    f,
				externalIPAttachment: attachment,
			}

			Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())

			err := t.delete(ctx)

			Expect(errors.Is(err, resolutionErr)).To(BeTrue())
			Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue(), "finalizer should remain")
		}
	})

	It("removes the finalizer when no hub is assigned and the canonical Hub is gone", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: attachmentID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{}.Build(),
		}.Build()

		f := &function{
			logger: logger,
			networkingHubReader: &fakeNetworkingHubReader{
				err: fmt.Errorf("canonical networking hub %q: %w", "hub-gone", controllers.ErrCanonicalHubNotFound),
			},
		}

		t := &task{
			r:                    f,
			externalIPAttachment: attachment,
		}

		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "",
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		attachment := privatev1.ExternalIPAttachment_builder{}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-defaults",
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		t.setDefaults()

		Expect(t.externalIPAttachment.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING),
		)
	})

	It("should not overwrite existing state", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-existing-state",
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY,
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		t.setDefaults()

		Expect(t.externalIPAttachment.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY),
		)
	})

	It("should create status if it doesn't exist", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-no-status",
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		Expect(t.externalIPAttachment.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.externalIPAttachment.HasStatus()).To(BeTrue())
		Expect(t.externalIPAttachment.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING),
		)
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
		Expect(t.externalIPAttachment.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-no-metadata",
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		Expect(t.externalIPAttachment.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.externalIPAttachment.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())
		Expect(t.externalIPAttachment.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIPAttachment)).To(BeFalse())
		Expect(t.externalIPAttachment.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-uuid-no-metadata",
		}.Build()

		t := &task{
			externalIPAttachment: attachment,
		}

		t.removeFinalizer()

		Expect(t.externalIPAttachment.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("selectHub", func() {
	It("uses the canonical Hub for empty and sticky assignments and never falls back", func() {
		ctx := context.Background()
		kubeClient := fake.NewClientBuilder().Build()
		resolver := readyNetworkingHubReader("hub-a", "hub-a-ns", kubeClient)
		f := &function{logger: logger, networkingHubReader: resolver}
		newAttachment := func(hubID string) *privatev1.ExternalIPAttachment {
			return privatev1.ExternalIPAttachment_builder{
				Id: "eia-canonical-hub",
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-1"}.Build(),
				}.Build(),
				Status: privatev1.ExternalIPAttachmentStatus_builder{Hub: hubID}.Build(),
			}.Build()
		}

		for _, assignedHubID := range []string{"", "hub-a"} {
			t := &task{r: f, externalIPAttachment: newAttachment(assignedHubID)}
			Expect(t.selectHub(ctx)).To(Succeed())
			Expect(t.hubId).To(Equal("hub-a"))
			Expect(t.hubNamespace).To(Equal("hub-a-ns"))
			Expect(t.hubClient).To(BeIdenticalTo(kubeClient))
		}
		Expect(resolver.calls).To(Equal(2))

		conflict := &task{r: f, externalIPAttachment: newAttachment("hub-b")}
		Expect(conflict.selectHub(ctx)).To(MatchError(ContainSubstring(controllers.ErrResourceHubConflict.Error())))
		Expect(conflict.hubClient).To(BeNil())

		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			resolver.err = resolutionErr
			t := &task{r: f, externalIPAttachment: newAttachment("hub-a")}
			Expect(t.selectHub(ctx)).To(MatchError(resolutionErr))
			Expect(t.hubClient).To(BeNil())
		}
	})
})

var _ = Describe("hub persistence", func() {
	const (
		attachmentID = "test-attachment-hub"
		hubID        = "test-hub-123"
		hubNamespace = "hub-123-ns"
	)

	It("creates the ExternalIPAttachment CR and persists the selected hub in the same reconcile", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		attachmentsClient := NewMockExternalIPAttachmentsClient(ctrl)
		attachmentsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPAttachmentsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPAttachmentsUpdateResponse, error) {
				return &privatev1.ExternalIPAttachmentsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		attachment := privatev1.ExternalIPAttachment_builder{
			Id: attachmentID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPAttachmentSpec_builder{
				ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
				Cluster:    privatev1.ClusterLocalReference_builder{Id: "cluster-123"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
			}.Build(),
		}.Build()

		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: attachmentsClient,
			networkingHubReader:         resolver,
			maskCalculator:              masks.NewCalculator().Build(),
		}

		Expect(f.run(ctx, attachment)).To(Succeed())
		Expect(attachment.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.ExternalIPAttachmentList{}
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))

		// The next reconcile adopts the CR instead of creating another one:
		Expect(f.run(ctx, attachment)).To(Succeed())
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})

	It("finds the CR on delete when persisting the selected hub failed after its creation", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		attachmentsClient := NewMockExternalIPAttachmentsClient(ctrl)
		attachmentsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, errors.New("Fulfillment status update failed"))

		attachment := privatev1.ExternalIPAttachment_builder{
			Id: attachmentID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPAttachmentSpec_builder{
				ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
				Cluster:    privatev1.ClusterLocalReference_builder{Id: "cluster-123"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
			}.Build(),
		}.Build()

		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: attachmentsClient,
			networkingHubReader:         resolver,
			maskCalculator:              masks.NewCalculator().Build(),
		}
		Expect(f.run(ctx, attachment)).To(MatchError(ContainSubstring("Fulfillment status update failed")))

		list := &osacv1alpha1.ExternalIPAttachmentList{}
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))

		// A later delete read from Fulfillment has no persisted hub. It looks the CR up in the canonical hub,
		// deletes it, and keeps the finalizer until the CR is gone:
		attachment.GetStatus().SetHub("")
		deleteTask := &task{r: f, externalIPAttachment: attachment}
		_ = deleteTask.delete(ctx)
		Expect(hasFinalizer(attachment)).To(BeTrue())
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())
		deleteTask = &task{r: f, externalIPAttachment: attachment}
		Expect(deleteTask.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(attachment)).To(BeFalse())
	})
})

var _ = Describe("Kubernetes lifecycle label projection", func() {
	It("projects trusted auto-created ownership labels without arbitrary metadata labels", func() {
		const (
			attachmentID = "eia-label-test"
			hubID        = "hub-label-test"
			hubNamespace = "hub-label-test-ns"
			tenantName   = "tenant-label-test"
		)
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		attachmentsClient := NewMockExternalIPAttachmentsClient(ctrl)
		attachmentsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPAttachmentsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPAttachmentsUpdateResponse, error) {
				return &privatev1.ExternalIPAttachmentsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		attachment := privatev1.ExternalIPAttachment_builder{
			Id: attachmentID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
				Creator:    "system",
				Labels: map[string]string{
					"osac.openshift.io/auto-created":     "true",
					"osac.openshift.io/auto-created-for": "cluster-123",
					"example.com/user-label":             "do-not-project",
				},
			}.Build(),
			Spec: privatev1.ExternalIPAttachmentSpec_builder{
				ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
				Cluster:    privatev1.ClusterLocalReference_builder{Id: "cluster-123"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: attachmentsClient,
			networkingHubReader:         resolver,
			maskCalculator:              masks.NewCalculator().Build(),
		}
		Expect(f.run(ctx, attachment)).To(Succeed())

		list := &osacv1alpha1.ExternalIPAttachmentList{}
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created", "true"))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created-for", "cluster-123"))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.ExternalIPAttachmentUuid, attachmentID))
		Expect(list.Items[0].Labels).ToNot(HaveKey("example.com/user-label"))

		// Existing CRs from before these labels were projected must be repaired on reconcile.
		legacy := list.Items[0].DeepCopy()
		legacy.Labels = map[string]string{labels.ExternalIPAttachmentUuid: attachmentID}
		Expect(fakeClient.Update(ctx, legacy)).To(Succeed())
		Expect(f.run(ctx, attachment)).To(Succeed())
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created", "true"))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created-for", "cluster-123"))
	})
})

var _ = Describe("Kubernetes validation error handling", func() {
	It("should set state to FAILED when K8s Create returns Invalid error", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return apierrors.NewInvalid(
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ExternalIPAttachment"},
						"eia-test",
						field.ErrorList{
							field.Invalid(
								field.NewPath("spec", "externalIP"),
								"invalid-value",
								"spec.externalIP is invalid",
							),
						},
					)
				},
			}).
			Build()

		resolver := readyNetworkingHubReader("hub-1", "test-ns", fakeClient)

		externalIPAttachmentsClient := NewMockExternalIPAttachmentsClient(ctrl)
		externalIPAttachmentsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPAttachmentsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPAttachmentsUpdateResponse, error) {
				return &privatev1.ExternalIPAttachmentsUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		attachment := privatev1.ExternalIPAttachment_builder{
			Id: "eia-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPAttachmentSpec_builder{
				ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				Hub:   "hub-1",
			}.Build(),
		}.Build()

		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: externalIPAttachmentsClient,
			networkingHubReader:         resolver,
			maskCalculator:              masks.NewCalculator().Build(),
		}

		err := f.run(ctx, attachment)
		Expect(err).ToNot(HaveOccurred())

		Expect(attachment.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED),
		)
		Expect(attachment.GetStatus().GetMessage()).To(ContainSubstring("spec.externalIP"))
	})
})

// etcdTimeoutError is what the API server returns when etcd does not answer a request in time.
func etcdTimeoutError() error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Code:    http.StatusInternalServerError,
		Message: "etcdserver: request timed out",
	}}
}

var _ = Describe("Transient errors", func() {
	const (
		attachmentID = "eia-transient"
		hubID        = "hub-1"
		hubNamespace = "hub-ns"
	)

	var (
		ctx    context.Context
		ctrl   *gomock.Controller
		scheme *runtime.Scheme
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		scheme = runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
	})

	newAttachment := func() *privatev1.ExternalIPAttachment {
		return privatev1.ExternalIPAttachment_builder{
			Id: attachmentID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPAttachmentSpec_builder{
				ExternalIp: privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
				Cluster:    privatev1.ClusterLocalReference_builder{Id: "cluster-123"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPAttachmentStatus_builder{
				State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
			}.Build(),
		}.Build()
	}

	It("retries a Create that timed out after committing, and adopts the object instead of creating another", func() {
		failedCreates := 0
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					if failedCreates > 0 {
						return c.Create(ctx, obj, opts...)
					}
					failedCreates++
					Expect(c.Create(ctx, obj, opts...)).To(Succeed())
					return etcdTimeoutError()
				},
			}).
			Build()

		var saved []*privatev1.ExternalIPAttachmentsUpdateRequest
		attachmentsClient := NewMockExternalIPAttachmentsClient(ctrl)
		attachmentsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ExternalIPAttachmentsUpdateRequest, _ ...grpc.CallOption) (*privatev1.ExternalIPAttachmentsUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.ExternalIPAttachmentsUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: attachmentsClient,
			networkingHubReader:         readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:              masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newAttachment())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		attachment := newAttachment()
		Expect(f.run(ctx, attachment)).To(Succeed())
		Expect(attachment.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(attachment.GetStatus().GetState()).ToNot(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED),
		)

		objects := &osacv1alpha1.ExternalIPAttachmentList{}
		Expect(kubeClient.List(ctx, objects, clnt.InNamespace(hubNamespace))).To(Succeed())
		Expect(objects.Items).To(HaveLen(1))
	})

	It("retries when listing the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(context.Context, clnt.WithWatch, clnt.ObjectList, ...clnt.ListOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		attachment := newAttachment()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIPAttachment: attachment,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(attachment.GetStatus().GetState()).ToNot(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED),
		)
	})

	It("retries when creating the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.CreateOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		attachment := newAttachment()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIPAttachment: attachment,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(attachment.GetStatus().GetState()).ToNot(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED),
		)
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newAttachmentCR(attachmentID, hubNamespace, "externalipattachment-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		attachment := newAttachment()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIPAttachment: attachment,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(attachment.GetStatus().GetState()).ToNot(
			Equal(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED),
		)
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newAttachmentCR(attachmentID, hubNamespace, "externalipattachment-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(attachmentID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.externalIPAttachment)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		client := NewMockExternalIPAttachmentsClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.ExternalIPAttachmentsUpdateResponse{}, nil)
		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: client,
			networkingHubReader:         &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:              masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newAttachment())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		client := NewMockExternalIPAttachmentsClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:                      logger,
			externalIPAttachmentsClient: client,
			networkingHubReader:         readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:              masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newAttachment())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		object := newAttachment()
		object.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, externalIPAttachment: object}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(object)).To(BeTrue())
	})
})
