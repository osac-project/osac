/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package hypershift contains OSAC's shared interpretation of HyperShift state.
package hypershift

import (
	"regexp"

	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	ClusterOrderNameLabel = "osac.openshift.io/cluster-order"
	NodeSetLabel          = "osac.openshift.io/node-set"
)

// ControlPlaneNamespace returns the HyperShift namespace for the control plane.
func ControlPlaneNamespace(hc *hypershiftv1beta1.HostedCluster) string {
	return hc.Namespace + "-" + hc.Name
}

// OwnsControlPlane checks both the HyperShift namespace and ownership annotation.
func OwnsControlPlane(hc *hypershiftv1beta1.HostedCluster, hcp *hypershiftv1beta1.HostedControlPlane) bool {
	return hcp != nil && hcp.Namespace == ControlPlaneNamespace(hc) && hcp.Name == hc.Name &&
		hcp.Annotations["hypershift.openshift.io/cluster"] == hc.Namespace+"/"+hc.Name
}

// NodePoolsByNodeSet selects owned pools by logical node set. A nil entry
// denotes ambiguous membership.
func NodePoolsByNodeSet(hc *hypershiftv1beta1.HostedCluster, orderName string,
	pools []hypershiftv1beta1.NodePool) map[string]*hypershiftv1beta1.NodePool {
	selected := make(map[string]*hypershiftv1beta1.NodePool, len(pools))
	for i := range pools {
		pool := &pools[i]
		if pool.Namespace != hc.Namespace || pool.Labels[ClusterOrderNameLabel] != orderName ||
			pool.Spec.ClusterName != hc.Name {
			continue
		}
		name := pool.Labels[NodeSetLabel]
		if name == "" {
			continue
		}
		if _, seen := selected[name]; seen {
			selected[name] = nil
		} else {
			selected[name] = pool
		}
	}
	return selected
}

// NodePoolReadyAtVersion reports the current completion signals for a
// NodePool with a nonempty reported version.
func NodePoolReadyAtVersion(pool *hypershiftv1beta1.NodePool) bool {
	if pool.Status.Version == "" {
		return false
	}
	return currentNodePoolConditionStatus(pool, hypershiftv1beta1.NodePoolUpdatingVersionConditionType, corev1.ConditionFalse) &&
		currentNodePoolConditionStatus(pool, hypershiftv1beta1.NodePoolAllMachinesReadyConditionType, corev1.ConditionTrue) &&
		currentNodePoolConditionStatus(pool, hypershiftv1beta1.NodePoolReadyConditionType, corev1.ConditionTrue)
}

// HostedClusterControlPlaneHealthy requires the current HostedCluster health
// signals shared by upgrade completion and Fulfillment readiness.
func HostedClusterControlPlaneHealthy(hc *hypershiftv1beta1.HostedCluster) bool {
	if hc == nil {
		return false
	}
	return currentHostedClusterConditionStatus(hc, string(hypershiftv1beta1.HostedClusterAvailable), metav1.ConditionTrue) &&
		currentHostedClusterConditionStatus(hc, string(hypershiftv1beta1.HostedClusterDegraded), metav1.ConditionFalse) &&
		currentHostedClusterConditionStatus(hc, string(hypershiftv1beta1.ClusterVersionSucceeding), metav1.ConditionTrue) &&
		currentHostedClusterConditionStatus(hc, string(hypershiftv1beta1.ClusterVersionProgressing), metav1.ConditionFalse)
}

// currentHostedClusterCondition returns a HostedCluster
// condition observed at the current generation.
func currentHostedClusterCondition(hc *hypershiftv1beta1.HostedCluster, kind string) *metav1.Condition {
	condition := apimeta.FindStatusCondition(hc.Status.Conditions, kind)
	if condition == nil || condition.ObservedGeneration < hc.Generation {
		return nil
	}
	return condition
}

// currentHostedClusterConditionStatus requires a condition from the current
// HostedCluster generation with the specified status.
func currentHostedClusterConditionStatus(hc *hypershiftv1beta1.HostedCluster, kind string,
	status metav1.ConditionStatus) bool {
	condition := currentHostedClusterCondition(hc, kind)
	return condition != nil && condition.Status == status
}

// CurrentNodePoolCondition returns a NodePool condition observed
// at the current generation.
func CurrentNodePoolCondition(pool *hypershiftv1beta1.NodePool, kind string) *hypershiftv1beta1.NodePoolCondition {
	condition := nodePoolCondition(pool, kind)
	if condition == nil || condition.ObservedGeneration < pool.Generation {
		return nil
	}
	return condition
}

