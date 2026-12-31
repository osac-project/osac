/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package externalip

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
	"google.golang.org/protobuf/types/known/timestamppb"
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

var _ = Describe("buildSpec", func() {
	It("Includes pool in spec", func() {
		t := &task{
			externalIP: privatev1.ExternalIP_builder{
				Id: "eip-test-1",
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: "pool-abc123"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.Pool).To(Equal("pool-abc123"))
	})

	It("Does not include status fields", func() {
		t := &task{
			externalIP: privatev1.ExternalIP_builder{
				Id: "eip-test-3",
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: "pool-abc789"}.Build(),
				}.Build(),
				Status: privatev1.ExternalIPStatus_builder{
					State:   privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
					Hub:     "hub-1",
					Address: "10.0.0.5",
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.Pool).To(Equal("pool-abc789"))
	})
})

// newExternalIPCR creates a typed ExternalIP CR for use with the fake client.
func newExternalIPCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.ExternalIP {
	obj := &osacv1alpha1.ExternalIP{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.ExternalIPUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/externalip"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the external IP.
func hasFinalizer(externalIP *privatev1.ExternalIP) bool {
	return slices.Contains(externalIP.GetMetadata().GetFinalizers(), finalizers.Controller)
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
func newTaskForDelete(externalIPID, hubID string, hubCache controllers.HubCache) *task {
	externalIP := privatev1.ExternalIP_builder{
		Id: externalIPID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.ExternalIPStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:   logger,
		hubCache: hubCache,
	}

	return &task{
		r:          f,
		externalIP: externalIP,
	}
}

var _ = Describe("delete", func() {
	const (
		externalIPID = "eip-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "externalip-test"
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

		t := newTaskForDelete(externalIPID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIP)).To(BeFalse())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newExternalIPCR(externalIPID, hubNamespace, crName, nil)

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

		t := newTaskForDelete(externalIPID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeTrue())
		// Finalizer should NOT be removed: K8s object still exists
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newExternalIPCR(externalIPID, hubNamespace, crName, &now)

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

		t := newTaskForDelete(externalIPID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeFalse())
		// Finalizer should NOT be removed: K8s object still being deleted
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(externalIPID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		// Finalizer should NOT be removed on error
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		// This test verifies the core behavior: when a hub is decommissioned/deleted,
		// the reconciler removes its finalizer to allow the external IP to be archived.
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(externalIPID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())

		err := t.delete(ctx)
		// Should return nil (not propagate the error)
		Expect(err).ToNot(HaveOccurred())
		// Finalizer should be removed to allow archiving
		Expect(hasFinalizer(t.externalIP)).To(BeFalse())
	})

	It("keeps the finalizer when no hub is assigned and resolution fails transiently", func() {
		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			externalIP := privatev1.ExternalIP_builder{
				Id: externalIPID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.ExternalIPStatus_builder{
					// No hub assigned
				}.Build(),
			}.Build()

			f := &function{
				logger:              logger,
				networkingHubReader: &fakeNetworkingHubReader{err: resolutionErr},
			}

			t := &task{
				r:          f,
				externalIP: externalIP,
			}

			Expect(hasFinalizer(t.externalIP)).To(BeTrue())

			err := t.delete(ctx)

			Expect(errors.Is(err, resolutionErr)).To(BeTrue())
			Expect(hasFinalizer(t.externalIP)).To(BeTrue(), "finalizer should remain")
		}
	})

	It("removes the finalizer when no hub is assigned and the canonical Hub is gone", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				// No hub assigned
			}.Build(),
		}.Build()

		f := &function{
			logger: logger,
			networkingHubReader: &fakeNetworkingHubReader{
				err: fmt.Errorf("canonical networking hub %q: %w", "hub-gone", controllers.ErrCanonicalHubNotFound),
			},
		}

		t := &task{
			r:          f,
			externalIP: externalIP,
		}

		Expect(hasFinalizer(t.externalIP)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIP)).To(BeFalse())
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		externalIP := privatev1.ExternalIP_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		externalIP := privatev1.ExternalIP_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "",
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		externalIP := privatev1.ExternalIP_builder{}.Build()

		t := &task{
			externalIP: externalIP,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-defaults",
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setDefaults()

		Expect(t.externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
	})

	It("should not overwrite existing state", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-existing-state",
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setDefaults()

		Expect(t.externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED))
	})

	It("should create status if it doesn't exist", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-no-status",
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		Expect(t.externalIP.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.externalIP.HasStatus()).To(BeTrue())
		Expect(t.externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
	})

	It("should stamp the transition time when setting PENDING", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-defaults-stamp",
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setDefaults()

		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
	})

	It("should keep the transition time when the state is already set", func() {
		stamp := timestamppb.New(time.Unix(1000, 0))
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-existing-stamp",
			Status: privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
				StateTransitionTime: stamp,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setDefaults()

		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).To(Equal(stamp))
	})
})

