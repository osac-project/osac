/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestSetManagedClusterObservationPersistsNormalizedUIFields(t *testing.T) {
	object := testIdentityManagedCluster("identity-123", map[string]any{
		aiGridEnabledLabel: "true", aiGridRoleLabel: "inference", maasSiteLabel: "ashburn",
		maasLocationLabel: "us-east", maasOpenShiftVersionLabel: "4.17.3",
	})
	object.SetAnnotations(map[string]string{
		maasSiteNameAnnotation: "Ashburn DC1", maasLatitudeAnnotation: "39.04", maasLongitudeAnnotation: "-77.49",
	})
	created := metav1.NewTime(time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC))
	object.SetCreationTimestamp(created)
	require.NoError(t, unstructured.SetNestedStringMap(object.Object, map[string]string{
		"cpu": "68", "memory": "273509824Ki", "nvidia.com/gpu": "4", "pods": "250",
	}, "status", "capacity"))
	require.NoError(t, unstructured.SetNestedStringMap(object.Object, map[string]string{
		"cpu": "65", "memory": "264506816Ki", "nvidia.com/gpu": "4", "pods": "250",
	}, "status", "allocatable"))
	require.NoError(t, unstructured.SetNestedField(object.Object, "v1.30.4", "status", "version", "kubernetes"))
	require.NoError(t, unstructured.SetNestedSlice(object.Object, []any{
		map[string]any{"name": managedClusterIdentityClaim, "value": "identity-123"},
		map[string]any{"name": claimRegion, "value": "us-east-1"},
		map[string]any{"name": claimPlatform, "value": "AWS"},
		map[string]any{"name": claimProduct, "value": "OpenShift"},
		map[string]any{"name": claimConsoleURL, "value": "https://console.example.com"},
		map[string]any{"name": claimOpenShiftVersion, "value": "4.17"},
		map[string]any{"name": claimAPIServerURL, "value": "https://api.example.com:6443"},
	}, "status", "clusterClaims"))
	require.NoError(t, unstructured.SetNestedSlice(object.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
		map[string]any{"type": "ManagedClusterJoined", "status": "True"},
		map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "message": "Managed cluster is available"},
	}, "status", "conditions"))

	status := privatev1.WorkloadClusterStatus_builder{}.Build()
	gpus := privatev1.MaasGPUInventory_builder{Total: 4, NodeCount: 2}.Build()
	provisioning := "Compliant"
	require.NoError(t, setManagedClusterObservation(status, object, gpus, &provisioning))
	observed := status.GetMaasSpokeStatus().GetManagedCluster()

	require.Equal(t, "identity-123", observed.GetIdentity())
	require.True(t, observed.GetAiGridMember())
	require.Equal(t, "inference", observed.GetRole())
	require.Equal(t, "ashburn", observed.GetSite())
	require.Equal(t, "us-east", observed.GetLocationLabel())
	require.Equal(t, "Compliant", observed.GetProvisioning())
	require.Equal(t, privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, observed.GetState())
	require.Equal(t, "Managed cluster is available", observed.GetStateMessage())
	require.Equal(t, "v1.30.4", observed.GetKubernetesVersion())
	require.Equal(t, "4.17.3", observed.GetOpenshiftVersion())
	require.Equal(t, "AWS", observed.GetPlatform())
	require.Equal(t, "OpenShift", observed.GetProduct())
	require.Equal(t, "https://console.example.com", observed.GetConsoleUrl())
	require.Equal(t, "4.17", observed.GetOpenshiftVersionClaim())
	require.Equal(t, "https://api.example.com:6443", observed.GetMonitoringApiServerUrl())
	require.Equal(t, map[string]string{"cpu": "68", "memory": "273509824Ki", "nvidia.com/gpu": "4"}, observed.GetCapacity())
	require.Equal(t, map[string]string{"cpu": "65", "memory": "264506816Ki"}, observed.GetAllocatable())
	require.NotContains(t, observed.GetCapacity(), "pods")
	require.NotContains(t, observed.GetAllocatable(), "pods")
	require.Equal(t, created.Unix(), observed.GetCreationTimestamp().AsTime().Unix())
	require.Equal(t, int32(4), observed.GetGpus().GetTotal())
	require.Equal(t, "Ashburn DC1", observed.GetLocation().GetSiteName())
	require.Equal(t, "ANNOTATIONS", observed.GetLocation().GetSource())
	require.Equal(t, "us-east-1", observed.GetLocation().GetRegion())
	require.Equal(t, 39.04, observed.GetLocation().GetLatitude())
	require.Equal(t, -77.49, observed.GetLocation().GetLongitude())
	// The raw labels, annotations, claims, conditions and resource version are inputs to these values,
	// not part of the persisted MaaS observation.
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("labels"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("annotations"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("available"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("joined"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("conditions"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("cluster_claims"))
	require.Nil(t, observed.ProtoReflect().Descriptor().Fields().ByName("resource_version"))
	require.Nil(t, privatev1.MaasGPUConfiguration_builder{}.Build().ProtoReflect().Descriptor().Fields().ByName("vendor"))
	require.Nil(t, privatev1.MaasGPUSharing_builder{}.Build().ProtoReflect().Descriptor().Fields().ByName("mig_capable"))
	roundTrip := privateMaaSSpokeStatus(kubernetesMaaSSpokeStatus(status.GetMaasSpokeStatus()))
	require.True(t, proto.Equal(status.GetMaasSpokeStatus(), roundTrip), "Fulfillment feedback preserves normalized MaaS status")
}

func TestKubernetesMaaSGPUInventoryBoundsDetailsAndKeepsSummary(t *testing.T) {
	const nodeCount = 5000
	inventory := privatev1.MaasGPUInventory_builder{Total: nodeCount, NodeCount: nodeCount}.Build()
	inventory.SetObservedAt(timestamppb.New(time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)))
	inventory.SetConfigurations([]*privatev1.MaasGPUConfiguration{
		privatev1.MaasGPUConfiguration_builder{Product: "NVIDIA GPU", NodeCount: nodeCount}.Build(),
	})
	nodes := make([]*privatev1.MaasGPUNode, 0, nodeCount)
	for i := 0; i < nodeCount; i++ {
		nodes = append(nodes, privatev1.MaasGPUNode_builder{
			Name:   fmt.Sprintf("node-%04d-%s", i, strings.Repeat("n", 200)),
			Vendor: "NVIDIA", Product: strings.Repeat("p", 60), DriverVersion: strings.Repeat("v", 60),
		}.Build())
	}
	inventory.SetNodes(nodes)

	observed := kubernetesMaaSGPUs(inventory)
	serialized, err := json.Marshal(observed)
	require.NoError(t, err)
	require.LessOrEqual(t, len(serialized), maxMaaSGPUInventoryBytes)
	require.Equal(t, int32(nodeCount), observed.Total)
	require.Equal(t, int32(nodeCount), observed.NodeCount)
	require.Equal(t, int32(nodeCount), observed.Configurations[0].NodeCount)
	require.Equal(t, inventory.GetObservedAt().AsTime(), observed.ObservedAt.Time)
	require.Less(t, len(observed.Nodes), nodeCount,
		"optional node detail is truncated when the full inventory exceeds the status budget")
}

func TestMaaSGPUInventoryObservationTimeRoundTrips(t *testing.T) {
	observedAt := metav1.NewTime(time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC))
	inventory := &v1alpha1.MaaSGPUInventory{Total: 3, ObservedAt: &observedAt}

	roundTrip := kubernetesMaaSGPUs(privateMaaSGPUs(inventory))
	require.Equal(t, inventory, roundTrip)
}

func TestSetManagedClusterObservationRejectsMalformedKubernetesVersion(t *testing.T) {
	object := testIdentityManagedCluster("identity-123", nil)
	require.NoError(t, unstructured.SetNestedField(object.Object, int64(130), "status", "version", "kubernetes"))
	status := privatev1.WorkloadClusterStatus_builder{}.Build()
	status.SetMaasSpokeStatus(privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
		Identity: "old-identity", KubernetesVersion: "v1.old",
	}.Build()}.Build())

	emptyProvisioning := ""
	err := setManagedClusterObservation(status, object, nil, &emptyProvisioning)

	require.ErrorContains(t, err, "read ManagedCluster Kubernetes version")
	require.Equal(t, "identity-123", status.GetMaasSpokeStatus().GetManagedCluster().GetIdentity())
	require.Empty(t, status.GetMaasSpokeStatus().GetManagedCluster().GetKubernetesVersion(),
		"malformed input replaces the previous nested snapshot with an empty version instead of retaining stale data")
}

