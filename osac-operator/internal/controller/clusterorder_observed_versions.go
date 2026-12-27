/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/hypershift"
	ckv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	completedNodePoolConfigAnnotation = "hypershift.openshift.io/nodePoolCurrentConfigVersion"
	ignitionNodePoolAnnotation        = "hypershift.openshift.io/nodePool"
	ignitionConfigAnnotation          = "hypershift.openshift.io/ignition-config"
	capiClusterNameLabel              = "cluster.x-k8s.io/cluster-name"
	machineConfigCurrent              = "machineconfiguration.openshift.io/currentConfig"
	machineConfigDesired              = "machineconfiguration.openshift.io/desiredConfig"
	machineConfigState                = "machineconfiguration.openshift.io/state"
	machineConfigDesiredDrain         = "machineconfiguration.openshift.io/desiredDrain"
	machineConfigAppliedDrain         = "machineconfiguration.openshift.io/lastAppliedDrain"
	appliedReleaseObservationTimeout  = 3 * time.Second
)

// recordAppliedNodePoolReleases refreshes the digest for each owned pool.
// Fulfillment verifies the pool revision live before trusting this status.
func (r *ClusterOrderReconciler) recordAppliedNodePoolReleases(ctx context.Context, order *ckv1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster, hcp *hypershiftv1beta1.HostedControlPlane, pools []hypershiftv1beta1.NodePool) {
	owned := hypershift.OwnsControlPlane(hc, hcp) && hc.Labels[hypershift.ClusterOrderNameLabel] == order.Name
	selected := hypershift.NodePoolsByNodeSet(hc, order.Name, pools)
	ctx, cancel := context.WithTimeout(ctx, appliedReleaseObservationTimeout)
	defer cancel()
	var machinesByPool map[string][]*unstructured.Unstructured
	var guestNodes map[string]*corev1.Node
	for i := range order.Status.NodeRequests {
		status := &order.Status.NodeRequests[i]
		status.AppliedRelease = nil
		pool := selected[status.NodeSet]
		if !owned || hc.Spec.InfraID == "" || pool == nil || !canObserveAppliedNodePoolRelease(pool) {
			continue
		}
		if machinesByPool == nil {
			machinesByPool = r.listNodePoolMachines(ctx, hcp.Namespace, hc.Spec.InfraID)
		}
		machines := machinesByPool[client.ObjectKeyFromObject(pool).String()]
		if len(machines) != int(pool.Status.Replicas) {
			continue
		}
		if guestNodes == nil {
			guestNodes = r.listGuestNodesForAppliedRelease(ctx, hc)
		}
		if len(guestNodes) != 0 {
			status.AppliedRelease = r.observeAppliedNodePoolRelease(ctx, hcp.Namespace, pool, machines, guestNodes)
		}
	}
}

func canObserveAppliedNodePoolRelease(pool *hypershiftv1beta1.NodePool) bool {
	if pool.Annotations[completedNodePoolConfigAnnotation] == "" ||
		pool.UID == "" || pool.ResourceVersion == "" || pool.Status.Replicas <= 0 ||
		hypershift.ReleaseDigest(pool.Spec.Release.Image) == "" || !hypershift.NodePoolReleaseReady(pool) {
		return false
	}
	switch pool.Spec.Platform.Type {
	case hypershiftv1beta1.AgentPlatform, hypershiftv1beta1.KubevirtPlatform:
		return true
	default:
		return false
	}
}

func (r *ClusterOrderReconciler) listNodePoolMachines(ctx context.Context, namespace, clusterName string) map[string][]*unstructured.Unstructured {
	byPool := make(map[string][]*unstructured.Unstructured)
	machines := &unstructured.UnstructuredList{}
	machines.SetGroupVersionKind(schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineList"})
	if err := r.apiReader.List(ctx, machines, client.InNamespace(namespace),
		client.MatchingLabels{capiClusterNameLabel: clusterName}); err != nil {
		return byPool
	}
	for i := range machines.Items {
		machine := &machines.Items[i]
		if owner := machine.GetAnnotations()[ignitionNodePoolAnnotation]; owner != "" {
			byPool[owner] = append(byPool[owner], machine)
		}
	}
	return byPool
}

func (r *ClusterOrderReconciler) listGuestNodesForAppliedRelease(ctx context.Context,
	hc *hypershiftv1beta1.HostedCluster) map[string]*corev1.Node {
	byName := make(map[string]*corev1.Node)
	guest, err := r.guestClusterServiceNetworkClient(ctx, hc)
	if err != nil || guest == nil {
		return byName
	}
	nodes, err := guest.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return byName
	}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		byName[node.Name] = node
	}
	return byName
}

