/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	maasLatitudeAnnotation         = "ai-grid/latitude"
	maasLongitudeAnnotation        = "ai-grid/longitude"
	maasSiteNameAnnotation         = "ai-grid/site-name"
	maasSiteLabel                  = "ai-grid/site"
	maasLocationLabel              = "location"
	maasOpenShiftVersionLabel      = "openshiftVersion"
	claimRegion                    = "region.open-cluster-management.io"
	claimPlatform                  = "platform.open-cluster-management.io"
	claimProduct                   = "product.open-cluster-management.io"
	claimConsoleURL                = "consoleurl.cluster.open-cluster-management.io"
	claimOpenShiftVersion          = "version.openshift.io"
	claimAPIServerURL              = "apiserverurl.openshift.io"
	managedClusterNotAcceptedState = "NOT_ACCEPTED"
	maxMaaSGPUInventoryBytes       = 256 << 10
)

var decimalCoordinatePattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

func observedManagedClusterIdentity(status v1alpha1.WorkloadClusterStatus) string {
	if status.MaaSSpokeStatus == nil || status.MaaSSpokeStatus.ManagedCluster == nil {
		return legacyManagedClusterIdentity(status)
	}
	if identity := status.MaaSSpokeStatus.ManagedCluster.Identity; identity != "" {
		return identity
	}
	return legacyManagedClusterIdentity(status)
}

func legacyManagedClusterIdentity(status v1alpha1.WorkloadClusterStatus) string {
	//nolint:staticcheck // Read the old CRD field once so upgrades preserve the identity pin.
	return status.ManagedClusterIdentity
}

func setObservedManagedClusterIdentity(status *v1alpha1.WorkloadClusterStatus, identity string) {
	if identity == "" {
		return
	}
	if status.MaaSSpokeStatus == nil {
		status.MaaSSpokeStatus = &v1alpha1.MaaSSpokeStatus{}
	}
	if status.MaaSSpokeStatus.ManagedCluster == nil {
		status.MaaSSpokeStatus.ManagedCluster = &v1alpha1.MaaSManagedClusterStatus{}
	}
	status.MaaSSpokeStatus.ManagedCluster.Identity = identity
	//nolint:staticcheck // Clear the old CRD field after migrating its identity.
	status.ManagedClusterIdentity = ""
}

func registeredManagedClusterIdentity(status *privatev1.WorkloadClusterStatus) string {
	if status == nil {
		return ""
	}
	return status.GetMaasSpokeStatus().GetManagedCluster().GetIdentity()
}

func setRegisteredManagedClusterIdentity(status *privatev1.WorkloadClusterStatus, identity string) {
	if status == nil {
		return
	}
	spoke := status.GetMaasSpokeStatus()
	if spoke == nil {
		spoke = privatev1.MaasSpokeStatus_builder{}.Build()
	} else {
		spoke = proto.Clone(spoke).(*privatev1.MaasSpokeStatus)
	}
	managedCluster := spoke.GetManagedCluster()
	if managedCluster == nil {
		managedCluster = privatev1.MaasManagedClusterStatus_builder{}.Build()
	} else {
		managedCluster = proto.Clone(managedCluster).(*privatev1.MaasManagedClusterStatus)
	}
	managedCluster.SetIdentity(identity)
	spoke.SetManagedCluster(managedCluster)
	status.SetMaasSpokeStatus(spoke)
}