func TestSetManagedClusterObservationAllowsMissingKubernetesVersion(t *testing.T) {
	object := testIdentityManagedCluster("identity-123", nil)
	status := privatev1.WorkloadClusterStatus_builder{}.Build()

	emptyProvisioning := ""
	require.NoError(t, setManagedClusterObservation(status, object, nil, &emptyProvisioning))
	require.Empty(t, status.GetMaasSpokeStatus().GetManagedCluster().GetKubernetesVersion())
}

func TestLegacyManagedClusterIdentityMovesIntoMaaSSpokeStatus(t *testing.T) {
	//nolint:staticcheck // Exercise upgrading from the legacy CRD status shape.
	legacy := v1alpha1.WorkloadClusterStatus{ManagedClusterIdentity: "pinned-identity"}
	require.Equal(t, "pinned-identity", observedManagedClusterIdentity(legacy))

	privateStatus := privateWorkloadClusterStatus(legacy)
	require.Equal(t, "pinned-identity", registeredManagedClusterIdentity(privateStatus))

	migrated := kubernetesWorkloadClusterStatus(privateStatus)
	require.Equal(t, "pinned-identity", observedManagedClusterIdentity(migrated))
	require.Empty(t, legacyManagedClusterIdentity(migrated), "the legacy field is cleared after conversion")
}

