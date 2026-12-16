package cluster

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestReserveOrderNameWaitsForAllHubs(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	hubs := controllers.NewMockHubsClient(ctrl)
	hubCache := controllers.NewMockHubCache(ctrl)
	clusters := NewMockClustersClient(ctrl)
	catalog := privatev1.HubsListResponse_builder{Size: 2, Total: 2, Items: []*privatev1.Hub{
		privatev1.Hub_builder{Id: "hub-a"}.Build(),
		privatev1.Hub_builder{Id: "hub-b"}.Build(),
	}}.Build()
	hubA := orderInventoryHub(t, "order-bcdfg", "cluster-a")
	hubB := orderInventoryHub(t, "order-bcdfh", "cluster-b")
	unavailable := errors.New("hub unavailable")
	gomock.InOrder(
		hubs.EXPECT().List(ctx, gomock.Any()).Return(catalog, nil),
		hubCache.EXPECT().Get(ctx, "hub-a").Return(hubA, nil),
		hubCache.EXPECT().Get(ctx, "hub-b").Return(nil, unavailable),
		hubs.EXPECT().List(ctx, gomock.Any()).Return(catalog, nil),
		hubCache.EXPECT().Get(ctx, "hub-a").Return(hubA, nil),
		hubCache.EXPECT().Get(ctx, "hub-b").Return(hubB, nil),
	)

	var registered []string
	complete := false
	checkpoint := func(_ context.Context, markComplete bool) (bool, error) {
		if markComplete {
			if len(registered) != 2 {
				t.Fatalf("completion marked before all names were recorded: %v", registered)
			}
			complete = true
		}
		return complete, nil
	}
	reconciler := &function{clustersClient: clusters, orderNameInventory: &orderNameInventory{
		hubs: hubs, hubCache: hubCache,
		checkpoint: checkpoint,
		record: func(_ context.Context, id, name string) error {
			registered = append(registered, id+"/"+name)
			return nil
		},
	}}
	if _, err := reconciler.reserveOrderName(ctx, "new-cluster"); !errors.Is(err, unavailable) {
		t.Fatalf("expected allocation to wait for the missing hub, got %v", err)
	}
	if len(registered) != 0 {
		t.Fatalf("registered names from a partial inventory: %v", registered)
	}
	if complete {
		t.Fatal("partial inventory was marked complete")
	}

	clusters.EXPECT().ReserveOrderName(ctx, gomock.Any()).
		DoAndReturn(func(_ context.Context, req *privatev1.ClustersReserveOrderNameRequest, _ ...grpc.CallOption) (*privatev1.ClustersReserveOrderNameResponse, error) {
			if req.GetClusterId() != "new-cluster" || !slices.Equal(registered, []string{"cluster-a/order-bcdfg", "cluster-b/order-bcdfh"}) {
				t.Fatalf("unexpected allocation request or inventory: %v, %v", req, registered)
			}
			return privatev1.ClustersReserveOrderNameResponse_builder{Name: "order-bcdfj"}.Build(), nil
		}).Times(3)
	for range 2 {
		if result, err := reconciler.reserveOrderName(ctx, "new-cluster"); err != nil || result.GetName() != "order-bcdfj" {
			t.Fatalf("allocation after the inventory = %v, %v", result, err)
		}
	}
	// A new process reads the durable checkpoint without contacting any hub.
	reconciler.orderNameInventory = &orderNameInventory{hubs: hubs, hubCache: hubCache, checkpoint: checkpoint}
	if _, err := reconciler.reserveOrderName(ctx, "new-cluster"); err != nil {
		t.Fatalf("allocation after restarting with a completed inventory: %v", err)
	}
}

func TestOrderNameInventoryRejectsDuplicateNames(t *testing.T) {
	ctx := context.Background()
	orders := make(map[string]observedOrderIdentity)
	if err := collectOrderNames(ctx, orderInventoryHub(t, "order-bcdfg", "cluster-a"), orders); err != nil {
		t.Fatal(err)
	}
	if err := collectOrderNames(ctx, orderInventoryHub(t, "order-bcdfg", "cluster-b"), orders); err == nil {
		t.Fatal("expected duplicate name on another hub to fail inventory")
	}
}

func orderInventoryHub(t *testing.T, name, clusterID string) *controllers.HubEntry {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := osacv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	order := &osacv1alpha1.ClusterOrder{ObjectMeta: metav1.ObjectMeta{
		Namespace: "orders", Name: name, UID: types.UID(clusterID), Labels: map[string]string{labels.ClusterOrderUuid: clusterID},
	}}
	return &controllers.HubEntry{Namespace: order.Namespace, Client: fake.NewClientBuilder().
		WithScheme(scheme).WithObjects(order).Build()}
}
