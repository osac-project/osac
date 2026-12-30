/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subnet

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

var _ = Describe("buildSpec", func() {
	It("Copies the IPv4 CIDR", func() {
		ipv4 := "10.0.1.0/24"
		vnetID := "vnet-123"

		task := &task{
			subnet: privatev1.Subnet_builder{
				Id: "subnet-test-123",
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnetID}.Build(),
					Ipv4Cidr:       &ipv4,
				}.Build(),
			}.Build(),
		}

		spec := task.buildSpec()

		Expect(spec.VirtualNetwork).To(Equal(vnetID))
		Expect(spec.IPv4CIDR).To(Equal(ipv4))
	})

	It("Includes only IPv4 when IPv6 is not present", func() {
		ipv4 := "192.168.1.0/24"
		vnetID := "vnet-456"

		task := &task{
			subnet: privatev1.Subnet_builder{
				Id: "subnet-test-456",
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnetID}.Build(),
					Ipv4Cidr:       &ipv4,
				}.Build(),
			}.Build(),
		}

		spec := task.buildSpec()

		Expect(spec.VirtualNetwork).To(Equal(vnetID))
		Expect(spec.IPv4CIDR).To(Equal(ipv4))
	})

})

// newSubnetCR creates a typed Subnet CR for use with the fake client.
func newSubnetCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.Subnet {
	obj := &osacv1alpha1.Subnet{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.SubnetUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/subnet"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the subnet.
func hasFinalizer(subnet *privatev1.Subnet) bool {
	return slices.Contains(subnet.GetMetadata().GetFinalizers(), finalizers.Controller)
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
func newTaskForDelete(subnetID, hubID string, hubCache controllers.HubCache) *task {
	subnet := privatev1.Subnet_builder{
		Id: subnetID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.SubnetStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		networkClassesClient: planNetworkClasses{},
		logger:               logger,
		hubCache:             hubCache,
	}

	return &task{
		r:      f,
		subnet: subnet,
	}
}

var _ = Describe("delete", func() {
	const (
		subnetID     = "subnet-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "subnet-test"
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

		t := newTaskForDelete(subnetID, hubID, hubCache)
		Expect(hasFinalizer(t.subnet)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.subnet)).To(BeFalse())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newSubnetCR(subnetID, hubNamespace, crName, nil)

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

		t := newTaskForDelete(subnetID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeTrue())
		// Finalizer should NOT be removed — K8s object still exists
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newSubnetCR(subnetID, hubNamespace, crName, &now)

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

		t := newTaskForDelete(subnetID, hubID, hubCache)

		err := t.delete(ctx)
		expectDeletionRetry(err)
		Expect(deleteCalled).To(BeFalse())
		// Finalizer should NOT be removed — K8s object still being deleted
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(subnetID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		// Finalizer should NOT be removed on error
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		// This test verifies the core behavior: when a hub is decommissioned/deleted,
		// the reconciler removes its finalizer to allow the subnet to be archived.
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(subnetID, hubID, hubCache)
		Expect(hasFinalizer(t.subnet)).To(BeTrue())

		err := t.delete(ctx)
		// Should return nil (not propagate the error)
		Expect(err).ToNot(HaveOccurred())
		// Finalizer should be removed to allow archiving
		Expect(hasFinalizer(t.subnet)).To(BeFalse())
	})

	It("keeps the finalizer when no hub is assigned and resolution fails transiently", func() {
		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			subnet := privatev1.Subnet_builder{
				Id: subnetID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					// No hub assigned
				}.Build(),
			}.Build()

			f := &function{
				networkClassesClient: planNetworkClasses{},
				logger:               logger,
				networkingHubReader:  &fakeNetworkingHubReader{err: resolutionErr},
			}

			t := &task{
				r:      f,
				subnet: subnet,
			}

			Expect(hasFinalizer(t.subnet)).To(BeTrue())

			err := t.delete(ctx)

			Expect(errors.Is(err, resolutionErr)).To(BeTrue())
			Expect(hasFinalizer(t.subnet)).To(BeTrue(), "finalizer should remain")
		}
	})

	It("removes the finalizer when no hub is assigned and the canonical Hub is gone", func() {
		subnet := privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				// No hub assigned
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			networkingHubReader: &fakeNetworkingHubReader{
				err: fmt.Errorf("canonical networking hub %q: %w", "hub-gone", controllers.ErrCanonicalHubNotFound),
			},
		}

		t := &task{
			r:      f,
			subnet: subnet,
		}

		Expect(hasFinalizer(t.subnet)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.subnet)).To(BeFalse())
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		subnet := privatev1.Subnet_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		subnet := privatev1.Subnet_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "",
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		subnet := privatev1.Subnet_builder{}.Build()

		t := &task{
			subnet: subnet,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-defaults",
		}.Build()

		t := &task{
			subnet: subnet,
		}

		t.setDefaults()

		Expect(t.subnet.GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_PENDING))
	})

	It("should not overwrite existing state", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-existing-state",
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_READY,
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		t.setDefaults()

		Expect(t.subnet.GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
	})

	It("should create status if it doesn't exist", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-no-status",
		}.Build()

		t := &task{
			subnet: subnet,
		}

		Expect(t.subnet.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.subnet.HasStatus()).To(BeTrue())
		Expect(t.subnet.GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_PENDING))
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
		// Should not duplicate
		Expect(t.subnet.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-no-metadata",
		}.Build()

		t := &task{
			subnet: subnet,
		}

		Expect(t.subnet.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.subnet.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		Expect(hasFinalizer(t.subnet)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.subnet)).To(BeFalse())
		// Other finalizers should remain
		Expect(t.subnet.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			subnet: subnet,
		}

		Expect(hasFinalizer(t.subnet)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.subnet)).To(BeFalse())
		Expect(t.subnet.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		subnet := privatev1.Subnet_builder{
			Id: "subnet-no-metadata",
		}.Build()

		t := &task{
			subnet: subnet,
		}

		// Should not panic
		t.removeFinalizer()

		Expect(t.subnet.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("hub persistence", func() {
	const (
		subnetID     = "test-subnet-hub"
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

	It("should persist the hub and create the Subnet CR with the address plan in the same reconcile", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SubnetsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		subnet := privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkingHubReader:  resolver,
			maskCalculator:       nil,
		}

		err := f.run(ctx, subnet)
		Expect(err).ToNot(HaveOccurred())
		Expect(subnet.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.SubnetList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.AddressPlan).To(Equal(osacv1alpha1.SubnetAddressPlan{Overlay: 12, Fabric: 2, LBVIP: 2}))
	})

	It("should not create CR when no hubs available", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{err: controllers.ErrNoNetworkingHubs}
		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SubnetsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			})

		subnet := privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkingHubReader:  resolver,
			maskCalculator:       nil,
		}

		err := f.run(ctx, subnet)
		Expect(errors.Is(err, controllers.ErrNoNetworkingHubs)).To(BeTrue())
		Expect(subnet.GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_PENDING))
		Expect(subnet.GetStatus().GetHub()).To(BeEmpty())
		Expect(subnet.GetStatus().GetMessage()).To(ContainSubstring(controllers.ErrNoNetworkingHubs.Error()))

		list := &osacv1alpha1.SubnetList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty())
	})

	It("should skip hub selection if already set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SubnetsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		subnet := privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkingHubReader:  resolver,
			maskCalculator:       nil,
		}

		err := f.run(ctx, subnet)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(1), "existing assignments must be checked against the canonical Hub")

		list := &osacv1alpha1.SubnetList{}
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

		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SubnetsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		subnet := privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkingHubReader:  resolver,
			maskCalculator:       nil,
		}

		// First reconcile: the hub is selected and persisted, and the CR is created
		err := f.run(ctx, subnet)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.SubnetList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		// Second reconcile: the existing CR is patched, not duplicated
		subnet.GetStatus().SetHub(hubID)

		err = f.run(ctx, subnet)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(2), "each reconciliation must revalidate the stored Hub assignment")

		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Namespace).To(Equal(hubNamespace))
	})
})

