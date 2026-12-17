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
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func newTestSubscriptionsServer(t *testing.T, delegate privatev1.SubscriptionsServer, models subscriptionModelsServer) *SubscriptionsServer {
	t.Helper()
	server, err := NewSubscriptionsServer().SetLogger(slog.New(slog.DiscardHandler)).
		SetDelegate(delegate).
		SetTenantsServer(subscriptionTestTenantsServer{}).
		SetModelsServer(models).
		SetNamespace("models-as-a-service").Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return server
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
	object *privatev1.Model
	err    error
}

func (s subscriptionTestModelsServer) Get(_ context.Context, _ *privatev1.ModelsGetRequest) (*privatev1.ModelsGetResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	return privatev1.ModelsGetResponse_builder{Object: s.object}.Build(), nil
}

func (s subscriptionTestModelsServer) getModelForSubscriptionReference(ctx context.Context, id string) (*privatev1.Model, error) {
	response, err := s.Get(ctx, privatev1.ModelsGetRequest_builder{Id: id}.Build())
	if err != nil {
		return nil, err
	}
	return response.GetObject(), nil
}

type subscriptionTestDelegate struct {
	privatev1.UnimplementedSubscriptionsServer
	objects               map[string]*privatev1.Subscription
	deleteResourceVersion int32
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
	if err == nil && s.listCalls == 0 {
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
		object.SetStatus(&privatev1.SubscriptionStatus{Phase: "Pending"})
	}
	s.objects[object.GetId()] = object
	return privatev1.SubscriptionsCreateResponse_builder{Object: proto.Clone(object).(*privatev1.Subscription)}.Build(), nil
}

func (s *subscriptionTestDelegate) Update(_ context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	current := s.objects[request.GetObject().GetId()]
	if current == nil {
		return nil, status.Error(codes.NotFound, "not found")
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
		}
	}
	updated.GetMetadata().SetVersion(current.GetMetadata().GetVersion() + 1)
	s.objects[updated.GetId()] = updated
	return privatev1.SubscriptionsUpdateResponse_builder{Object: proto.Clone(updated).(*privatev1.Subscription)}.Build(), nil
}

func (s *subscriptionTestDelegate) Delete(_ context.Context, request *privatev1.SubscriptionsDeleteRequest) (*privatev1.SubscriptionsDeleteResponse, error) {
	s.deleteResourceVersion = request.GetResourceVersion()
	current := s.objects[request.GetId()]
	if current == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	if request.GetResourceVersion() != 0 && request.GetResourceVersion() != current.GetMetadata().GetVersion() {
		return nil, status.Errorf(codes.Aborted, "Subscription %q has changed; fetch the latest version and retry", request.GetId())
	}
	delete(s.objects, request.GetId())
	return privatev1.SubscriptionsDeleteResponse_builder{}.Build(), nil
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
				subscriptionDisplayName: "Granite 3B", subscriptionDescription: "Granite model",
			},
		}.Build(),
	}.Build()
}