func setManagedClusterObservation(
	status *privatev1.WorkloadClusterStatus, object *unstructured.Unstructured,
	gpus *privatev1.MaasGPUInventory, provisioning *string,
) error {
	if status == nil || object == nil {
		return nil
	}
	kubernetesVersion, _, err := unstructured.NestedString(object.Object, "status", "version", "kubernetes")
	versionErr := err
	if versionErr != nil {
		kubernetesVersion = ""
	}
	identity, _ := managedClusterIdentity(object)
	provisioningValue := status.GetMaasSpokeStatus().GetManagedCluster().GetProvisioning()
	if provisioning != nil {
		provisioningValue = *provisioning
	}
	observed := privatev1.MaasManagedClusterStatus_builder{
		Identity: identity, AiGridMember: object.GetLabels()[aiGridEnabledLabel] == labelValueTrue,
		Role: object.GetLabels()[aiGridRoleLabel], Site: object.GetLabels()[maasSiteLabel],
		LocationLabel: object.GetLabels()[maasLocationLabel], Provisioning: provisioningValue,
	}.Build()
	if created := object.GetCreationTimestamp(); !created.IsZero() {
		observed.SetCreationTimestamp(timestamppb.New(created.Time))
	}
	observed.KubernetesVersion = kubernetesVersion
	// Keep only quantities displayed by the console: CPU, memory, and GPU
	// capacity; allocatable CPU and memory.
	observed.Capacity = managedClusterQuantities(object, "capacity", "cpu", "memory", "nvidia.com/gpu")
	observed.Allocatable = managedClusterQuantities(object, "allocatable", "cpu", "memory")
	conditions := managedClusterConditions(object)
	observed.State, observed.StateMessage = managedClusterLifecycleState(object, conditions)
	observed.Platform = managedClusterClaimValue(object, claimPlatform)
	observed.Product = managedClusterClaimValue(object, claimProduct)
	observed.ConsoleUrl = managedClusterClaimValue(object, claimConsoleURL)
	observed.OpenshiftVersion = object.GetLabels()[maasOpenShiftVersionLabel]
	observed.OpenshiftVersionClaim = managedClusterClaimValue(object, claimOpenShiftVersion)
	observed.MonitoringApiServerUrl = managedClusterClaimValue(object, claimAPIServerURL)
	observed.Location = managedClusterObservedLocation(object.GetAnnotations(),
		managedClusterClaimValue(object, claimRegion), observed.GetPlatform())
	observed.Gpus = gpus
	status.SetMaasSpokeStatus(privatev1.MaasSpokeStatus_builder{ManagedCluster: observed}.Build())
	if versionErr != nil {
		return fmt.Errorf("read ManagedCluster Kubernetes version: %w", versionErr)
	}
	return nil
}

func managedClusterQuantities(object *unstructured.Unstructured, field string, resourceNames ...string) map[string]string {
	values, found, err := unstructured.NestedMap(object.Object, "status", field)
	if err != nil || !found || len(values) == 0 {
		return nil
	}
	quantities := make(map[string]string, len(resourceNames))
	for _, name := range resourceNames {
		if quantity, ok := values[name].(string); ok {
			quantities[name] = quantity
		}
	}
	if len(quantities) == 0 {
		return nil
	}
	return quantities
}

type managedClusterCondition struct {
	typeName, status, reason, message string
}

func managedClusterConditions(object *unstructured.Unstructured) []managedClusterCondition {
	values, found, err := unstructured.NestedSlice(object.Object, "status", "conditions")
	if err != nil || !found {
		return nil
	}
	conditions := make([]managedClusterCondition, 0, len(values))
	for _, value := range values {
		fields, ok := value.(map[string]any)
		if !ok {
			continue
		}
		condition := managedClusterCondition{}
		condition.typeName, _ = fields["type"].(string)
		condition.status, _ = fields["status"].(string)
		condition.reason, _ = fields["reason"].(string)
		condition.message, _ = fields["message"].(string)
		conditions = append(conditions, condition)
	}
	return conditions
}

func managedClusterClaimValue(object *unstructured.Unstructured, name string) string {
	values, found, err := unstructured.NestedSlice(object.Object, "status", "clusterClaims")
	if err != nil || !found {
		return ""
	}
	for _, value := range values {
		fields, ok := value.(map[string]any)
		if !ok {
			continue
		}
		claimName, _ := fields["name"].(string)
		if claimName == name {
			claimValue, _ := fields["value"].(string)
			return claimValue
		}
	}
	return ""
}

func managedClusterAvailableCondition(conditions []managedClusterCondition) string {
	for _, condition := range conditions {
		if condition.typeName == "ManagedClusterConditionAvailable" || condition.typeName == "Available" {
			return condition.status
		}
	}
	return ""
}