var _ = Describe("canonical networking Hub resolution", func() {
	It("rejects conflicting assignments and never selects a fallback Hub", func() {
		resolver := readyNetworkingHubReader("hub-a", "hub-a-ns", fake.NewClientBuilder().Build())
		r := &function{logger: logger, networkingHubReader: resolver, networkClassesClient: planNetworkClasses{}}
		t := &task{
			r: r,
			subnet: privatev1.Subnet_builder{
				Status: privatev1.SubnetStatus_builder{Hub: "hub-b"}.Build(),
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
			t := &task{r: r, subnet: privatev1.Subnet_builder{}.Build()}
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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "Subnet"},
						"",
						field.ErrorList{
							field.Invalid(field.NewPath("spec", "ipv4Cidr"), "bad-cidr", "CIDR is invalid"),
						},
					)
				},
			}).
			Build()

		resolver := readyNetworkingHubReader("hub-validation", "hub-ns", fakeClient)

		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SubnetsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		subnet := privatev1.Subnet_builder{
			Id: "subnet-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
				Hub:   "hub-validation",
			}.Build(),
		}.Build()

		f := &function{
			networkClassesClient: planNetworkClasses{},
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkingHubReader:  resolver,
			maskCalculator:       nil,
		}

		err := f.run(ctx, subnet)
		Expect(err).ToNot(HaveOccurred())

		Expect(subnet.GetStatus().GetState()).To(
			Equal(privatev1.SubnetState_SUBNET_STATE_FAILED),
		)
		Expect(subnet.GetStatus().GetMessage()).To(ContainSubstring("CIDR is invalid"))
	})
})

