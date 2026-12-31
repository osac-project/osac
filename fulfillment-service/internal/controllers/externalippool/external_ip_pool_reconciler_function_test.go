/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package externalippool

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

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
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/annotations"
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
	It("Maps IPv4 family to flat spec fields", func() {
		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{
				Id: "pool-ipv4",
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs:    []string{"203.0.113.0/24", "198.51.100.0/24"},
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
			}.Build(),
		}

		spec := t.buildSpec()

		Expect(spec.CIDRs).To(Equal([]string{"203.0.113.0/24", "198.51.100.0/24"}))
		Expect(spec.IPFamily).To(Equal("IPv4"))
	})

})

var _ = Describe("validateIPFamily", func() {
	It("should succeed for IPv4", func() {
		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{
				Spec: privatev1.ExternalIPPoolSpec_builder{
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
			}.Build(),
		}

		err := t.validateIPFamily()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail for the reserved IPv6 family", func() {
		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{
				Spec: privatev1.ExternalIPPoolSpec_builder{
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV6,
				}.Build(),
			}.Build(),
		}

		err := t.validateIPFamily()
		Expect(err).To(MatchError(errUnsupportedIPFamily))
	})

	It("should fail for unspecified IP family", func() {
		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{
				Spec: privatev1.ExternalIPPoolSpec_builder{
					IpFamily: privatev1.IPFamily_IP_FAMILY_UNSPECIFIED,
				}.Build(),
			}.Build(),
		}

		err := t.validateIPFamily()
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errUnsupportedIPFamily)).To(BeTrue())
	})
})

// newExternalIPPoolCR creates a typed ExternalIPPool CR for use with the fake client.
func newExternalIPPoolCR(id, namespace, name string, deletionTimestamp *metav1.Time) *osacv1alpha1.ExternalIPPool {
	obj := &osacv1alpha1.ExternalIPPool{
		Namespace: namespace,
		Name:      name,
		Labels: map[string]string{
			labels.ExternalIPPoolUuid: id,
		},
	}
	if deletionTimestamp != nil {
		obj.SetDeletionTimestamp(deletionTimestamp)
		obj.SetFinalizers([]string{"osac.openshift.io/externalippool"})
	}
	return obj
}

// hasFinalizer checks if the fulfillment-controller finalizer is present on the external IP pool.
func hasFinalizer(pool *privatev1.ExternalIPPool) bool {
	return slices.Contains(pool.GetMetadata().GetFinalizers(), finalizers.Controller)
}

// newTaskForDelete creates a task configured for testing delete() with hub-dependent paths.
func newTaskForDelete(poolID, hubID string, hubCache controllers.HubCache) *task {
	pool := privatev1.ExternalIPPool_builder{
		Id: poolID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
		}.Build(),
		Status: privatev1.ExternalIPPoolStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:   logger,
		hubCache: hubCache,
	}

	return &task{
		r:              f,
		externalIPPool: pool,
	}
}