func managedClusterConditionTrue(conditions []managedClusterCondition, names ...string) bool {
	for _, condition := range conditions {
		for _, name := range names {
			if condition.typeName == name && strings.EqualFold(condition.status, "True") {
				return true
			} else if condition.typeName == name {
				return false
			}
		}
	}
	return false
}

func managedClusterLifecycleState(object *unstructured.Unstructured, conditions []managedClusterCondition) (privatev1.ManagedClusterState, string) {
	if object.GetDeletionTimestamp() != nil {
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_DETACHING, ""
	}
	if len(conditions) == 0 {
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED, ""
	}
	if !managedClusterConditionTrue(conditions, "HubAcceptedManagedCluster") {
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_NOT_ACCEPTED, managedClusterConditionMessage(conditions, "HubAcceptedManagedCluster")
	}
	if !managedClusterConditionTrue(conditions, "ManagedClusterJoined", "Joined") {
		for _, condition := range conditions {
			if condition.typeName != "ManagedClusterImportSucceeded" || !strings.EqualFold(condition.status, "False") {
				continue
			}
			switch condition.reason {
			case "ManagedClusterImporting":
				return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORTING, condition.message
			case "ManagedClusterImportFailed":
				return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORT_FAILED, condition.message
			}
		}
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_PENDING_IMPORT, managedClusterConditionMessage(conditions, "ManagedClusterImportSucceeded", "ManagedClusterJoined", "Joined")
	}
	available := managedClusterAvailableCondition(conditions)
	switch {
	case strings.EqualFold(available, "True"):
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, managedClusterConditionMessage(conditions, "ManagedClusterConditionAvailable", "Available")
	case strings.EqualFold(available, "False"):
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_OFFLINE, managedClusterConditionMessage(conditions, "ManagedClusterConditionAvailable", "Available")
	default:
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNKNOWN, managedClusterConditionMessage(conditions, "ManagedClusterConditionAvailable", "Available")
	}
}

func managedClusterConditionMessage(conditions []managedClusterCondition, names ...string) string {
	for _, condition := range conditions {
		for _, name := range names {
			if condition.typeName == name {
				return condition.message
			}
		}
	}
	return ""
}

func managedClusterObservedLocation(annotations map[string]string, region, platform string) *privatev1.MaasManagedClusterLocation {
	location := privatev1.MaasManagedClusterLocation_builder{
		SiteName: strings.TrimSpace(annotations[maasSiteNameAnnotation]),
		Region:   region,
		Source:   "NONE",
	}.Build()
	latitude, longitude, hasAnnotations, problem := managedClusterAnnotationCoordinates(annotations)
	if problem != "" {
		location.Problem = problem
		return location
	}
	if hasAnnotations {
		location.SetLatitude(latitude)
		location.SetLongitude(longitude)
		location.Source = "ANNOTATIONS"
		return location
	}
	if point, exists := maasCloudRegionPoint(platform, region); exists {
		location.SetLatitude(point.lat)
		location.SetLongitude(point.lon)
		location.Source = "CLOUD_REGION"
	}
	return location
}

