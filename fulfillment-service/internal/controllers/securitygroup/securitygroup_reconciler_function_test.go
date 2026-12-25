/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package securitygroup

import (
	"context"
	"errors"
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

// fakeHub is a Hub registry with at most one Hub. It provides the Hubs client and the Hub cache.
type fakeHub struct {
	id        string
	namespace string
	client    clnt.Client
	listErr   error
	getErr    error
}

func (f *fakeHub) hubs() privatev1.HubsClient { return fakeHubsClient{hub: f} }

func (f *fakeHub) cache() controllers.HubCache { return fakeHubCache{f} }

type fakeHubsClient struct {
	privatev1.HubsClient
	hub *fakeHub
}

func (f fakeHubsClient) List(context.Context, *privatev1.HubsListRequest,
	...grpc.CallOption) (*privatev1.HubsListResponse, error) {
	if f.hub.listErr != nil {
		return nil, f.hub.listErr
	}
	var items []*privatev1.Hub
	if f.hub.id != "" {
		items = append(items, privatev1.Hub_builder{Id: f.hub.id}.Build())
	}
	return privatev1.HubsListResponse_builder{Items: items}.Build(), nil
}

type fakeHubCache struct{ hub *fakeHub }

func (f fakeHubCache) Get(_ context.Context, id string) (*controllers.HubEntry, error) {
	if f.hub.getErr != nil {
		return nil, f.hub.getErr
	}
	if id != f.hub.id {
		return nil, controllers.ErrHubNotFound
	}
	return &controllers.HubEntry{Namespace: f.hub.namespace, Client: f.hub.client}, nil
}

func readyHub(id, namespace string, client clnt.Client) *fakeHub {
	return &fakeHub{id: id, namespace: namespace, client: client}
}

var _ = Describe("buildSpec", func() {
	It("Includes virtualNetwork and rules", func() {
		portFrom := int32(80)
		portTo := int32(443)
		ipv4 := "10.0.0.0/8"

		t := &task{
			securityGroup: privatev1.SecurityGroup_builder{
				Id: "sg-test-123",
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-123"}.Build(),
					Ingress: []*privatev1.SecurityRule{
						privatev1.SecurityRule_builder{
							Protocol: privatev1.Protocol_PROTOCOL_TCP,
							PortFrom: &portFrom,
							PortTo:   &portTo,
							Ipv4Cidr: &ipv4,
						}.Build(),
					},
					Egress: []*privatev1.SecurityRule{
						privatev1.SecurityRule_builder{
							Protocol: privatev1.Protocol_PROTOCOL_ALL,
							Ipv4Cidr: &ipv4,
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		spec, err := t.buildSpec()
		Expect(err).ToNot(HaveOccurred())

		Expect(spec.VirtualNetwork).To(Equal("vnet-123"))

		Expect(spec.IngressRules).To(HaveLen(1))
		Expect(string(spec.IngressRules[0].Protocol)).To(Equal("tcp"))
		Expect(*spec.IngressRules[0].PortFrom).To(Equal(int32(80)))
		Expect(*spec.IngressRules[0].PortTo).To(Equal(int32(443)))
		Expect(spec.IngressRules[0].SourceCIDR).To(Equal("10.0.0.0/8"))
		Expect(spec.IngressRules[0].DestinationCIDR).To(BeEmpty())

		Expect(spec.EgressRules).To(HaveLen(1))
		Expect(string(spec.EgressRules[0].Protocol)).To(Equal("all"))
		Expect(spec.EgressRules[0].DestinationCIDR).To(Equal("10.0.0.0/8"))
		Expect(spec.EgressRules[0].SourceCIDR).To(BeEmpty())
		Expect(spec.EgressRules[0].PortFrom).To(BeNil())
		Expect(spec.EgressRules[0].PortTo).To(BeNil())
	})

	It("Omits empty rule lists", func() {
		t := &task{
			securityGroup: privatev1.SecurityGroup_builder{
				Id: "sg-test-456",
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-456"}.Build(),
				}.Build(),
			}.Build(),
		}

		spec, err := t.buildSpec()
		Expect(err).ToNot(HaveOccurred())

		Expect(spec.VirtualNetwork).To(Equal("vnet-456"))
		Expect(spec.IngressRules).To(BeEmpty())
		Expect(spec.EgressRules).To(BeEmpty())
	})

	It("Rejects an ingress rule with an empty IPv4 CIDR", func() {
		ipv4 := ""
		t := &task{
			securityGroup: privatev1.SecurityGroup_builder{
				Id: "sg-empty-cidr",
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-empty-cidr"}.Build(),
					Ingress: []*privatev1.SecurityRule{
						privatev1.SecurityRule_builder{
							Protocol: privatev1.Protocol_PROTOCOL_ALL,
							Ipv4Cidr: &ipv4,
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}

		_, err := t.buildSpec()
		Expect(err).To(MatchError("security group ingress rule 0 must contain an IPv4 CIDR"))
	})
})

var _ = Describe("protocolToString", func() {
	It("Converts all protocol values correctly", func() {
		Expect(protocolToString(privatev1.Protocol_PROTOCOL_TCP)).To(Equal("tcp"))
		Expect(protocolToString(privatev1.Protocol_PROTOCOL_UDP)).To(Equal("udp"))
		Expect(protocolToString(privatev1.Protocol_PROTOCOL_ICMP)).To(Equal("icmp"))
		Expect(protocolToString(privatev1.Protocol_PROTOCOL_ALL)).To(Equal("all"))
	})
})

// hasFinalizer checks if the fulfillment-controller finalizer is present on the security group.
func hasFinalizer(sg *privatev1.SecurityGroup) bool {
	return slices.Contains(sg.GetMetadata().GetFinalizers(), finalizers.Controller)
}

func expectDeletionRetry(err error) {
	var retryable interface{ RequeueAfter() time.Duration }
	Expect(errors.As(err, &retryable)).To(BeTrue())
	Expect(retryable.RequeueAfter()).To(Equal(time.Second))
	var backoff interface{ UseExponentialBackoff() bool }
	Expect(errors.As(err, &backoff)).To(BeTrue())
	Expect(backoff.UseExponentialBackoff()).To(BeFalse())
}

var _ = Describe("validateTenant", func() {
	It("should succeed when a tenant is assigned", func() {
		sg := privatev1.SecurityGroup_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-1",
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		err := t.validateTenant()
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when tenant is empty", func() {
		sg := privatev1.SecurityGroup_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "",
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})

	It("should fail when metadata is missing", func() {
		sg := privatev1.SecurityGroup_builder{}.Build()

		t := &task{
			securityGroup: sg,
		}

		err := t.validateTenant()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tenant"))
	})
})

var _ = Describe("setDefaults", func() {
	It("should set PENDING state when status is unspecified", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-defaults",
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		t.setDefaults()

		Expect(t.securityGroup.GetStatus().GetState()).To(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING))
	})

	It("should not overwrite existing state", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-existing-state",
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		t.setDefaults()

		Expect(t.securityGroup.GetStatus().GetState()).To(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY))
	})

	It("should create status if it doesn't exist", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-no-status",
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		Expect(t.securityGroup.HasStatus()).To(BeFalse())

		t.setDefaults()

		Expect(t.securityGroup.HasStatus()).To(BeTrue())
		Expect(t.securityGroup.GetStatus().GetState()).To(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING))
	})
})

var _ = Describe("addFinalizer", func() {
	It("should add finalizer when not present", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{},
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(hasFinalizer(t.securityGroup)).To(BeTrue())
	})

	It("should not add finalizer when already present", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		added := t.addFinalizer()

		Expect(added).To(BeFalse())
		Expect(hasFinalizer(t.securityGroup)).To(BeTrue())
		// Should not duplicate
		Expect(t.securityGroup.GetMetadata().GetFinalizers()).To(HaveLen(1))
	})

	It("should create metadata if it doesn't exist", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-no-metadata",
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		Expect(t.securityGroup.HasMetadata()).To(BeFalse())

		added := t.addFinalizer()

		Expect(added).To(BeTrue())
		Expect(t.securityGroup.HasMetadata()).To(BeTrue())
		Expect(hasFinalizer(t.securityGroup)).To(BeTrue())
	})
})