var _ = Describe("delete", func() {
	const (
		poolID       = "pool-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "externalippool-test"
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

		t := newTaskForDelete(poolID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())
	})

	It("should call hubClient.Delete when K8s object exists without DeletionTimestamp", func() {
		cr := newExternalIPPoolCR(poolID, hubNamespace, crName, nil)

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

		t := newTaskForDelete(poolID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteCalled).To(BeTrue())
		// Finalizer should NOT be removed — K8s object still exists
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("should not call hubClient.Delete when K8s object has DeletionTimestamp", func() {
		now := metav1.Now()
		cr := newExternalIPPoolCR(poolID, hubNamespace, crName, &now)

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

		t := newTaskForDelete(poolID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteCalled).To(BeFalse())
		// Finalizer should NOT be removed — K8s object still being deleted
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("should propagate error when hub cache returns error", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, errors.New("hub not found"))

		t := newTaskForDelete(poolID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("hub not found"))
		// Finalizer should NOT be removed on error
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("should remove finalizer when hub cache returns ErrHubNotFound", func() {
		// This test verifies the core behavior: when a hub is decommissioned/deleted,
		// the reconciler removes its finalizer to allow the external IP pool to be archived.
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().
			Get(gomock.Any(), hubID).
			Return(nil, controllers.ErrHubNotFound)

		t := newTaskForDelete(poolID, hubID, hubCache)
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())

		err := t.delete(ctx)
		// Should return nil (not propagate the error)
		Expect(err).ToNot(HaveOccurred())
		// Finalizer should be removed to allow archiving
		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())
	})

	It("keeps the finalizer when no hub is assigned and resolution fails transiently", func() {
		for _, resolutionErr := range []error{
			controllers.ErrNoNetworkingHubs,
			controllers.ErrMultipleNetworkingHubs,
			controllers.ErrCanonicalHubUnavailable,
		} {
			pool := privatev1.ExternalIPPool_builder{
				Id: poolID,
				Metadata: privatev1.Metadata_builder{
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					// No hub assigned
				}.Build(),
			}.Build()

			f := &function{
				logger:              logger,
				networkingHubReader: &fakeNetworkingHubReader{err: resolutionErr},
			}

			t := &task{
				r:              f,
				externalIPPool: pool,
			}

			Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())

			err := t.delete(ctx)

			Expect(errors.Is(err, resolutionErr)).To(BeTrue())
			Expect(hasFinalizer(t.externalIPPool)).To(BeTrue(), "finalizer should remain")
		}
	})

	It("removes the finalizer when no hub is assigned and the canonical Hub is gone", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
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
			r:              f,
			externalIPPool: pool,
		}

		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())

		err := t.delete(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())
	})
})

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		pool := privatev1.ExternalIPPool_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		pool := privatev1.ExternalIPPool_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "",
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errInvalidTenantCount)).To(BeTrue())
	})

	It("should fail when metadata is missing", func() {
		pool := privatev1.ExternalIPPool_builder{}.Build()

		t := &task{
			externalIPPool: pool,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errInvalidTenantCount)).To(BeTrue())
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-defaults",
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		t.setDefaults()

		Expect(t.externalIPPool.GetStatus().GetState()).To(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING))
	})

	It("should not overwrite existing state", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-existing-state",
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		t.setDefaults()

		Expect(t.externalIPPool.GetStatus().GetState()).To(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY))
	})

	It("should create status if it doesn't exist", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-no-status",
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		Expect(t.externalIPPool.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.externalIPPool.HasStatus()).To(BeTrue())
		Expect(t.externalIPPool.GetStatus().GetState()).To(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING))
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
		// Should not duplicate
		Expect(t.externalIPPool.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-no-metadata",
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		Expect(t.externalIPPool.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.externalIPPool.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})
})

// newTaskForUpdate creates a task configured for testing update() with the K8s create/patch paths.
// The pool has a finalizer already present, one tenant, valid IP family, and a pre-set hub ID
func newTaskForUpdate(poolID, hubID string, networkingHubReader controllers.NetworkingHubReader) *task {
	pool := privatev1.ExternalIPPool_builder{
		Id: poolID,
		Metadata: privatev1.Metadata_builder{
			Finalizers: []string{finalizers.Controller},
			Tenant:     "tenant-1",
		}.Build(),
		Spec: privatev1.ExternalIPPoolSpec_builder{
			Cidrs:    []string{"203.0.113.0/24"},
			IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
		}.Build(),
		Status: privatev1.ExternalIPPoolStatus_builder{
			Hub: hubID,
		}.Build(),
	}.Build()

	f := &function{
		logger:              logger,
		networkingHubReader: networkingHubReader,
	}

	return &task{
		r:              f,
		externalIPPool: pool,
	}
}

// newSchemeWithExternalIPPoolList creates a runtime.Scheme that registers the ExternalIPPool types
// so the fake client can handle List operations.
func newSchemeWithExternalIPPoolList() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = osacv1alpha1.AddToScheme(scheme)
	return scheme
}

var _ = Describe("getKubeObject", func() {
	const (
		poolID       = "pool-kube-id"
		hubNamespace = "test-ns"
	)

	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	It("should return nil when no objects exist", func() {
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			Build()

		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{Id: poolID}.Build(),
			hubClient:      fakeClient,
			hubNamespace:   hubNamespace,
		}

		obj, err := t.getKubeObject(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj).To(BeNil())
	})

	It("should return the object when exactly one exists", func() {
		cr := newExternalIPPoolCR(poolID, hubNamespace, "externalippool-one", nil)
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			Build()

		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{Id: poolID}.Build(),
			hubClient:      fakeClient,
			hubNamespace:   hubNamespace,
		}

		obj, err := t.getKubeObject(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(obj).ToNot(BeNil())
		Expect(obj.GetName()).To(Equal("externalippool-one"))
	})

	It("should return ErrDuplicateExternalIPPool when multiple objects match", func() {
		cr1 := newExternalIPPoolCR(poolID, hubNamespace, "externalippool-dup-1", nil)
		cr2 := newExternalIPPoolCR(poolID, hubNamespace, "externalippool-dup-2", nil)
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr1, cr2).
			Build()

		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{Id: poolID}.Build(),
			hubClient:      fakeClient,
			hubNamespace:   hubNamespace,
		}

		obj, err := t.getKubeObject(ctx)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errDuplicateExternalIPPool)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("2"))
		Expect(obj).To(BeNil())
	})

	It("should propagate List error", func() {
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, client clnt.WithWatch, list clnt.ObjectList, opts ...clnt.ListOption) error {
					return errors.New("list failed")
				},
			}).
			Build()

		t := &task{
			externalIPPool: privatev1.ExternalIPPool_builder{Id: poolID}.Build(),
			hubClient:      fakeClient,
			hubNamespace:   hubNamespace,
		}

		obj, err := t.getKubeObject(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("list failed"))
		Expect(obj).To(BeNil())
	})
})

