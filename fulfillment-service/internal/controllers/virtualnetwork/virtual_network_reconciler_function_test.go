/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package virtualnetwork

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
	"google.golang.org/protobuf/proto"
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

var _ = Describe("buildSpec", func() {
	It("Copies the IPv4 CIDR", func() {
		ipv4 := "10.0.0.0/16"

		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Id: "vnet-test-123",
				Spec: privatev1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4,
				}.Build(),
			}.Build(),
		}

		spec := task.buildSpec()

		Expect(spec.IPv4CIDR).To(Equal(ipv4))
	})

	It("Includes only IPv4 when IPv6 is not present", func() {
		ipv4 := "192.168.0.0/16"

		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Id: "vnet-test-456",
				Spec: privatev1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4,
				}.Build(),
			}.Build(),
		}

		spec := task.buildSpec()

		Expect(spec.IPv4CIDR).To(Equal(ipv4))
	})

	It("Handles missing capabilities field", func() {
		ipv4 := "172.16.0.0/12"

		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Id: "vnet-test-no-caps",
				Spec: privatev1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4,
				}.Build(),
			}.Build(),
		}

		spec := task.buildSpec()

		Expect(spec.IPv4CIDR).To(Equal(ipv4))
	})
})

// newVirtualNetworkCR creates a typed VirtualNetwork CR for use with the fake client.
func newVirtualNetworkCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.VirtualNetwork {
	obj := &osacv1alpha1.VirtualNetwork{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.VirtualNetworkUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/virtualnetwork"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the virtual network.
func hasFinalizer(virtualNetwork *privatev1.VirtualNetwork) bool {
	return slices.Contains(virtualNetwork.GetMetadata().GetFinalizers(), finalizers.Controller)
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
func newTaskForDelete(virtualNetworkID, hubID string, hubCache controllers.HubCache) *task {
	virtualNetwork := privatev1.VirtualNetwork_builder{
		Id: virtualNetworkID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.VirtualNetworkStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:              logger,
		hubCache:            hubCache,
		networkingHubReader: &fakeNetworkingHubReader{err: controllers.ErrNoNetworkingHubs},
	}

	return &task{
		r:              f,
		virtualNetwork: virtualNetwork,
	}
}

type fakeNetworkingHubReader struct {
	result controllers.NetworkingHub
	err    error
	calls  int
}

func (f *fakeNetworkingHubReader) Resolve(context.Context) (controllers.NetworkingHubResolution, error) {
	f.calls++
	return controllers.NetworkingHubResolution{
		NetworkingHub: f.result,
		HubID:         f.result.ID,
		State:         privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
	}, f.err
}

var _ = Describe("delete", func() {
	var (
		ctx              context.Context
		ctrl             *gomock.Controller
		mockHubCache     *controllers.MockHubCache
		fakeClient       clnt.Client
		scheme           *runtime.Scheme
		virtualNetworkID string
		hubID            string
		namespace        string
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		mockHubCache = controllers.NewMockHubCache(ctrl)

		virtualNetworkID = "vnet-delete-123"
		hubID = "hub-xyz"
		namespace = "test-namespace"

		scheme = runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	When("hub is not yet assigned and canonical Hub resolution fails", func() {
		newUnassignedTask := func(reader controllers.NetworkingHubReader) *task {
			return &task{
				r: &function{
					logger:              logger,
					hubCache:            mockHubCache,
					networkingHubReader: reader,
				},
				virtualNetwork: privatev1.VirtualNetwork_builder{
					Id: virtualNetworkID,
					Metadata: privatev1.Metadata_builder{
						Finalizers: []string{finalizers.Controller},
					}.Build(),
					Status: privatev1.VirtualNetworkStatus_builder{}.Build(),
				}.Build(),
			}
		}

		It("keeps the finalizer and retries on transient resolution failures", func() {
			for _, resolutionErr := range []error{
				controllers.ErrNoNetworkingHubs,
				controllers.ErrMultipleNetworkingHubs,
				controllers.ErrCanonicalHubUnavailable,
			} {
				task := newUnassignedTask(&fakeNetworkingHubReader{err: resolutionErr})

				err := task.delete(ctx)

				Expect(errors.Is(err, resolutionErr)).To(BeTrue())
				Expect(controllers.IsRequeueable(err)).To(BeTrue(), "delete should be retried")
				Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue(), "finalizer should remain")
			}
		})

		It("removes the finalizer when the canonical Hub is not found", func() {
			task := newUnassignedTask(&fakeNetworkingHubReader{
				err: fmt.Errorf("canonical networking hub %q: %w", "hub-gone", controllers.ErrCanonicalHubNotFound),
			})

			err := task.delete(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(task.virtualNetwork)).To(BeFalse(), "finalizer should be removed")
		})
	})

	When("hub cache fails", func() {
		It("returns error and does not remove finalizer", func() {
			expectedErr := errors.New("hub cache unavailable")
			mockHubCache.EXPECT().Get(gomock.Any(), hubID).Return(nil, expectedErr)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)

			err := task.delete(ctx)

			Expect(err).To(MatchError(expectedErr))
			Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue(), "finalizer should remain")
		})
	})

	When("hub cache returns ErrHubNotFound", func() {
		It("removes finalizer to allow archiving", func() {
			// This test verifies the core behavior: when a hub is decommissioned/deleted,
			// the reconciler removes its finalizer to allow the virtual network to be archived.
			mockHubCache.EXPECT().
				Get(gomock.Any(), hubID).
				Return(nil, controllers.ErrHubNotFound)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)
			Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue())

			err := task.delete(ctx)

			// Should return nil (not propagate the error)
			Expect(err).ToNot(HaveOccurred())
			// Finalizer should be removed to allow archiving
			Expect(hasFinalizer(task.virtualNetwork)).To(BeFalse())
		})
	})

	When("K8s object does not exist", func() {
		It("removes the finalizer", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

			mockHubCache.EXPECT().
				Get(gomock.Any(), hubID).
				Return(&controllers.HubEntry{
					Namespace: namespace,
					Client:    fakeClient,
				}, nil)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)

			err := task.delete(ctx)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasFinalizer(task.virtualNetwork)).To(BeFalse(), "finalizer should be removed")
		})
	})

	When("K8s object exists without deletion timestamp", func() {
		It("deletes the K8s object and keeps the finalizer", func() {
			existingCR := newVirtualNetworkCR(virtualNetworkID, namespace, "vnet-123", nil)

			deleteCalled := false
			fakeClient = fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(existingCR).
				WithInterceptorFuncs(interceptor.Funcs{
					Delete: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.DeleteOption) error {
						deleteCalled = true
						return nil
					},
				}).
				Build()

			mockHubCache.EXPECT().
				Get(gomock.Any(), hubID).
				Return(&controllers.HubEntry{
					Namespace: namespace,
					Client:    fakeClient,
				}, nil)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)

			err := task.delete(ctx)

			expectDeletionRetry(err)
			Expect(deleteCalled).To(BeTrue(), "Delete should have been called")
			Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue(), "finalizer should remain until K8s object is fully deleted")
		})
	})

	When("K8s object exists with deletion timestamp (finalizers being processed)", func() {
		It("does not remove the finalizer and waits", func() {
			now := metav1.Now()
			existingCR := newVirtualNetworkCR(virtualNetworkID, namespace, "vnet-456", &now)
			fakeClient = fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(existingCR).
				Build()

			mockHubCache.EXPECT().
				Get(gomock.Any(), hubID).
				Return(&controllers.HubEntry{
					Namespace: namespace,
					Client:    fakeClient,
				}, nil)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)

			err := task.delete(ctx)

			expectDeletionRetry(err)
			Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue(), "finalizer should remain while K8s finalizers process")
		})
	})

	When("K8s List operation fails", func() {
		It("returns error and does not remove finalizer", func() {
			expectedErr := errors.New("list failed")
			fakeClient = fake.NewClientBuilder().
				WithScheme(scheme).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, client clnt.WithWatch, list clnt.ObjectList, opts ...clnt.ListOption) error {
						return expectedErr
					},
				}).
				Build()

			mockHubCache.EXPECT().
				Get(gomock.Any(), hubID).
				Return(&controllers.HubEntry{
					Namespace: namespace,
					Client:    fakeClient,
				}, nil)

			task := newTaskForDelete(virtualNetworkID, hubID, mockHubCache)

			err := task.delete(ctx)

			Expect(err).To(MatchError(expectedErr))
			Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue(), "finalizer should remain on error")
		})
	})
})