// HyperShift records the completed CAPI configuration on the pool. A token at
// that hash is evidence only if the current workers bootstrapped from it and
// their guest nodes still report that configuration.
func (r *ClusterOrderReconciler) observeAppliedNodePoolRelease(ctx context.Context, namespace string,
	pool *hypershiftv1beta1.NodePool, machines []*unstructured.Unstructured,
	guestNodes map[string]*corev1.Node) *ckv1alpha1.NodePoolReleaseObservation {
	config := pool.Annotations[completedNodePoolConfigAnnotation]
	configSuffix := pool.Name + "-" + config
	secret := &corev1.Secret{}
	if err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "token-" + configSuffix}, secret); err != nil {
		return nil
	}
	if secret.Annotations[ignitionConfigAnnotation] != "true" ||
		secret.Annotations[ignitionNodePoolAnnotation] != client.ObjectKeyFromObject(pool).String() ||
		secret.Annotations[hypershiftv1beta1.IgnitionServerTokenExpirationTimestampAnnotation] != "" ||
		!secret.DeletionTimestamp.IsZero() || secret.CreationTimestamp.IsZero() ||
		secret.CreationTimestamp.Before(&pool.CreationTimestamp) ||
		string(secret.Data["release-version"]) != pool.Status.Version {
		return nil
	}
	digest := hypershift.ReleaseDigest(string(secret.Data["release"]))
	if digest == "" {
		return nil
	}
	log := ctrllog.FromContext(ctx)
	seen := make(map[string]bool, len(machines))
	for _, machine := range machines {
		// Accessor errors can include the raw value. Report only the Machine and field.
		bootstrap, _, err := unstructured.NestedString(machine.Object, "spec", "bootstrap", "dataSecretName")
		if err != nil {
			log.Info("Skipping worker release observation for malformed Machine field",
				"machine", client.ObjectKeyFromObject(machine), "field", "spec.bootstrap.dataSecretName")
			return nil
		}
		nodeName, _, err := unstructured.NestedString(machine.Object, "status", "nodeRef", "name")
		if err != nil {
			log.Info("Skipping worker release observation for malformed Machine field",
				"machine", client.ObjectKeyFromObject(machine), "field", "status.nodeRef.name")
			return nil
		}
		providerID, _, err := unstructured.NestedString(machine.Object, "spec", "providerID")
		if err != nil {
			log.Info("Skipping worker release observation for malformed Machine field",
				"machine", client.ObjectKeyFromObject(machine), "field", "spec.providerID")
			return nil
		}
		created := machine.GetCreationTimestamp()
		// HyperShift can recreate a token at the same hash. A token created
		// after any Machine cannot prove what that Machine bootstrapped with.
		if machine.GetDeletionTimestamp() != nil || bootstrap != "user-data-"+configSuffix ||
			seen[nodeName] || !secret.CreationTimestamp.Before(&created) ||
			!guestNodeAtBootstrapConfig(guestNodes[nodeName], providerID, &created, config, pool.Spec.Management.UpgradeType) {
			return nil
		}
		seen[nodeName] = true
	}
	return &ckv1alpha1.NodePoolReleaseObservation{
		NodePoolUID: string(pool.UID), ResourceVersion: pool.ResourceVersion, Digest: digest,
	}
}