var _ = Describe("update", func() {
	const (
		poolID       = "pool-update-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		crName       = "externalippool-existing"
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

	It("should return early after adding finalizer", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			r:              &function{logger: logger},
			externalIPPool: pool,
		}

		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("should create K8s object when none exists", func() {
		scheme := newSchemeWithExternalIPPoolList()
		createCalled := false
		var createdObj *osacv1alpha1.ExternalIPPool
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					createCalled = true
					createdObj = obj.(*osacv1alpha1.ExternalIPPool)
					return nil
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(createCalled).To(BeTrue())
		Expect(createdObj.GetGenerateName()).To(Equal(objectPrefix))
		Expect(createdObj.GetNamespace()).To(Equal(hubNamespace))
		Expect(createdObj.GetLabels()).To(HaveKeyWithValue(labels.ExternalIPPoolUuid, poolID))
		Expect(createdObj.GetAnnotations()).To(HaveKeyWithValue(annotations.Tenant, "tenant-1"))

		Expect(createdObj.Spec.CIDRs).ToNot(BeEmpty())
		Expect(createdObj.Spec.IPFamily).ToNot(BeEmpty())
	})

	It("should patch existing K8s object", func() {
		cr := newExternalIPPoolCR(poolID, hubNamespace, crName, nil)
		scheme := newSchemeWithExternalIPPoolList()

		patchCalled := false
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, patch clnt.Patch, opts ...clnt.PatchOption) error {
					patchCalled = true
					return nil
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(patchCalled).To(BeTrue())
	})

	It("should propagate Create error", func() {
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return errors.New("create failed")
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("create failed"))
	})

	It("should propagate Patch error", func() {
		cr := newExternalIPPoolCR(poolID, hubNamespace, crName, nil)
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cr).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, patch clnt.Patch, opts ...clnt.PatchOption) error {
					return errors.New("patch failed")
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("patch failed"))
	})

	It("should propagate getKubeObject error", func() {
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, client clnt.WithWatch, list clnt.ObjectList, opts ...clnt.ListOption) error {
					return errors.New("list failed")
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("list failed"))
	})

	It("should set hub ID in status", func() {
		scheme := newSchemeWithExternalIPPoolList()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client clnt.WithWatch, obj clnt.Object, opts ...clnt.CreateOption) error {
					return nil
				},
			}).
			Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)
		t := newTaskForUpdate(poolID, hubID, resolver)

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(t.externalIPPool.GetStatus().GetHub()).To(Equal(hubID))
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())
		// Other finalizers should remain
		Expect(t.externalIPPool.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.externalIPPool)).To(BeFalse())
		Expect(t.externalIPPool.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-no-metadata",
		}.Build()

		t := &task{
			externalIPPool: pool,
		}

		// Should not panic
		t.removeFinalizer()

		Expect(t.externalIPPool.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("hub persistence", func() {
	const (
		poolID       = "test-pool-hub"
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

	It("should persist the hub and create the ExternalIPPool CR in the same reconcile", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, pool)
		Expect(err).ToNot(HaveOccurred())
		Expect(pool.GetStatus().GetHub()).To(Equal(hubID))

		list := &osacv1alpha1.ExternalIPPoolList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))
	})

	It("should not create CR when no hubs available", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := &fakeNetworkingHubReader{err: controllers.ErrNoNetworkingHubs}

		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			})

		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, pool)
		Expect(errors.Is(err, controllers.ErrNoNetworkingHubs)).To(BeTrue())
		Expect(pool.GetStatus().GetState()).To(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING))
		Expect(pool.GetStatus().GetHub()).To(BeEmpty())
		Expect(pool.GetStatus().GetMessage()).To(ContainSubstring(controllers.ErrNoNetworkingHubs.Error()))

		// No CR should be created
		list := &osacv1alpha1.ExternalIPPoolList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(BeEmpty())
	})

	It("should skip hub selection if already set", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		resolver := readyNetworkingHubReader(hubID, hubNamespace, fakeClient)

		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				Expect(req.GetUpdateMask().GetPaths()).ToNot(ContainElement("status.hub"))
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
				Hub:   hubID,
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, pool)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolver.calls).To(Equal(1), "existing assignments must be checked against the canonical Hub")

		list := &osacv1alpha1.ExternalIPPoolList{}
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

		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			}).AnyTimes()

		pool := privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     tenantName,
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
				Hub:   "",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		// First reconcile: the hub is selected and persisted, then the CR is created
		err := f.run(ctx, pool)
		Expect(err).ToNot(HaveOccurred())

		list := &osacv1alpha1.ExternalIPPoolList{}
		err = fakeClient.List(ctx, list)
		Expect(err).ToNot(HaveOccurred())
		Expect(list.Items).To(HaveLen(1))

		// Second reconcile: the existing CR is patched, not duplicated
		pool.GetStatus().SetHub(hubID)

		err = f.run(ctx, pool)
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
		r := &function{logger: logger, networkingHubReader: resolver}
		t := &task{
			r: r,
			externalIPPool: privatev1.ExternalIPPool_builder{
				Status: privatev1.ExternalIPPoolStatus_builder{Hub: "hub-b"}.Build(),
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
			t := &task{r: r, externalIPPool: privatev1.ExternalIPPool_builder{}.Build()}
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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "ExternalIPPool"},
						"",
						field.ErrorList{
							field.Invalid(field.NewPath("spec", "cidrs"), "bad-cidr", "CIDR is invalid"),
						},
					)
				},
			}).
			Build()

		resolver := readyNetworkingHubReader("hub-validation", "hub-ns", fakeClient)

		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, opts ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		pool := privatev1.ExternalIPPool_builder{
			Id: "pool-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
				Hub:   "hub-validation",
			}.Build(),
		}.Build()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   resolver,
			maskCalculator:        nil,
		}

		err := f.run(ctx, pool)
		Expect(err).ToNot(HaveOccurred())

		Expect(pool.GetStatus().GetState()).To(
			Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_FAILED),
		)
		Expect(pool.GetStatus().GetMessage()).To(ContainSubstring("CIDR is invalid"))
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
		poolID       = "pool-transient"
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

	newPool := func() *privatev1.ExternalIPPool {
		return privatev1.ExternalIPPool_builder{
			Id: poolID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.ExternalIPPoolSpec_builder{
				Cidrs:    []string{"203.0.113.0/24"},
				IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
			}.Build(),
			Status: privatev1.ExternalIPPoolStatus_builder{
				State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING,
			}.Build(),
		}.Build()
	}

	newUpdateTask := func(kubeClient clnt.Client) *task {
		return &task{
			r: &function{
				logger:              logger,
				networkingHubReader: readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			},
			externalIPPool: newPool(),
		}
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

		var saved []*privatev1.ExternalIPPoolsUpdateRequest
		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.ExternalIPPoolsUpdateRequest, _ ...grpc.CallOption) (*privatev1.ExternalIPPoolsUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.ExternalIPPoolsUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newPool())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		pool := newPool()
		Expect(f.run(ctx, pool)).To(Succeed())
		Expect(pool.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(pool.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_FAILED))

		objects := &osacv1alpha1.ExternalIPPoolList{}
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
		t := newUpdateTask(kubeClient)

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(t.externalIPPool.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_FAILED))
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
		t := newUpdateTask(kubeClient)

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(t.externalIPPool.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_FAILED))
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newExternalIPPoolCR(poolID, hubNamespace, "externalippool-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		t := newUpdateTask(kubeClient)

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(t.externalIPPool.GetStatus().GetState()).ToNot(Equal(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(newExternalIPPoolCR(poolID, hubNamespace, "externalippool-existing", nil)).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		t := newTaskForDelete(poolID, hubID, hubCache)

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(t.externalIPPool)).To(BeTrue())
	})

	It("retries when the canonical hub is unavailable", func() {
		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&privatev1.ExternalIPPoolsUpdateResponse{}, nil)
		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   &fakeNetworkingHubReader{err: controllers.ErrCanonicalHubUnavailable},
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newPool())
		Expect(err).To(MatchError(controllers.ErrCanonicalHubUnavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		poolsClient := NewMockExternalIPPoolsClient(ctrl)
		poolsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:                logger,
			externalIPPoolsClient: poolsClient,
			networkingHubReader:   readyNetworkingHubReader(hubID, hubNamespace, kubeClient),
			maskCalculator:        masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newPool())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		pool := newPool()
		pool.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, externalIPPool: pool}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(pool)).To(BeTrue())
	})
})