var _ = Describe("validateTenant", func() {
	It("succeeds when a tenant is assigned", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-abc",
				}.Build(),
			}.Build(),
		}

		err := task.validateTenant()

		Expect(err).ToNot(HaveOccurred())
	})

	It("fails when no metadata is present", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{}.Build(),
		}

		err := task.validateTenant()

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("fails when tenant is empty", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Tenant: "",
				}.Build(),
			}.Build(),
		}

		err := task.validateTenant()

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("sets status to PENDING when status is missing", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{}.Build(),
		}

		task.setDefaults()

		Expect(task.virtualNetwork.HasStatus()).To(BeTrue())
		Expect(task.virtualNetwork.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING))
	})

	It("sets state to PENDING when state is UNSPECIFIED", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_UNSPECIFIED,
				}.Build(),
			}.Build(),
		}

		task.setDefaults()

		Expect(task.virtualNetwork.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING))
	})

	It("does not change state when already set to READY", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
				}.Build(),
			}.Build(),
		}

		task.setDefaults()

		Expect(task.virtualNetwork.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY))
	})

	It("does not change state when already set to FAILED", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED,
				}.Build(),
			}.Build(),
		}

		task.setDefaults()

		Expect(task.virtualNetwork.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED))
	})
})

var _ = Describe("addFinalizer", func() {
	It("adds finalizer when not present and creates metadata", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{}.Build(),
		}

		added := task.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue())
	})

	It("adds finalizer when not present but metadata exists", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{"other-finalizer"},
				}.Build(),
			}.Build(),
		}

		added := task.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(task.virtualNetwork)).To(BeTrue())
		Expect(task.virtualNetwork.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("does not add finalizer when already present", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
			}.Build(),
		}

		added := task.addFinalizer()

		Expect(added).To(BeFalse())
		finalizerList := task.virtualNetwork.GetMetadata().GetFinalizers()
		Expect(finalizerList).To(HaveLen(1))
		Expect(finalizerList[0]).To(Equal(finalizers.Controller))
	})
})

