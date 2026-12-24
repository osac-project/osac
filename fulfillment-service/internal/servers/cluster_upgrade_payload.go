/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"regexp"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/gvks"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	clusterOrderNameLabel = "osac.openshift.io/cluster-order"
	clusterNodeSetLabel   = "osac.openshift.io/node-set"
)

// A mutable tag can resolve to a different payload while all version strings
// and generation checks continue to match.
var pinnedClusterRelease = regexp.MustCompile(`^[^@]+(@sha256:[0-9a-f]{64})$`)

// clusterPayloadAtTarget reads the Hub directly because Fulfillment's stored
// observed versions are display versions and can retain the last known value.
// An unavailable or ambiguous observation cannot confirm a no-op.
func (s *PrivateClustersServer) clusterPayloadAtTarget(ctx context.Context, current *privatev1.Cluster,
	target *privatev1.ClusterVersion, participants []string) (controlPlaneCurrent, allCurrent bool) {
	image, version := target.GetSpec().GetImage(), target.GetSpec().GetVersion()
	digest := pinnedClusterRelease.FindStringSubmatch(image)
	if s.hubClientProvider == nil || current.GetStatus().GetHub() == "" || len(digest) == 0 {
		return false, false
	}

	// Resolve credentials inside a savepoint so a failed optional lookup
	// does not roll back an otherwise admissible upgrade.
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, false
	}
	deadline := time.Now().Add(2 * time.Second)
	var hub *HubClientInfo
	err = tx.Savepoint(ctx, func(spCtx context.Context) error {
		probeCtx, cancel := context.WithDeadline(spCtx, deadline)
		defer cancel()
		var err error
		hub, err = s.hubClientProvider.GetClient(probeCtx, current.GetStatus().GetHub())
		return err
	})
	if err != nil {
		return false, false
	}

	// The caller holds the cluster row lock. Bound the live hub reads.
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	orders := &osacv1alpha1.ClusterOrderList{}
	if err := hub.Client.List(ctx, orders, clnt.InNamespace(hub.Namespace),
		clnt.MatchingLabels{labels.ClusterOrderUuid: current.GetId()}); err != nil || len(orders.Items) != 1 {
		return false, false
	}
	order := &orders.Items[0]
	namespace, name := order.GetClusterReferenceNamespace(), order.GetClusterReferenceHostedClusterName()
	if namespace == "" || name == "" || !order.DeletionTimestamp.IsZero() {
		return false, false
	}

	hostedCluster := &unstructured.Unstructured{}
	hostedCluster.SetGroupVersionKind(gvks.HostedCluster)
	if err := hub.Client.Get(ctx, clnt.ObjectKey{Namespace: namespace, Name: name}, hostedCluster); err != nil ||
		hostedCluster.GetLabels()[clusterOrderNameLabel] != order.Name {
		return false, false
	}
	if !hostedClusterAtTarget(ctx, hub.Client, hostedCluster, image, version, digest[1]) {
		return false, false
	}
	return true, participatingNodePoolsAtTarget(ctx, hub.Client, current, hostedCluster, order.Name,
		image, version, participants)
}

func hostedClusterAtTarget(ctx context.Context, client clnt.Reader, hostedCluster *unstructured.Unstructured,
	image, version, digest string) bool {
	// Keep the HostedCluster's actual release reference unchanged when the
	// upgrade only needs to release workers.
	if nestedReleaseString(hostedCluster.Object, "spec", "release", "image") != image ||
		!hasCurrentReleaseConditions(hostedCluster, map[string]string{
			"Available": "True", "Degraded": "False",
			"ClusterVersionSucceeding": "True", "ClusterVersionProgressing": "False",
		}) {
		return false
	}
	controlPlane := &unstructured.Unstructured{}
	controlPlane.SetGroupVersionKind(gvks.HostedCluster.GroupVersion().WithKind("HostedControlPlane"))
	key := clnt.ObjectKey{
		Namespace: hostedCluster.GetNamespace() + "-" + hostedCluster.GetName(),
		Name:      hostedCluster.GetName(),
	}
	if err := client.Get(ctx, key, controlPlane); err != nil || !controlPlane.GetDeletionTimestamp().IsZero() ||
		controlPlane.GetGeneration() <= 0 || nestedReleaseString(controlPlane.Object, "spec", "releaseImage") != image {
		return false
	}
	// Guest history tracks the guest ClusterVersion generation. The HostedCluster
	// conditions above are current for the HostedCluster instead.
	generation, _, _ := unstructured.NestedInt64(controlPlane.Object, "status", "controlPlaneVersion", "observedGeneration")
	guestGeneration, _, _ := unstructured.NestedInt64(controlPlane.Object, "status", "versionStatus", "observedGeneration")
	return generation == controlPlane.GetGeneration() && guestGeneration > 0 &&
		completedReleaseHistory(controlPlane, "controlPlaneVersion", version, digest) &&
		completedReleaseHistory(controlPlane, "versionStatus", version, digest)
}