var _ = Describe("delete", func() {
	const (
		sgID         = "sg-delete-id"
		hubID        = "test-hub"
		hubNamespace = "test-ns"
		vnetID       = "vnet-123"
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

	It("should remove finalizer for a legacy resource when the selected Hub is not found", func() {
		resolver := readyHub(hubID, hubNamespace, nil)
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, controllers.ErrHubNotFound)

		sg := privatev1.SecurityGroup_builder{
			Id: sgID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnetID}.Build(),
			}.Build(),
		}.Build()

		f := &function{
			logger:     logger,
			hubCache:   hubCache,
			hubsClient: resolver.hubs(),
		}

		t := &task{
			r:             f,
			securityGroup: sg,
		}

		Expect(hasFinalizer(t.securityGroup)).To(BeTrue())

		err := t.delete(ctx)
		// Should return nil (not propagate the error)
		Expect(err).ToNot(HaveOccurred())
		// Finalizer should be removed to allow archiving
		Expect(hasFinalizer(t.securityGroup)).To(BeFalse())
	})

	It("should remove finalizer when its assigned Hub has been decommissioned", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, controllers.ErrHubNotFound)
		sg := privatev1.SecurityGroup_builder{
			Id: sgID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{Hub: hubID}.Build(),
		}.Build()
		t := &task{
			r:             &function{logger: logger, hubCache: hubCache},
			securityGroup: sg,
		}

		Expect(t.delete(ctx)).To(Succeed())
		Expect(hasFinalizer(sg)).To(BeFalse())
	})

	It("should delete the Kubernetes object from its assigned Hub when another Hub is listed", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		oldHubClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(&osacv1alpha1.SecurityGroup{
				Name:      "securitygroup-old",
				Namespace: "old-hub-ns",
				Labels:    map[string]string{labels.SecurityGroupUuid: sgID},
			}).
			Build()
		newHubClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyHub("new-hub", "new-hub-ns", newHubClient)
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, "old-hub").Return(&controllers.HubEntry{
			Namespace: "old-hub-ns",
			Client:    oldHubClient,
		}, nil)

		sg := privatev1.SecurityGroup_builder{
			Id: sgID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{Hub: "old-hub"}.Build(),
		}.Build()
		f := &function{
			logger:     logger,
			hubCache:   hubCache,
			hubsClient: resolver.hubs(),
		}
		t := &task{r: f, securityGroup: sg}

		err := t.delete(ctx)
		expectDeletionRetry(err)

		remaining := &osacv1alpha1.SecurityGroupList{}
		Expect(oldHubClient.List(ctx, remaining, clnt.InNamespace("old-hub-ns"))).To(Succeed())
		Expect(remaining.Items).To(BeEmpty())
		Expect(hasFinalizer(sg)).To(BeTrue())
	})
})