func managedClusterAnnotationCoordinates(annotations map[string]string) (latitude, longitude float64, set bool, problem string) {
	rawLatitude := strings.TrimSpace(annotations[maasLatitudeAnnotation])
	rawLongitude := strings.TrimSpace(annotations[maasLongitudeAnnotation])
	if rawLatitude == "" && rawLongitude == "" {
		return 0, 0, false, ""
	}

	var problems []string
	switch {
	case rawLatitude == "":
		problems = append(problems, fmt.Sprintf("%s is set but %s is not; set both or neither", maasLongitudeAnnotation, maasLatitudeAnnotation))
	case rawLongitude == "":
		problems = append(problems, fmt.Sprintf("%s is set but %s is not; set both or neither", maasLatitudeAnnotation, maasLongitudeAnnotation))
	}

	latitude, latitudeNumber := parseManagedClusterCoordinate(rawLatitude)
	longitude, longitudeNumber := parseManagedClusterCoordinate(rawLongitude)
	for _, coordinate := range []struct {
		key, raw string
		valid    bool
	}{{maasLatitudeAnnotation, rawLatitude, latitudeNumber}, {maasLongitudeAnnotation, rawLongitude, longitudeNumber}} {
		if coordinate.raw != "" && !coordinate.valid {
			problems = append(problems, fmt.Sprintf("%s %s is not a decimal number of degrees, such as 40.7128 or -74.006", coordinate.key, quoteMaaSCoordinate(coordinate.raw)))
		}
	}

	latitudeInRange := latitudeNumber && math.Abs(latitude) <= 90
	longitudeInRange := longitudeNumber && math.Abs(longitude) <= 180
	if latitudeNumber && longitudeNumber && !latitudeInRange && math.Abs(latitude) <= 180 && math.Abs(longitude) <= 90 {
		problems = append(problems, fmt.Sprintf("%s %s and %s %s look swapped: latitude must be within -90..90 and longitude within -180..180",
			maasLatitudeAnnotation, quoteMaaSCoordinate(rawLatitude), maasLongitudeAnnotation, quoteMaaSCoordinate(rawLongitude)))
	} else {
		if latitudeNumber && !latitudeInRange {
			problems = append(problems, fmt.Sprintf("%s %s is outside -90..90", maasLatitudeAnnotation, quoteMaaSCoordinate(rawLatitude)))
		}
		if longitudeNumber && !longitudeInRange {
			problems = append(problems, fmt.Sprintf("%s %s is outside -180..180", maasLongitudeAnnotation, quoteMaaSCoordinate(rawLongitude)))
		}
	}
	if len(problems) != 0 {
		return 0, 0, false, strings.Join(problems, "; ")
	}
	return latitude, longitude, true, ""
}

func parseManagedClusterCoordinate(value string) (float64, bool) {
	if !decimalCoordinatePattern.MatchString(value) {
		return 0, false
	}
	coordinate, err := strconv.ParseFloat(value, 64)
	if err != nil && !math.IsInf(coordinate, 0) {
		return 0, false
	}
	if coordinate == 0 {
		coordinate = 0
	}
	return coordinate, true
}

const maxQuotedMaaSCoordinateRunes = 40

func quoteMaaSCoordinate(value string) string {
	runes := []rune(value)
	if len(runes) > maxQuotedMaaSCoordinateRunes {
		return strconv.Quote(string(runes[:maxQuotedMaaSCoordinateRunes])) + "..."
	}
	return strconv.Quote(value)
}

func kubernetesMaaSSpokeStatus(status *privatev1.MaasSpokeStatus) *v1alpha1.MaaSSpokeStatus {
	if status == nil {
		return nil
	}
	managedCluster := status.GetManagedCluster()
	if managedCluster == nil {
		return &v1alpha1.MaaSSpokeStatus{}
	}
	result := &v1alpha1.MaaSManagedClusterStatus{
		KubernetesVersion: managedCluster.GetKubernetesVersion(), Capacity: maps.Clone(managedCluster.GetCapacity()), Allocatable: maps.Clone(managedCluster.GetAllocatable()),
		State: kubernetesManagedClusterState(managedCluster.GetState()), StateMessage: managedCluster.GetStateMessage(),
		AIGridMember: managedCluster.GetAiGridMember(), Role: managedCluster.GetRole(), Site: managedCluster.GetSite(),
		LocationLabel: managedCluster.GetLocationLabel(), Provisioning: managedCluster.GetProvisioning(),
		Platform: managedCluster.GetPlatform(), Product: managedCluster.GetProduct(), ConsoleURL: managedCluster.GetConsoleUrl(),
		OpenShiftVersion: managedCluster.GetOpenshiftVersion(), OpenShiftVersionClaim: managedCluster.GetOpenshiftVersionClaim(),
		MonitoringAPIServerURL: managedCluster.GetMonitoringApiServerUrl(),
		Identity:               managedCluster.GetIdentity(),
	}
	if managedCluster.GetCreationTimestamp() != nil {
		created := metav1.NewTime(managedCluster.GetCreationTimestamp().AsTime())
		result.CreationTimestamp = &created
	}
	if location := managedCluster.GetLocation(); location != nil {
		result.Location = &v1alpha1.MaaSManagedClusterLocation{
			SiteName: location.GetSiteName(), Source: location.GetSource(), Problem: location.GetProblem(), Region: location.GetRegion(),
		}
		if location.HasLatitude() && finiteMaaSCoordinate(location.GetLatitude()) {
			latitude := location.GetLatitude()
			result.Location.Latitude = &latitude
		}
		if location.HasLongitude() && finiteMaaSCoordinate(location.GetLongitude()) {
			longitude := location.GetLongitude()
			result.Location.Longitude = &longitude
		}
	}
	result.GPUs = kubernetesMaaSGPUs(managedCluster.GetGpus())
	return &v1alpha1.MaaSSpokeStatus{ManagedCluster: result}
}

