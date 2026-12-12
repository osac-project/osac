/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func validateMaaSWorkloadCluster(object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	hasHubType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB)
	hasSpokeType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE)
	if hasHubType && hasSpokeType {
		return status.Error(codes.InvalidArgument, "a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke")
	}
	if hasHubType != spec.HasMaasHubConfig() {
		return status.Error(codes.InvalidArgument, "maas_hub_config is required exactly for the MaaS Hub type")
	}
	if hasSpokeType != spec.HasMaasSpokeConfig() {
		return status.Error(codes.InvalidArgument, "maas_spoke_config is required exactly for the MaaS spoke type")
	}
	if hasHubType != spec.HasSecret() {
		return status.Error(codes.InvalidArgument, "a Secret reference is required exactly for the MaaS Hub type")
	}
	if hasSpokeType {
		hub := spec.GetMaasSpokeConfig().GetMaasHub()
		if hub == nil || (hub.GetId() == "" && hub.GetName() == "") {
			return status.Error(codes.InvalidArgument, "a MaaS spoke must reference its MaaS Hub WorkloadCluster")
		}
		if err := validateMaaSManagedClusterLabels(spec.GetMaasSpokeConfig()); err != nil {
			return err
		}
	}
	return nil
}

func validateMaaSManagedClusterLabels(spoke *privatev1.MaasSpokeConfig) error {
	if spoke == nil {
		return nil
	}
	for key, value := range spoke.GetManagedClusterLabels() {
		if key == "ai-grid/role" {
			return status.Error(codes.InvalidArgument, `spec.maas_spoke_config.managed_cluster_labels must not set "ai-grid/role"; use spec.maas_spoke_config.role`)
		}
		if key != "location" && !strings.HasPrefix(key, "ai-grid/") {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster label %q is not managed by MaaS WorkloadClusters; only ai-grid/* and location labels are supported", key)
		}
		if problems := validation.IsQualifiedName(key); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid ManagedCluster label key %q: %s", key, strings.Join(problems, ", "))
		}
		if problems := validation.IsValidLabelValue(value); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid value for ManagedCluster label %q: %s", key, strings.Join(problems, ", "))
		}
	}
	return nil
}

func (s *PrivateWorkloadClustersServer) resolveMaaSSpecReferences(ctx context.Context, object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	if hasMaaSWorkloadClusterType(spec, privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB) {
		resolvedSecret, err := resolveAndCanonicalizeReference(ctx, s.secretsDAO, object.GetMetadata(), spec.GetSecret(),
			"Secret in spec.secret", codes.InvalidArgument)
		if err != nil {
			return err
		}
		if resolvedSecret.GetType() != privatev1.SecretType_SECRET_TYPE_KUBECONFIG {
			return status.Error(codes.InvalidArgument, "MaaS Hub credentials must reference a kubeconfig Secret")
		}
		spec.SetSecret(privatev1.SecretLocalReference_builder{Id: resolvedSecret.GetId(), Name: resolvedSecret.GetMetadata().GetName()}.Build())
	}
	if hasMaaSWorkloadClusterType(spec, privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE) {
		return s.resolveMaaSHubReference(ctx, object)
	}
	return nil
}

func (s *PrivateWorkloadClustersServer) resolveMaaSHubReference(ctx context.Context, object *privatev1.WorkloadCluster) error {
	spoke := object.GetSpec().GetMaasSpokeConfig()
	if spoke == nil || spoke.GetMaasHub() == nil {
		return status.Error(codes.InvalidArgument, "spec.maas_spoke_config.maas_hub is required for a MaaS spoke")
	}
	reference := spoke.GetMaasHub()
	if (reference.GetId() != "" && reference.GetId() == object.GetId()) ||
		(reference.GetId() == "" && reference.GetName() != "" && reference.GetName() == object.GetMetadata().GetName()) {
		return status.Error(codes.InvalidArgument, "a MaaS spoke cannot reference itself as its MaaS Hub")
	}
	hub, err := resolveAndCanonicalizeReference(ctx, s.generic.dao, object.GetMetadata(), reference,
		"WorkloadCluster in spec.maas_spoke_config.maas_hub", codes.InvalidArgument)
	if err != nil {
		return err
	}
	if !hasMaaSWorkloadClusterType(hub.GetSpec(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB) {
		return status.Error(codes.InvalidArgument, "spec.maas_spoke_config.maas_hub must reference a MaaS Hub WorkloadCluster")
	}
	if hub.GetSpec().GetSourceHub().GetId() != object.GetSpec().GetSourceHub().GetId() {
		return status.Error(codes.InvalidArgument, "MaaS Hub and spoke must use the same spec.source_hub")
	}
	spoke.SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId(), Name: hub.GetMetadata().GetName()}.Build())
	return nil
}

func sameMaaSWorkloadClusterIdentity(candidate, current *privatev1.WorkloadClusterSpec) bool {
	if !proto.Equal(candidate.GetMaasHubConfig(), current.GetMaasHubConfig()) {
		return false
	}
	candidateSpoke, currentSpoke := candidate.GetMaasSpokeConfig(), current.GetMaasSpokeConfig()
	return sameWorkloadClusterReference(candidateSpoke.GetMaasHub(), currentSpoke.GetMaasHub()) &&
		candidateSpoke.GetManagedClusterName() == currentSpoke.GetManagedClusterName() &&
		candidateSpoke.GetAutoDiscovered() == currentSpoke.GetAutoDiscovered()
}

func prepareMaaSSpokeUpdate(candidate, current *privatev1.WorkloadCluster) {
	spoke := candidate.GetSpec().GetMaasSpokeConfig()
	if spoke == nil {
		return
	}
	old := current.GetSpec().GetMaasSpokeConfig()
	spoke.SetMaasHub(old.GetMaasHub())
	if spoke.GetRole() == old.GetRole() && maps.Equal(spoke.GetManagedClusterLabels(), old.GetManagedClusterLabels()) {
		return
	}
	// The previous label observation describes a different desired state.
	statusObject := proto.CloneOf(candidate.GetStatus())
	if statusObject == nil {
		statusObject = &privatev1.WorkloadClusterStatus{}
	}
	conditions := statusObject.GetConditions()
	index := slices.IndexFunc(conditions, func(c *privatev1.WorkloadClusterCondition) bool { return c.GetType() == "LabelsReconciled" })
	switch {
	case index == -1:
		statusObject.SetConditions(append(conditions, pendingLabelCondition()))
	case conditions[index].GetStatus() != "Unknown" || conditions[index].GetReason() != "ObservationPending":
		conditions[index] = pendingLabelCondition()
	}
	candidate.SetStatus(statusObject)
}

func isMaaSObserver(ctx context.Context) bool {
	return auth.IsControllerServiceAccount(ctx) || auth.IsServiceAccount(ctx, "osac-operator")
}

func initializeMaaSSpokeStatus(ctx context.Context, candidate *privatev1.WorkloadCluster, initial *privatev1.WorkloadClusterStatus) error {
	spoke := candidate.GetSpec().GetMaasSpokeConfig()
	if spoke == nil {
		return nil
	}
	if spoke.GetAutoDiscovered() {
		if !isMaaSObserver(ctx) {
			return status.Error(codes.PermissionDenied, "only the MaaS observer can register a discovered spoke")
		}
		identity := candidate.GetStatus().GetManagedClusterIdentity()
		if identity == "" {
			return status.Error(codes.InvalidArgument, "discovered spokes require the observed ManagedCluster identity")
		}
		initial.SetManagedClusterIdentity(identity)
	}
	initial.SetConditions(append(initial.GetConditions(), pendingLabelCondition()))
	return nil
}

func pendingLabelCondition() *privatev1.WorkloadClusterCondition {
	return &privatev1.WorkloadClusterCondition{
		Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending",
		Message: "ManagedCluster label reconciliation has not completed.", LastTransitionTime: timestamppb.New(time.Now().UTC()),
	}
}

func hasMaaSWorkloadClusterType(spec *privatev1.WorkloadClusterSpec, wanted privatev1.ClusterType) bool {
	return spec != nil && slices.Contains(spec.GetClusterTypes(), wanted)
}