var _ = Describe("removeFinalizer", func() {
	It("should remove finalizer when present", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-has-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller, "other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		Expect(hasFinalizer(t.securityGroup)).To(BeTrue())

		t.removeFinalizer()

		Expect(hasFinalizer(t.securityGroup)).To(BeFalse())
		// Other finalizers should remain
		Expect(t.securityGroup.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when finalizer not present", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-no-finalizer",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{"other-finalizer"},
			}.Build(),
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		Expect(hasFinalizer(t.securityGroup)).To(BeFalse())

		t.removeFinalizer()

		Expect(hasFinalizer(t.securityGroup)).To(BeFalse())
		Expect(t.securityGroup.GetMetadata().GetFinalizers()).To(ContainElement("other-finalizer"))
	})

	It("should do nothing when metadata doesn't exist", func() {
		sg := privatev1.SecurityGroup_builder{
			Id: "sg-no-metadata",
		}.Build()

		t := &task{
			securityGroup: sg,
		}

		// Should not panic
		t.removeFinalizer()

		Expect(t.securityGroup.HasMetadata()).To(BeFalse())
	})
})

var _ = Describe("Hub selection", func() {
	It("picks the listed Hub and fails when there are no Hubs", func() {
		kubeClient := fake.NewClientBuilder().Build()
		resolver := readyHub("hub-a", "hub-a-ns", kubeClient)
		r := &function{logger: logger, hubCache: resolver.cache(), hubsClient: resolver.hubs()}
		t := &task{r: r, securityGroup: privatev1.SecurityGroup_builder{}.Build()}
		Expect(t.selectHub(context.Background())).To(Succeed())
		Expect(t.hubId).To(Equal("hub-a"))
		Expect(t.hubNamespace).To(Equal("hub-a-ns"))
		Expect(t.hubClient).To(BeIdenticalTo(kubeClient))

		empty := readyHub("", "", nil)
		r = &function{logger: logger, hubCache: empty.cache(), hubsClient: empty.hubs()}
		failed := &task{r: r, securityGroup: privatev1.SecurityGroup_builder{}.Build()}
		Expect(failed.selectHub(context.Background())).To(MatchError("there are no hubs"))
		Expect(failed.hubClient).To(BeNil())
	})

	It("keeps the stored Hub assignment", func() {
		kubeClient := fake.NewClientBuilder().Build()
		resolver := readyHub("old-hub", "old-hub-ns", kubeClient)
		t := &task{
			r: &function{logger: logger, hubCache: resolver.cache(), hubsClient: resolver.hubs()},
			securityGroup: privatev1.SecurityGroup_builder{
				Status: privatev1.SecurityGroupStatus_builder{Hub: "old-hub"}.Build(),
			}.Build(),
		}

		Expect(t.selectHub(context.Background())).To(Succeed())
		Expect(t.hubId).To(Equal("old-hub"))
		Expect(t.securityGroup.GetStatus().GetHub()).To(Equal("old-hub"))
	})

	It("creates the Kubernetes object and persists the Hub assignment in the same reconcile", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		resolver := readyHub("hub-a", "hub-a-ns", kubeClient)
		updates := 0
		securityGroupsClient := NewMockSecurityGroupsClient(ctrl)
		securityGroupsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecurityGroupsUpdateRequest, _ ...grpc.CallOption) (*privatev1.SecurityGroupsUpdateResponse, error) {
				updates++
				if updates > 1 {
					return &privatev1.SecurityGroupsUpdateResponse{Object: req.GetObject()}, nil
				}
				Expect(req.GetObject().GetStatus().GetHub()).To(Equal("hub-a"))
				Expect(req.GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
				return &privatev1.SecurityGroupsUpdateResponse{Object: req.GetObject()}, nil
			}).MinTimes(1)

		sg := privatev1.SecurityGroup_builder{
			Id: "sg-hub-assignment",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING,
			}.Build(),
		}.Build()
		f := &function{
			logger:               logger,
			securityGroupsClient: securityGroupsClient,
			hubCache:             resolver.cache(), hubsClient: resolver.hubs(),
			maskCalculator: masks.NewCalculator().Build(),
		}

		Expect(f.run(ctx, sg)).To(Succeed())
		Expect(sg.GetStatus().GetHub()).To(Equal("hub-a"))
		objects := &osacv1alpha1.SecurityGroupList{}
		Expect(kubeClient.List(ctx, objects, clnt.InNamespace("hub-a-ns"))).To(Succeed())
		Expect(objects.Items).To(HaveLen(1))
	})
})