func kubernetesManagedClusterState(state privatev1.ManagedClusterState) string {
	name, ok := privatev1.ManagedClusterState_name[int32(state)]
	if !ok {
		return ""
	}
	return strings.TrimPrefix(name, "MANAGED_CLUSTER_STATE_")
}

func privateManagedClusterState(state string) privatev1.ManagedClusterState {
	name := strings.TrimPrefix(state, "MANAGED_CLUSTER_STATE_")
	value, ok := privatev1.ManagedClusterState_value["MANAGED_CLUSTER_STATE_"+name]
	if !ok {
		return privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED
	}
	return privatev1.ManagedClusterState(value)
}

func privateMaaSSpokeStatus(status *v1alpha1.MaaSSpokeStatus) *privatev1.MaasSpokeStatus {
	if status == nil {
		return nil
	}
	managedCluster := status.ManagedCluster
	if managedCluster == nil {
		return privatev1.MaasSpokeStatus_builder{}.Build()
	}
	result := privatev1.MaasManagedClusterStatus_builder{
		Identity: managedCluster.Identity, AiGridMember: managedCluster.AIGridMember,
		KubernetesVersion: managedCluster.KubernetesVersion, Capacity: maps.Clone(managedCluster.Capacity), Allocatable: maps.Clone(managedCluster.Allocatable),
		State: privateManagedClusterState(managedCluster.State), StateMessage: managedCluster.StateMessage,
		Role: managedCluster.Role, Site: managedCluster.Site, LocationLabel: managedCluster.LocationLabel, Provisioning: managedCluster.Provisioning,
		Platform: managedCluster.Platform, Product: managedCluster.Product, ConsoleUrl: managedCluster.ConsoleURL,
		OpenshiftVersion: managedCluster.OpenShiftVersion, OpenshiftVersionClaim: managedCluster.OpenShiftVersionClaim,
		MonitoringApiServerUrl: managedCluster.MonitoringAPIServerURL,
	}.Build()
	if managedCluster.CreationTimestamp != nil {
		result.SetCreationTimestamp(timestamppb.New(managedCluster.CreationTimestamp.Time))
	}
	if managedCluster.Location != nil {
		location := privatev1.MaasManagedClusterLocation_builder{
			SiteName: managedCluster.Location.SiteName, Source: managedCluster.Location.Source, Problem: managedCluster.Location.Problem, Region: managedCluster.Location.Region,
		}.Build()
		if managedCluster.Location.Latitude != nil && finiteMaaSCoordinate(*managedCluster.Location.Latitude) {
			location.SetLatitude(*managedCluster.Location.Latitude)
		}
		if managedCluster.Location.Longitude != nil && finiteMaaSCoordinate(*managedCluster.Location.Longitude) {
			location.SetLongitude(*managedCluster.Location.Longitude)
		}
		result.SetLocation(location)
	}
	result.Gpus = privateMaaSGPUs(managedCluster.GPUs)
	return privatev1.MaasSpokeStatus_builder{ManagedCluster: result}.Build()
}