func completedReleaseHistory(cluster *unstructured.Unstructured, field, version, digest string) bool {
	history, _, _ := unstructured.NestedSlice(cluster.Object, "status", field, "history")
	if len(history) == 0 {
		return false
	}
	latest, ok := history[0].(map[string]any)
	return ok && nestedReleaseString(latest, "state") == "Completed" &&
		nestedReleaseString(latest, "version") == version &&
		nestedReleaseString(cluster.Object, "status", field, "desired", "version") == version &&
		imageHasReleaseDigest(nestedReleaseString(latest, "image"), digest) &&
		imageHasReleaseDigest(nestedReleaseString(cluster.Object, "status", field, "desired", "image"), digest)
}

func imageHasReleaseDigest(image, digest string) bool {
	match := pinnedClusterRelease.FindStringSubmatch(image)
	return len(match) != 0 && match[1] == digest
}

func participatingNodePoolsAtTarget(ctx context.Context, client clnt.Reader, current *privatev1.Cluster,
	hostedCluster *unstructured.Unstructured, orderName, image, version string, participants []string) bool {
	if len(participants) == 0 {
		return true
	}
	pools := &unstructured.UnstructuredList{}
	pools.SetGroupVersionKind(gvks.HostedCluster.GroupVersion().WithKind("NodePoolList"))
	if err := client.List(ctx, pools, clnt.InNamespace(hostedCluster.GetNamespace()),
		clnt.MatchingLabels{clusterOrderNameLabel: orderName}); err != nil {
		return false
	}
	seen := make(map[string]bool, len(participants))
	for _, name := range participants {
		seen[name] = false
	}
	matched := 0
	for i := range pools.Items {
		pool := &pools.Items[i]
		name := pool.GetLabels()[clusterNodeSetLabel]
		duplicate, participating := seen[name]
		if !participating || nestedReleaseString(pool.Object, "spec", "clusterName") != hostedCluster.GetName() {
			continue
		}
		size, sizeObserved, err := unstructured.NestedInt64(pool.Object, "status", "replicas")
		if duplicate || err != nil || !sizeObserved || size != int64(current.GetSpec().GetNodeSets()[name].GetSize()) ||
			!nodePoolAtTarget(pool, image, version) {
			return false
		}
		seen[name] = true
		matched++
	}
	return matched == len(participants)
}

func nodePoolAtTarget(pool *unstructured.Unstructured, image, version string) bool {
	// HyperShift reports the applied version rather than an image in NodePool
	// status. Bind completion to the generation of the pinned release spec.
	return nestedReleaseString(pool.Object, "spec", "release", "image") == image &&
		nestedReleaseString(pool.Object, "status", "version") == version &&
		hasCurrentReleaseConditions(pool, map[string]string{
			"UpdatingVersion": "False", "UpdatingConfig": "False", "AllMachinesReady": "True",
			"Ready": "True", "ValidReleaseImage": "True",
		})
}

func hasCurrentReleaseConditions(object *unstructured.Unstructured, expected map[string]string) bool {
	generation := object.GetGeneration()
	if generation <= 0 || !object.GetDeletionTimestamp().IsZero() {
		return false
	}
	conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
	conditionsByType := make(map[string]map[string]any, len(conditions))
	for _, value := range conditions {
		condition, ok := value.(map[string]any)
		if !ok {
			return false
		}
		kind := nestedReleaseString(condition, "type")
		if _, duplicate := conditionsByType[kind]; duplicate {
			return false
		}
		conditionsByType[kind] = condition
	}
	for kind, status := range expected {
		condition := conditionsByType[kind]
		observed, _, _ := unstructured.NestedInt64(condition, "observedGeneration")
		if observed != generation || nestedReleaseString(condition, "status") != status {
			return false
		}
		// A failed in-place update can also report UpdatingConfig=False.
		if (kind == "UpdatingConfig" || kind == "UpdatingVersion") &&
			nestedReleaseString(condition, "reason") != "AsExpected" {
			return false
		}
	}
	return true
}

func nestedReleaseString(object map[string]any, fields ...string) string {
	value, _, _ := unstructured.NestedString(object, fields...)
	return value
}
