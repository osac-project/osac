/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalworker

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	// clusterOrderIDLabel is the label set by the fulfillment-service provisioning flow, carrying
	// the fulfillment-service Cluster UUID. Same key as controller.osacClusterOrderIDLabel (unexported).
	clusterOrderIDLabel      = "osac.openshift.io/clusterorder-uuid"
	clusterOrderLabel        = "osac.openshift.io/cluster-order"
	ownerReferenceAnnotation = "osac.openshift.io/owner-reference"
	jsonNameField            = "name"
	literalTrue              = "true"
	conditionStatusTrue      = "True"
	v1beta1APIVersion        = "v1beta1"
)

// nodeRequestFabricInterface returns the host NIC stored on a bare-metal node
// request, or empty when the request has no bare-metal spec.
func nodeRequestFabricInterface(nr *v1alpha1.NodeRequest) string {
	if nr == nil || nr.BareMetal == nil {
		return ""
	}
	return nr.BareMetal.FabricInterface
}

// authoritativeCluster loads the fulfillment Cluster that owns this order's workers. Neither the
// label nor the order annotation is a source of BMI ownership; the loaded Cluster is.
func (r *Reconciler) authoritativeCluster(ctx context.Context, co *v1alpha1.ClusterOrder) (*privatev1.Cluster, error) {
	id := co.Labels[clusterOrderIDLabel]
	if id == "" {
		return nil, r.rejectWorkerIdentity(co, "missing Cluster ID label")
	}
	cluster, err := r.fulfillment.GetCluster(ctx, id)
	if err != nil {
		// Transport unavailability is not an ownership mismatch. Fail closed with
		// the real blocker and let the reconciler persist the availability
		// condition; only semantic failures are reported as ownership rejections.
		if errors.Is(err, ErrFulfillmentServiceUnavailable) {
			return nil, fmt.Errorf("getting authoritative Cluster %s: %w", id, err)
		}
		return nil, r.rejectWorkerIdentity(co, fmt.Sprintf("getting authoritative Cluster %s: %v", id, err))
	}
	if cluster == nil || cluster.GetId() != id {
		return nil, r.rejectWorkerIdentity(co, "authoritative Cluster ID does not match the order")
	}
	return cluster, nil
}

// authoritativeWorkerCluster loads the fulfillment Cluster that owns this order's workers and
// validates the order/cluster tenant match. Workers live in its tenant and project and record it
// in status.cluster; Reconcile fetches it once per invocation and passes it down.
func (r *Reconciler) authoritativeWorkerCluster(ctx context.Context, co *v1alpha1.ClusterOrder) (*privatev1.Cluster, error) {
	cluster, err := r.authoritativeCluster(ctx, co)
	if err != nil {
		return nil, err
	}
	tenant := cluster.GetMetadata().GetTenant()
	if tenant == "" || co.Annotations["osac.openshift.io/tenant"] != tenant {
		return nil, r.rejectWorkerIdentity(co, "missing or mismatched ClusterOrder/Cluster tenant")
	}
	return cluster, nil
}

// authoritativeWorkerTenant uses order metadata only to locate/check the fulfillment Cluster.
func (r *Reconciler) authoritativeWorkerTenant(ctx context.Context, co *v1alpha1.ClusterOrder) (string, error) {
	cluster, err := r.authoritativeWorkerCluster(ctx, co)
	if err != nil {
		return "", err
	}
	return cluster.GetMetadata().GetTenant(), nil
}

func (r *Reconciler) rejectWorkerIdentity(co *v1alpha1.ClusterOrder, reason string) error {
	r.recorder.Eventf(co, nil, corev1.EventTypeWarning, "WorkerOwnershipMismatch", "CheckWorkerOwnership", "%s", reason)
	return fmt.Errorf("worker ownership: %s", reason)
}

func checkWorkerInstance(co *v1alpha1.ClusterOrder, tenant, name string, instance workerInstance) error {
	if instance == nil {
		return fmt.Errorf("missing worker instance %s", name)
	}
	if instance.GetId() == "" || instance.GetMetadata().GetTenant() != tenant ||
		instance.GetMetadata().GetName() != name ||
		instance.GetMetadata().GetAnnotations()[ownerReferenceAnnotation] != "ClusterOrder/"+co.Name ||
		instance.GetMetadata().GetLabels()[clusterOrderLabel] != co.Name {
		return fmt.Errorf("instance %s is not owned by ClusterOrder %s in tenant %s", instance.GetId(), co.Name, tenant)
	}
	return nil
}

// validateWorkerInstanceReferences requires a supported kind and explicit
// instance.name on every saved worker. The worker slot name is independent
// of the instance name.
func validateWorkerInstanceReferences(co *v1alpha1.ClusterOrder) error {
	for _, w := range co.Status.Workers {
		switch w.Kind {
		case v1alpha1.WorkerKindBareMetalInstance, v1alpha1.WorkerKindComputeInstance:
		default:
			return fmt.Errorf("worker %q: unsupported worker kind %q", w.Name, w.Kind)
		}
		if w.Instance.Name == "" {
			return fmt.Errorf("worker %q: instance.name is required", w.Name)
		}
	}
	return nil
}

func checkRecordedWorkerInstance(co *v1alpha1.ClusterOrder, tenant string, ref v1alpha1.WorkerInstanceReference, instance workerInstance) error {
	if err := checkWorkerInstance(co, tenant, ref.Name, instance); err != nil {
		return err
	}
	if instance.GetId() != ref.ID {
		return fmt.Errorf("instance ID does not match the recorded reference")
	}
	return nil
}
