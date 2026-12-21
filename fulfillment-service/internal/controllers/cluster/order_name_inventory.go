package cluster

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// orderNameInventory gates this controller's first allocation. Older
// controllers that do not reserve names must be stopped before this scan.
type orderNameInventory struct {
	hubs       privatev1.HubsClient
	hubCache   controllers.HubCache
	record     func(context.Context, string, string) error
	checkpoint func(context.Context, bool) (bool, error)

	mu       sync.Mutex
	complete bool
}

type observedOrderIdentity struct {
	clusterID string
	uid       types.UID
}

func (i *orderNameInventory) ensure(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.complete {
		return nil
	}
	complete, err := i.checkpoint(ctx, false)
	if err != nil {
		return fmt.Errorf("read ClusterOrder name inventory checkpoint: %w", err)
	}
	if complete {
		i.complete = true
		return nil
	}

	hubs, err := controllers.ListAllHubs(ctx, i.hubs)
	if err != nil {
		return fmt.Errorf("list hubs for ClusterOrder name inventory: %w", err)
	}
	orders := make(map[string]observedOrderIdentity)
	seenHubs := make(map[string]bool)
	for _, hub := range hubs {
		if hub.GetId() == "" || seenHubs[hub.GetId()] {
			return fmt.Errorf("hub catalog has an empty or duplicate hub ID")
		}
		seenHubs[hub.GetId()] = true
		entry, err := i.hubCache.Get(ctx, hub.GetId())
		if err != nil {
			return fmt.Errorf("get hub %q for ClusterOrder name inventory: %w", hub.GetId(), err)
		}
		if err := collectOrderNames(ctx, entry, orders); err != nil {
			return fmt.Errorf("inventory ClusterOrder names on hub %q: %w", hub.GetId(), err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(orders)) {
		if err := i.record(ctx, orders[name].clusterID, name); err != nil {
			return fmt.Errorf("register inventoried ClusterOrder %q: %w", name, err)
		}
	}
	complete, err = i.checkpoint(ctx, true)
	if err != nil {
		return fmt.Errorf("persist ClusterOrder name inventory checkpoint: %w", err)
	}
	if !complete {
		return fmt.Errorf("ClusterOrder name inventory completion was not persisted")
	}
	i.complete = true
	return nil
}

func collectOrderNames(ctx context.Context, hub *controllers.HubEntry, orders map[string]observedOrderIdentity) error {
	if hub == nil || hub.Namespace == "" {
		return fmt.Errorf("hub has no ClusterOrder namespace")
	}
	next := ""
	for {
		var page osacv1alpha1.ClusterOrderList
		if err := hub.Client.List(ctx, &page, clnt.InNamespace(hub.Namespace), clnt.Limit(250), clnt.Continue(next)); err != nil {
			return err
		}
		for _, order := range page.Items {
			identity := observedOrderIdentity{clusterID: order.Labels[labels.ClusterOrderUuid], uid: order.UID}
			if identity.clusterID == "" || identity.uid == "" {
				return fmt.Errorf("ClusterOrder %q is missing its owning Cluster ID or UID", order.Name)
			}
			if previous, exists := orders[order.Name]; exists && previous != identity {
				return fmt.Errorf("ClusterOrder name %q is used by more than one order", order.Name)
			}
			orders[order.Name] = identity
		}
		if page.Continue == "" {
			return nil
		}
		if page.Continue == next {
			return fmt.Errorf("ClusterOrder listing did not advance")
		}
		next = page.Continue
	}
}