// currentNodePoolConditionStatus requires a condition from the current
// NodePool generation with the specified status.
func currentNodePoolConditionStatus(pool *hypershiftv1beta1.NodePool, kind string,
	status corev1.ConditionStatus) bool {
	condition := CurrentNodePoolCondition(pool, kind)
	return condition != nil && condition.Status == status
}

// nodePoolCondition returns the NodePool condition of the requested kind.
func nodePoolCondition(pool *hypershiftv1beta1.NodePool, kind string) *hypershiftv1beta1.NodePoolCondition {
	for i := range pool.Status.Conditions {
		condition := &pool.Status.Conditions[i]
		if condition.Type == kind {
			return condition
		}
	}
	return nil
}

// A mutable tag can resolve to a different payload while version strings and
// generation checks continue to match.
var releaseDigestPattern = regexp.MustCompile(`^[^@]+(@sha256:[0-9a-f]{64})$`)

// ReleaseDigest returns the digest of a pinned release pullspec.
func ReleaseDigest(image string) string {
	match := releaseDigestPattern.FindStringSubmatch(image)
	if len(match) == 0 {
		return ""
	}
	return match[1]
}

// ControlPlaneAtRelease confirms that changing the catalog reference leaves
// the current release unchanged and that both live control-plane histories
// completed at that payload.
func ControlPlaneAtRelease(hc *hypershiftv1beta1.HostedCluster, hcp *hypershiftv1beta1.HostedControlPlane,
	image, version string) bool {
	digest := ReleaseDigest(image)
	if digest == "" || hc.Generation <= 0 || !hc.DeletionTimestamp.IsZero() ||
		hc.Spec.Release.Image != image || !HostedClusterControlPlaneHealthy(hc) ||
		!OwnsControlPlane(hc, hcp) || hcp.Generation <= 0 || !hcp.DeletionTimestamp.IsZero() || hcp.Spec.ReleaseImage != image {
		return false
	}
	controlPlane := hcp.Status.ControlPlaneVersion
	guest := hcp.Status.VersionStatus
	if controlPlane.ObservedGeneration != hcp.Generation ||
		guest == nil || guest.ObservedGeneration <= 0 ||
		len(controlPlane.History) == 0 || len(guest.History) == 0 {
		return false
	}
	controlPlaneHistory, guestHistory := controlPlane.History[0], guest.History[0]
	return completedRelease(controlPlane.Desired, controlPlaneHistory.Version, controlPlaneHistory.Image,
		controlPlaneHistory.State, version, digest) &&
		completedRelease(guest.Desired, guestHistory.Version, guestHistory.Image, guestHistory.State, version, digest)
}

func completedRelease(desired configv1.Release, observedVersion, observedImage string,
	state configv1.UpdateState, version, digest string) bool {
	return state == configv1.CompletedUpdate && desired.Version == version && observedVersion == version &&
		ReleaseDigest(desired.Image) == digest && ReleaseDigest(observedImage) == digest
}

// NodePoolAtRelease confirms that the current pool is ready and that its
// observed bootstrap payload matches the pinned target.
func NodePoolAtRelease(pool *hypershiftv1beta1.NodePool, image, version, appliedDigest string) bool {
	return appliedDigest != "" && ReleaseDigest(image) == appliedDigest &&
		pool.Spec.Release.Image == image && pool.Status.Version == version && NodePoolReleaseReady(pool)
}

// NodePoolReleaseReady checks completion of the pool's version and config rollouts.
func NodePoolReleaseReady(pool *hypershiftv1beta1.NodePool) bool {
	if pool.Generation <= 0 || !pool.DeletionTimestamp.IsZero() || !NodePoolReadyAtVersion(pool) ||
		!currentNodePoolConditionStatus(pool, hypershiftv1beta1.NodePoolValidReleaseImageConditionType, corev1.ConditionTrue) {
		return false
	}
	updatingVersion := CurrentNodePoolCondition(pool, hypershiftv1beta1.NodePoolUpdatingVersionConditionType)
	updatingConfig := CurrentNodePoolCondition(pool, hypershiftv1beta1.NodePoolUpdatingConfigConditionType)
	// Failed in-place updates can also report a False updating condition.
	return updatingVersion.Reason == hypershiftv1beta1.AsExpectedReason && updatingConfig != nil &&
		updatingConfig.Status == corev1.ConditionFalse && updatingConfig.Reason == hypershiftv1beta1.AsExpectedReason
}