var _ = Describe("setPending", func() {
	It("should stamp the transition time when moving to PENDING", func() {
		stamp := timestamppb.New(time.Unix(1000, 0))
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-pending-stamp",
			Status: privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
				StateTransitionTime: stamp,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setPending(errors.New("retry"))

		Expect(t.externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(Equal(stamp))
		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
	})

	It("should keep the transition time when staying in PENDING", func() {
		stamp := timestamppb.New(time.Unix(1000, 0))
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-pending-keep",
			Status: privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				StateTransitionTime: stamp,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setPending(errors.New("retry"))

		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).To(Equal(stamp))
	})

	It("should stamp the transition time when PENDING has none", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-pending-no-stamp",
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setPending(errors.New("retry"))

		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
	})
})

var _ = Describe("setFailed", func() {
	It("should stamp the transition time when moving to FAILED", func() {
		stamp := timestamppb.New(time.Unix(1000, 0))
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-failed-stamp",
			Status: privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED,
				StateTransitionTime: stamp,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setFailed(errors.New("boom"))

		Expect(t.externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(Equal(stamp))
		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).NotTo(BeNil())
	})

	It("should keep the transition time when staying in FAILED", func() {
		stamp := timestamppb.New(time.Unix(1000, 0))
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-failed-keep",
			Status: privatev1.ExternalIPStatus_builder{
				State:               privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED,
				StateTransitionTime: stamp,
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		t.setFailed(errors.New("boom"))

		Expect(t.externalIP.GetStatus().GetStateTransitionTime()).To(Equal(stamp))
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
		// Should not duplicate
		Expect(t.externalIP.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-no-metadata",
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		Expect(t.externalIP.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.externalIP.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		Expect(hasFinalizer(t.externalIP)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIP)).To(BeFalse())
		// Other finalizers should remain
		Expect(t.externalIP.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		Expect(hasFinalizer(t.externalIP)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIP)).To(BeFalse())
		Expect(t.externalIP.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-no-metadata",
		}.Build()

		t := &task{
			externalIP: externalIP,
		}

		// Should not panic
		t.removeFinalizer()

		Expect(t.externalIP.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("selectHub", func() {
	It("uses the canonical Hub for empty and sticky assignments and never falls back", func() {
		ctx := context.Background()
		kubeClient := fake.NewClientBuilder().Build()
		resolver := readyNetworkingHubReader("hub-a", "hub-a-ns", kubeClient)
		f := &function{logger: logger, networkingHubReader: resolver}
		newExternalIP := func(hubID string) *privatev1.ExternalIP {
			return privatev1.ExternalIP_builder{
				Id: "eip-canonical-hub",
				Spec: privatev1.ExternalIPSpec_builder{
					Pool: privatev1.ExternalIPPoolReference_builder{Id: "pool-1"}.Build(),
				}.Build(),
				Status: privatev1.ExternalIPStatus_builder{Hub: hubID}.Build(),
			}.Build()
		}

		for _, assignedHubID := range []string{"", "hub-a"} {
			t := &task{r: f, externalIP: newExternalIP(assignedHubID)}
			Expect(t.selectHub(ctx)).To(Succeed())
			Expect(t.hubId).To(Equal("hub-a"))
			Expect(t.hubNamespace).To(Equal("hub-a-ns"))
			Expect(t.hubClient).To(BeIdenticalTo(kubeClient))
		}
		Expect(resolver.calls).To(Equal(2), "existing assignments must be checked against the canonical Hub")

		conflict := &task{r: f, externalIP: newExternalIP("hub-b")}
		Expect(conflict.selectHub(ctx)).To(MatchError(ContainSubstring(controllers.ErrResourceHubConflict.Error())))
		Expect(conflict.hubClient).To(BeNil())

		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			resolver.err = resolutionErr
			t := &task{r: f, externalIP: newExternalIP("hub-a")}
			Expect(t.selectHub(ctx)).To(MatchError(resolutionErr))
			Expect(t.hubClient).To(BeNil())
		}
	})
})

var _ = Describe("hub persistence", func() {
	const (
		externalIPID = "test-externalip-hub"
		poolID       = "pool-123"
		tenantName   = "test-tenant"
		hubID        = "test-hub-123"
		hubNamespace = "hub-123-ns"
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

	It("should persist the hub and create the ExternalIP CR in the same reconcile", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
			maskCalculator:      nil,
		}

		err := f.run(ctx, externalIP)
		Expect(err).ToNot(HaveOccurred())
		Expect(externalIP.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.ExternalIPList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
	})

	It("should not create CR when no hubs available", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{err: controllers.ErrNoNetworkingHubs}
		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			})

		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
			maskCalculator:      nil,
		}

		err := f.run(ctx, externalIP)
		Expect(errors.Is(err, controllers.ErrNoNetworkingHubs)).To(BeTrue())
		Expect(externalIP.GetStatus().GetState()).To(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING))
		Expect(externalIP.GetStatus().GetHub()).To(BeEmpty())
		Expect(externalIP.GetStatus().GetMessage()).To(ContainSubstring(controllers.ErrNoNetworkingHubs.Error()))

		list := &osacv1alpha1.ExternalIPList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty())
	})

	It("should skip hub selection if already set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
			maskCalculator:      nil,
		}

		err := f.run(ctx, externalIP)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(1), "existing assignments must be checked against the canonical Hub")

		list := &osacv1alpha1.ExternalIPList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})

	It("should adopt the CR created by an earlier reconcile", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		externalIPsClient := NewMockExternalIPsClient(ctrl)

		// First reconcile: persist hub succeeds
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).To(Equal([]string{"status.hub"}))
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			})

		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
			maskCalculator:      nil,
		}

		// First reconcile: hub="" -> selects hub, returns early, no CR
		err := f.run(ctx, externalIP)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ExternalIPList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		// Second reconcile: hub already set -> CR created
		externalIP.GetStatus().SetHub(hubID)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.ExternalIPsUpdateResponse{Object: externalIP}, nil).
			AnyTimes()

		err = f.run(ctx, externalIP)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(2), "each reconciliation must revalidate the stored Hub assignment")

		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})
})

