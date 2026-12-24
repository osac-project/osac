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
	"fmt"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	// Coarse lifecycle labels used in titles, details.lifecycle, and (with
	// lifecycleTypePrefix) the CloudEvent type suffix resource_<label>.
	lifecycleLabelProvisioning = "provisioning"
	lifecycleLabelReady        = "ready"
	lifecycleLabelFailed       = "failed"

	lifecycleTypePrefix = "resource_"
)

func lifecycleTypeName(label string) string {
	return lifecycleTypePrefix + label
}

// enqueueLifecycleOutbox writes one outbox row.
func enqueueLifecycleOutbox(
	ctx context.Context,
	kind string,
	meta *privatev1.Metadata,
	creator string,
	id string,
	state string,
	severity string,
	label string,
	resource *NotificationResource,
) error {
	if creator == "" {
		return nil
	}
	// The inbox matches recipient_id against the login username, while
	// attribution stores the creator as a user id whenever a User row backs
	// the caller, so resolve before addressing the event.
	recipient, err := auth.ResolveUsername(ctx, creator)
	if err != nil {
		return err
	}
	name := meta.GetName()
	if name == "" {
		name = id
	}
	return enqueueNotificationOutbox(ctx, meta.GetTenant(), notificationOutboxPayload{
		TypeName:           lifecycleTypeName(label),
		Severity:           severity,
		Title:              fmt.Sprintf("%s %s is %s", kind, name, label),
		Description:        fmt.Sprintf("%s %s transitioned to %s.", kind, name, label),
		Recipients:         []string{recipient},
		MatchSubscriptions: true,
		Details: map[string]string{
			"lifecycle": label,
			"name":      name,
			"state":     state,
		},
		Resource: resource,
	})
}

// enqueueComputeInstanceLifecycleNotification writes an outbox row when status.state
// moves to STARTING, RUNNING, or FAILED.
func enqueueComputeInstanceLifecycleNotification(
	ctx context.Context, current, candidate *privatev1.ComputeInstance,
) error {
	if current == nil || candidate == nil {
		return nil
	}
	oldState := current.GetStatus().GetState()
	newState := candidate.GetStatus().GetState()
	if oldState == newState {
		return nil
	}
	severity, label, ok := computeInstanceLifecycleEvent(newState)
	if !ok {
		return nil
	}
	return enqueueLifecycleOutbox(
		ctx,
		"Compute instance",
		candidate.GetMetadata(),
		current.GetMetadata().GetCreator(),
		candidate.GetId(),
		newState.String(),
		severity,
		label,
		&NotificationResource{ComputeInstance: &NotificationLocalRef{ID: candidate.GetId()}},
	)
}

func computeInstanceLifecycleEvent(
	state privatev1.ComputeInstanceState,
) (severity, label string, ok bool) {
	switch state {
	case privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING:
		return notificationSeverityInfo, lifecycleLabelProvisioning, true
	case privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING:
		return notificationSeverityInfo, lifecycleLabelReady, true
	case privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED:
		return notificationSeverityCritical, lifecycleLabelFailed, true
	default:
		return "", "", false
	}
}

// enqueueClusterLifecycleNotification writes an outbox row when status.state
// moves to PROGRESSING, READY, or FAILED.
func enqueueClusterLifecycleNotification(
	ctx context.Context, current, candidate *privatev1.Cluster,
) error {
	if current == nil || candidate == nil {
		return nil
	}
	oldState := current.GetStatus().GetState()
	newState := candidate.GetStatus().GetState()
	if oldState == newState {
		return nil
	}
	severity, label, ok := clusterLifecycleEvent(newState)
	if !ok {
		return nil
	}
	return enqueueLifecycleOutbox(
		ctx,
		"Cluster",
		candidate.GetMetadata(),
		current.GetMetadata().GetCreator(),
		candidate.GetId(),
		newState.String(),
		severity,
		label,
		&NotificationResource{Cluster: &NotificationLocalRef{ID: candidate.GetId()}},
	)
}

func clusterLifecycleEvent(
	state privatev1.ClusterState,
) (severity, label string, ok bool) {
	switch state {
	case privatev1.ClusterState_CLUSTER_STATE_PROGRESSING:
		return notificationSeverityInfo, lifecycleLabelProvisioning, true
	case privatev1.ClusterState_CLUSTER_STATE_READY:
		return notificationSeverityInfo, lifecycleLabelReady, true
	case privatev1.ClusterState_CLUSTER_STATE_FAILED:
		return notificationSeverityCritical, lifecycleLabelFailed, true
	default:
		return "", "", false
	}
}

// enqueueBareMetalInstanceLifecycleNotification writes an outbox row when status.state
// moves to PROVISIONING, RUNNING, or FAILED.
func enqueueBareMetalInstanceLifecycleNotification(
	ctx context.Context, current, candidate *privatev1.BareMetalInstance,
) error {
	if current == nil || candidate == nil {
		return nil
	}
	oldState := current.GetStatus().GetState()
	newState := candidate.GetStatus().GetState()
	if oldState == newState {
		return nil
	}
	severity, label, ok := bareMetalInstanceLifecycleEvent(newState)
	if !ok {
		return nil
	}
	return enqueueLifecycleOutbox(
		ctx,
		"Bare metal instance",
		candidate.GetMetadata(),
		current.GetMetadata().GetCreator(),
		candidate.GetId(),
		newState.String(),
		severity,
		label,
		&NotificationResource{BareMetalInstance: &NotificationLocalRef{ID: candidate.GetId()}},
	)
}

func bareMetalInstanceLifecycleEvent(
	state privatev1.BareMetalInstanceState,
) (severity, label string, ok bool) {
	switch state {
	case privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING:
		return notificationSeverityInfo, lifecycleLabelProvisioning, true
	case privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING:
		return notificationSeverityInfo, lifecycleLabelReady, true
	case privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED:
		return notificationSeverityCritical, lifecycleLabelFailed, true
	default:
		return "", "", false
	}
}