// planNetworkClasses returns a NetworkClass with the default address plan.
type planNetworkClasses struct {
	privatev1.NetworkClassesClient
}

func (planNetworkClasses) List(context.Context, *privatev1.NetworkClassesListRequest,
	...grpc.CallOption) (*privatev1.NetworkClassesListResponse, error) {
	return privatev1.NetworkClassesListResponse_builder{
		Items: []*privatev1.NetworkClass{privatev1.NetworkClass_builder{
			Id: "nc-1",
			Spec: privatev1.NetworkClassSpec_builder{
				AddressPlan: privatev1.AddressPlan_builder{
					Overlay: 0.75,
					Fabric:  0.125,
					LbVip:   0.125,
				}.Build(),
			}.Build(),
		}.Build()},
	}.Build(), nil
}

// failingNetworkClasses fails every NetworkClass List with the configured error.
type failingNetworkClasses struct {
	privatev1.NetworkClassesClient
	err error
}

func (f failingNetworkClasses) List(context.Context, *privatev1.NetworkClassesListRequest,
	...grpc.CallOption) (*privatev1.NetworkClassesListResponse, error) {
	return nil, f.err
}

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
		subnetID     = "subnet-transient"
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

	newSubnet := func() *privatev1.Subnet {
		return privatev1.Subnet_builder{
			Id: subnetID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vn-123"}.Build(),
			}.Build(),
			Status: privatev1.SubnetStatus_builder{
				State: privatev1.SubnetState_SUBNET_STATE_PENDING,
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

		var saved []*privatev1.SubnetsUpdateRequest
		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SubnetsUpdateRequest, _ ...grpc.CallOption) (*privatev1.SubnetsUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.SubnetsUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkClassesClient: planNetworkClasses{},
			networkingHubReader:  readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:       masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newSubnet())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		subnet := newSubnet()
		Expect(f.run(ctx, subnet)).To(Succeed())
		Expect(subnet.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(subnet.GetStatus().GetState()).ToNot(Equal(privatev1.SubnetState_SUBNET_STATE_FAILED))

		objects := &osacv1alpha1.SubnetList{}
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
		subnet := newSubnet()
		t := &task{
			r: &function{
				logger:               logger,
				networkClassesClient: planNetworkClasses{},
				networkingHubReader:  readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			subnet: subnet,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(subnet.GetStatus().GetState()).ToNot(Equal(privatev1.SubnetState_SUBNET_STATE_FAILED))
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
		subnet := newSubnet()
		t := &task{
			r: &function{
				logger:               logger,
				networkClassesClient: planNetworkClasses{},
				networkingHubReader:  readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			subnet: subnet,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(subnet.GetStatus().GetState()).ToNot(Equal(privatev1.SubnetState_SUBNET_STATE_FAILED))
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newSubnetCR(subnetID, hubNamespace, "subnet-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		subnet := newSubnet()
		t := &task{
			r: &function{
				logger:               logger,
				networkClassesClient: planNetworkClasses{},
				networkingHubReader:  readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			subnet: subnet,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(subnet.GetStatus().GetState()).ToNot(Equal(privatev1.SubnetState_SUBNET_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newSubnetCR(subnetID, hubNamespace, "subnet-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(gomock.Any(), hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(subnetID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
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
		t := newTaskForDelete(subnetID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.subnet)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.SubnetsUpdateResponse{}, nil)
		f := &function{
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkClassesClient: planNetworkClasses{},
			networkingHubReader:  &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:       masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newSubnet())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		subnetsClient := NewMockSubnetsClient(ctrl)
		subnetsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:               logger,
			subnetsClient:        subnetsClient,
			networkClassesClient: planNetworkClasses{},
			networkingHubReader:  readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:       masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newSubnet())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		subnet := newSubnet()
		subnet.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, subnet: subnet}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(subnet)).To(BeTrue())
	})

	It("retries when listing network classes fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		subnet := newSubnet()
		t := &task{
			r: &function{
				logger: logger,
				networkClassesClient: failingNetworkClasses{
					err: grpcstatus.Error(grpccodes.Unavailable, "connection refused"),
				},
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			subnet: subnet,
		}

		err := t.update(ctx)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})
})

var _ = Describe("IPv4AddressAssignment projection", func() {
	reconcile := func(value privatev1.SubnetIPv4AddressAssignment, existing ...clnt.Object) *osacv1alpha1.Subnet {
		GinkgoHelper()
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing...).Build()
		f := &function{
			logger:               logger,
			networkingHubReader:  readyNetworkingHubReader("hub-1", "hub-ns", client),
			networkClassesClient: planNetworkClasses{},
		}
		record := privatev1.Subnet_builder{
			Id: "record-1",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "tenant-a",
			}.Build(),
			Spec: privatev1.SubnetSpec_builder{Ipv4AddressAssignment: value}.Build(),
		}.Build()
		Expect((&task{r: f, subnet: record}).update(context.Background())).To(Succeed())
		list := &osacv1alpha1.SubnetList{}
		Expect(client.List(context.Background(), list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		return &list.Items[0]
	}

	DescribeTable("creates the CR with the value of the record",
		func(value privatev1.SubnetIPv4AddressAssignment, expected osacv1alpha1.IPv4AddressAssignment) {
			Expect(reconcile(value).Spec.IPv4AddressAssignment).To(Equal(expected))
		},
		Entry("record stored before the field existed", privatev1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_UNSPECIFIED,
			osacv1alpha1.IPv4AddressAssignmentDHCP),
		Entry("dhcp", privatev1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP, osacv1alpha1.IPv4AddressAssignmentDHCP),
		Entry("static", privatev1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC, osacv1alpha1.IPv4AddressAssignmentStatic),
	)

	It("leaves a CR created before the field existed unchanged", func() {
		existing := newSubnetCR("record-1", "hub-ns", "existing", nil)
		result := reconcile(privatev1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP, existing)
		Expect(result.Spec).To(Equal(existing.Spec))
	})
})