func finiteMaaSCoordinate(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func kubernetesMaaSGPUs(input *privatev1.MaasGPUInventory) *v1alpha1.MaaSGPUInventory {
	if input == nil {
		return nil
	}
	result := &v1alpha1.MaaSGPUInventory{Total: input.GetTotal(), NodeCount: input.GetNodeCount()}
	if input.GetObservedAt() != nil {
		observedAt := metav1.NewTime(input.GetObservedAt().AsTime())
		result.ObservedAt = &observedAt
	}
	for _, item := range input.GetConfigurations() {
		result.Configurations = append(result.Configurations, v1alpha1.MaaSGPUConfiguration{
			Product: item.GetProduct(), MemoryMiB: item.GetMemoryMib(), GPUsPerNode: item.GetGpusPerNode(),
			NodeCount: item.GetNodeCount(), Sharing: kubernetesMaaSGPUSharing(item.GetSharing()),
		})
	}
	for _, item := range input.GetNodes() {
		result.Nodes = append(result.Nodes, v1alpha1.MaaSGPUNode{
			Name: item.GetName(), Vendor: item.GetVendor(), Product: item.GetProduct(), Count: item.GetCount(), MemoryMiB: item.GetMemoryMib(),
			Family: item.GetFamily(), ComputeCapability: item.GetComputeCapability(), DriverVersion: item.GetDriverVersion(),
			CUDARuntimeVersion: item.GetCudaRuntimeVersion(), Sharing: kubernetesMaaSGPUSharing(item.GetSharing()),
			InstanceType: item.GetInstanceType(), Ready: item.GetReady(),
		})
	}
	return boundedMaaSGPUInventory(result)
}

// Keep GPU detail below the API server's object-size budget. Omit per-node
// details first, then configurations if necessary, while retaining totals.
func boundedMaaSGPUInventory(inventory *v1alpha1.MaaSGPUInventory) *v1alpha1.MaaSGPUInventory {
	fits := func() bool {
		data, err := json.Marshal(inventory)
		return err == nil && len(data) <= maxMaaSGPUInventoryBytes
	}
	if fits() {
		return inventory
	}

	inventory.Nodes = nil
	if !fits() {
		inventory.Configurations = nil
	}
	return inventory
}

func privateMaaSGPUs(input *v1alpha1.MaaSGPUInventory) *privatev1.MaasGPUInventory {
	if input == nil {
		return nil
	}
	result := privatev1.MaasGPUInventory_builder{Total: input.Total, NodeCount: input.NodeCount}.Build()
	if input.ObservedAt != nil {
		result.SetObservedAt(timestamppb.New(input.ObservedAt.Time))
	}
	for _, item := range input.Configurations {
		result.Configurations = append(result.Configurations, privatev1.MaasGPUConfiguration_builder{
			Product: item.Product, MemoryMib: item.MemoryMiB, GpusPerNode: item.GPUsPerNode,
			NodeCount: item.NodeCount, Sharing: privateMaaSGPUSharing(item.Sharing),
		}.Build())
	}
	for _, item := range input.Nodes {
		result.Nodes = append(result.Nodes, privatev1.MaasGPUNode_builder{
			Name: item.Name, Vendor: item.Vendor, Product: item.Product, Count: item.Count, MemoryMib: item.MemoryMiB,
			Family: item.Family, ComputeCapability: item.ComputeCapability, DriverVersion: item.DriverVersion,
			CudaRuntimeVersion: item.CUDARuntimeVersion, Sharing: privateMaaSGPUSharing(item.Sharing),
			InstanceType: item.InstanceType, Ready: item.Ready,
		}.Build())
	}
	return result
}

func kubernetesMaaSGPUSharing(input *privatev1.MaasGPUSharing) *v1alpha1.MaaSGPUSharing {
	if input == nil {
		return nil
	}
	return &v1alpha1.MaaSGPUSharing{Strategy: input.GetStrategy(), Replicas: input.GetReplicas(), MIGStrategy: input.GetMigStrategy()}
}

func privateMaaSGPUSharing(input *v1alpha1.MaaSGPUSharing) *privatev1.MaasGPUSharing {
	if input == nil {
		return nil
	}
	return privatev1.MaasGPUSharing_builder{
		Strategy: input.Strategy, Replicas: input.Replicas, MigStrategy: input.MIGStrategy,
	}.Build()
}
