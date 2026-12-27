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
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"

	ckv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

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
	selected := make(map[string]string, len(statusByNodeSet))
	seen := make(map[string]bool, len(statusByNodeSet))
	ambiguous := make(map[string]bool)
	for i := range pools {
		pool := &pools[i]
		if pool.Namespace != hc.Namespace ||
			pool.Labels[osacClusterOrderNameLabel] != order.Name || pool.Spec.ClusterName != hc.Name {
			continue
		}
		name, ok := nodePoolNodeSet(pool)
		if !ok || statusByNodeSet[name] == nil {
			continue
		}
		if seen[name] {
			ambiguous[name] = true
		}
		seen[name] = true
		selected[name] = pool.Status.Version
	}
	for name, version := range selected {
		if !ambiguous[name] && version != "" {
			statusByNodeSet[name].ObservedVersion = version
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
