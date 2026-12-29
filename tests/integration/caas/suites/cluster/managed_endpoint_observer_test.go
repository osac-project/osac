// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"fmt"
	"sync"
	"time"

	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

// managedEndpointReadyObserver retains the first published Ready order, even if
// a later reconciliation changes its status before the test reads it.
type managedEndpointReadyObserver struct {
	mu         sync.Mutex
	firstReady *osacv1.ClusterOrder
	err        error
	cancel     context.CancelFunc
	done       chan struct{}
}

// observeManagedEndpointReady starts a list/watch at the original order's
// resource version before any endpoint work can finish.
func observeManagedEndpointReady(
	ctx context.Context, environment *harness.Environment, clusterID string,
) (*managedEndpointReadyObserver, error) {
	startup, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()

	selector := client.MatchingLabels{"osac.openshift.io/clusterorder-uuid": clusterID}
	orders := &osacv1.ClusterOrderList{}
	if err := environment.WatchClient.List(startup, orders,
		client.InNamespace(environment.Namespace), selector); err != nil {
		return nil, fmt.Errorf("list managed endpoint orders before watching: %w", err)
	}

	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	observer := &managedEndpointReadyObserver{cancel: cancel, done: make(chan struct{})}

	for i := range orders.Items {
		observer.capture(&orders.Items[i])
	}

	go func() {
		defer close(observer.done)

		observer.run(lifetime, environment, selector, orders.ResourceVersion)
	}()

	return observer, nil
}

// run follows every version of the original order until its first Ready state.
// Reopening a closed watch from its last resource version preserves ordering.
func (observer *managedEndpointReadyObserver) run(
	ctx context.Context,
	environment *harness.Environment,
	selector client.MatchingLabels,
	resourceVersion string,
) {
	for ctx.Err() == nil {
		if order, _ := observer.snapshot(); order != nil {
			return
		}

		stream, err := environment.WatchClient.Watch(ctx, &osacv1.ClusterOrderList{},
			client.InNamespace(environment.Namespace), selector,
			&client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: resourceVersion}})
		if err != nil {
			if ctx.Err() == nil {
				observer.fail(fmt.Errorf("watch managed endpoint order: %w", err))
			}

			return
		}

		var finished bool

		resourceVersion, finished, err = observer.consume(ctx, stream, resourceVersion)
		stream.Stop()

		if err != nil {
			observer.fail(err)
			return
		}

		if finished {
			return
		}
	}
}

// consume retains the next resource version and the first Ready event from one
// watch stream. A normal server close resumes from that version.
func (observer *managedEndpointReadyObserver) consume(
	ctx context.Context, stream watch.Interface, resourceVersion string,
) (string, bool, error) {
	for {
		select {
		case <-ctx.Done():
			return resourceVersion, true, nil
		case event, ok := <-stream.ResultChan():
			if !ok {
				return resourceVersion, false, nil
			}

			nextVersion, ready, err := observer.handleEvent(event, resourceVersion)
			resourceVersion = nextVersion
			if err != nil {
				return resourceVersion, true, err
			}

			if ready {
				return resourceVersion, true, nil
			}
		}
	}
}

// handleEvent validates a watch event and records the first Ready version.
func (observer *managedEndpointReadyObserver) handleEvent(
	event watch.Event, resourceVersion string,
) (string, bool, error) {
	switch event.Type {
	case watch.Error:
		return resourceVersion, false, fmt.Errorf("watch managed endpoint order: %w", apierrors.FromObject(event.Object))
	case watch.Bookmark:
		bookmark, err := meta.Accessor(event.Object)
		if err != nil {
			return resourceVersion, false, fmt.Errorf("read managed endpoint watch bookmark: %w", err)
		}

		return bookmark.GetResourceVersion(), false, nil
	case watch.Added, watch.Modified, watch.Deleted:
		order, ok := event.Object.(*osacv1.ClusterOrder)
		if !ok {
			return resourceVersion, false, fmt.Errorf("watch managed endpoint order returned %T", event.Object)
		}

		if event.Type == watch.Deleted {
			return order.ResourceVersion, false, nil
		}

		return order.ResourceVersion, observer.capture(order), nil
	default:
		return resourceVersion, false, fmt.Errorf("unexpected managed endpoint watch event %q", event.Type)
	}
}

// capture retains the first version that reports EndpointsReady=True.
func (observer *managedEndpointReadyObserver) capture(order *osacv1.ClusterOrder) bool {
	if !meta.IsStatusConditionTrue(order.Status.Conditions,
		string(osacv1.ClusterOrderConditionEndpointsReady)) {
		return false
	}

	observer.mu.Lock()
	defer observer.mu.Unlock()

	if observer.firstReady == nil {
		observer.firstReady = order.DeepCopy()
	}

	return true
}

// fail retains a watch error so the test cannot treat an observation gap as a pass.
func (observer *managedEndpointReadyObserver) fail(err error) {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	observer.err = err
}

// snapshot returns an independent copy of the first Ready transition and any
// observation error.
func (observer *managedEndpointReadyObserver) snapshot() (*osacv1.ClusterOrder, error) {
	observer.mu.Lock()
	defer observer.mu.Unlock()

	if observer.firstReady == nil {
		return nil, observer.err
	}

	return observer.firstReady.DeepCopy(), observer.err
}

// Close stops the watch before the case's cleanup removes its order.
func (observer *managedEndpointReadyObserver) Close() {
	observer.cancel()
	<-observer.done
}
