/*
Copyright (c) 2026 Red Hat Inc.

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

package servers

import (
	"context"
	"fmt"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func newTestSubscriptionsServer(delegate privatev1.SubscriptionsServer, models privatev1.ModelsServer) *SubscriptionsServer {
	GinkgoHelper()
	subscriptionsServer, err := NewSubscriptionsServer().SetLogger(slog.New(slog.DiscardHandler)).
		SetDelegate(delegate).
		SetTenantsServer(subscriptionTestTenantsServer{}).
		SetModelsServer(models).
		SetNamespace("models-as-a-service").Build()
	Expect(err).ToNot(HaveOccurred())
	return subscriptionsServer
}

type subscriptionTestTenantsServer struct {
	privatev1.UnimplementedTenantsServer
}

func (subscriptionTestTenantsServer) Get(_ context.Context, request *privatev1.TenantsGetRequest) (*privatev1.TenantsGetResponse, error) {
	return privatev1.TenantsGetResponse_builder{
		Object: privatev1.Tenant_builder{Id: request.GetId()}.Build(),
	}.Build(), nil
}

type subscriptionTestModelsServer struct {
	privatev1.UnimplementedModelsServer
	object   *privatev1.Model
	err      error
	getCalls *int
}

func (s subscriptionTestModelsServer) Get(_ context.Context, _ *privatev1.ModelsGetRequest) (*privatev1.ModelsGetResponse, error) {
	if s.getCalls != nil {
		*s.getCalls++
	}
	if s.err != nil {
		return nil, s.err
	}
	return privatev1.ModelsGetResponse_builder{Object: s.object}.Build(), nil
}

type subscriptionTestDelegate struct {
	privatev1.UnimplementedSubscriptionsServer
	objects    map[string]*privatev1.Subscription
	lastDelete *privatev1.SubscriptionsDeleteRequest
	// beforeUpdate, when set, runs once before the next Update, to model a
	// concurrent write.
	beforeUpdate func()
}

func newSubscriptionTestDelegate() *subscriptionTestDelegate {
	return &subscriptionTestDelegate{objects: map[string]*privatev1.Subscription{}}
}

func (s *subscriptionTestDelegate) List(_ context.Context, request *privatev1.SubscriptionsListRequest) (*privatev1.SubscriptionsListResponse, error) {
	items := make([]*privatev1.Subscription, 0, len(s.objects))
	for _, object := range s.objects {
		items = append(items, proto.Clone(object).(*privatev1.Subscription))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].GetId() < items[j].GetId() })
	if quotedID, ok := strings.CutPrefix(request.GetFilter(), "this.id > "); ok {
		lastID, err := strconv.Unquote(quotedID)
		if err != nil {
			return nil, err
		}
		items = slices.DeleteFunc(items, func(item *privatev1.Subscription) bool { return item.GetId() <= lastID })
	}
	total := int32(len(items))
	start := min(int(request.GetOffset()), len(items))
	end := len(items)
	if request.HasLimit() {
		end = min(start+int(request.GetLimit()), end)
	}
	page := items[start:end]
	return privatev1.SubscriptionsListResponse_builder{Items: page, Size: int32(len(page)), Total: total}.Build(), nil
}

type changingSubscriptionListDelegate struct {
	*subscriptionTestDelegate
	afterFirstPage func()
	listCalls      int
}

func (s *changingSubscriptionListDelegate) List(ctx context.Context, request *privatev1.SubscriptionsListRequest) (*privatev1.SubscriptionsListResponse, error) {
	response, err := s.subscriptionTestDelegate.List(ctx, request)
	if err == nil && s.listCalls == 0 && s.afterFirstPage != nil {
		s.afterFirstPage()
	}
	s.listCalls++
	return response, err
}

func (s *subscriptionTestDelegate) Get(_ context.Context, request *privatev1.SubscriptionsGetRequest) (*privatev1.SubscriptionsGetResponse, error) {
	object := s.objects[request.GetId()]
	if object == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return privatev1.SubscriptionsGetResponse_builder{Object: proto.Clone(object).(*privatev1.Subscription)}.Build(), nil
}

func (s *subscriptionTestDelegate) Create(_ context.Context, request *privatev1.SubscriptionsCreateRequest) (*privatev1.SubscriptionsCreateResponse, error) {
	object := proto.Clone(request.GetObject()).(*privatev1.Subscription)
	object.GetMetadata().SetVersion(1)
	if object.GetStatus() == nil {
		object.SetStatus(&privatev1.SubscriptionStatus{Phase: modelcatalog.SubscriptionPhasePending})
	}
	s.objects[object.GetId()] = object
	return privatev1.SubscriptionsCreateResponse_builder{Object: proto.Clone(object).(*privatev1.Subscription)}.Build(), nil
}

func (s *subscriptionTestDelegate) Update(_ context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	if hook := s.beforeUpdate; hook != nil {
		s.beforeUpdate = nil
		hook()
	}
	current := s.objects[request.GetObject().GetId()]
	if current == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	if request.GetLock() && request.GetObject().GetMetadata().GetVersion() != current.GetMetadata().GetVersion() {
		return nil, status.Error(codes.Aborted, "modified")
	}
	updated := proto.Clone(current).(*privatev1.Subscription)
	for _, path := range request.GetUpdateMask().GetPaths() {
		switch path {
		case "status":
			updated.SetStatus(proto.Clone(request.GetObject().GetStatus()).(*privatev1.SubscriptionStatus))
		case "metadata.finalizers":
			updated.GetMetadata().SetFinalizers(append([]string(nil), request.GetObject().GetMetadata().GetFinalizers()...))
		case "spec":
			updated.SetSpec(proto.Clone(request.GetObject().GetSpec()).(*privatev1.SubscriptionSpec))
		case "spec.priority":
			updated.GetSpec().SetPriority(request.GetObject().GetSpec().GetPriority())
		case "metadata.labels":
			updated.GetMetadata().SetLabels(maps.Clone(request.GetObject().GetMetadata().GetLabels()))
		}
	}
	updated.GetMetadata().SetVersion(current.GetMetadata().GetVersion() + 1)
	s.objects[updated.GetId()] = updated
	return privatev1.SubscriptionsUpdateResponse_builder{Object: proto.Clone(updated).(*privatev1.Subscription)}.Build(), nil
}

func (s *subscriptionTestDelegate) Delete(_ context.Context, request *privatev1.SubscriptionsDeleteRequest) (*privatev1.SubscriptionsDeleteResponse, error) {
	s.lastDelete = request
	current := s.objects[request.GetId()]
	if current == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	deleted := proto.Clone(current).(*privatev1.Subscription)
	delete(s.objects, request.GetId())
	return privatev1.SubscriptionsDeleteResponse_builder{Object: deleted}.Build(), nil
}

func testSubscription(id string) *publicv1.Subscription {
	return publicv1.Subscription_builder{
		Id:       id,
		Metadata: publicv1.Metadata_builder{Name: id}.Build(),
		Spec: publicv1.SubscriptionSpec_builder{
			Organization: publicv1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        publicv1.SubscriptionOwner_builder{Groups: []string{"developers"}, Users: []string{"sa-user"}}.Build(),
			ModelRefs: []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*publicv1.TokenRateLimit{publicv1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
	}.Build()
}

func testSubscriptionModel() *privatev1.Model {
	return privatev1.Model_builder{
		Id: "granite-3b",
		Metadata: privatev1.Metadata_builder{
			Name: "granite-3b", Annotations: map[string]string{
				modelcatalog.DisplayNameAnnotation: "Granite 3B", modelcatalog.DescriptionAnnotation: "Granite model",
			},
		}.Build(),
	}.Build()
}

// storeTestSubscriptions stores the given subscriptions in the delegate the way
// the public server would after a create.
func storeTestSubscriptions(delegate *subscriptionTestDelegate, objects ...*publicv1.Subscription) {
	GinkgoHelper()
	mapper, err := NewGenericMapper[*publicv1.Subscription, *privatev1.Subscription]().
		SetLogger(slog.New(slog.DiscardHandler)).SetStrict(false).Build()
	Expect(err).ToNot(HaveOccurred())
	for _, object := range objects {
		privateObject := &privatev1.Subscription{}
		Expect(mapper.Copy(context.Background(), object, privateObject)).To(Succeed())
		privateObject.GetMetadata().SetTenant(auth.SharedTenant)
		privateObject.GetMetadata().SetVersion(1)
		delegate.objects[object.GetId()] = privateObject
	}
}

func numberedTestSubscriptions(count int) []*publicv1.Subscription {
	objects := make([]*publicv1.Subscription, 0, count)
	for index := range count {
		objects = append(objects, testSubscription(fmt.Sprintf("tenant-a-%03d", index)))
	}
	return objects
}

func subscriptionIDs(items []*publicv1.Subscription) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.GetId())
	}
	return ids
}

var _ = Describe("Public subscriptions server", func() {
	It("delegates desired state to the private service", func(specCtx SpecContext) {
		delegate := newSubscriptionTestDelegate()
		subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
		created, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")})
		Expect(err).ToNot(HaveOccurred())
		Expect(created.GetObject().GetMetadata().GetVersion()).To(BeEquivalentTo(1))
		Expect(created.GetObject().GetStatus().GetAuthPolicies()).To(BeEmpty(),
			"status must only carry observed policies")
		Expect(created.GetAuthPolicy().GetId()).To(Equal("tenant-a-access-policy"))
		Expect(delegate.objects["tenant-a-access"].GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
		Expect(delegate.objects["tenant-a-access"].GetSpec().GetOwner().GetGroups()[0]).To(Equal("developers"),
			"stored owner group should keep its unqualified value")
		ref := created.GetObject().GetSpec().GetModelRefs()[0]
		Expect(ref.GetModelId()).To(Equal("granite-3b"))
		Expect(ref.GetDisplayName()).To(Equal("Granite 3B"))
		Expect(ref.GetDescription()).To(Equal("Granite model"))

		mask, err := fieldmaskpb.New(&publicv1.Subscription{}, "spec.priority")
		Expect(err).ToNot(HaveOccurred())
		updated := testSubscription("tenant-a-access")
		updated.GetMetadata().SetVersion(created.GetObject().GetMetadata().GetVersion())
		updated.GetSpec().SetPriority(8)
		response, err := subscriptionsServer.Update(specCtx, &publicv1.SubscriptionsUpdateRequest{Object: updated, UpdateMask: mask, Lock: true})
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetObject().GetSpec().GetPriority()).To(BeEquivalentTo(8))
		Expect(response.GetObject().GetMetadata().GetVersion()).To(BeEquivalentTo(2))

		deleted, err := subscriptionsServer.Delete(specCtx, &publicv1.SubscriptionsDeleteRequest{Id: "tenant-a-access"})
		Expect(err).ToNot(HaveOccurred())
		Expect(deleted.GetObject().GetId()).To(Equal("tenant-a-access"))
	})

	It("keeps a concurrent change to another label during an unlocked key update", func(specCtx SpecContext) {
		delegate := newSubscriptionTestDelegate()
		subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
		object := testSubscription("tenant-a-access")
		object.GetMetadata().SetLabels(map[string]string{"example.com/a": "1"})
		_, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
		Expect(err).ToNot(HaveOccurred())
		delegate.beforeUpdate = func() {
			stored := delegate.objects["tenant-a-access"]
			stored.GetMetadata().GetLabels()["example.com/c"] = "3"
			stored.GetMetadata().SetVersion(stored.GetMetadata().GetVersion() + 1)
		}

		updated := testSubscription("tenant-a-access")
		updated.GetMetadata().SetLabels(map[string]string{"example.com/b": "2"})
		_, err = subscriptionsServer.Update(specCtx, &publicv1.SubscriptionsUpdateRequest{
			Object: updated, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels.example.com/b"}},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(delegate.objects["tenant-a-access"].GetMetadata().GetLabels()).To(Equal(map[string]string{
			"example.com/a": "1", "example.com/b": "2", "example.com/c": "3",
		}))
	})

	It("returns the response fields that existing clients read", func(specCtx SpecContext) {
		delegate := newSubscriptionTestDelegate()
		subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
		object := testSubscription("tenant-a-access")
		object.SetId("")
		created, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
		Expect(err).ToNot(HaveOccurred())
		Expect(created.GetObject().GetId()).To(Equal("tenant-a-access"), "the ID defaults to metadata.name")
		Expect(created.GetAuthPolicy().GetId()).To(Equal("tenant-a-access-policy"))
		Expect(created.GetObject().GetStatus().GetPhase()).To(Equal(modelcatalog.SubscriptionPhasePending))

		got, err := subscriptionsServer.Get(specCtx, &publicv1.SubscriptionsGetRequest{Id: "tenant-a-access"})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetAuthPolicies()).To(HaveLen(1))
		Expect(got.GetAuthPolicies()[0].GetId()).To(Equal("tenant-a-access-policy"))
		Expect(got.GetModelRegistrations()).To(HaveLen(1))
		Expect(got.GetModelRegistrations()[0].GetName()).To(Equal("granite-3b"))
		Expect(got.GetModelRegistrations()[0].GetConditions()[0].GetType()).To(Equal(modelcatalog.SubscriptionConditionReady))

		_, err = subscriptionsServer.Delete(specCtx, &publicv1.SubscriptionsDeleteRequest{Id: "tenant-a-access", ResourceVersion: 1})
		Expect(err).ToNot(HaveOccurred())
		Expect(delegate.lastDelete.GetResourceVersion()).To(BeEquivalentTo(1), "the delete forwards the expected version")
	})

	It("accepts DNS-qualified metadata keys but not keys the catalog manages", func(specCtx SpecContext) {
		subscriptionsServer := newTestSubscriptionsServer(newSubscriptionTestDelegate(), subscriptionTestModelsServer{object: testSubscriptionModel()})
		object := testSubscription("tenant-a-access")
		object.GetMetadata().SetLabels(map[string]string{"example.com/team": "a"})
		object.GetMetadata().SetAnnotations(map[string]string{"example.com/owner": "b"})
		_, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
		Expect(err).ToNot(HaveOccurred())

		for _, labels := range []map[string]string{
			{"argocd.argoproj.io/instance": "x"},
			{"app.kubernetes.io/instance": "x"},
			{"ai-grid/subscription": "x"},
		} {
			object := testSubscription("tenant-a-other")
			object.GetMetadata().SetLabels(labels)
			_, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "%v", labels)
		}
		object = testSubscription("tenant-a-other")
		object.GetMetadata().SetAnnotations(map[string]string{"argocd.argoproj.io/hook": "PreSync"})
		_, err = subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))

		// Key retention would keep access after the Subscription is deleted.
		object = testSubscription("tenant-a-other")
		object.GetMetadata().SetAnnotations(map[string]string{modelcatalog.RetainAPIKeysOnDeleteAnnotation: "true"})
		_, err = subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: object})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})

	It("requires an existing model", func(specCtx SpecContext) {
		subscriptionsServer := newTestSubscriptionsServer(newSubscriptionTestDelegate(),
			subscriptionTestModelsServer{err: status.Error(codes.NotFound, "not found")})
		_, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")})
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
	})

	It("rejects a model that is being deleted", func(specCtx SpecContext) {
		model := testSubscriptionModel()
		model.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		delegate := newSubscriptionTestDelegate()
		subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: model})

		_, err := subscriptionsServer.Create(specCtx, &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")})
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(delegate.objects).ToNot(HaveKey("tenant-a-access"),
			"subscription must not be persisted while its model is being deleted")
	})

	Describe("List", func() {
		It("filters, orders and paginates", func(specCtx SpecContext) {
			delegate := newSubscriptionTestDelegate()
			low := testSubscription("tenant-a-low")
			low.GetSpec().SetPriority(1)
			high := testSubscription("tenant-a-high")
			high.GetSpec().SetPriority(9)
			storeTestSubscriptions(delegate, low, high)
			subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
			response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{Order: proto.String("-priority"), Limit: proto.Int32(1)})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeEquivalentTo(2))
			Expect(response.GetSize()).To(BeEquivalentTo(1))
			Expect(response.GetItems()[0].GetId()).To(Equal("tenant-a-high"))
		})

		It("reads one page from the database and enriches only that page", func(specCtx SpecContext) {
			base := newSubscriptionTestDelegate()
			storeTestSubscriptions(base, numberedTestSubscriptions(101)...)
			delegate := &changingSubscriptionListDelegate{subscriptionTestDelegate: base}
			modelGets := 0
			subscriptionsServer := newTestSubscriptionsServer(delegate,
				subscriptionTestModelsServer{object: testSubscriptionModel(), getCalls: &modelGets})

			response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeEquivalentTo(101))
			Expect(response.GetSize()).To(BeEquivalentTo(defaultSubscriptionListLimit))
			Expect(response.GetItems()[0].GetId()).To(Equal("tenant-a-000"))
			Expect(response.GetItems()[0].GetSpec().GetModelRefs()[0].GetDisplayName()).To(Equal("Granite 3B"))
			Expect(delegate.listCalls).To(Equal(1))
			Expect(modelGets).To(Equal(int(defaultSubscriptionListLimit)))
		})

		It("passes offset and limit to the database", func(specCtx SpecContext) {
			base := newSubscriptionTestDelegate()
			storeTestSubscriptions(base, numberedTestSubscriptions(5)...)
			delegate := &changingSubscriptionListDelegate{subscriptionTestDelegate: base}
			subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})

			response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{
				Offset: proto.Int32(1), Limit: proto.Int32(2), Order: proto.String("metadata.name"),
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeEquivalentTo(5))
			Expect(subscriptionIDs(response.GetItems())).To(Equal([]string{"tenant-a-001", "tenant-a-002"}))
			Expect(delegate.listCalls).To(Equal(1))
		})

		It("returns only the total when the limit is zero", func(specCtx SpecContext) {
			delegate := newSubscriptionTestDelegate()
			storeTestSubscriptions(delegate, numberedTestSubscriptions(3)...)
			subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})

			response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{Limit: proto.Int32(0)})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeEquivalentTo(3))
			Expect(response.GetSize()).To(BeZero())
			Expect(response.GetItems()).To(BeEmpty())
		})

		It("rejects a filter on reserved metadata even when only counting", func(specCtx SpecContext) {
			delegate := newSubscriptionTestDelegate()
			storeTestSubscriptions(delegate, numberedTestSubscriptions(3)...)
			subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})

			for _, filter := range []string{
				`this.metadata.labels['admin.osac.openshift.io/managed'] == 'true'`,
				`'controller.admin.osac.openshift.io/source' in this.metadata.annotations`,
			} {
				_, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{
					Filter: proto.String(filter), Limit: proto.Int32(0),
				})
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument), filter)
			}
		})

		It("fetches every private page when the order needs the whole collection", func(specCtx SpecContext) {
			delegate := newSubscriptionTestDelegate()
			storeTestSubscriptions(delegate, numberedTestSubscriptions(101)...)
			subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
			response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{
				Order: proto.String("priority"), Limit: proto.Int32(200),
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(BeEquivalentTo(101))
			Expect(response.GetSize()).To(BeEquivalentTo(101))
		})

		DescribeTable("keeps the ID cursor across page changes",
			func(specCtx SpecContext, mutate func(map[string]*privatev1.Subscription), addedID string) {
				newObject := func(id string) *privatev1.Subscription {
					return privatev1.Subscription_builder{
						Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
						Spec: privatev1.SubscriptionSpec_builder{}.Build(),
					}.Build()
				}
				base := newSubscriptionTestDelegate()
				want := make([]string, 0, 102)
				for index := range 101 {
					id := fmt.Sprintf("tenant-a-%03d", index)
					base.objects[id] = newObject(id)
					want = append(want, id)
				}
				if addedID != "" {
					want = append(want, addedID)
					slices.Sort(want)
				}
				delegate := &changingSubscriptionListDelegate{
					subscriptionTestDelegate: base,
					afterFirstPage: func() {
						mutate(base.objects)
						if addedID != "" {
							base.objects[addedID] = newObject(addedID)
						}
					},
				}
				subscriptionsServer := newTestSubscriptionsServer(delegate, subscriptionTestModelsServer{})
				// Ordering by priority reads the whole collection; equal priorities keep ID order.
				response, err := subscriptionsServer.List(specCtx, &publicv1.SubscriptionsListRequest{
					Order: proto.String("priority"), Limit: proto.Int32(200),
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(subscriptionIDs(response.GetItems())).To(Equal(want))
				Expect(response.GetTotal()).To(BeEquivalentTo(len(want)))
				Expect(delegate.listCalls).To(BeNumerically(">=", 2), "private List should be called for at least two pages")
			},
			Entry("delete from first page", func(objects map[string]*privatev1.Subscription) {
				delete(objects, "tenant-a-000")
			}, ""),
			Entry("insert before cursor", func(objects map[string]*privatev1.Subscription) {
				objects["tenant-a-050a"] = privatev1.Subscription_builder{
					Id: "tenant-a-050a", Metadata: privatev1.Metadata_builder{Name: "tenant-a-050a"}.Build(),
					Spec: privatev1.SubscriptionSpec_builder{}.Build(),
				}.Build()
			}, ""),
			Entry("insert after cursor", func(map[string]*privatev1.Subscription) {}, "tenant-a-099a"),
		)
	})
})