func TestManagedClusterLifecycleStateMatchesBackend(t *testing.T) {
	tests := []struct {
		name       string
		conditions []any
		deleting   bool
		wantState  privatev1.ManagedClusterState
		wantMsg    string
	}{
		{
			name: "ready",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "message": "available"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, wantMsg: "available",
		},
		{
			name: "joined and available remain ready while import condition is false",
			conditions: []any{
				map[string]any{"type": "ManagedClusterImportSucceeded", "status": "False", "reason": "ManagedClusterImporting"},
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "message": "available"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, wantMsg: "available",
		},
		{
			name: "importing",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "False"},
				map[string]any{"type": "ManagedClusterImportSucceeded", "status": "False", "reason": "ManagedClusterImporting", "message": "importing"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORTING, wantMsg: "importing",
		},
		{
			name: "import failed",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterImportSucceeded", "status": "False", "reason": "ManagedClusterImportFailed", "message": "import failed"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORT_FAILED, wantMsg: "import failed",
		},
		{
			name: "detaching takes precedence over all conditions", deleting: true,
			conditions: []any{
				map[string]any{"type": "ManagedClusterImportSucceeded", "message": "previous import failure"},
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_DETACHING,
		},
		{name: "detaching without conditions", deleting: true, wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_DETACHING},
		{name: "no conditions", wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED},
		{
			name: "hub rejected the cluster",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "message": "denied"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_NOT_ACCEPTED, wantMsg: "denied",
		},
		{
			name:       "missing hub acceptance is not accepted",
			conditions: []any{map[string]any{"type": "ManagedClusterJoined", "status": "True"}},
			wantState:  privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_NOT_ACCEPTED,
		},
		{
			name: "accepted and waiting for import",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterImportSucceeded", "status": "False", "reason": "ManagedClusterWaitForImporting", "message": "waiting"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_PENDING_IMPORT, wantMsg: "waiting",
		},
		{
			name:       "accepted without join condition is pending import",
			conditions: []any{map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"}},
			wantState:  privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_PENDING_IMPORT,
		},
		{
			name: "offline",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "False", "message": "offline"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_OFFLINE, wantMsg: "offline",
		},
		{
			name: "unknown when availability is missing",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNKNOWN,
		},
		{
			name: "first availability condition wins",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"},
				map[string]any{"type": "ManagedClusterJoined", "status": "True"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "False", "message": "first"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "message": "second"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_OFFLINE, wantMsg: "first",
		},
		{
			name: "condition values are case insensitive and spec acceptance is not consulted",
			conditions: []any{
				map[string]any{"type": "HubAcceptedManagedCluster", "status": "true"},
				map[string]any{"type": "ManagedClusterJoined", "status": "true"},
				map[string]any{"type": "ManagedClusterConditionAvailable", "status": "true"},
			},
			wantState: privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			object := testIdentityManagedCluster("", nil)
			require.NoError(t, unstructured.SetNestedSlice(object.Object, test.conditions, "status", "conditions"))
			if test.deleting {
				now := metav1.Now()
				object.SetDeletionTimestamp(&now)
			}
			state, message := managedClusterLifecycleState(object, managedClusterConditions(object))
			require.Equal(t, test.wantState, state)
			require.Equal(t, test.wantMsg, message)
		})
	}
}

func TestManagedClusterStateMatchesAIGridEnumAndKubernetesStatus(t *testing.T) {
	for _, test := range []struct {
		state privatev1.ManagedClusterState
		value string
	}{
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNSPECIFIED, "UNSPECIFIED"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_READY, "READY"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_OFFLINE, "OFFLINE"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_UNKNOWN, "UNKNOWN"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_PENDING_IMPORT, "PENDING_IMPORT"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORTING, "IMPORTING"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_IMPORT_FAILED, "IMPORT_FAILED"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_NOT_ACCEPTED, "NOT_ACCEPTED"},
		{privatev1.ManagedClusterState_MANAGED_CLUSTER_STATE_DETACHING, "DETACHING"},
	} {
		t.Run(test.value, func(t *testing.T) {
			require.Equal(t, "MANAGED_CLUSTER_STATE_"+test.value, test.state.String())
			require.Equal(t, test.value, kubernetesManagedClusterState(test.state))
			require.Equal(t, test.state, privateManagedClusterState(test.value))
		})
	}
}

func TestManagedClusterObservedLocationMatchesBackend(t *testing.T) {
	for _, test := range []struct {
		name        string
		annotations map[string]string
		region      string
		platform    string
		source      string
		siteName    string
		latitude    float64
		longitude   float64
		coordinates bool
		problem     bool
	}{
		{name: "no location", source: "NONE"},
		{name: "site name without coordinates", annotations: map[string]string{maasSiteNameAnnotation: " West DC1 "}, siteName: "West DC1", source: "NONE"},
		{name: "valid annotation coordinates", annotations: map[string]string{maasLatitudeAnnotation: " 47.6 ", maasLongitudeAnnotation: "-122.3"}, source: "ANNOTATIONS", latitude: 47.6, longitude: -122.3, coordinates: true},
		{name: "known AWS region fallback", region: "us-east-2", platform: "AWS", source: "CLOUD_REGION", latitude: 39.96, longitude: -83, coordinates: true},
		{name: "Azure France Central region fallback", region: "francecentral", platform: "Azure", source: "CLOUD_REGION", latitude: 48.86, longitude: 2.35, coordinates: true},
		{name: "GCE uses the GCP region table", region: "europe-west4", platform: "GCE", source: "CLOUD_REGION", latitude: 53.44, longitude: 6.83, coordinates: true},
		{name: "annotations override region fallback", annotations: map[string]string{maasLatitudeAnnotation: "47.6", maasLongitudeAnnotation: "-122.3"}, region: "us-east-2", platform: "AWS", source: "ANNOTATIONS", latitude: 47.6, longitude: -122.3, coordinates: true},
		{name: "unknown region", region: "unknown-region", platform: "AWS", source: "NONE"},
		{name: "region without platform", region: "us-east-2", source: "NONE"},
		{name: "incomplete annotations do not fall back", annotations: map[string]string{maasLatitudeAnnotation: "47.6"}, region: "us-east-2", platform: "AWS", source: "NONE", problem: true},
		{name: "exponent is not a plain decimal", annotations: map[string]string{maasLatitudeAnnotation: "4.76e1", maasLongitudeAnnotation: "-122.3"}, region: "us-east-2", platform: "AWS", source: "NONE", problem: true},
		{name: "swapped coordinates are reported", annotations: map[string]string{maasLatitudeAnnotation: "151.2", maasLongitudeAnnotation: "-33.8"}, source: "NONE", problem: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			location := managedClusterObservedLocation(test.annotations, test.region, test.platform)
			require.Equal(t, test.source, location.GetSource())
			require.Equal(t, test.siteName, location.GetSiteName())
			require.Equal(t, test.region, location.GetRegion())
			require.Equal(t, test.problem, location.GetProblem() != "")
			require.Equal(t, test.coordinates, location.HasLatitude())
			require.Equal(t, test.coordinates, location.HasLongitude())
			if test.coordinates {
				require.Equal(t, test.latitude, location.GetLatitude())
				require.Equal(t, test.longitude, location.GetLongitude())
			}
		})
	}
}

func TestManagedClusterObservedLocationRequiresDecimalCoordinates(t *testing.T) {
	for _, test := range []struct {
		name      string
		latitude  string
		longitude string
		wantError bool
	}{
		{name: "decimal", latitude: "40.7", longitude: "-74.0"},
		{name: "decimal exponent", latitude: "4.07e1", longitude: "-7.4E1", wantError: true},
		{name: "hexadecimal", latitude: "0x1p5", longitude: "-74", wantError: true},
		{name: "incomplete exponent", latitude: "40.7e", longitude: "-74", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			location := managedClusterObservedLocation(map[string]string{
				maasLatitudeAnnotation: test.latitude, maasLongitudeAnnotation: test.longitude,
			}, "", "")
			if test.wantError {
				require.NotEmpty(t, location.GetProblem())
				require.Equal(t, "NONE", location.GetSource())
				return
			}
			require.Empty(t, location.GetProblem())
			require.Equal(t, "ANNOTATIONS", location.GetSource())
		})
	}
}

