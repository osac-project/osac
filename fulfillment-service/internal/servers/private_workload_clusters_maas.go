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
	"math"
	"regexp"
	"slices"
	"strconv"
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

var maaSDecimalCoordinatePattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

func validateMaaSWorkloadCluster(object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	hasHubType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB)
	hasSpokeType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE)
	if hasHubType && hasSpokeType {
		return status.Error(codes.InvalidArgument, "a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke")
	}
	if hasSpokeType != spec.HasMaasSpokeConfig() {
		return status.Error(codes.InvalidArgument, "maas_spoke_config is required exactly for the MaaS spoke type")
	}
	if hasHubType != spec.HasMaasHubConfig() {
		return status.Error(codes.InvalidArgument, "maas_hub_config is required exactly for the MaaS Hub type")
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
		if err := validateMaaSManagedClusterAnnotations(spec.GetMaasSpokeConfig()); err != nil {
			return err
		}
	}
	return nil
}

func defaultMaaSManualAcceptanceName(object *privatev1.WorkloadCluster) {
	spoke := object.GetSpec().GetMaasSpokeConfig()
	managed := spoke.GetManagedCluster()
	if spoke == nil || managed == nil || spoke.GetAutoDiscovered() || managed.GetName() != "" ||
		!managed.HasHubAcceptsClient() || !managed.GetHubAcceptsClient() {
		return
	}
	// Persist the registration-name fallback as an explicit selection so the
	// pre-identity acceptance check and per-Hub uniqueness key use the same name.
	if name := object.GetMetadata().GetName(); name != "" {
		managed.SetName(name)
	}
}

