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
	"time"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/hypershift"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const clusterUpgradeProbeTimeout = 2 * time.Second

// Each probe retains its request's database connection. Leave connections
// available for unrelated requests when the Hub is slow.
var clusterUpgradeProbeSlots = make(chan struct{}, 2)

// ClusterUpgradeHubClient obtains a read-only client for a release observation.
type ClusterUpgradeHubClient func(context.Context, string) (*HubClientInfo, error)

// NewClusterUpgradeHubClient fixes resource mappings so every Hub request is
// bound by the probe context. It uses the authorized credentials for each read.
func NewClusterUpgradeHubClient(scheme *runtime.Scheme, lookup HubLookup) ClusterUpgradeHubClient {
	hyperGroup := hypershiftv1beta1.SchemeGroupVersion
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{osacv1alpha1.GroupVersion, hyperGroup})
	mapper.Add(osacv1alpha1.GroupVersion.WithKind("ClusterOrder"), meta.RESTScopeNamespace)
	for _, kind := range []string{"HostedCluster", "HostedControlPlane", "NodePool"} {
		mapper.Add(hyperGroup.WithKind(kind), meta.RESTScopeNamespace)
	}
	return func(ctx context.Context, id string) (*HubClientInfo, error) {
		kubeconfig, namespace, err := lookup.GetKubeconfig(ctx, id)
		if err != nil {
			return nil, err
		}
		config, err := controllers.ParseHubRESTConfig(kubeconfig)
		if err != nil {
			return nil, err
		}
		client, err := clnt.New(config, clnt.Options{Scheme: scheme, Mapper: mapper})
		if err != nil {
			return nil, err
		}
		return &HubClientInfo{Client: client, Namespace: namespace}, nil
	}
}

type clusterUpgradeObservation struct {
	revision int32
	hubID    string
	deadline time.Time
	nodeSets map[string]bool
	busy     bool
}

// payloadAtTarget applies the live observation only to the row revision it read
// before locking. Participants come from the completed candidate, once the full
// update mask has been applied.
func (o *clusterUpgradeObservation) payloadAtTarget(current *privatev1.Cluster, participants []string) (bool, bool) {
	if o == nil || current.GetMetadata().GetVersion() != o.revision ||
		current.GetStatus().GetHub() != o.hubID || !time.Now().Before(o.deadline) {
		return false, false
	}
	for _, name := range participants {
		if !o.nodeSets[name] {
			return true, false
		}
	}
	return true, true
}

// observeClusterUpgrade reads live release state before taking the tenant and
// cluster write locks. Unavailable or ambiguous evidence leaves the normal
// admission and attempt path available.
func (s *PrivateClustersServer) observeClusterUpgrade(ctx context.Context, request *privatev1.ClustersUpdateRequest,
	target *privatev1.ClusterVersion) *clusterUpgradeObservation {
	image := target.GetSpec().GetImage()
	if s.clusterUpgradeHubClient == nil || hypershift.ReleaseDigest(image) == "" ||
		!updateIncludesField(request.GetUpdateMask(), "spec.version") {
		return nil
	}
	select {
	case clusterUpgradeProbeSlots <- struct{}{}:
		defer func() { <-clusterUpgradeProbeSlots }()
	default:
		return &clusterUpgradeObservation{busy: true}
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(clusterUpgradeProbeTimeout)
	var current *privatev1.Cluster
	var hub *HubClientInfo
	// DAO errors in the optional lookup belong to this savepoint. Rollback uses
	// the outer context so the ordinary update can proceed after a probe timeout.
	if err := tx.Savepoint(ctx, func(spCtx context.Context) error {
		probeCtx, cancel := context.WithDeadline(spCtx, deadline)
		defer cancel()
		response, err := s.generic.dao.Get().SetId(request.GetObject().GetId()).
			Do(auth.ContextForMutationTarget(probeCtx))
		if err != nil {
			return err
		}
		current = response.GetObject()
		if current.GetStatus().GetHub() == "" || current.GetSpec().GetVersion().GetId() == target.GetId() ||
			!clusterUpgradeAdmissible(current.GetStatus()) {
			return nil
		}
		hub, err = s.clusterUpgradeHubClient(probeCtx, current.GetStatus().GetHub())
		return err
	}); err != nil || hub == nil {
		return nil
	}
	probeCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return probeClusterRelease(probeCtx, hub, current, target, deadline)
}

func probeClusterRelease(ctx context.Context, hub *HubClientInfo, cluster *privatev1.Cluster,
	target *privatev1.ClusterVersion, deadline time.Time) *clusterUpgradeObservation {
	if hub.Namespace == "" {
		return nil
	}
	orders := &osacv1alpha1.ClusterOrderList{}
	if err := hub.Client.List(ctx, orders, clnt.InNamespace(hub.Namespace),
		clnt.MatchingLabels{labels.ClusterOrderUuid: cluster.GetId()}); err != nil || len(orders.Items) != 1 {
		return nil
	}
	order := &orders.Items[0]
	namespace, name := order.GetClusterReferenceNamespace(), order.GetClusterReferenceHostedClusterName()
	if namespace == "" || name == "" || !order.DeletionTimestamp.IsZero() {
		return nil
	}
	hc := &hypershiftv1beta1.HostedCluster{}
	if err := hub.Client.Get(ctx, clnt.ObjectKey{Namespace: namespace, Name: name}, hc); err != nil ||
		hc.Labels[hypershift.ClusterOrderNameLabel] != order.Name {
		return nil
	}
	image, version := target.GetSpec().GetImage(), target.GetSpec().GetVersion()
	if hc.Spec.Release.Image != image {
		return nil
	}
	hcp := &hypershiftv1beta1.HostedControlPlane{}
	if err := hub.Client.Get(ctx, clnt.ObjectKey{Namespace: hypershift.ControlPlaneNamespace(hc), Name: name}, hcp); err != nil ||
		!hypershift.ControlPlaneAtRelease(hc, hcp, image, version) {
		return nil
	}
	observation := &clusterUpgradeObservation{
		revision: cluster.GetMetadata().GetVersion(),
		hubID:    cluster.GetStatus().GetHub(),
		deadline: deadline,
		nodeSets: make(map[string]bool),
	}
	pools := &hypershiftv1beta1.NodePoolList{}
	if err := hub.Client.List(ctx, pools, clnt.InNamespace(namespace),
		clnt.MatchingLabels{hypershift.ClusterOrderNameLabel: order.Name}); err != nil {
		return observation
	}
	appliedReleases := make(map[string]*osacv1alpha1.NodePoolReleaseObservation, len(order.Status.NodeRequests))
	for _, request := range order.Status.NodeRequests {
		if _, exists := appliedReleases[request.NodeSet]; exists {
			appliedReleases[request.NodeSet] = nil
		} else {
			appliedReleases[request.NodeSet] = request.AppliedRelease
		}
	}
	for name, pool := range hypershift.NodePoolsByNodeSet(hc, order.Name, pools.Items) {
		nodeSet := cluster.GetSpec().GetNodeSets()[name]
		if pool != nil && nodeSet != nil && pool.Status.Replicas == nodeSet.GetSize() &&
			hypershift.NodePoolAtRelease(pool, image, version, appliedReleases[name].DigestFor(pool)) {
			observation.nodeSets[name] = true
		}
	}
	return observation
}