var _ = Describe("removeFinalizer", func() {
	It("removes the controller finalizer when present", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller, "other-finalizer"},
				}.Build(),
			}.Build(),
		}

		task.removeFinalizer()

		Expect(hasFinalizer(task.virtualNetwork)).To(BeFalse())
		Expect(task.virtualNetwork.GetMetadata().GetFinalizers()).To(ConsistOf("other-finalizer"))
	})

	It("does nothing when finalizer is not present", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{"other-finalizer"},
				}.Build(),
			}.Build(),
		}

		task.removeFinalizer()

		Expect(task.virtualNetwork.GetMetadata().GetFinalizers()).To(ConsistOf("other-finalizer"))
	})

	It("does nothing when metadata is missing", func() {
		task := &task{
			virtualNetwork: privatev1.VirtualNetwork_builder{}.Build(),
		}

		task.removeFinalizer()

		Expect(task.virtualNetwork.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("hub persistence", func() {
	const (
		virtualNetworkID = "test-vn-hub"
		tenantName       = "test-tenant"
		hubID            = "test-hub-123"
		hubNamespace     = "hub-123-ns"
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

	It("should persist the hub and then create the VirtualNetwork CR in the same reconcile", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        hubID,
			Namespace: hubNamespace,
			Client:    fakeClient,
		}}

		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.VirtualNetworksUpdateRequest, opts ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		vn := privatev1.VirtualNetwork_builder{
			Id: virtualNetworkID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   resolver,
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, vn)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(1))
		Expect(vn.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.VirtualNetworkList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
	})

	It("should not create CR when no hubs available", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{err: controllers.ErrNoNetworkingHubs}

		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.VirtualNetworksUpdateRequest, opts ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			})

		vn := privatev1.VirtualNetwork_builder{
			Id: virtualNetworkID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   resolver,
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, vn)
		Expect(errors.Is(err, controllers.ErrNoNetworkingHubs)).To(BeTrue())
		Expect(vn.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING))
		Expect(vn.GetStatus().GetHub()).To(BeEmpty())
		Expect(vn.GetStatus().GetMessage()).To(ContainSubstring(controllers.ErrNoNetworkingHubs.Error()))
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(hubResolutionRetryDelay))

		list := &osacv1alpha1.VirtualNetworkList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty())
	})

	It("should skip hub selection if already set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        hubID,
			Namespace: hubNamespace,
			Client:    fakeClient,
		}}

		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.VirtualNetworksUpdateRequest, opts ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		vn := privatev1.VirtualNetwork_builder{
			Id: virtualNetworkID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, vn)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(1))

		list := &osacv1alpha1.VirtualNetworkList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})

	DescribeTable("creates the CR, persists the hub and preserves subsequent READY feedback", func(initialStatus *privatev1.VirtualNetworkStatus, expectedMask string) {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        hubID,
			Namespace: hubNamespace,
			Client:    fakeClient,
		}}
		updates := 0
		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.VirtualNetworksUpdateRequest, opts ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				updates++
				if updates > 1 {
					return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
				}
				Expect(req.GetUpdateMask().GetPaths()).To(Equal([]string{expectedMask}))
				Expect(req.GetObject().GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING))
				Expect(req.GetObject().GetStatus().GetHub()).To(Equal(hubID))
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			}).MinTimes(1)

		vn := privatev1.VirtualNetwork_builder{
			Id: virtualNetworkID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec:   privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: proto.CloneOf(initialStatus),
		}.Build()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   resolver,
			maskCalculator:        masks.NewCalculator().Build(),
		}

		// The CR is created or adopted by label first, so a restart before the status write finds it again; the hub is
		// then persisted with the final status write:
		err := f.run(ctx, vn)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.VirtualNetworkList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))

		vn.GetStatus().SetState(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY)
		Expect(f.run(ctx, vn)).To(Succeed())
		Expect(vn.GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY))
	},
		Entry("missing status requires a whole-status initialization write", nil, "status"),
		Entry("existing PENDING status requires only a Hub write", privatev1.VirtualNetworkStatus_builder{
			State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
		}.Build(), "status.hub"),
	)
})

