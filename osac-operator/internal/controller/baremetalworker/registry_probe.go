// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/registryprobe"
)

// registryProbes binds the guest-side registry probe to this reconciler. The
// probe package owns the low-level guest resources; this adapter supplies the
// reconciler's clients and the worker failure reaction.
func (r *Reconciler) registryProbes() *registryprobe.Probe {
	return &registryprobe.Probe{
		Client:            r.Client,
		Reader:            r.apiReader,
		NetworkingEnabled: r.NetworkingProvisioningEnabled,
		RequeueAfter:      agentRequeueInterval,
		GuestResolver:     r.registryProbeGuestResolver,
		OnPullFailure:     r.recordRegistryProbePullFailure,
	}
}

// recordRegistryProbePullFailure marks a worker whose image source cannot pull
// the release image. The guest-side probe reports the result; the worker phase,
// failure telemetry and event remain owned by the reconciler.
func (r *Reconciler) recordRegistryProbePullFailure(
	order *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus, message string,
) {
	worker.Phase = workerPhaseFailed
	worker.LastFailureReason = eventReasonRegistryAccessFailed
	worker.LastFailureMessage = message
	worker.ReadySince = nil
	failedAt := metav1.Now()
	worker.LastFailureTime = &failedAt
	observeProvisioningFailure(tenantOf(order), *worker)
	if r.recorder != nil {
		r.recorder.Eventf(order, nil, corev1.EventTypeWarning, eventReasonRegistryAccessFailed,
			"CheckWorkerRegistryAccess", "worker %s: %s", worker.Name, message)
	}
}