var _ = Describe("Kubernetes lifecycle label projection", func() {
	It("projects trusted auto-created ownership labels without arbitrary metadata labels", func() {
		const (
			externalIPID = "eip-label-test"
			poolID       = "pool-label-test"
			tenantName   = "tenant-label-test"
		)
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyNetworkingHubReader("hub-1", "hub-ns", fakeClient)

		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		externalIP := privatev1.ExternalIP_builder{
			Id: externalIPID,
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
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: poolID}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   "hub-1",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
		}
		Expect(f.run(ctx, externalIP)).To(Succeed())

		list := &osacv1alpha1.ExternalIPList{}
		Expect(fakeClient.List(ctx, list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created", "true"))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue("osac.openshift.io/auto-created-for", "cluster-123"))
		Expect(list.Items[0].Labels).To(HaveKeyWithValue(labels.ExternalIPUuid, externalIPID))
		Expect(list.Items[0].Labels).ToNot(HaveKey("example.com/user-label"))

		// Existing CRs from before these labels were projected must be repaired on reconcile.
		legacy := list.Items[0].DeepCopy()
		legacy.Labels = map[string]string{labels.ExternalIPUuid: externalIPID}
		Expect(fakeClient.Update(ctx, legacy)).To(Succeed())
		Expect(f.run(ctx, externalIP)).To(Succeed())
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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ExternalIP"},
						"",
						field.ErrorList{
							field.Invalid(field.NewPath("spec", "pool"), "bad-pool", "pool reference is invalid"),
						},
					)
				},
			}).
			Build()

		resolver := readyNetworkingHubReader("hub-validation", "hub-ns", fakeClient)

		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		externalIP := privatev1.ExternalIP_builder{
			Id: "eip-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: "pool-test"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
				Hub:   "hub-validation",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: resolver,
			maskCalculator:      nil,
		}

		err := f.run(ctx, externalIP)
		Expect(err).ToNot(HaveOccurred())

		Expect(externalIP.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED),
		)
		Expect(externalIP.GetStatus().GetMessage()).To(ContainSubstring("pool reference is invalid"))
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
		externalIPID = "eip-transient"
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

	newExternalIP := func() *privatev1.ExternalIP {
		return privatev1.ExternalIP_builder{
			Id: externalIPID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPSpec_builder{
				Pool: privatev1.ExternalIPPoolReference_builder{Id: "pool-1"}.Build(),
			}.Build(),
			Status: privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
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

		var saved []*privatev1.ExternalIPsUpdateRequest
		externalIPsClient := NewMockExternalIPsClient(ctrl)
		externalIPsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ExternalIPsUpdateRequest, _ ...grpc.CallOption) (*privatev1.ExternalIPsUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.ExternalIPsUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:              logger,
			externalIPsClient:   externalIPsClient,
			networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newExternalIP())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		externalIP := newExternalIP()
		Expect(f.run(ctx, externalIP)).To(Succeed())
		Expect(externalIP.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(externalIP.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))

		objects := &osacv1alpha1.ExternalIPList{}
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
		externalIP := newExternalIP()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIP: externalIP,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(externalIP.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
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
		externalIP := newExternalIP()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIP: externalIP,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(externalIP.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newExternalIPCR(externalIPID, hubNamespace, "externalip-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		externalIP := newExternalIP()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIP: externalIP,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(externalIP.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newExternalIPCR(externalIPID, hubNamespace, "externalip-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(externalIPID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.externalIP)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		client := NewMockExternalIPsClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.ExternalIPsUpdateResponse{}, nil)
		f := &function{
			logger:              logger,
			externalIPsClient:   client,
			networkingHubReader: &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newExternalIP())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		client := NewMockExternalIPsClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:              logger,
			externalIPsClient:   client,
			networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newExternalIP())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		object := newExternalIP()
		object.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, externalIP: object}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(object)).To(BeTrue())
	})
})