var _ = Describe("canonical networking Hub resolution", func() {
	It("rejects a conflicting assignment and never selects a Hub when resolution is unavailable", func() {
		resolver := &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        "hub-a",
			Namespace: "hub-a-ns",
			Client:    fake.NewClientBuilder().Build(),
		}}
		r := &function{logger: logger, networkingHubReader: resolver}
		t := &task{
			r: r,
			virtualNetwork: privatev1.VirtualNetwork_builder{
				Status: privatev1.VirtualNetworkStatus_builder{Hub: "hub-b"}.Build(),
			}.Build(),
		}
		err := t.selectHub(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, controllers.ErrResourceHubConflict)).To(BeTrue())
		Expect(t.hubClient).To(BeNil())

		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			resolver.err = resolutionErr
			t := &task{r: r, virtualNetwork: privatev1.VirtualNetwork_builder{}.Build()}
			Expect(t.selectHub(context.Background())).To(MatchError(resolutionErr))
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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "VirtualNetwork"},
						"",
						field.ErrorList{
							field.Invalid(field.NewPath("spec", "networkClass"), "bad-class", "network class is invalid"),
						},
					)
				},
			}).
			Build()

		resolver := &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        "hub-validation",
			Namespace: "hub-ns",
			Client:    fakeClient,
		}}
		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.VirtualNetworksUpdateRequest, opts ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		vn := privatev1.VirtualNetwork_builder{
			Id: "vn-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
				Hub:   "hub-validation",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, vn)
		Expect(err).ToNot(HaveOccurred())

		Expect(vn.GetStatus().GetState()).To(
			Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED),
		)
		Expect(vn.GetStatus().GetMessage()).To(ContainSubstring("network class is invalid"))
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
		virtualNetworkID = "vn-transient"
		hubID            = "hub-1"
		hubNamespace     = "hub-ns"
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

	newVirtualNetwork := func() *privatev1.VirtualNetwork {
		return privatev1.VirtualNetwork_builder{
			Id: virtualNetworkID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
			Status: privatev1.VirtualNetworkStatus_builder{
				State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
			}.Build(),
		}.Build()
	}

	readyHubReader := func(client clnt.Client) *fakeNetworkingHubReader {
		return &fakeNetworkingHubReader{result: controllers.NetworkingHub{
			ID:        hubID,
			Namespace: hubNamespace,
			Client:    client,
		}}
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

		var saved []*privatev1.VirtualNetworksUpdateRequest
		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.VirtualNetworksUpdateRequest, _ ...grpc.CallOption) (*privatev1.VirtualNetworksUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.VirtualNetworksUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   readyHubReader(kubeClient),
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newVirtualNetwork())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		vn := newVirtualNetwork()
		Expect(f.run(ctx, vn)).To(Succeed())
		Expect(vn.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(vn.GetStatus().GetState()).ToNot(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED))

		objects := &osacv1alpha1.VirtualNetworkList{}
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
		vn := newVirtualNetwork()
		t := &task{r: &function{logger: logger, networkingHubReader: readyHubReader(kubeClient)}, virtualNetwork: vn}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(vn.GetStatus().GetState()).ToNot(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED))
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
		vn := newVirtualNetwork()
		t := &task{r: &function{logger: logger, networkingHubReader: readyHubReader(kubeClient)}, virtualNetwork: vn}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(vn.GetStatus().GetState()).ToNot(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED))
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newVirtualNetworkCR(virtualNetworkID, hubNamespace, "vn-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		vn := newVirtualNetwork()
		t := &task{r: &function{logger: logger, networkingHubReader: readyHubReader(kubeClient)}, virtualNetwork: vn}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(vn.GetStatus().GetState()).ToNot(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newVirtualNetworkCR(virtualNetworkID, hubNamespace, "vn-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(virtualNetworkID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.virtualNetwork)).To(BeTrue())
	})

	It("retries when listing the Kubernetes object fails during deletion", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(context.Context, clnt.WithWatch, clnt.ObjectList, ...clnt.ListOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(virtualNetworkID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.virtualNetwork)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.VirtualNetworksUpdateResponse{}, nil)
		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newVirtualNetwork())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		var retryable interface{ RequeueAfter() time.Duration }
		Expect(errors.As(err, &retryable)).To(BeTrue())
		Expect(retryable.RequeueAfter()).To(Equal(hubResolutionRetryDelay))
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		vnClient := NewMockVirtualNetworksClient(ctrl)
		vnClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:                logger,
			virtualNetworksClient: vnClient,
			networkingHubReader:   readyHubReader(kubeClient),
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newVirtualNetwork())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		vn := newVirtualNetwork()
		vn.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, virtualNetwork: vn}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(vn)).To(BeTrue())
	})
})