func guestNodeAtBootstrapConfig(node *corev1.Node, providerID string, machineCreated *metav1.Time, config string,
	upgradeType hypershiftv1beta1.UpgradeType) bool {
	if node == nil || providerID == "" || node.Spec.ProviderID != providerID ||
		!node.DeletionTimestamp.IsZero() || node.CreationTimestamp.Before(machineCreated) {
		return false
	}
	annotations := node.Annotations
	if annotations[machineConfigDesiredDrain] != annotations[machineConfigAppliedDrain] {
		return false
	}
	// In-place workers need a current MCD report. A canceled rollout or a
	// re-registered guest node can otherwise look like its initial bootstrap.
	current, desired, state := annotations[machineConfigCurrent], annotations[machineConfigDesired], annotations[machineConfigState]
	if upgradeType != hypershiftv1beta1.UpgradeTypeReplace || current != "" || desired != "" || state != "" {
		if current != config || desired != config || state != "Done" {
			return false
		}
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// recordObservedClusterVersions stores live versions on ClusterOrder status.
// Missing or ambiguous observations leave the last known values unchanged.
// A selected NodePool's reported version is independent of its replica count.
func recordObservedClusterVersions(order *ckv1alpha1.ClusterOrder,
	hc *hypershiftv1beta1.HostedCluster, hcp *hypershiftv1beta1.HostedControlPlane,
	pools []hypershiftv1beta1.NodePool) {
	if hc == nil || hc.Labels[osacClusterOrderNameLabel] != order.Name {
		return
	}
	if version, current := hostedClusterVersionBaseline(hc, hcp); current {
		order.Status.ObservedVersion = version
	}

	requested := make(map[string]bool, len(order.Spec.NodeRequests))
	for _, request := range order.Spec.NodeRequests {
		requested[request.NodeSet] = true
	}
	statusByNodeSet := make(map[string]*ckv1alpha1.NodeRequestStatus, len(order.Status.NodeRequests))
	for i := range order.Status.NodeRequests {
		status := &order.Status.NodeRequests[i]
		if requested[status.NodeSet] {
			statusByNodeSet[status.NodeSet] = status
		}
	}
	for name, pool := range hypershift.NodePoolsByNodeSet(hc, order.Name, pools) {
		if status := statusByNodeSet[name]; status != nil && pool != nil && pool.Status.Version != "" {
			status.ObservedVersion = pool.Status.Version
		}
	}
}

// hostedClusterVersionBaseline reports the semver only when both newest version
// histories are completed, agree, and are current for their freshness domains.
// ControlPlaneVersion uses the HostedControlPlane generation. The guest Version
// ObservedGeneration belongs to the guest ClusterVersion, so it is not compared
// with the HostedCluster generation; callers require current HostedCluster
// conditions in addition to this completed, matching history.
func hostedClusterVersionBaseline(hc *hypershiftv1beta1.HostedCluster,
	hcp *hypershiftv1beta1.HostedControlPlane) (string, bool) {
	if hc == nil || hcp == nil || hc.Status.Version == nil ||
		hc.Status.ControlPlaneVersion.ObservedGeneration < hcp.Generation {
		return "", false
	}
	controlPlane := controlPlaneVersionAtState(
		&hc.Status.ControlPlaneVersion, configv1.CompletedUpdate)
	guest := versionAtState(hc.Status.Version, configv1.CompletedUpdate)
	if controlPlane == "" || controlPlane != guest {
		return "", false
	}
	return controlPlane, true
}

// syncClusterOrderObservedVersions copies the order's live observations to the
// existing output-only Cluster status fields. Empty fields preserve the
// ClusterVersion baseline or the previous live observation.
func syncClusterOrderObservedVersions(order *ckv1alpha1.ClusterOrder, remote *privatev1.Cluster) {
	if order.Status.ObservedVersion != "" {
		remote.GetStatus().SetObservedVersion(order.Status.ObservedVersion)
	}
	requested := make(map[string]bool, len(order.Spec.NodeRequests))
	for _, request := range order.Spec.NodeRequests {
		requested[request.NodeSet] = true
	}
	for _, request := range order.Status.NodeRequests {
		if request.ObservedVersion == "" ||
			!requested[request.NodeSet] ||
			remote.GetSpec().GetNodeSets()[request.NodeSet] == nil {
			continue
		}
		if status := remote.GetStatus().GetNodeSets()[request.NodeSet]; status != nil {
			status.SetObservedVersion(request.ObservedVersion)
		}
	}
}
