/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package natgateway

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

// newNATGatewayCR creates a typed NATGateway CR for use with the fake client.
func newNATGatewayCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.NATGateway {
	obj := &osacv1alpha1.NATGateway{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.NATGatewayUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/natgateway"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the NAT gateway.
func hasFinalizer(natGateway *privatev1.NATGateway) bool {
	return slices.Contains(natGateway.GetMetadata().GetFinalizers(), finalizers.Controller)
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
func newTaskForDelete(gatewayID, hubID string, hubCache controllers.HubCache) *task {
	natGateway := privatev1.NATGateway_builder{
		Id: gatewayID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.NATGatewayStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:   logger,
		hubCache: hubCache,
	}

	return &task{
		r:          f,
		natGateway: natGateway,
	}
}

var _ = Describe("buildSpec", func() {
	It("Includes virtualNetwork and externalIP in spec", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-test-1",
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-uuid-abc123"}.Build(),
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-abc123"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.VirtualNetwork).To(Equal("vn-uuid-abc123"))
		Expect(spec.ExternalIP).To(Equal("eip-uuid-abc123"))
	})

	It("Does not include status fields", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-test-2",
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-uuid-abc456"}.Build(),
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-uuid-abc456"}.Build(),
				}.Build(),
				Status: privatev1.NATGatewayStatus_builder{
					State: privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY,
					Hub:   "hub-1",
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.VirtualNetwork).To(Equal("vn-uuid-abc456"))
		Expect(spec.ExternalIP).To(Equal("eip-uuid-abc456"))
	})
})