var _ = Describe("Kubernetes validation error handling", func() {
	It("should mark a rule without an IPv4 CIDR as failed without contacting Kubernetes", func() {
		ctx := context.Background()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		resolver := readyHub("hub-1", "test-ns", nil)

		sg := privatev1.SecurityGroup_builder{
			Id: "sg-legacy-ipv6",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
				Ingress: []*privatev1.SecurityRule{
					privatev1.SecurityRule_builder{}.Build(),
				},
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING,
			}.Build(),
		}.Build()

		t := &task{
			r: &function{
				logger:   logger,
				hubCache: resolver.cache(), hubsClient: resolver.hubs(),
			},
			securityGroup: sg,
		}

		err := t.update(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(sg.GetStatus().GetState()).To(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED))
		Expect(sg.GetStatus().GetMessage()).To(ContainSubstring("must contain an IPv4 CIDR"))
	})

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
						schema.GroupKind{Group: "osac.openshift.io", Kind: "SecurityGroup"},
						"sg-test",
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

		resolver := readyHub("hub-1", "test-ns", fakeClient)

		securityGroupsClient := NewMockSecurityGroupsClient(ctrl)
		securityGroupsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, req *privatev1.SecurityGroupsUpdateRequest, opts ...grpc.CallOption) (*privatev1.SecurityGroupsUpdateResponse, error) {
				return &privatev1.SecurityGroupsUpdateResponse{Object: req.GetObject()}, nil
			}).
			MinTimes(1)

		sg := privatev1.SecurityGroup_builder{
			Id: "sg-validation-test",
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING,
			}.Build(),
		}.Build()

		f := &function{
			logger:               logger,
			securityGroupsClient: securityGroupsClient,
			hubCache:             resolver.cache(), hubsClient: resolver.hubs(),
			maskCalculator: masks.NewCalculator().Build(),
		}

		// The first pass stores the Hub assignment. The next pass creates the Kubernetes object.
		Expect(f.run(ctx, sg)).To(Succeed())
		err := f.run(ctx, sg)
		Expect(err).ToNot(HaveOccurred())

		Expect(sg.GetStatus().GetState()).To(
			Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED),
		)
		Expect(sg.GetStatus().GetMessage()).To(ContainSubstring("spec.virtualNetwork"))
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
		sgID         = "sg-transient"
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

	newSecurityGroup := func() *privatev1.SecurityGroup {
		return privatev1.SecurityGroup_builder{
			Id: sgID,
			Metadata: privatev1.Metadata_builder{
				Finalizers: []string{finalizers.Controller},
				Tenant:     "test-tenant",
			}.Build(),
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "vnet-1"}.Build(),
			}.Build(),
			Status: privatev1.SecurityGroupStatus_builder{
				State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING,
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

		var saved []*privatev1.SecurityGroupsUpdateRequest
		securityGroupsClient := NewMockSecurityGroupsClient(ctrl)
		securityGroupsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, req *privatev1.SecurityGroupsUpdateRequest, _ ...grpc.CallOption) (*privatev1.SecurityGroupsUpdateResponse, error) {
				saved = append(saved, req)
				return &privatev1.SecurityGroupsUpdateResponse{Object: req.GetObject()}, nil
			}).
			AnyTimes()

		f := &function{
			logger:               logger,
			securityGroupsClient: securityGroupsClient,
			hubsClient:           readyHub(hubID, hubNamespace, kubeClient).hubs(), hubCache: readyHub(hubID, hubNamespace, kubeClient).cache(),
			maskCalculator: masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newSecurityGroup())
		Expect(err).To(MatchError(ContainSubstring("etcdserver: request timed out")))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(saved).To(BeEmpty())

		// The retry starts again from the stored object, which has no Hub yet.
		sg := newSecurityGroup()
		Expect(f.run(ctx, sg)).To(Succeed())
		Expect(sg.GetStatus().GetHub()).To(Equal(hubID))
		Expect(saved).To(HaveLen(1))
		Expect(saved[0].GetUpdateMask().GetPaths()).To(ContainElement("status.hub"))
		Expect(sg.GetStatus().GetState()).ToNot(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED))

		objects := &osacv1alpha1.SecurityGroupList{}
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
		t := &task{
			r: &function{
				logger:     logger,
				hubsClient: readyHub(hubID, hubNamespace, kubeClient).hubs(), hubCache: readyHub(hubID, hubNamespace, kubeClient).cache(),
			},
			securityGroup: newSecurityGroup(),
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when patching the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(&osacv1alpha1.SecurityGroup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "securitygroup-existing",
					Namespace: hubNamespace,
					Labels:    map[string]string{labels.SecurityGroupUuid: sgID},
				},
			}).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, clnt.WithWatch, clnt.Object, clnt.Patch, ...clnt.PatchOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		sg := newSecurityGroup()
		t := &task{
			r: &function{
				logger:     logger,
				hubsClient: readyHub(hubID, hubNamespace, kubeClient).hubs(), hubCache: readyHub(hubID, hubNamespace, kubeClient).cache(),
			},
			securityGroup: sg,
		}

		err := t.update(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(sg.GetStatus().GetState()).ToNot(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED))
	})

	It("retries when deleting the Kubernetes object fails", func() {
		kubeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(&osacv1alpha1.SecurityGroup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "securitygroup-existing",
					Namespace: hubNamespace,
					Labels:    map[string]string{labels.SecurityGroupUuid: sgID},
				},
			}).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.DeleteOption) error {
					return etcdTimeoutError()
				},
			}).
			Build()
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(&controllers.HubEntry{Namespace: hubNamespace, Client: kubeClient}, nil)
		sg := newSecurityGroup()
		sg.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, securityGroup: sg}

		err := t.delete(ctx)
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(sg)).To(BeTrue())
	})

	DescribeTable("retries when selecting a hub fails",
		func(hub *fakeHub, message string) {
			f := &function{logger: logger, hubsClient: hub.hubs(), hubCache: hub.cache()}

			err := f.run(ctx, newSecurityGroup())
			Expect(err).To(MatchError(message))
			Expect(controllers.IsRequeueable(err)).To(BeTrue())
		},
		Entry("listing the hubs fails", &fakeHub{listErr: errors.New("connection refused")}, "connection refused"),
		Entry("there are no hubs", &fakeHub{}, "there are no hubs"),
		Entry("getting the hub client fails", &fakeHub{id: hubID, getErr: errors.New("connection refused")},
			"connection refused"),
	)

	It("retries when saving the status fails", func() {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		securityGroupsClient := NewMockSecurityGroupsClient(ctrl)
		securityGroupsClient.EXPECT().
			Update(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(nil, grpcstatus.Error(grpccodes.Unavailable, "connection refused"))
		f := &function{
			logger:               logger,
			securityGroupsClient: securityGroupsClient,
			hubsClient:           readyHub(hubID, hubNamespace, kubeClient).hubs(), hubCache: readyHub(hubID, hubNamespace, kubeClient).cache(),
			maskCalculator: masks.NewCalculator().Build(),
		}

		err := f.run(ctx, newSecurityGroup())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
	})

	It("retries when getting the recorded hub fails during deletion", func() {
		hubCache := controllers.NewMockHubCache(ctrl)
		hubCache.EXPECT().Get(ctx, hubID).Return(nil, errors.New("failed to get kubeconfig secret"))
		sg := newSecurityGroup()
		sg.GetStatus().SetHub(hubID)
		t := &task{r: &function{logger: logger, hubCache: hubCache}, securityGroup: sg}

		err := t.delete(ctx)
		Expect(err).To(MatchError("failed to get kubeconfig secret"))
		Expect(controllers.IsRequeueable(err)).To(BeTrue())
		Expect(hasFinalizer(sg)).To(BeTrue())
	})
})