var _ = Describe("InterfaceRole projection", func() {
	reconcile := func(value privatev1.VirtualNetworkInterfaceRole, existing ...clnt.Object) *osacv1alpha1.VirtualNetwork {
		GinkgoHelper()
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing...).Build()
		f := &function{
			logger: logger,
			networkingHubReader: &fakeNetworkingHubReader{result: controllers.NetworkingHub{
				ID: "hub-1", Namespace: "hub-ns", Client: client,
			}},
		}
		record := privatev1.VirtualNetwork_builder{
			Id: "record-1",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "tenant-a",
			}.Build(),
			Spec: privatev1.VirtualNetworkSpec_builder{InterfaceRole: value}.Build(),
		}.Build()
		Expect((&task{r: f, virtualNetwork: record}).update(context.Background())).To(Succeed())
		list := &osacv1alpha1.VirtualNetworkList{}
		Expect(client.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		return &list.Items[0]
	}

	DescribeTable("creates the CR with the value of the record",
		func(value privatev1.VirtualNetworkInterfaceRole, expected osacv1alpha1.InterfaceRole) {
			Expect(reconcile(value).Spec.InterfaceRole).To(Equal(expected))
		},
		Entry("record stored before the field existed", privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_UNSPECIFIED,
			osacv1alpha1.InterfaceRolePrimary),
		Entry("primary", privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY, osacv1alpha1.InterfaceRolePrimary),
		Entry("secondary", privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY, osacv1alpha1.InterfaceRoleSecondary),
	)

	It("leaves a CR created before the field existed unchanged", func() {
		existing := newVirtualNetworkCR("record-1", "hub-ns", "existing", nil)
		result := reconcile(privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY, existing)
		Expect(result.Spec).To(Equal(existing.Spec))
	})
})