var _ = Describe("delete", func() {
	const (
		gatewayID    = "natgw-uuid-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "natgateway-test"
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

		t := newTaskForDelete(gatewayID, hubID, hubCache)
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.natGateway)).To(BeFalse())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newNATGatewayCR(gatewayID, hubNamespace, crName, nil)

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

		t := newTaskForDelete(gatewayID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeTrue())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newNATGatewayCR(gatewayID, hubNamespace, crName, &now)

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

		t := newTaskForDelete(gatewayID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeFalse())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(gatewayID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(gatewayID, hubID, hubCache)
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.natGateway)).To(BeFalse())
	})

	It("keeps the finalizer when no hub is assigned and resolution fails transiently", func() {
		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			natGateway := privatev1.NATGateway_builder{
				Id: gatewayID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.NATGatewayStatus_builder{}.Build(),
			}.Build()

			f := &function{
				logger:              logger,
				networkingHubReader: &fakeNetworkingHubReader{err: resolutionErr},
			}

			t := &task{
				r:          f,
				natGateway: natGateway,
			}

			Expect(hasFinalizer(t.natGateway)).To(BeTrue())

			err := t.delete(ctx)

			Expect(errors.Is(err, resolutionErr)).To(BeTrue())
			Expect(hasFinalizer(t.natGateway)).To(BeTrue(), "finalizer should remain")
		}
	})

	It("removes the finalizer when no hub is assigned and the canonical Hub is gone", func() {
		natGateway := privatev1.NATGateway_builder{
			Id: gatewayID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.NATGatewayStatus_builder{}.Build(),
		}.Build()

		f := &function{
			logger: logger,
			networkingHubReader: &fakeNetworkingHubReader{
				err: fmt.Errorf("canonical networking hub %q: %w", "hub-gone", controllers.ErrCanonicalHubNotFound),
			},
		}

		t := &task{
			r:          f,
			natGateway: natGateway,
		}

		Expect(hasFinalizer(t.natGateway)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.natGateway)).To(BeFalse())
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-1",
				}.Build(),
			}.Build(),
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: "",
				}.Build(),
			}.Build(),
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{}.Build(),
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-defaults",
			}.Build(),
		}

		t.setDefaults()

		Expect(t.natGateway.GetStatus().GetState()).To(
			Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_PENDING),
		)
	})

	It("should not overwrite existing state", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-existing-state",
				Status: privatev1.NATGatewayStatus_builder{
					State: privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY,
				}.Build(),
			}.Build(),
		}

		t.setDefaults()

		Expect(t.natGateway.GetStatus().GetState()).To(
			Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY),
		)
	})

	It("should create status if it doesn't exist", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-no-status",
			}.Build(),
		}

		Expect(t.natGateway.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.natGateway.HasStatus()).To(BeTrue())
		Expect(t.natGateway.GetStatus().GetState()).To(
			Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_PENDING),
		)
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-no-finalizer",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{},
				}.Build(),
			}.Build(),
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-has-finalizer",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
			}.Build(),
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
		Expect(t.natGateway.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-no-metadata",
			}.Build(),
		}

		Expect(t.natGateway.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.natGateway.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-has-finalizer",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller, "other-finalizer"},
				}.Build(),
			}.Build(),
		}

		Expect(hasFinalizer(t.natGateway)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.natGateway)).To(BeFalse())
		Expect(t.natGateway.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-no-finalizer",
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{"other-finalizer"},
				}.Build(),
			}.Build(),
		}

		Expect(hasFinalizer(t.natGateway)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.natGateway)).To(BeFalse())
		Expect(t.natGateway.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		t := &task{
			natGateway: privatev1.NATGateway_builder{
				Id: "natgw-uuid-no-metadata",
			}.Build(),
		}

		t.removeFinalizer()

		Expect(t.natGateway.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("selectHub", func() {
	It("uses the canonical Hub for empty and sticky assignments and never falls back", func() {
		ctx := context.Background()
		kubeClient := fake.NewClientBuilder().Build()
		resolver := readyNetworkingHubReader("hub-a", "hub-a-ns", kubeClient)
		f := &function{logger: logger, networkingHubReader: resolver}
		newNATGateway := func(hubID string) *privatev1.NATGateway {
			return privatev1.NATGateway_builder{
				Id: "natgw-canonical-hub",
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-uuid-1"}.Build(),
				}.Build(),
				Status: privatev1.NATGatewayStatus_builder{Hub: hubID}.Build(),
			}.Build()
		}

		for _, assignedHubID := range []string{"", "hub-a"} {
			t := &task{r: f, natGateway: newNATGateway(assignedHubID)}
			Expect(t.selectHub(ctx)).To(Succeed())
			Expect(t.hubId).To(Equal("hub-a"))
			Expect(t.hubNamespace).To(Equal("hub-a-ns"))
			Expect(t.hubClient).To(BeIdenticalTo(kubeClient))
		}
		Expect(resolver.calls).To(Equal(2))

		conflict := &task{r: f, natGateway: newNATGateway("hub-b")}
		Expect(conflict.selectHub(ctx)).To(MatchError(ContainSubstring(controllers.ErrResourceHubConflict.Error())))
		Expect(conflict.hubClient).To(BeNil())

		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			resolver.err = resolutionErr
			t := &task{r: f, natGateway: newNATGateway("hub-a")}
			Expect(t.selectHub(ctx)).To(MatchError(resolutionErr))
			Expect(t.hubClient).To(BeNil())
		}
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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "NATGateway"},
						"natgw-test",
						field.ErrorList{
							field.Invalid(
								field.NewPath("spec", "virtualNetwork"),
								"invalid-value",
								"spec.virtualNetwork is invalid",
							),
						},
					)
				},
			}).
			Build()

		resolver := readyNetworkingHubReader("hub-1", "test-ns", fakeClient)

		natGatewaysClient := NewMockNATGatewaysClient(ctrl)
		natGatewaysClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.NATGatewaysUpdateRequest, opts ...grpc.CallOption) (*privatev1.NATGatewaysUpdateResponse, error) {
				return &privatev1.NATGatewaysUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		natGateway := privatev1.NATGateway_builder{
			Id: "natgw-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.NATGatewaySpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
				ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
			}.Build(),
			Status: privatev1.NATGatewayStatus_builder{
				State: privatev1.NATGatewayState_NAT_GATEWAY_STATE_PENDING,
				Hub:   "hub-1",
			}.Build(),
		}.Build()

		f := &function{
			logger:              logger,
			natGatewaysClient:   natGatewaysClient,
			networkingHubReader: resolver,
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, natGateway)
		Expect(err).ToNot(HaveOccurred())

		Expect(natGateway.GetStatus().GetState()).To(
			Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED),
		)
		Expect(natGateway.GetStatus().GetMessage()).To(ContainSubstring("spec.virtualNetwork"))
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
		gatewayID    = "natgw-transient"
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

	newNATGateway := func() *privatev1.NATGateway {
		return privatev1.NATGateway_builder{
			Id: gatewayID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.NATGatewaySpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
				ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip-123"}.Build(),
			}.Build(),
			Status: privatev1.NATGatewayStatus_builder{
				State: privatev1.NATGatewayState_NAT_GATEWAY_STATE_PENDING,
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

		var saved []*privatev1.NATGatewaysUpdateRequest
		natGatewaysClient := NewMockNATGatewaysClient(ctrl)
		natGatewaysClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.NATGatewaysUpdateRequest, _ ...grpc.CallOption) (*privatev1.NATGatewaysUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.NATGatewaysUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:              logger,
			natGatewaysClient:   natGatewaysClient,
			networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newNATGateway())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		natGateway := newNATGateway()
		Expect(f.run(ctx, natGateway)).To(Succeed())
		Expect(natGateway.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(natGateway.GetStatus().GetState()).ToNot(Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED))

		objects := &osacv1alpha1.NATGatewayList{}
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
		natGateway := newNATGateway()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			natGateway: natGateway,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(natGateway.GetStatus().GetState()).ToNot(Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED))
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
		natGateway := newNATGateway()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			natGateway: natGateway,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(natGateway.GetStatus().GetState()).ToNot(Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED))
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newNATGatewayCR(gatewayID, hubNamespace, "natgateway-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		natGateway := newNATGateway()
		t := &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			natGateway: natGateway,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(natGateway.GetStatus().GetState()).ToNot(Equal(privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newNATGatewayCR(gatewayID, hubNamespace, "natgateway-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(gatewayID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.natGateway)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		client := NewMockNATGatewaysClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.NATGatewaysUpdateResponse{}, nil)
		f := &function{
			logger:              logger,
			natGatewaysClient:   client,
			networkingHubReader: &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newNATGateway())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		client := NewMockNATGatewaysClient(ctrl)
		client.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:              logger,
			natGatewaysClient:   client,
			networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:      masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newNATGateway())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		object := newNATGateway()
		object.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, natGateway: object}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(object)).To(BeTrue())
	})
})