func validateMaaSManagedClusterLabels(spoke *privatev1.MaasSpokeConfig) error {
	if spoke == nil || spoke.GetManagedCluster() == nil {
		return nil
	}
	for key, value := range spoke.GetManagedCluster().GetLabels() {
		if key != "location" && !strings.HasPrefix(key, "ai-grid/") {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster label %q is not managed by MaaS WorkloadClusters; only ai-grid/* and location labels are supported", key)
		}
		if problems := validation.IsQualifiedName(key); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid ManagedCluster label key %q: %s", key, strings.Join(problems, ", "))
		}
		if problems := validation.IsValidLabelValue(value); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid value for ManagedCluster label %q: %s", key, strings.Join(problems, ", "))
		}
		if key == "ai-grid/role" && value != "inference" && value != "ingress" && value != "combined" {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster label %q must be ingress, inference, or combined", key)
		}
	}
	return nil
}

func validateMaaSManagedClusterAnnotations(spoke *privatev1.MaasSpokeConfig) error {
	if spoke == nil || spoke.GetManagedCluster() == nil {
		return nil
	}
	annotationSize := 0
	for key, value := range spoke.GetManagedCluster().GetAnnotations() {
		annotationSize += len(key) + len(value)
		if !strings.HasPrefix(key, "ai-grid/") {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster annotation %q is not managed by MaaS WorkloadClusters; only ai-grid/* annotations are supported", key)
		}
		if problems := validation.IsQualifiedName(key); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid ManagedCluster annotation key %q: %s", key, strings.Join(problems, ", "))
		}
	}
	if annotationSize > 256*1024 {
		return status.Error(codes.InvalidArgument, "ManagedCluster annotations exceed the Kubernetes 256 KiB size limit")
	}
	for _, coordinate := range []struct {
		key   string
		limit float64
	}{{"ai-grid/latitude", 90}, {"ai-grid/longitude", 180}} {
		value := strings.TrimSpace(spoke.GetManagedCluster().GetAnnotations()[coordinate.key])
		if value == "" {
			continue
		}
		if !maaSDecimalCoordinatePattern.MatchString(value) {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster annotation %q must be a decimal number between %v and %v", coordinate.key, -coordinate.limit, coordinate.limit)
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || math.Abs(parsed) > coordinate.limit {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster annotation %q must be a decimal number between %v and %v", coordinate.key, -coordinate.limit, coordinate.limit)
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

func sameMaaSWorkloadClusterIdentity(candidate, current *privatev1.WorkloadCluster) bool {
	candidateSpec, currentSpec := candidate.GetSpec(), current.GetSpec()
	candidateSpoke, currentSpoke := candidateSpec.GetMaasSpokeConfig(), currentSpec.GetMaasSpokeConfig()
	candidateName := maaSManagedClusterRegistrationName(candidate)
	currentName := maaSManagedClusterRegistrationName(current)
	return sameWorkloadClusterReference(candidateSpoke.GetMaasHub(), currentSpoke.GetMaasHub()) &&
		candidateName == currentName &&
		candidateSpoke.GetAutoDiscovered() == currentSpoke.GetAutoDiscovered()
}

func maaSManagedClusterRegistrationName(object *privatev1.WorkloadCluster) string {
	if name := object.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName(); name != "" {
		return name
	}
	return object.GetMetadata().GetName()
}

func prepareMaaSSpokeUpdate(candidate, current *privatev1.WorkloadCluster) {
	spoke := candidate.GetSpec().GetMaasSpokeConfig()
	if spoke == nil {
		return
	}
	old := current.GetSpec().GetMaasSpokeConfig()
	spoke.SetMaasHub(old.GetMaasHub())
	if proto.Equal(spoke.GetManagedCluster(), old.GetManagedCluster()) {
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
	managedClusterIndex := slices.IndexFunc(conditions, func(c *privatev1.WorkloadClusterCondition) bool { return c.GetType() == "ManagedClusterReconciled" })
	switch {
	case managedClusterIndex == -1:
		statusObject.SetConditions(append(statusObject.GetConditions(), pendingManagedClusterCondition()))
	case conditions[managedClusterIndex].GetStatus() != "Unknown" || conditions[managedClusterIndex].GetReason() != "ObservationPending":
		statusObject.GetConditions()[managedClusterIndex] = pendingManagedClusterCondition()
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
		identity := workloadClusterManagedClusterIdentity(candidate.GetStatus())
		if identity == "" {
			return status.Error(codes.InvalidArgument, "discovered spokes require the observed ManagedCluster identity")
		}
		setWorkloadClusterManagedClusterIdentity(initial, identity)
	}
	initial.SetConditions(append(initial.GetConditions(), pendingLabelCondition()))
	initial.SetConditions(append(initial.GetConditions(), pendingManagedClusterCondition()))
	return nil
}

func workloadClusterManagedClusterIdentity(statusObject *privatev1.WorkloadClusterStatus) string {
	return statusObject.GetMaasSpokeStatus().GetManagedCluster().GetIdentity()
}

func setWorkloadClusterManagedClusterIdentity(statusObject *privatev1.WorkloadClusterStatus, identity string) {
	if statusObject == nil {
		return
	}
	spokeStatus := statusObject.GetMaasSpokeStatus()
	if spokeStatus == nil {
		spokeStatus = privatev1.MaasSpokeStatus_builder{}.Build()
	} else {
		spokeStatus = proto.Clone(spokeStatus).(*privatev1.MaasSpokeStatus)
	}
	managedClusterStatus := spokeStatus.GetManagedCluster()
	if managedClusterStatus == nil {
		managedClusterStatus = privatev1.MaasManagedClusterStatus_builder{}.Build()
	} else {
		managedClusterStatus = proto.Clone(managedClusterStatus).(*privatev1.MaasManagedClusterStatus)
	}
	managedClusterStatus.SetIdentity(identity)
	spokeStatus.SetManagedCluster(managedClusterStatus)
	statusObject.SetMaasSpokeStatus(spokeStatus)
}

func pendingLabelCondition() *privatev1.WorkloadClusterCondition {
	return &privatev1.WorkloadClusterCondition{
		Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending",
		Message: "ManagedCluster label reconciliation has not completed.", LastTransitionTime: timestamppb.New(time.Now().UTC()),
	}
}

func pendingManagedClusterCondition() *privatev1.WorkloadClusterCondition {
	return &privatev1.WorkloadClusterCondition{
		Type: "ManagedClusterReconciled", Status: "Unknown", Reason: "ObservationPending",
		Message: "ManagedCluster configuration has not been reconciled.", LastTransitionTime: timestamppb.New(time.Now().UTC()),
	}
}

func hasMaaSWorkloadClusterType(spec *privatev1.WorkloadClusterSpec, wanted privatev1.ClusterType) bool {
	return spec != nil && slices.Contains(spec.GetClusterTypes(), wanted)
}