func TestSubscriptionsAPIDelegatesDesiredStateToPrivateService(t *testing.T) {
	ctx := context.Background()
	delegate := newSubscriptionTestDelegate()
	server := newTestSubscriptionsServer(t, delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
	created, err := server.Create(ctx, &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.GetObject().GetMetadata().GetVersion() != 1 {
		t.Fatalf("created version = %d, want 1", created.GetObject().GetMetadata().GetVersion())
	}
	if created.GetAuthPolicy().GetId() != "tenant-a-access-policy" {
		t.Fatalf("managed policy ID = %q", created.GetAuthPolicy().GetId())
	}
	if got := delegate.objects["tenant-a-access"].GetMetadata().GetTenant(); got != auth.SharedTenant {
		t.Fatalf("stored tenant = %q, want shared tenant", got)
	}
	if got := delegate.objects["tenant-a-access"].GetSpec().GetOwner().GetGroups()[0]; got != "developers" {
		t.Fatalf("stored owner group = %q, want unqualified value", got)
	}
	if got := created.GetObject().GetSpec().GetModelRefs()[0]; got.GetModelId() != "granite-3b" || got.GetDisplayName() != "Granite 3B" || got.GetDescription() != "Granite model" {
		t.Fatalf("model catalog enrichment = %v", got)
	}

	mask, err := fieldmaskpb.New(&publicv1.Subscription{}, "spec.priority")
	if err != nil {
		t.Fatal(err)
	}
	updated := testSubscription("tenant-a-access")
	updated.GetMetadata().SetVersion(created.GetObject().GetMetadata().GetVersion())
	updated.GetSpec().SetPriority(8)
	response, err := server.Update(ctx, &publicv1.SubscriptionsUpdateRequest{Object: updated, UpdateMask: mask, Lock: true})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if response.GetObject().GetSpec().GetPriority() != 8 || response.GetObject().GetMetadata().GetVersion() != 2 {
		t.Fatalf("updated priority=%d version=%d", response.GetObject().GetSpec().GetPriority(), response.GetObject().GetMetadata().GetVersion())
	}
	if _, err := server.Delete(ctx, &publicv1.SubscriptionsDeleteRequest{Id: "tenant-a-access", ResourceVersion: 1}); status.Code(err) != codes.Aborted {
		t.Fatalf("stale Delete error = %v, want Aborted", err)
	}
	if delegate.deleteResourceVersion != 1 {
		t.Fatalf("stale Delete resource version = %d, want 1", delegate.deleteResourceVersion)
	}
	if _, err := server.Delete(ctx, &publicv1.SubscriptionsDeleteRequest{Id: "tenant-a-access", ResourceVersion: 2}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if delegate.deleteResourceVersion != 2 {
		t.Fatalf("Delete resource version = %d, want 2", delegate.deleteResourceVersion)
	}
}

func TestSubscriptionsRequireExistingModel(t *testing.T) {
	server := newTestSubscriptionsServer(t, newSubscriptionTestDelegate(), subscriptionTestModelsServer{err: status.Error(codes.NotFound, "not found")})
	if _, err := server.Create(context.Background(), &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Create missing model error = %v, want FailedPrecondition", err)
	}
}

func TestSubscriptionsRejectModelBeingDeleted(t *testing.T) {
	model := testSubscriptionModel()
	model.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
	delegate := newSubscriptionTestDelegate()
	server := newTestSubscriptionsServer(t, delegate, subscriptionTestModelsServer{object: model})

	if _, err := server.Create(context.Background(), &publicv1.SubscriptionsCreateRequest{Object: testSubscription("tenant-a-access")}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Create with deleting model error = %v, want FailedPrecondition", err)
	}
	if _, exists := delegate.objects["tenant-a-access"]; exists {
		t.Fatal("subscription was persisted while its model was being deleted")
	}
}

func TestSubscriptionsListFiltersOrdersAndPaginates(t *testing.T) {
	delegate := newSubscriptionTestDelegate()
	for _, item := range []struct {
		id       string
		priority int32
	}{{"tenant-a-low", 1}, {"tenant-a-high", 9}} {
		object := testSubscription(item.id)
		object.GetSpec().SetPriority(item.priority)
		privateObject := &privatev1.Subscription{}
		mapper, err := NewGenericMapper[*publicv1.Subscription, *privatev1.Subscription]().SetLogger(slog.New(slog.DiscardHandler)).SetStrict(false).Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := mapper.Copy(context.Background(), object, privateObject); err != nil {
			t.Fatal(err)
		}
		privateObject.GetMetadata().SetTenant(auth.SharedTenant)
		privateObject.GetMetadata().SetVersion(1)
		delegate.objects[item.id] = privateObject
	}
	server := newTestSubscriptionsServer(t, delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
	response, err := server.List(context.Background(), &publicv1.SubscriptionsListRequest{Order: proto.String("-priority"), Limit: proto.Int32(1)})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if response.GetTotal() != 2 || response.GetSize() != 1 || response.GetItems()[0].GetId() != "tenant-a-high" {
		t.Fatalf("List response = %v", response)
	}
}

func TestSubscriptionsListFetchesEveryPrivatePage(t *testing.T) {
	delegate := newSubscriptionTestDelegate()
	for index := range 101 {
		id := fmt.Sprintf("tenant-a-%03d", index)
		object := &privatev1.Subscription{}
		mapper, err := NewGenericMapper[*publicv1.Subscription, *privatev1.Subscription]().SetLogger(slog.New(slog.DiscardHandler)).SetStrict(false).Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := mapper.Copy(context.Background(), testSubscription(id), object); err != nil {
			t.Fatal(err)
		}
		object.GetMetadata().SetTenant(auth.SharedTenant)
		object.GetMetadata().SetVersion(1)
		delegate.objects[id] = object
	}
	server := newTestSubscriptionsServer(t, delegate, subscriptionTestModelsServer{object: testSubscriptionModel()})
	response, err := server.List(context.Background(), &publicv1.SubscriptionsListRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if response.GetTotal() != 101 || response.GetSize() != 101 {
		t.Fatalf("List total=%d size=%d, want 101 for both", response.GetTotal(), response.GetSize())
	}
}

func TestSubscriptionsListKeepsIDCursorAcrossPageChanges(t *testing.T) {
	newObject := func(id string) *privatev1.Subscription {
		return privatev1.Subscription_builder{
			Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
			Spec: privatev1.SubscriptionSpec_builder{}.Build(),
		}.Build()
	}
	for _, test := range []struct {
		name    string
		mutate  func(map[string]*privatev1.Subscription)
		addedID string
	}{
		{
			name: "delete from first page",
			mutate: func(objects map[string]*privatev1.Subscription) {
				delete(objects, "tenant-a-000")
			},
		},
		{
			name: "insert before cursor",
			mutate: func(objects map[string]*privatev1.Subscription) {
				objects["tenant-a-050a"] = newObject("tenant-a-050a")
			},
		},
		{
			name: "insert after cursor",
			mutate: func(objects map[string]*privatev1.Subscription) {
				objects["tenant-a-099a"] = newObject("tenant-a-099a")
			},
			addedID: "tenant-a-099a",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := newSubscriptionTestDelegate()
			want := make([]string, 0, 102)
			for index := range 101 {
				id := fmt.Sprintf("tenant-a-%03d", index)
				base.objects[id] = newObject(id)
				want = append(want, id)
			}
			if test.addedID != "" {
				want = append(want, test.addedID)
				slices.Sort(want)
			}
			delegate := &changingSubscriptionListDelegate{
				subscriptionTestDelegate: base,
				afterFirstPage:           func() { test.mutate(base.objects) },
			}
			server := newTestSubscriptionsServer(t, delegate, subscriptionTestModelsServer{})
			response, err := server.List(context.Background(), &publicv1.SubscriptionsListRequest{})
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			got := make([]string, 0, len(response.GetItems()))
			for _, item := range response.GetItems() {
				got = append(got, item.GetId())
			}
			if !slices.Equal(got, want) || response.GetTotal() != int32(len(want)) {
				t.Errorf("listed IDs=%v total=%d, want IDs=%v total=%d", got, response.GetTotal(), want, len(want))
			}
			if delegate.listCalls < 2 {
				t.Errorf("private List calls=%d, want at least two pages", delegate.listCalls)
			}
		})
	}
}

func TestModelDeleteGuardUsesConfiguredSubscriptionNamespace(t *testing.T) {
	ctx := context.Background()
	delegate := newSubscriptionTestDelegate()
	delegate.objects["team-a"] = privatev1.Subscription_builder{
		Id: "team-a",
		Spec: privatev1.SubscriptionSpec_builder{
			ModelRefs: []*privatev1.SubscriptionModelRef{privatev1.SubscriptionModelRef_builder{
				Name: "granite-3b", Namespace: "custom-maas",
			}.Build()},
		}.Build(),
	}.Build()
	server := &PrivateModelsServer{subscriptionsServer: delegate, subscriptionNamespace: "custom-maas"}

	err := server.ensureModelNotSubscribed(ctx, "granite-3b")
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("ensureModelNotSubscribed error = %v, want FailedPrecondition for a ref in the configured namespace", err)
	}
	if err := server.ensureModelNotSubscribed(ctx, "llama-3"); err != nil {
		t.Fatalf("ensureModelNotSubscribed for an unreferenced model = %v, want nil", err)
	}
}