func TestManagedClusterObservedLocationFallsBackToKnownCloudRegion(t *testing.T) {
	location := managedClusterObservedLocation(nil, "us-east-2", "AWS")
	require.Equal(t, "CLOUD_REGION", location.GetSource())
	require.Equal(t, "us-east-2", location.GetRegion())
	require.Equal(t, 39.96, location.GetLatitude())
	require.Equal(t, -83.0, location.GetLongitude())
}

func TestReadMaaSProvisioningFromReadyPolicy(t *testing.T) {
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1",
		"kind":       "Policy",
		"metadata":   map[string]any{"namespace": maasReadyPolicyNamespace, "name": maasReadyPolicyName},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "ready", "compliant": "Compliant"},
			map[string]any{"clustername": "pending", "compliant": "UnknownCompliantValue"},
			map[string]any{"clustername": "not-ready", "compliant": "NonCompliant"},
			map[string]any{"compliant": "Compliant"},
			"malformed entry",
		}},
	}}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		maasPolicyGVR: "PolicyList",
	}, policy)

	got, err := readMaaSProvisioning(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"ready": "Compliant", "pending": "Pending", "not-ready": "NonCompliant",
	}, got)

	missingPolicy := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		maasPolicyGVR: "PolicyList",
	})
	got, err = readMaaSProvisioning(context.Background(), missingPolicy)
	require.NoError(t, err)
	require.Empty(t, got, "a missing optional ready Policy leaves provisioning unset")
}
