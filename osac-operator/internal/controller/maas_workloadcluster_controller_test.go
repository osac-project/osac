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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientfeatures "k8s.io/client-go/features"
	clientfeaturestesting "k8s.io/client-go/features/testing"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestEligibleForDiscovery(t *testing.T) {
	for _, test := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{name: "inference", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "inference"}, want: true},
		{name: "ingress", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "ingress"}, want: true},
		{name: "combined", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "combined"}, want: true},
		{name: "disabled", labels: map[string]string{aiGridEnabledLabel: "false", aiGridRoleLabel: "inference"}},
		{name: "missing role", labels: map[string]string{aiGridEnabledLabel: "true"}},
		{name: "unknown role", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "hub"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, eligibleForDiscovery(test.labels))
		})
	}
}

func TestAutoSpokeNameIsDNSLabelAndStable(t *testing.T) {
	name := autoSpokeName("maas-hub-id", strings.Repeat("cluster-name-", 20))
	require.LessOrEqual(t, len(name), 63)
	require.Regexp(t, regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`), name)
	require.Equal(t, name, autoSpokeName("maas-hub-id", strings.Repeat("cluster-name-", 20)))
	require.NotEqual(t, name, autoSpokeName("another-hub-id", strings.Repeat("cluster-name-", 20)))
}

func TestMatchesManagedClusterSpoke(t *testing.T) {
	for _, test := range []struct {
		name               string
		observedName       string
		managedClusterName string
		registrationName   string
		hubID              string
		want               bool
	}{
		{name: "configured ManagedCluster name", observedName: "acm-spoke", managedClusterName: "acm-spoke", registrationName: "registration", hubID: "hub-1", want: true},
		{name: "registration name fallback", observedName: "registration", registrationName: "registration", hubID: "hub-1", want: true},
		{name: "different hub", observedName: "acm-spoke", managedClusterName: "acm-spoke", registrationName: "registration", hubID: "hub-2"},
		{name: "different ManagedCluster", observedName: "acm-spoke", managedClusterName: "other", registrationName: "registration", hubID: "hub-1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			registration := privatev1.WorkloadCluster_builder{
				Metadata: privatev1.Metadata_builder{Name: test.registrationName}.Build(),
				Spec: privatev1.WorkloadClusterSpec_builder{
					MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
						MaasHub:            privatev1.WorkloadClusterLocalReference_builder{Id: test.hubID}.Build(),
						ManagedClusterName: &test.managedClusterName,
					}.Build(),
				}.Build(),
			}.Build()
			require.Equal(t, test.want, matchesManagedClusterSpoke(registration, "hub-1", test.observedName))
		})
	}
}

func TestManagedClusterAvailability(t *testing.T) {
	for _, tc := range []struct{ reported, want, reason string }{
		{"True", "True", "ManagedClusterAvailable"},
		{"False", "False", "ACMReason"},
		{"Unknown", "Unknown", "ACMReason"},
		{"invalid", "Unknown", "ManagedClusterConditionsMalformed"},
		{"", "Unknown", "ManagedClusterConditionsMalformed"},
	} {
		condition := map[string]any{"type": "ManagedClusterConditionAvailable", "reason": "ACMReason", "message": "ACM message"}
		if tc.reported != "" {
			condition["status"] = tc.reported
		}
		object := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{condition}}}}
		status, reason, message := managedClusterAvailability(object)
		require.Equal(t, tc.want, status)
		require.Equal(t, tc.reason, reason)
		if tc.reported == tc.want {
			require.Equal(t, "ACM message", message)
		}
	}
}

func TestManagedClusterAcceptanceRequiresHubAcceptedCondition(t *testing.T) {
	for _, test := range []struct {
		name       string
		conditions []any
		accepted   bool
		reason     string
	}{
		{name: "accepted", conditions: []any{map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"}}, accepted: true, reason: "HubAccepted"},
		{name: "denied", conditions: []any{map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"}}, reason: "HubClusterAdminDenied"},
		{name: "missing", conditions: []any{map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True"}}, reason: "ManagedClusterAcceptanceMissing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			managedCluster := &unstructured.Unstructured{Object: map[string]any{
				"status": map[string]any{"conditions": test.conditions},
			}}
			accepted, reason, _ := managedClusterAcceptance(managedCluster)
			require.Equal(t, test.accepted, accepted)
			require.Equal(t, test.reason, reason)
		})
	}
}

func TestManagedClusterIdentityReadsIDClaim(t *testing.T) {
	for _, test := range []struct {
		name   string
		claims []any
		want   string
		found  bool
	}{
		{name: "id claim", claims: []any{map[string]any{"name": "id.k8s.io", "value": "cluster-identity-1"}}, want: "cluster-identity-1", found: true},
		{name: "other claim", claims: []any{map[string]any{"name": "product.example/id", "value": "not-the-id"}}},
		{name: "empty id claim", claims: []any{map[string]any{"name": "id.k8s.io", "value": ""}}},
		{name: "missing claims"},
	} {
		t.Run(test.name, func(t *testing.T) {
			object := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"clusterClaims": test.claims}}}
			if test.name == "missing claims" {
				object.Object["status"] = map[string]any{}
			}
			identity, found := managedClusterIdentity(object)
			require.Equal(t, test.want, identity)
			require.Equal(t, test.found, found)
		})
	}
}

func TestUpdateRegistrationObservationBindsIdentityAndAppliesDesiredLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("cluster-identity-1", map[string]any{"owner": "acm"})
	managedCluster.SetResourceVersion("7")
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	var patchBody []byte
	remote.PrependReactor("patch", "managedclusters", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patchBody = action.(k8stesting.PatchAction).GetPatch()
		return false, nil, nil
	})
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	var patchObject map[string]any
	require.NoError(t, json.Unmarshal(patchBody, &patchObject))
	metadataPatch, found, err := unstructured.NestedMap(patchObject, "metadata")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "7", metadataPatch["resourceVersion"], "label changes are bound to the identity-checked ManagedCluster version")
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "cluster-identity-1", stored.Status.ManagedClusterIdentity)
	require.Equal(t, "True", string(projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status))
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, updated.GetLabels())
	// A subsequent observation with the same claim remains normal even if Fulfillment feedback
	// has not populated the registration status yet; the projected CR carries the first identity.
	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, updated))
	require.Equal(t, "True", string(projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status))
}

func TestSpokeRetriesWhenProjectionHasNewerDesiredLabels(t *testing.T) {
	reg := testMaaSSpokeRegistration("spoke", "id")
	kube := projectedSpokeTestClientWithIdentity(t, reg.GetId(), "id")
	cr := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kube.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: reg.GetId()}, cr))
	cr.Spec.MaasSpokeConfig.ManagedClusterLabels["location"] = "east"
	require.NoError(t, kube.Update(t.Context(), cr))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: cr.Namespace}
	err := r.updateRegistrationObservation(t.Context(), testObservationHub(), reg, remote, testIdentityManagedCluster("id", nil))
	require.ErrorContains(t, err, "changed during observation")
	require.Empty(t, remote.Actions())
	require.NoError(t, kube.Get(t.Context(), clnt.ObjectKeyFromObject(cr), cr))
	require.Empty(t, cr.Status.Conditions)
}

func TestUnmanagedHubPreventsPatchingRegisteredSpoke(t *testing.T) {
	reg := testMaaSSpokeRegistration("spoke-id", "identity")
	client := projectedSpokeTestClientWithIdentity(t, reg.GetId(), "identity")
	hub := testObservationHub()
	current := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(hub), current))
	current.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
	require.NoError(t, client.Update(t.Context(), current))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	r := &MaaSWorkloadClusterReconciler{Client: client, namespace: "osac"}
	require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, testIdentityManagedCluster("identity", nil)))
	denied := testIdentityManagedCluster("identity", nil)
	unstructured.RemoveNestedField(denied.Object, "status", "conditions")
	require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, denied))
	_, observed := projectedMaaSTestConditionIfExists(t, client, hub.Namespace, reg.GetId(), "Available")
	require.False(t, observed)
	require.Empty(t, remote.Actions())
}

func TestSpokeOptOutPreventsRemoteLabels(t *testing.T) {
	for _, stage := range []string{"managed", "before binding", "after binding", "already bound"} {
		t.Run(stage, func(t *testing.T) {
			reg := testMaaSSpokeRegistration("spoke", "")
			cr := testProjectedSpoke(reg.GetId(), "")
			hub := testObservationHub()
			if stage == "already bound" {
				reg.GetStatus().SetManagedClusterIdentity("identity")
				cr.Status.ManagedClusterIdentity = "identity"
			}
			if stage == "before binding" {
				cr.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
			}
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha1.AddToScheme(scheme))
			client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, hub).WithStatusSubresource(cr).
				WithInterceptorFuncs(interceptor.Funcs{
					SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
						if err := c.SubResource(sub).Patch(ctx, obj, patch, opts...); err != nil || stage != "after binding" {
							return err
						}
						obj.SetAnnotations(map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged})
						return c.Update(ctx, obj)
					},
				}).Build()
			r := &MaaSWorkloadClusterReconciler{Client: client, projectionReader: client, namespace: cr.Namespace}
			if stage == "already bound" {
				// The cached object is still managed, but the API server has the opt-out.
				live := cr.DeepCopy()
				live.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
				r.projectionReader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(live, hub).Build()
			}
			managedCluster := testIdentityManagedCluster("identity", map[string]any{})
			remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
			require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, managedCluster))
			if stage == "managed" {
				require.Len(t, remote.Actions(), 1)
				require.True(t, remote.Actions()[0].Matches("patch", "managedclusters"))
				return
			}
			require.Empty(t, remote.Actions())
			stored := &v1alpha1.WorkloadCluster{}
			require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(cr), stored))
			require.Empty(t, stored.Status.Conditions)
			if stage == "before binding" {
				require.Empty(t, stored.Status.ManagedClusterIdentity)
			} else {
				require.Equal(t, "identity", stored.Status.ManagedClusterIdentity)
			}
		})
	}
}

func TestUpdateRegistrationObservationRejectsReplacementBeforeApplyingLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("replacement-identity", map[string]any{
		"owner": "replacement", "ai-grid/enabled": "false", "ai-grid/role": "ingress", "location": "east",
	})
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "original-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "original-identity", stored.Status.ManagedClusterIdentity)
	require.Equal(t, "ManagedClusterIdentityMismatch", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Unreachable").Status)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "replacement", "ai-grid/enabled": "false", "ai-grid/role": "ingress", "location": "east",
	}, updated.GetLabels(), "identity mismatch must not patch labels on the replacement ManagedCluster")

	original := testIdentityManagedCluster("original-identity", map[string]any{"owner": "original"})
	original, err = remote.Resource(managedClusterGVR).Update(t.Context(), original, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, original))
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
}

func TestDiscoveredSpokeWithoutRecordedIdentityDoesNotApplyLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	registration.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	managedCluster := testIdentityManagedCluster("unverified", map[string]any{"owner": "acm"})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	client := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Empty(t, remote.Actions())
	require.Equal(t, "ManagedClusterIdentityUnavailable", projectedMaaSTestCondition(t, client, "osac", registration.GetId(), "LabelsReconciled").Reason)
}

func TestUpdateRegistrationObservationWithoutIdentityDoesNotBindOrApplyLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Empty(t, stored.Status.ManagedClusterIdentity)
	require.Equal(t, "ManagedClusterIdentityUnavailable", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())
}

func TestUpdateRegistrationObservationDoesNotReportUnacceptedManagedClusterAvailable(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	managedCluster := testIdentityManagedCluster("replacement-identity", map[string]any{"owner": "acm"})
	conditions, _, err := unstructured.NestedSlice(managedCluster.Object, "status", "conditions")
	require.NoError(t, err)
	conditions[0].(map[string]any)["status"] = "False"
	conditions[0].(map[string]any)["reason"] = "HubClusterAdminDenied"
	conditions[0].(map[string]any)["message"] = "Rejected by hub administrator."
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, conditions, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "pinned-identity", stored.Status.ManagedClusterIdentity)
	require.Equal(t, "HubClusterAdminDenied", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())
}

func TestUpdateRegistrationObservationReportsLabelPatchFailureAndRecovers(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("cluster-identity-1", map[string]any{"owner": "acm"})
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	patchAttempts := 0
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		patchAttempts++
		if patchAttempts == 1 {
			return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("patch denied"))
		}
		if patchAttempts == 2 {
			// Admission accepted the request but stripped a desired label.
			return true, managedCluster.DeepCopy(), nil
		}
		return false, nil, nil
	})
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "patch denied")
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "cluster-identity-1", stored.Status.ManagedClusterIdentity,
		"bind the first observed identity before attempting label mutation")
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Unreachable").Status)
	labelsCondition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionFalse, labelsCondition.Status)
	require.Equal(t, "LabelPatchForbidden", labelsCondition.Reason)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())

	err = reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "did not retain")
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	labelsCondition = projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionTrue, labelsCondition.Status)
	require.Equal(t, "LabelsApplied", labelsCondition.Reason)
	updated, err = remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, updated.GetLabels())
}

func TestLabelPatchTimeoutLeavesTimeToRecordFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), maasReconciliationTimeout)
		defer cancel()
		// Earlier reads have consumed most of this worker attempt.
		time.Sleep(maasReconciliationTimeout - 4*time.Second)
		remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
			restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}))
		require.NoError(t, err)
		reg := testMaaSSpokeRegistration("spoke-id", "identity")
		kube := projectedSpokeTestClient(t, reg.GetId())
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: "osac"}
		err = r.updateRegistrationObservation(ctx, testObservationHub(), reg, remote, testIdentityManagedCluster("identity", nil))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, ctx.Err())
		require.Equal(t, "LabelReconciliationFailed", projectedMaaSTestCondition(t, kube, "osac", reg.GetId(), "LabelsReconciled").Reason)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, "osac", reg.GetId(), "Available"))
	})
}

func testMaaSSpokeRegistration(id, identity string) *privatev1.WorkloadCluster {
	status := privatev1.WorkloadClusterStatus_builder{ManagedClusterIdentity: identity}.Build()
	return privatev1.WorkloadCluster_builder{
		Id: id, Metadata: privatev1.Metadata_builder{Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			Role:                 privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			ManagedClusterLabels: map[string]string{"ai-grid/enabled": "true", "location": "west"},
		}.Build()}.Build(),
		Status: status,
	}.Build()
}

func testIdentityManagedCluster(identity string, labels map[string]any) *unstructured.Unstructured {
	claims := []any{}
	if identity != "" {
		claims = append(claims, map[string]any{"name": managedClusterIdentityClaim, "value": identity})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1",
		"kind":       "ManagedCluster",
		"metadata":   map[string]any{"name": "registered-spoke", "labels": labels},
		"status": map[string]any{"clusterClaims": claims, "conditions": []any{
			map[string]any{"type": "HubAcceptedManagedCluster", "status": "True", "reason": "HubClusterAdminAccepted"},
			map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined", "message": "available"},
		}},
	}}
}

func TestManagedClusterLabelsPatchReconcilesDesiredKeysAndPreservesUnmanagedKeys(t *testing.T) {
	patch := managedClusterLabelsPatch(map[string]string{
		"owner": "provider", "ai-grid/role": "ingress", "ai-grid/stale": "old", "location": "west",
	}, map[string]string{
		"ai-grid/role": "inference", "ai-grid/enabled": "true", "location": "east",
	})
	require.Equal(t, map[string]any{
		"ai-grid/role": "inference", "ai-grid/stale": nil,
		"ai-grid/enabled": "true", "location": "east",
	}, patch)
	require.False(t, isMaaSManagedLabel("owner"))
	require.True(t, isMaaSManagedLabel("ai-grid/unmanaged-by-another-component"))
	require.True(t, isMaaSManagedLabel("location"))
}

func TestManagedClusterLabelsPatchAppliesRequestedEmptyValueToAbsentKey(t *testing.T) {
	patch := managedClusterLabelsPatch(map[string]string{"owner": "provider"}, map[string]string{"location": ""})
	require.Equal(t, map[string]any{"location": ""}, patch)
}

func TestDiscoveryBindsDesiredLabelsToObservedManagedCluster(t *testing.T) {
	client := &maasTestWorkloadClustersClient{registrations: make(map[string]*privatev1.WorkloadCluster)}
	hub := testObservationHub()
	hub.Spec.SourceHub = "source-hub-id"
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	reconciler := &MaaSWorkloadClusterReconciler{Client: kube, WorkloadClustersClient: client}
	ctx := t.Context()
	labels := map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "ingress", "ai-grid/site": "west", "location": "west", "owner": "acm",
	}
	pending := testIdentityManagedCluster("", labels)
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, pending))
	require.Nil(t, client.createRequest)
	unaccepted := testIdentityManagedCluster("untrusted", labels)
	unstructured.RemoveNestedField(unaccepted.Object, "status", "conditions")
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, unaccepted))
	require.Nil(t, client.createRequest)
	managedCluster := testIdentityManagedCluster("original-identity", labels)
	for _, state := range []string{"unmanaged", "recreated", "deleting", "absent"} {
		t.Run(state, func(t *testing.T) {
			current := hub.DeepCopy()
			switch state {
			case "unmanaged":
				current.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
			case "recreated":
				current.UID = "replacement"
			case "deleting":
				now := metav1.Now()
				current.DeletionTimestamp = &now
				current.Finalizers = []string{"example.com/protect"}
			}
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if state != "absent" {
				builder.WithObjects(current)
			}
			reconciler.projectionReader = builder.Build()
			require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, managedCluster))
			require.Nil(t, client.createRequest)
		})
	}
	reconciler.projectionReader = nil
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, managedCluster))
	request := client.createRequest
	require.NotNil(t, request)
	require.Equal(t, "source-hub-id", request.GetObject().GetSpec().GetSourceHub().GetId())
	require.Equal(t, "original-identity", request.GetObject().GetStatus().GetManagedClusterIdentity())
	spoke := request.GetObject().GetSpec().GetMaasSpokeConfig()
	require.Equal(t, privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, spoke.GetRole())
	require.Equal(t, map[string]string{
		"ai-grid/enabled": "true", "ai-grid/site": "west", "location": "west",
	}, spoke.GetManagedClusterLabels())
	require.NotContains(t, spoke.GetManagedClusterLabels(), aiGridRoleLabel)
	require.Empty(t, request.GetObject().GetMetadata().GetLabels())

	// The ACM object was replaced before Fulfillment projected the new spoke.
	registration := client.registrations["discovered-id"]
	reconciler.namespace = "osac"
	reconciler.Client = projectedSpokeTestClient(t, registration.GetId())
	replacement := testIdentityManagedCluster("replacement-identity", map[string]any{"owner": "replacement"})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), replacement)
	require.NoError(t, reconciler.reconcileManagedCluster(ctx, hub, remote, replacement, true))
	require.Empty(t, remote.Actions(), "the replacement must not receive the original cluster's labels")
	require.Equal(t, "ManagedClusterIdentityMismatch", projectedMaaSTestCondition(t, reconciler.Client, "osac", registration.GetId(), "Available").Reason)
}

func TestSetConditionKeepsTransitionTimeWhenStatusAndReasonAreStable(t *testing.T) {
	transition := time.Now().Add(-time.Hour).UTC()
	status := &privatev1.WorkloadClusterStatus{}
	setCondition(status, "Available", "True", "ManagedClusterAvailable", "available")
	status.GetConditions()[0].SetLastTransitionTime(timestamppb.New(transition))
	setCondition(status, "Available", "True", "ManagedClusterAvailable", "still available")
	require.Equal(t, transition.Unix(), status.GetConditions()[0].GetLastTransitionTime().AsTime().Unix())
	require.Equal(t, "still available", status.GetConditions()[0].GetMessage())
	require.True(t, status.GetConditions()[0].GetLastObservedTime().AsTime().After(transition))
}

func TestManagedClusterAvailabilityReportsMalformedConditions(t *testing.T) {
	object := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"conditions": "not-a-list"},
	}}
	status, reason, message := managedClusterAvailability(object)
	require.Equal(t, "Unknown", status)
	require.Equal(t, "ManagedClusterConditionsMalformed", reason)
	require.Equal(t, "ACM ManagedCluster conditions are malformed.", message)
}

func TestSetFailureConditionsUsesCapabilityMessage(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "MaaS capabilities could not be checked.", time.Now())

	require.Len(t, status.GetConditions(), 3)
	require.Equal(t, "connection failed", findWorkloadClusterCondition(t, status, "Available").GetMessage())
	require.Equal(t, "MaaS capabilities could not be checked.", findWorkloadClusterCondition(t, status, "CapabilityMissing").GetMessage())
}

func TestHasFailureConditionsRequiresAvailableAndUnreachable(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "capabilities unknown", time.Now())
	require.True(t, hasOutageConditions(status, "MaaSHubUnreachable"))

	status.SetConditions(status.GetConditions()[1:])
	require.False(t, hasOutageConditions(status, "MaaSHubUnreachable"))
}

func TestValidateMaaSKubeconfigCredentials(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*rest.Config)
		want   string
	}{
		{name: "exec plugin", modify: func(config *rest.Config) {
			config.ExecProvider = &clientcmdapi.ExecConfig{Command: "credential-helper"}
		}, want: "exec credential plugin"},
		{name: "auth provider", modify: func(config *rest.Config) {
			config.AuthProvider = &clientcmdapi.AuthProviderConfig{Name: "credential-helper"}
		}, want: "auth provider"},
		{name: "bearer token file", modify: func(config *rest.Config) { config.BearerTokenFile = "/var/run/token" }, want: "bearer token file"},
		{name: "certificate file", modify: func(config *rest.Config) {
			config.TLSClientConfig.CertFile = "/var/run/client.crt"
		}, want: "client certificate file"},
		{name: "key file", modify: func(config *rest.Config) {
			config.TLSClientConfig.KeyFile = "/var/run/client.key"
		}, want: "client key file"},
		{name: "CA file", modify: func(config *rest.Config) {
			config.TLSClientConfig.CAFile = "/var/run/ca.crt"
		}, want: "CA file"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := &rest.Config{}
			test.modify(config)
			require.ErrorContains(t, validateWorkloadClusterKubeconfigCredentials(config), test.want)
		})
	}

	require.NoError(t, validateWorkloadClusterKubeconfigCredentials(&rest.Config{
		BearerToken: "embedded-token",
		TLSClientConfig: rest.TLSClientConfig{
			CAData: []byte("embedded-ca"), CertData: []byte("embedded-cert"), KeyData: []byte("embedded-key"),
		},
	}))
}

func TestRejectMaaSKubeconfigFileReferences(t *testing.T) {
	for _, test := range []struct {
		name   string
		config *clientcmdapi.Config
		want   string
	}{
		{
			name: "CA file",
			config: &clientcmdapi.Config{Clusters: map[string]*clientcmdapi.Cluster{
				"hub": {CertificateAuthority: "/missing/ca.pem"},
			}},
			want: "CA file",
		},
		{
			name: "client certificate file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {ClientCertificate: "/missing/client.pem"},
			}},
			want: "client certificate file",
		},
		{
			name: "client key file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {ClientKey: "/missing/client.key"},
			}},
			want: "client key file",
		},
		{
			name: "bearer token file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {TokenFile: "/missing/token"},
			}},
			want: "bearer token file",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := rejectWorkloadClusterKubeconfigFileReferences(test.config)
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), "/missing/")
		})
	}
}

func TestRemoteClientFingerprintTracksKubeconfigData(t *testing.T) {
	writeKubeconfig := func(token string) []byte {
		kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
			Clusters:       map[string]*clientcmdapi.Cluster{"hub": {Server: "https://127.0.0.1:6443"}},
			AuthInfos:      map[string]*clientcmdapi.AuthInfo{"hub": {Token: token}},
			Contexts:       map[string]*clientcmdapi.Context{"hub": {Cluster: "hub", AuthInfo: "hub"}},
			CurrentContext: "hub",
		})
		require.NoError(t, err)
		return kubeconfig
	}

	firstKubeconfig := writeKubeconfig("first-token")
	secret := privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 7}.Build(),
		Data:     map[string][]byte{"kubeconfig": firstKubeconfig},
	}.Build()
	secrets := &maasTestSecretsClient{secret: secret}

	version, firstDigest, remote, err := workloadClusterClient(t.Context(), secrets, "secret-id")
	require.NoError(t, err)
	require.NotNil(t, remote)
	require.EqualValues(t, 7, version)
	require.Equal(t, sha256.Sum256(firstKubeconfig), firstDigest)

	secondKubeconfig := writeKubeconfig("second-token")
	secret.Data["kubeconfig"] = secondKubeconfig
	version, secondDigest, _, err := workloadClusterClient(t.Context(), secrets, "secret-id")
	require.NoError(t, err)
	require.EqualValues(t, 7, version, "the referenced HUB-backed Secret can keep its metadata version")
	require.NotEqual(t, firstDigest, secondDigest, "changed kubeconfig bytes must replace the watch")
}

func TestRemoteClientRejectsFileReferencesBeforeClientGoLoadsThem(t *testing.T) {
	kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			"hub": {Server: "https://127.0.0.1:6443", CertificateAuthority: "/missing/ca.pem"},
		},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"hub": {}},
		Contexts:       map[string]*clientcmdapi.Context{"hub": {Cluster: "hub", AuthInfo: "hub"}},
		CurrentContext: "hub",
	})
	require.NoError(t, err)
	secrets := &maasTestSecretsClient{secret: privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 1}.Build(), Data: map[string][]byte{"kubeconfig": kubeconfig},
	}.Build()}

	_, _, _, err = workloadClusterClient(t.Context(), secrets, "secret-id")
	require.ErrorContains(t, err, "CA file")
	require.NotContains(t, err.Error(), "no such file")
	require.NotContains(t, err.Error(), "/missing/ca.pem")
}

func TestCredentialRotationRetriesStatusWithoutBlockingNewWatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		var writes atomic.Int32
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					if writes.Add(1) == 1 {
						return errors.New("temporary status failure")
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		entered := make(chan struct{})
		signalEntered := sync.OnceFunc(func() { close(entered) })
		remote.PrependWatchReactor("managedclusters", func(k8stesting.Action) (bool, watch.Interface, error) {
			signalEntered()
			<-release
			return true, watch.NewRaceFreeFake(), nil
		})
		old, stopOld := context.WithCancel(t.Context())
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace,
			WorkloadClustersClient: &maasTestWorkloadClustersClient{}, watchContext: t.Context(),
			watchers: map[string]maasHubWatcher{hub.Name: {cancel: stopOld, secretVersion: 1}}}
		defer r.stopWatcher(hub.Name)
		require.NoError(t, r.ensureInformer(hub, 2, [sha256.Size]byte{}, remote))
		synctest.Wait()
		require.ErrorIs(t, old.Err(), context.Canceled)
		require.EqualValues(t, 2, r.watchers[hub.Name].secretVersion)
		require.Equal(t, int32(1), writes.Load())
		select {
		case <-entered:
		default:
			t.Fatal("replacement watch did not start before the status retry")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, maasHubWatchUnavailableReason, projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available").Reason)
		unblock()
		synctest.Wait()
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestEnsureInformerReplacesWatcherWhenKubeconfigFingerprintChanges(t *testing.T) {
	watchContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{},
		},
		namespace:    hub.Namespace,
		watchContext: watchContext,
		watchers:     make(map[string]maasHubWatcher),
	}
	firstDigest := sha256.Sum256([]byte("first kubeconfig"))
	secondDigest := sha256.Sum256([]byte("rotated kubeconfig"))

	require.NoError(t, reconciler.ensureInformer(hub, 4, firstDigest, remote))
	firstWatcher := reconciler.watchers[hub.Name]
	require.NoError(t, reconciler.ensureInformer(hub, 4, firstDigest, remote))
	require.Same(t, firstWatcher.queue, reconciler.watchers[hub.Name].queue,
		"same secret version and kubeconfig bytes should reuse the watcher")

	require.NoError(t, reconciler.ensureInformer(hub, 4, secondDigest, remote))
	secondWatcher := reconciler.watchers[hub.Name]
	require.NotSame(t, firstWatcher.queue, secondWatcher.queue,
		"changed kubeconfig bytes must replace the watcher even if Secret version is unchanged")
	require.True(t, firstWatcher.queue.ShuttingDown(), "replaced watcher queue must stop")
	replacement := hub.DeepCopy()
	replacement.UID = "replacement"
	require.NoError(t, reconciler.ensureInformer(replacement, 4, secondDigest, remote))
	require.NotSame(t, secondWatcher.queue, reconciler.watchers[hub.Name].queue)
	require.True(t, secondWatcher.queue.ShuttingDown(), "a recreated Hub needs its own watcher")

	reconciler.stopWatcher(hub.Name)
}

func TestWatcherContextCancellationShutsDownItsQueue(t *testing.T) {
	watchContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{},
		},
		namespace:    hub.Namespace,
		watchContext: watchContext,
		watchers:     make(map[string]maasHubWatcher),
	}
	require.NoError(t, reconciler.ensureInformer(hub, 1, sha256.Sum256([]byte("config")), remote))
	queue := reconciler.watchers[hub.Name].queue
	cancel()

	require.Eventually(t, queue.ShuttingDown, time.Second, time.Millisecond,
		"a canceled watcher must shut down its workqueue so the worker exits")
}

func TestWatchRenewalPausesSpokesUntilReplacementOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClientWithIDs(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{
			Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{},
		}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		watcherCtx, stopWatcher := context.WithCancel(t.Context())
		defer stopWatcher()
		health := maasWatchHealth{queue: queue}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		go r.runManagedClusterQueue(hub, remote, queue)
		stream, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		available := func() string {
			return projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available")
		}
		require.Equal(t, "True", available())
		remote.ClearActions()
		stream.Stop()
		queue.Add(maasQueueKey{spoke: "during-renewal"})
		synctest.Wait()
		require.Empty(t, remote.Actions(), "a closed watch cannot process spoke keys during the renewal interval")
		require.Equal(t, "True", available())

		rejectStreaming := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return nil, apierrors.NewBadRequest("sendInitialEvents unsupported")
		})
		_, err = rejectStreaming(watcherCtx, metav1.ListOptions{SendInitialEvents: ptr.To(true)})
		require.Error(t, err)
		synctest.Wait()
		require.Equal(t, "True", available(), "an ordinary List and Watch can still recover within grace")

		time.Sleep(maasHubProbeTimeout / 2)
		synctest.Wait()
		require.Equal(t, "True", available(), "the hub stays available during the renewal interval")
		replacement, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "True", available(), "the old renewal deadline cannot report an outage")
		remote.ClearActions()
		queue.Add(maasQueueKey{spoke: "after-renewal"})
		synctest.Wait()
		actions := remote.Actions()
		require.Len(t, actions, 1)
		require.Equal(t, "get", actions[0].GetVerb())

		replacement.Stop()
		stopWatcher()
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "True", available(), "a stopped watcher cannot publish a pending outage")
	})
}

func TestStreamChurnCannotCancelOverdueOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var started, canceled atomic.Int32
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					started.Add(1)
					select {
					case <-ctx.Done():
						canceled.Add(1)
						return ctx.Err()
					case <-release:
						return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
					}
				},
			}).Build()
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer unblock()
		health := maasWatchHealth{queue: queue, watcher: ctx}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		go r.runManagedClusterQueue(hub, nil, queue)
		opts := metav1.ListOptions{SendInitialEvents: ptr.To(true)}
		stream, err := open(ctx, opts)
		require.NoError(t, err)
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, int32(1), started.Load())
		for range 3 {
			stream.Stop()
			stream, err = open(ctx, opts)
			require.NoError(t, err)
			synctest.Wait()
		}
		defer stream.Stop()
		require.Zero(t, canceled.Load(), "stream changes must not cancel the pending outage write")
		unblock()
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestHealthyWatchAfterOutageListsBeforeAnotherSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		registrations := &maasTestWorkloadClustersClient{}
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: registrations}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		go r.runManagedClusterQueue(hub, remote, queue)
		fail := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return nil, errors.New("watch rejected")
		})
		reject := func() v1alpha1.WorkloadClusterCondition {
			_, err := fail(t.Context(), metav1.ListOptions{})
			require.Error(t, err)
			synctest.Wait()
			return projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available")
		}
		first := reject()
		listsAfterFirst := registrations.listCalls.Load()
		time.Sleep(time.Second)
		next := reject()
		require.Equal(t, listsAfterFirst, registrations.listCalls.Load(), "repeat opens must not rescan the same outage")
		require.Equal(t, metav1.ConditionFalse, next.Status)
		require.Equal(t, first.LastTransitionTime, next.LastTransitionTime)
		require.True(t, first.LastObservedTime.Before(next.LastObservedTime.Time))
		stored := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(t.Context(), clnt.ObjectKeyFromObject(hub), stored))
		require.NoError(t, r.reportHubObservation(t.Context(), hub, stored.Status.WatchID, false, maasHubWatchUnavailableReason,
			maasHubWatchUnavailableMessage, first.LastObservedTime.Time))
		require.Equal(t, next, projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available"))

		listsBefore := registrations.listCalls.Load()
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		defer stream.Stop()
		synctest.Wait()
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		require.Equal(t, listsBefore+1, registrations.listCalls.Load(), "only the recovery snapshot should list spokes")
	})
}

func TestWatchListWaitsForInitialEventsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		incoming := watch.NewRaceFreeFake()
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) { return incoming, nil })
		stream, err := open(t.Context(), metav1.ListOptions{SendInitialEvents: ptr.To(true)})
		require.NoError(t, err)
		defer stream.Stop()
		go r.runManagedClusterQueue(hub, remote, queue)

		forward := func(typ watch.EventType, obj *unstructured.Unstructured) {
			incoming.Action(typ, obj)
			require.Equal(t, watch.Event{Type: typ, Object: obj}, <-stream.ResultChan())
			synctest.Wait()
		}
		forward(watch.Added, testIdentityManagedCluster("id", nil))
		forward(watch.Bookmark, &unstructured.Unstructured{})
		require.Empty(t, remote.Actions(), "a streaming list is still collecting initial events")
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		end := &unstructured.Unstructured{}
		end.SetAnnotations(map[string]string{metav1.InitialEventsAnnotationKey: "true"})
		forward(watch.Bookmark, end)
		require.Len(t, remote.Actions(), 1)
		require.Equal(t, "list", remote.Actions()[0].GetVerb())
		time.Sleep(maasReconciliationTimeout)
		forward(watch.Modified, testIdentityManagedCluster("id", nil))
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestIncompleteWatchListFallsBackToListAndWatch(t *testing.T) {
	clientfeaturestesting.SetFeatureDuringTest(t, clientfeatures.WatchListClient, true)
	for _, cause := range []string{"timeout", "early EOF"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
				defer queue.ShutDown()
				health := maasWatchHealth{queue: queue}
				requests := make(chan string, 3)
				record := func(request string) {
					select {
					case requests <- request:
					case <-ctx.Done():
					}
				}
				initial := watch.NewRaceFreeFake()
				stream := watch.NewRaceFreeFake()
				spoke := testIdentityManagedCluster("id", nil)
				lw := &cache.ListWatch{
					WatchFuncWithContext: health.watch(func(_ context.Context, opts metav1.ListOptions) (watch.Interface, error) {
						if ptr.Deref(opts.SendInitialEvents, false) {
							record("streaming list")
							return initial, nil
						}
						record("watch")
						return stream, nil
					}),
					ListWithContextFunc: func(context.Context, metav1.ListOptions) (runtime.Object, error) {
						record("list")
						list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*spoke}}
						list.SetResourceVersion("1")
						return list, nil
					},
				}
				store := cache.NewStore(cache.MetaNamespaceKeyFunc)
				reflector := cache.NewReflector(lw, &unstructured.Unstructured{}, store, 0)
				go reflector.RunWithContext(ctx)
				synctest.Wait()
				require.Len(t, requests, 1)
				require.Equal(t, "streaming list", <-requests)
				if cause == "early EOF" {
					initial.Add(spoke)
					initial.Stop()
				} else {
					time.Sleep(maasReconciliationTimeout)
				}
				synctest.Wait()
				require.Len(t, requests, 2)
				require.Equal(t, "list", <-requests)
				require.Equal(t, "watch", <-requests)
				require.Len(t, store.List(), 1)
				stream.Delete(spoke)
				synctest.Wait()
				require.Empty(t, store.List())
			})
		})
	}
}

func TestEstablishedManagedClusterWatchHasLocalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		incoming := watch.NewRaceFreeFake()
		open := health.watch(func(ctx context.Context, _ metav1.ListOptions) (watch.Interface, error) {
			// A silent HTTP stream ends only when the client's context expires.
			context.AfterFunc(ctx, incoming.Stop)
			return incoming, nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{TimeoutSeconds: ptr.To(int64(60)), SendInitialEvents: ptr.To(true)})
		require.NoError(t, err)
		defer stream.Stop()
		bookmark := &unstructured.Unstructured{}
		bookmark.SetAnnotations(map[string]string{metav1.InitialEventsAnnotationKey: "true"})
		incoming.Action(watch.Bookmark, bookmark)
		require.Equal(t, watch.Bookmark, (<-stream.ResultChan()).Type)
		time.Sleep(time.Minute)
		require.False(t, incoming.IsStopped(), "allow the server to renew first")
		time.Sleep(maasHubProbeTimeout)
		_, openStream := <-stream.ResultChan()
		require.False(t, openStream, "the reflector must be able to renew the stalled watch")
	})
}

func TestFailedWatchOutageWriteIsRetriedBeforeRecoveryList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		var writes atomic.Int32
		var published []metav1.ConditionStatus
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					if writes.Add(1) == 1 {
						return errors.New("temporary outage status failure")
					}
					if err := c.SubResource(sub).Patch(ctx, obj, patch, opts...); err != nil {
						return err
					}
					for _, condition := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if condition.Type == "Available" {
							published = append(published, condition.Status)
						}
					}
					return nil
				},
			}).Build()
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		go r.runManagedClusterQueue(hub, remote, queue)
		health.unavailable(t.Context(), 0)
		synctest.Wait()
		require.EqualValues(t, 1, writes.Load())
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		defer stream.Stop()
		synctest.Wait()
		require.Empty(t, remote.Actions())
		_, found := projectedMaaSTestConditionIfExists(t, kube, hub.Namespace, hub.Name, "Available")
		require.False(t, found, "the retry has not run yet")
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, remote.Actions(), 1)
		require.Equal(t, []metav1.ConditionStatus{metav1.ConditionFalse, metav1.ConditionTrue}, published)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestWatchRecoveryMustFinishWithinRenewalGrace(t *testing.T) {
	for _, operation := range []string{"list", "readiness patch"} {
		t.Run(operation, func(t *testing.T) { testStalledWatchRecovery(t, operation) })
	}
}

func testStalledWatchRecovery(t *testing.T, operation string) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		var stall atomic.Bool
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		wait := func(ctx context.Context, action string) error {
			if action == operation && stall.Load() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
			}
			return nil
		}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					for _, cond := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if cond.Type == "Available" && cond.Status == metav1.ConditionTrue {
							if err := wait(ctx, "readiness patch"); err != nil {
								return err
							}
						}
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
			restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
				if err := wait(req.Context(), "list"); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"ManagedClusterList","items":[]}`))}, nil
			}))
		require.NoError(t, err)
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		watcherCtx, stop := context.WithCancel(t.Context())
		defer stop()
		health := maasWatchHealth{queue: queue}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		go r.runManagedClusterQueue(hub, remote, queue)
		stream, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		available := func() string { return projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available") }
		require.Equal(t, "True", available())
		stream.Stop()
		stall.Store(true)
		time.Sleep(maasHubProbeTimeout / 2)
		replacement, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		defer replacement.Stop()
		synctest.Wait()
		require.Equal(t, "True", available())
		time.Sleep(maasHubProbeTimeout / 2)
		synctest.Wait()
		require.Equal(t, "False", available(), "opening a watch cannot extend the original recovery deadline")
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, "False", available())
		unblock()
		synctest.Wait()
		require.Equal(t, "True", available())
	})
}

func TestInactiveHubSkipsQueuedOutageAndProbeSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		managed := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).Build()
		live := hub.DeepCopy()
		live.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
		registrations := &maasTestWorkloadClustersClient{}
		r := &MaaSWorkloadClusterReconciler{
			Client: managed, namespace: hub.Namespace, WorkloadClustersClient: registrations,
			projectionReader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(live).Build(),
		}
		require.NoError(t, r.reportProbeOutage(t.Context(), hub, "MaaSHubUnreachable", "hub unavailable"))
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go r.runManagedClusterQueue(hub, nil, queue)
		queue.Add(maasQueueKey{health: t.Context(), observedAt: time.Now()})
		synctest.Wait()
		require.Zero(t, registrations.listCalls.Load(), "the opted-out Hub's spokes must not be swept")
		current := &v1alpha1.WorkloadCluster{}
		require.NoError(t, managed.Get(t.Context(), clnt.ObjectKeyFromObject(hub), current))
		require.Empty(t, current.Status.Conditions)
	})
}

func TestClosedStreamCorrectsSubmittedReadyWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var writes []metav1.ConditionStatus
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					for _, condition := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if condition.Type != "Available" {
							continue
						}
						if condition.Status == metav1.ConditionTrue {
							close(entered)
							<-release
							// The API server already accepted the request.
							ctx = context.WithoutCancel(ctx)
						}
						writes = append(writes, condition.Status)
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer unblock()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		go r.runManagedClusterQueue(hub, remote, queue)
		health := maasWatchHealth{queue: queue, watcher: ctx}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		now := time.Now()
		stream, err := open(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("ready patch did not reach the API server")
		}
		stream.Stop()
		unblock()
		synctest.Wait()
		require.Equal(t, []metav1.ConditionStatus{metav1.ConditionTrue, metav1.ConditionFalse}, writes)
		require.Equal(t, now, time.Now(), "the correction must not wait for the renewal deadline")
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestCanceledWatchCannotOverwriteANewerHubStatus(t *testing.T) {
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	entered, release := make(chan struct{}), make(chan struct{})
	releasePatch := sync.OnceFunc(func() { close(release) })
	old, stop := context.WithCancel(t.Context())
	result := make(chan error, 1)
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).
		WithStatusSubresource(hub).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
			if ctx == old {
				close(entered)
				<-release
				// The API server has already received this canceled worker's request.
				ctx = context.WithoutCancel(ctx)
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r := &MaaSWorkloadClusterReconciler{Client: client, namespace: hub.Namespace}
	observed := time.Now()
	require.NoError(t, r.reportHubObservation(t.Context(), hub, "old", false, maasHubWatchUnavailableReason, "watch unavailable", observed))
	done := make(chan struct{})
	t.Cleanup(func() { stop(); releasePatch(); <-done })
	go func() {
		defer close(done)
		result <- r.reportHubObservation(old, hub, "old", true, "Reachable", "ready", time.Now())
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("ready patch did not reach the API server: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ready patch")
	}
	stop()
	require.NoError(t, r.reportHubObservation(t.Context(), hub, "new", false, maasHubWatchUnavailableReason, "watch unavailable", observed))
	releasePatch()
	require.True(t, apierrors.IsConflict(<-result))
	require.Equal(t, maasHubWatchUnavailableReason, projectedMaaSTestCondition(t, client, hub.Namespace, hub.Name, "Available").Reason)
}

func TestWatchRecoveryDoesNotPublishReadinessForStaleGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		initialStatus := &privatev1.WorkloadClusterStatus{}
		setCondition(initialStatus, "Available", workloadClusterStatusFalse, maasHubWatchUnavailableReason, "watch is unavailable")
		hub := &v1alpha1.WorkloadCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"},
			Status:     kubernetesWorkloadClusterStatus(initialStatus),
		}
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			managedClusterGVR: "ManagedClusterList",
		})
		listStarted := make(chan struct{})
		finishList := make(chan struct{})
		releaseList := sync.OnceFunc(func() { close(finishList) })
		remote.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			close(listStarted)
			<-finishList
			return true, &unstructured.UnstructuredList{}, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		watchCtx, stop := context.WithCancel(t.Context())
		cleanup := func() {
			stop()
			releaseList()
			queue.ShutDown()
		}
		t.Cleanup(cleanup)
		reconciler := &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}},
			namespace: "osac",
		}
		queue.Add(maasQueueKey{health: watchCtx, recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		workerDone := make(chan struct{})
		go func() {
			defer close(workerDone)
			reconciler.runManagedClusterQueue(hub, remote, queue)
		}()

		<-listStarted
		cleanup()
		<-workerDone

		available := projectedMaaSTestCondition(t, kubeClient, "osac", hub.Name, "Available")
		require.Equal(t, workloadClusterStatusFalse, string(available.Status))
		require.Equal(t, maasHubWatchUnavailableReason, available.Reason,
			"the stale generation must not overwrite the watch failure with readiness")
	})
}

func findWorkloadClusterCondition(
	t *testing.T, status *privatev1.WorkloadClusterStatus, conditionType string,
) *privatev1.WorkloadClusterCondition {
	t.Helper()
	for _, condition := range status.GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	require.FailNow(t, "condition %q not found", conditionType)
	return nil
}

func TestReconcileStopsWatchingUnmanagedHub(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "hub",
			Namespace:   "osac",
			Finalizers:  []string{maasHubObserverFinalizer},
			Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged},
		},
		Spec: v1alpha1.WorkloadClusterSpec{ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub}},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()

	watchContext, cancel := context.WithCancel(context.Background())
	r := &MaaSWorkloadClusterReconciler{
		Client:       client,
		namespace:    "osac",
		watchers:     map[string]maasHubWatcher{"hub": {cancel: cancel}},
		watchContext: watchContext,
	}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "hub", Namespace: "osac"}})
	require.NoError(t, err)
	require.Empty(t, result)
	require.Empty(t, r.watchers)

	select {
	case <-watchContext.Done():
	default:
		t.Fatal("unmanaged hub watcher was not stopped")
	}

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(context.Background(), types.NamespacedName{Name: "hub", Namespace: "osac"}, stored))
	require.Contains(t, stored.Finalizers, maasHubObserverFinalizer)
}

func TestReconcileIgnoresWorkloadClusterOutsideFulfillmentProjection(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "unprojected-hub", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			Secret:       "arbitrary-secret-id",
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	r := &MaaSWorkloadClusterReconciler{
		Client: client, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}},
		namespace: "osac",
	}

	watching, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r.watchers = map[string]maasHubWatcher{hub.Name: {cancel: cancel}}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: hub.Name, Namespace: hub.Namespace,
	}})
	require.NoError(t, err)

	require.ErrorIs(t, watching.Err(), context.Canceled)

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(context.Background(), types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}, stored))
	require.Empty(t, stored.Finalizers)
}

func TestReconcileSkipsWorkloadClusterWithoutMaaSType(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	cluster := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "vmaas-registration", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeVMaaS},
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster).Build()
	workloadClustersClient := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: workloadClustersClient, namespace: "osac",
	}

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: cluster.Name, Namespace: cluster.Namespace,
	}})
	require.NoError(t, err)

	workloadClustersClient.mu.Lock()
	defer workloadClustersClient.mu.Unlock()
	require.Zero(t, workloadClustersClient.getCalls)
}

func TestReconcileRejectsMismatchedFulfillmentProjection(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub:     "source-hub-id",
			Secret:        "secret-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			MaasHubConfig: &v1alpha1.MaasHubConfig{Namespace: "ai-grid"},
		},
	}
	registration := privatev1.WorkloadCluster_builder{
		Id:       hub.Name,
		Metadata: privatev1.Metadata_builder{Name: "hub", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "different-source-hub-id"}.Build(),
			Secret:       privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			MaasHubConfig: privatev1.MaasHubConfig_builder{
				Namespace: "ai-grid",
			}.Build(),
		}.Build(),
	}.Build()
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	workloadClustersClient := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration},
	}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: workloadClustersClient, namespace: "osac",
	}

	request := ctrl.Request{NamespacedName: clnt.ObjectKeyFromObject(hub)}
	watching, cancel := context.WithCancel(t.Context())
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
	t.Cleanup(queue.ShutDown)
	t.Cleanup(cancel)
	reconciler.watchers = map[string]maasHubWatcher{hub.Name: {cancel: cancel, queue: queue}}
	workloadClustersClient.getErr = grpcstatus.Error(codes.Unavailable, "temporarily unavailable")
	_, err := reconciler.Reconcile(t.Context(), request)
	require.Error(t, err)
	require.NoError(t, watching.Err())
	require.False(t, queue.ShuttingDown())

	workloadClustersClient.getErr = nil
	_, err = reconciler.Reconcile(t.Context(), request)
	require.NoError(t, err)
	require.ErrorIs(t, watching.Err(), context.Canceled)
	require.True(t, queue.ShuttingDown())

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}, stored))
	require.Empty(t, stored.Finalizers)
	require.Empty(t, reconciler.watchers)

	registration.GetSpec().GetSourceHub().SetId(hub.Spec.SourceHub)
	_, err = reconciler.Reconcile(t.Context(), request)
	require.NoError(t, err)
	require.NoError(t, kubeClient.Get(t.Context(), request.NamespacedName, stored))
	require.Contains(t, stored.Finalizers, maasHubObserverFinalizer)
}

type maaSTestWatchInterruption struct {
	stalled     atomic.Bool
	closeStream chan struct{}
	timedOut    chan struct{}
}

func (s *maaSTestWatchInterruption) blockHandshake(ctx context.Context) bool {
	if !s.stalled.Load() {
		return false
	}
	<-ctx.Done()
	select {
	case s.timedOut <- struct{}{}:
	default:
	}
	return true
}

func (s *maaSTestWatchInterruption) waitForClose(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-s.closeStream:
	}
}

func (s *maaSTestWatchInterruption) checkRecovery(t *testing.T, client clnt.Client, hubID, spokeID string) {
	t.Helper()
	// The established stream closes normally, but the next HTTP request never
	// receives headers. List still works throughout the outage.
	s.stalled.Store(true)
	s.closeStream <- struct{}{}
	require.Eventually(t, func() bool {
		hub, hubFound := projectedMaaSTestConditionIfExists(t, client, "osac", hubID, "Available")
		spoke, spokeFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Available")
		return hubFound && spokeFound && hub.Reason == maasHubWatchUnavailableReason && spoke.Reason == maasHubWatchUnavailableReason
	}, maasHubProbeTimeout+5*time.Second, 10*time.Millisecond)
	select {
	case <-s.timedOut:
	case <-time.After(maasHubProbeTimeout + 5*time.Second):
		t.Fatal("stalled watch handshake was not canceled")
	}
	s.stalled.Store(false)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Available") == "True"
	}, 20*time.Second, 10*time.Millisecond)
}

func TestHubOutageMarksSpokesUnavailableAndRecoveryRestartsWatcher(t *testing.T) {
	t.Setenv("AI_GRID_CATALOG_APP_NAMESPACE", "openshift-gitops")
	var apiAvailable atomic.Bool
	allowWatch := make(chan struct{})
	var ordinaryRejected atomic.Bool
	var watchRequests atomic.Uint64
	var healthyWatchRequests atomic.Uint64
	interruption := maaSTestWatchInterruption{closeStream: make(chan struct{}, 1), timedOut: make(chan struct{}, 1)}
	var managedClusterMu sync.Mutex
	managedCluster := map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
		"metadata": map[string]any{"name": "spoke-cluster", "resourceVersion": "1", "labels": map[string]any{
			"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "ingress",
			"ai-grid/stale": "remove-me", "location": "old",
		}},
		"status": map[string]any{
			"clusterClaims": []any{map[string]any{"name": managedClusterIdentityClaim, "value": "spoke-cluster-identity"}},
			"conditions": []any{map[string]any{
				"type": "HubAcceptedManagedCluster", "status": "True", "reason": "HubClusterAdminAccepted",
			}, map[string]any{
				"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined",
				"message": "ManagedCluster is available.",
			}},
		},
	}
	apiServer := newMaaSTestOutageAPIServer(t, &apiAvailable, allowWatch, &ordinaryRejected, &watchRequests, &healthyWatchRequests, &interruption, &managedClusterMu, managedCluster)
	kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"maas": {Server: apiServer.URL}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"maas": {}},
		Contexts:       map[string]*clientcmdapi.Context{"maas": {Cluster: "maas", AuthInfo: "maas"}},
		CurrentContext: "maas",
	})
	require.NoError(t, err)

	hubRegistration := privatev1.WorkloadCluster_builder{
		Id: "hub-id",
		Metadata: privatev1.Metadata_builder{
			Name: "hub", Tenant: sharedTenant,
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:     privatev1.HubLocalReference_builder{Id: "source-hub-id"}.Build(),
			Secret:        privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
		}.Build(),
	}.Build()
	managedClusterName := "spoke-cluster"
	spokeRegistration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    hubRegistration.GetSpec().GetSourceHub(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub:            privatev1.WorkloadClusterLocalReference_builder{Id: hubRegistration.GetId()}.Build(),
				Role:               privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
				ManagedClusterName: &managedClusterName,
				ManagedClusterLabels: map[string]string{
					"ai-grid/enabled": "true",
					"location":        "west",
				},
			}.Build(),
		}.Build(),
	}.Build()
	workloadClusters := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{
			hubRegistration.GetId():   hubRegistration,
			spokeRegistration.GetId(): spokeRegistration,
		},
	}
	secrets := &maasTestSecretsClient{secret: privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 1}.Build(),
		Data:     map[string][]byte{"kubeconfig": kubeconfig},
	}.Build()}

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:       hubRegistration.GetId(),
			Namespace:  "osac",
			Finalizers: []string{maasHubObserverFinalizer},
		},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub:     "source-hub-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			Secret:        "secret-id",
			MaasHubConfig: &v1alpha1.MaasHubConfig{Namespace: "ai-grid"},
		},
	}
	spoke := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: spokeRegistration.GetId(), Namespace: "osac", Labels: map[string]string{workloadClusterIDLabel: spokeRegistration.GetId()}},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub: "source-hub-id", ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSSpoke},
			MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{
				MaasHub: hubRegistration.GetId(), Role: v1alpha1.AIGridRoleInference,
				ManagedClusterName:   managedClusterName,
				ManagedClusterLabels: map[string]string{"ai-grid/enabled": "true", "location": "west"},
			},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub, spoke).Build()
	watchContext, stopWatchers := context.WithCancel(context.Background())
	r := &MaaSWorkloadClusterReconciler{
		Client:                 client,
		SecretsClient:          secrets,
		WorkloadClustersClient: workloadClusters,
		namespace:              "osac",
		watchContext:           watchContext,
		stopWatchers:           stopWatchers,
		watchers:               make(map[string]maasHubWatcher),
	}
	t.Cleanup(func() {
		stopWatchers()
		apiServer.Close()
	})

	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}}
	apiAvailable.Store(true)
	watchRequestsBeforeReconcile := watchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &watchRequests, watchRequestsBeforeReconcile)
	require.Contains(t, r.watchers, hub.Name)
	assertMaaSWatchFailureAndRecovery(t, client, hubRegistration.GetId(), spokeRegistration.GetId(), allowWatch, &healthyWatchRequests)
	managedClusterMu.Lock()
	labels, found, err := unstructured.NestedStringMap(managedCluster, "metadata", "labels")
	managedClusterMu.Unlock()
	require.NoError(t, err)
	require.True(t, found, "ManagedCluster response should include labels")
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, labels)

	interruption.checkRecovery(t, client, hub.Name, spoke.Name)

	secrets.err = fmt.Errorf("temporary Fulfillment Secret lookup failure")
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.NotContains(t, r.watchers, hub.Name, "credential lookup failure must invalidate the informer")
	secrets.err = nil
	healthyWatchesBeforeRecovery := healthyWatchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Contains(t, r.watchers, hub.Name)

	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, hub.Namespace, hub.Name, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, spoke.Namespace, spoke.Name, "Available") == "True"
	}, 5*time.Second, 10*time.Millisecond, "wait for recovery before the next outage")

	apiAvailable.Store(false)
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.NotContains(t, r.watchers, hub.Name)
	require.Equal(t, "False", projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Available"))
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Unreachable"))
	require.Equal(t, "False", projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Available"))
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Unreachable"))

	apiAvailable.Store(true)
	healthyWatchesBeforeRecovery = healthyWatchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Contains(t, r.watchers, hub.Name)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Unreachable") == "False"
	}, 5*time.Second, 10*time.Millisecond, "informer should restore the spoke observation after hub recovery")

}

func assertMaaSWatchFailureAndRecovery(
	t *testing.T, client clnt.Client, hubID, spokeID string, allowWatch chan struct{},
	healthyWatchRequests *atomic.Uint64,
) {
	t.Helper()
	require.Eventually(t, func() bool {
		condition, found := projectedMaaSTestConditionIfExists(t, client, "osac", hubID, "Available")
		return found && string(condition.Status) == "False" && condition.Reason == maasHubWatchUnavailableReason
	}, 5*time.Second, 10*time.Millisecond, "a rejected watch should make the MaaS Hub unavailable")
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Unreachable"))
	require.Eventually(t, func() bool {
		available, availableFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Available")
		unreachable, unreachableFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Unreachable")
		labels, labelsFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "LabelsReconciled")
		return availableFound && unreachableFound && labelsFound && string(available.Status) == "False" &&
			available.Reason == maasHubWatchUnavailableReason && string(unreachable.Status) == "True" &&
			unreachable.Reason == maasHubWatchUnavailableReason &&
			string(labels.Status) == string(metav1.ConditionUnknown) && labels.Reason == maasHubWatchUnavailableReason
	}, 5*time.Second, 10*time.Millisecond, "spokes should be unavailable while the MaaS Hub watch is rejected")

	healthyWatchesBeforeRecovery := healthyWatchRequests.Load()
	close(allowWatch)
	waitForMaaSWatch(t, healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "LabelsReconciled") == "True"
	}, 5*time.Second, 10*time.Millisecond, "watch recovery should reconcile the current snapshot and restore statuses")
}

type maasTestSecretsClient struct {
	privatev1.SecretsClient
	secret *privatev1.Secret
	err    error
}

func (c *maasTestSecretsClient) Get(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	if c.err != nil {
		return nil, c.err
	}
	return privatev1.SecretsGetResponse_builder{Object: proto.Clone(c.secret).(*privatev1.Secret)}.Build(), nil
}

type maasTestWorkloadClustersClient struct {
	privatev1.WorkloadClustersClient
	mu            sync.Mutex
	registrations map[string]*privatev1.WorkloadCluster
	createRequest *privatev1.WorkloadClustersCreateRequest
	updateErr     error
	deleteErr     error
	deleteCalls   int
	listCalls     atomic.Int32
	getErr        error
	getCalls      int
	updateCalls   int
	signalCalls   int
}

func (c *maasTestWorkloadClustersClient) Create(_ context.Context, request *privatev1.WorkloadClustersCreateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersCreateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.createRequest = proto.Clone(request).(*privatev1.WorkloadClustersCreateRequest)
	object := proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)
	object.SetId("discovered-id")
	c.registrations[object.GetId()] = proto.Clone(object).(*privatev1.WorkloadCluster)
	return privatev1.WorkloadClustersCreateResponse_builder{Object: object}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Get(_ context.Context, request *privatev1.WorkloadClustersGetRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersGetResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	if c.getErr != nil {
		return nil, c.getErr
	}
	registration := c.registrations[request.GetId()]
	if registration == nil {
		return nil, grpcstatus.Error(codes.NotFound, fmt.Sprintf("WorkloadCluster %q not found", request.GetId()))
	}
	return privatev1.WorkloadClustersGetResponse_builder{Object: proto.Clone(registration).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) List(_ context.Context, request *privatev1.WorkloadClustersListRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	c.listCalls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	env, err := cel.NewEnv(cel.Types(&privatev1.WorkloadCluster{}),
		cel.Variable("this", cel.ObjectType("osac.private.v1.WorkloadCluster")))
	if err != nil {
		return nil, err
	}
	expression := request.GetFilter()
	if expression == "" {
		expression = "true"
	}
	ast, issues := env.Compile(expression)
	if issues.Err() != nil {
		return nil, issues.Err()
	}
	filter, err := env.Program(ast)
	if err != nil {
		return nil, err
	}
	items := make([]*privatev1.WorkloadCluster, 0, len(c.registrations))
	for _, registration := range c.registrations {
		match, _, err := filter.Eval(map[string]any{"this": registration})
		if err != nil {
			return nil, err
		}
		if match.Value() == true {
			items = append(items, proto.Clone(registration).(*privatev1.WorkloadCluster))
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].GetId() < items[j].GetId() })
	total := len(items)
	start := int(request.GetOffset())
	if start > total {
		start = total
	}
	end := total
	if limit := int(request.GetLimit()); limit > 0 && start+limit < end {
		end = start + limit
	}
	items = items[start:end]
	return privatev1.WorkloadClustersListResponse_builder{
		Items: items, Size: int32(len(items)), Total: int32(total),
	}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Update(_ context.Context, request *privatev1.WorkloadClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersUpdateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updateCalls++
	if c.updateErr != nil {
		return nil, c.updateErr
	}
	updated := proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)
	c.registrations[updated.GetId()] = updated
	return privatev1.WorkloadClustersUpdateResponse_builder{Object: proto.Clone(updated).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Signal(context.Context, *privatev1.WorkloadClustersSignalRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersSignalResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signalCalls++
	return privatev1.WorkloadClustersSignalResponse_builder{}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Delete(_ context.Context, request *privatev1.WorkloadClustersDeleteRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersDeleteResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteCalls++
	if c.deleteErr != nil {
		return nil, c.deleteErr
	}
	delete(c.registrations, request.GetId())
	return privatev1.WorkloadClustersDeleteResponse_builder{}.Build(), nil
}

type shiftingRegistrationList struct {
	*maasTestWorkloadClustersClient
}

func (c shiftingRegistrationList) List(ctx context.Context, req *privatev1.WorkloadClustersListRequest, opts ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	page, err := c.maasTestWorkloadClustersClient.List(ctx, req, opts...)
	if err == nil && c.listCalls.Load() == 1 {
		// The next List sees a different set of rows before the page boundary.
		delete(c.registrations, page.GetItems()[0].GetId())
	}
	return page, err
}

func TestRecoveryListRetainsLastSpokeWhenEarlierPageShrinks(t *testing.T) {
	registrations := make(map[string]*privatev1.WorkloadCluster)
	for i := 0; i <= maasHubRegistrationsPageSize; i++ {
		id := fmt.Sprintf("site-%03d", i)
		reg := testMaaSSpokeRegistration(id, "")
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
		registrations[id] = reg
	}
	client := shiftingRegistrationList{&maasTestWorkloadClustersClient{registrations: registrations}}
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}
	matches, err := r.listRegistrations(t.Context(), "hub", "")
	require.NoError(t, err)
	require.Len(t, matches, maasHubRegistrationsPageSize+1)
	require.Equal(t, fmt.Sprintf("site-%03d", maasHubRegistrationsPageSize), matches[len(matches)-1].GetId())
}

type interruptedRegistrationList struct {
	*maasTestWorkloadClustersClient
	filters []string
}

func (c *interruptedRegistrationList) List(ctx context.Context, req *privatev1.WorkloadClustersListRequest, opts ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	c.filters = append(c.filters, req.GetFilter())
	if len(c.filters) == 2 {
		return nil, context.DeadlineExceeded
	}
	req.SetLimit(1)
	return c.maasTestWorkloadClustersClient.List(ctx, req, opts...)
}

func TestRecoveryPaginatesACMSnapshotAndRestartsExpiredContinue(t *testing.T) {
	var cursors []string
	remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
		restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
			query := req.URL.Query()
			require.Equal(t, fmt.Sprint(maasHubRegistrationsPageSize), query.Get("limit"))
			cursors = append(cursors, query.Get("continue"))
			name, next := "discarded", "first-token"
			switch len(cursors) {
			case 2:
				return nil, context.DeadlineExceeded
			case 3:
				return &http.Response{StatusCode: http.StatusGone, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Expired","code":410}`))}, nil
			case 4:
				name, next = "first", "next-token"
			case 5:
				name, next = "last", ""
			}
			list := fmt.Sprintf(`{"apiVersion":"v1","kind":"ManagedClusterList","metadata":{"continue":%q},"items":[{"metadata":{"name":%q}}]}`, next, name)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(list))}, nil
		}))
	require.NoError(t, err)
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
	recovery := &maasWatchRecovery{}
	require.ErrorIs(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery), context.DeadlineExceeded)
	require.True(t, apierrors.IsResourceExpired(r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery)))
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.Equal(t, []string{"", "first-token", "first-token", "", "next-token"}, cursors)
	require.Equal(t, map[string]struct{}{"first": {}, "last": {}}, recovery.names)
}

func TestRecoveryResumesInterruptedRegistrationPage(t *testing.T) {
	client := &interruptedRegistrationList{maasTestWorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}}
	for _, name := range []string{"site-a", "site-b"} {
		reg := testMaaSSpokeRegistration(name, "")
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
		reg.GetSpec().GetMaasSpokeConfig().SetManagedClusterName(name)
		client.registrations[name] = reg
	}
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
	recovery := &maasWatchRecovery{}
	require.ErrorIs(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery), context.DeadlineExceeded)
	require.False(t, recovery.listed)
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.True(t, recovery.listed)
	require.Equal(t, map[string]struct{}{"site-a": {}, "site-b": {}}, recovery.names)
	require.Len(t, remote.Actions(), 1)
	require.Len(t, client.filters, 3)
	require.Contains(t, client.filters[1], `this.id > "site-a"`)
	require.Equal(t, client.filters[1], client.filters[2])
}

func TestSpokeRegistrationFilterUsesEffectiveName(t *testing.T) {
	manual := testMaaSSpokeRegistration("manual", "")
	manual.SetMetadata(privatev1.Metadata_builder{Name: "site-a"}.Build())
	manual.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
	override := proto.Clone(manual).(*privatev1.WorkloadCluster)
	override.SetId("override")
	override.GetMetadata().SetName("registration-name")
	override.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("site-b")
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{"manual": manual, "override": override},
	}}
	for name, expected := range map[string][]string{"site-a": {"manual"}, "site-b": {"override"}, "registration-name": {}} {
		matches, err := r.listRegistrations(t.Context(), "hub", name)
		require.NoError(t, err)
		var ids []string
		for _, match := range matches {
			ids = append(ids, match.GetId())
		}
		require.ElementsMatch(t, expected, ids, name)
	}
}

func TestRegisteredSpokeWaitsForHubSnapshotWithoutPolling(t *testing.T) {
	spoke := privatev1.WorkloadCluster_builder{
		Id: "spoke", Metadata: privatev1.Metadata_builder{Name: "site-a", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
				Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}.Build(),
	}.Build()
	cr := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: spoke.GetId(), Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSSpoke},
			MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{MaasHub: "hub", Role: v1alpha1.AIGridRoleInference}}}
	require.True(t, workloadClusterMatchesRegistration(cr, spoke))
	r := &MaaSWorkloadClusterReconciler{namespace: cr.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{spoke.GetId(): spoke},
	}}
	result, err := r.reconcileRegistration(t.Context(), cr)
	require.NoError(t, err)
	require.Zero(t, result)
	recovery := &maasWatchRecovery{}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.Equal(t, map[string]struct{}{"site-a": {}}, recovery.names)
}

func TestSpokeRegisteredAfterWatchOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		spoke := testMaaSSpokeRegistration("new-spoke", "")
		spoke.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build())
		spoke.GetMetadata().SetName("site-a")
		kube := projectedSpokeTestClient(t, spoke.GetId())
		service := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		r := &MaaSWorkloadClusterReconciler{
			Client: kube, namespace: hub.Namespace, WorkloadClustersClient: service,
			watchers: map[string]maasHubWatcher{hub.Name: {queue: queue}},
		}
		remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		go r.runManagedClusterQueue(hub, remote, queue)
		queue.Add(maasQueueKey{health: t.Context(), observedAt: time.Now()})
		synctest.Wait()
		service.registrations[spoke.GetId()] = spoke
		r.enqueueRegisteredSpoke(spoke)
		synctest.Wait()
		unreachable := projectedMaaSTestCondition(t, kube, hub.Namespace, spoke.GetId(), "Unreachable")
		require.Equal(t, metav1.ConditionTrue, unreachable.Status)
		require.Equal(t, maasHubWatchUnavailableReason, unreachable.Reason)
		require.Empty(t, remote.Actions())
	})
}

func TestReconcileSnapshotKeepsMissingSpokesAndMarksThemUnavailable(t *testing.T) {
	manualName := "missing-manual-cluster"
	manual := privatev1.WorkloadCluster_builder{
		Id: "manual-id", Metadata: privatev1.Metadata_builder{Name: manualName, Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
			Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
		}.Build()}.Build(),
	}.Build()
	auto := privatev1.WorkloadCluster_builder{
		Id: "auto-id", Metadata: privatev1.Metadata_builder{Name: "auto-registration", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
			Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, ManagedClusterName: ptr.To("missing-auto-cluster"),
			AutoDiscovered: true,
		}.Build()}.Build(),
	}.Build()
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		manual.GetId(): manual, auto.GetId(): auto,
	}}
	kubeClient := projectedSpokeTestClientWithIDs(t, "hub-id", manual.GetId(), auto.GetId())
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac"}}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: client, namespace: "osac"}

	synctest.Test(t, func(t *testing.T) {
		failFirstList := true
		remote.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			if failFirstList {
				failFirstList = false
				return true, nil, apierrors.NewServiceUnavailable("list temporarily unavailable")
			}
			return false, nil, nil
		})
		confirm := make(chan struct{})
		release := sync.OnceFunc(func() { close(confirm) })
		defer release()
		remote.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			<-confirm
			return false, nil, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go reconciler.runManagedClusterQueue(hub, remote, queue)
		watchCtx, cancelWatch := context.WithCancel(t.Context())
		defer cancelWatch()
		queue.Add(maasQueueKey{health: watchCtx, recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		require.Empty(t, projectedMaaSTestConditionStatus(t, kubeClient, hub.Namespace, hub.Name, "Available"),
			"a failed list must not publish readiness")
		time.Sleep(time.Second) // Let the queue retry the failed list.
		synctest.Wait()
		hubStatus := projectedMaaSTestConditionStatus(t, kubeClient, hub.Namespace, hub.Name, "Available")
		_, prematurelyMissing := projectedMaaSTestConditionIfExists(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		release()
		require.Equal(t, "True", hubStatus, "a slow spoke Get must not block hub readiness")
		require.False(t, prematurelyMissing, "the snapshot alone cannot confirm absence")
		synctest.Wait()
		require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, hub.Namespace, manual.GetId(), "Available").Reason)
		observed := projectedMaaSTestCondition(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		require.Equal(t, "ManagedClusterNotFound", observed.Reason)

		time.Sleep(time.Second)
		cancelWatch()
		queue.Add(maasQueueKey{health: t.Context(), recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		refreshed := projectedMaaSTestCondition(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		require.True(t, observed.LastTransitionTime.Equal(&refreshed.LastTransitionTime))
		require.True(t, observed.LastObservedTime.Before(refreshed.LastObservedTime.Time))
	})
	require.Contains(t, client.registrations, manual.GetId())
	require.Contains(t, client.registrations, auto.GetId())
	require.Zero(t, client.deleteCalls)
}

func TestSpokeGetFailureAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		reg := testMaaSSpokeRegistration("spoke", "identity")
		mc := testIdentityManagedCluster("identity", nil)
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build())
		reg.GetSpec().GetMaasSpokeConfig().SetManagedClusterName(mc.GetName())
		kube := projectedSpokeTestClient(t, reg.GetId())
		cr := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(t.Context(), clnt.ObjectKey{Namespace: hub.Namespace, Name: reg.GetId()}, cr))
		cr.Spec.MaasSpokeConfig.MaasHub = hub.Name
		cr.Spec.MaasSpokeConfig.ManagedClusterName = mc.GetName()
		require.NoError(t, kube.Update(t.Context(), cr))
		require.NoError(t, kube.Create(t.Context(), hub))
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace,
			WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{reg.GetId(): reg}}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"}, mc)
		var getStatus atomic.Int32
		getStatus.Store(http.StatusForbidden)
		remote.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			switch getStatus.Load() {
			case http.StatusServiceUnavailable:
				return true, nil, apierrors.NewServiceUnavailable("unavailable")
			case http.StatusForbidden:
				return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), mc.GetName(), errors.New("access denied"))
			}
			return false, nil, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go r.runManagedClusterQueue(hub, remote, queue)
		queue.Add(maasQueueKey{health: t.Context(), recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		for typ, want := range map[string]metav1.ConditionStatus{
			"Available": metav1.ConditionFalse, "Unreachable": metav1.ConditionTrue, "LabelsReconciled": metav1.ConditionUnknown,
		} {
			cond := projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), typ)
			require.Equal(t, want, cond.Status)
			require.Equal(t, "Unreachable", cond.Reason)
		}
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		getStatus.Store(http.StatusServiceUnavailable)
		time.Sleep(time.Second)
		synctest.Wait()
		for typ, want := range map[string]metav1.ConditionStatus{
			"Available": metav1.ConditionUnknown, "LabelsReconciled": metav1.ConditionUnknown, "Unreachable": metav1.ConditionTrue,
		} {
			c := projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), typ)
			require.Equal(t, want, c.Status)
			require.Equal(t, managedClusterReadFailed, c.Reason)
		}
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		getStatus.Store(http.StatusOK)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, reg.GetId(), "Unreachable"))
		require.Equal(t, "ManagedClusterAvailable", projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), "Available").Reason)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, reg.GetId(), "LabelsReconciled"))
	})
}

func TestFreshFailedHubProbesAdvanceObservationTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace}
		probe := func() {
			require.NoError(t, r.reportHubObservation(t.Context(), hub, "", false, "MaaSHubUnreachable", maasHubUnavailableMessage, time.Now()))
		}
		condition := func() v1alpha1.WorkloadClusterCondition {
			return projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available")
		}
		probe()
		before := condition()
		time.Sleep(maasHubHealthCheckInterval)
		probe()
		after := condition()
		require.Equal(t, before.LastTransitionTime, after.LastTransitionTime)
		require.True(t, before.LastObservedTime.Before(after.LastObservedTime.Time))
		observedAt := time.Now()
		publish := func() {
			require.NoError(t, r.reportHubObservation(t.Context(), hub, "", false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage, observedAt))
		}
		publish()
		before = condition()
		time.Sleep(time.Second)
		publish()
		require.Equal(t, before, condition(), "a retry must reuse the original observation")
		observedAt = time.Now()
		publish()
		after = condition()
		require.Equal(t, before.LastTransitionTime, after.LastTransitionTime)
		require.Equal(t, observedAt.Unix(), after.LastObservedTime.Unix())
	})
}

func TestSpokeSnapshotIncludesObservedAndRegisteredNames(t *testing.T) {
	hubID := "hub-id"
	spoke := testMaaSSpokeRegistration("spoke-id", "")
	spoke.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hubID}.Build())
	spoke.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("registered")
	other := proto.Clone(spoke).(*privatev1.WorkloadCluster)
	other.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "other-hub"}.Build())
	other.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("other-spoke")
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{"spoke-id": spoke, "other-id": other},
	}}
	registered := testIdentityManagedCluster("id-a", nil)
	registered.SetName("registered")
	newCluster := testIdentityManagedCluster("id-b", nil)
	newCluster.SetName("new-on-acm")
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), registered, newCluster)
	recovery := &maasWatchRecovery{}
	require.NoError(t, reconciler.collectSpokeSnapshot(t.Context(), hubID, remote, recovery))
	require.Equal(t, map[string]struct{}{"registered": {}, "new-on-acm": {}}, recovery.names)
}

func TestMarkSpokesUnreachableResumesPastAlreadyMarkedPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const previouslyMarked = maasHubRegistrationsPageSize
		registrations := make(map[string]*privatev1.WorkloadCluster, previouslyMarked+1)
		projectedSpokes := make([]clnt.Object, 0, previouslyMarked+1)
		for index := int32(0); index < previouslyMarked; index++ {
			id := fmt.Sprintf("spoke-%03d", index)
			registrations[id] = privatev1.WorkloadCluster_builder{
				Id:       id,
				Metadata: privatev1.Metadata_builder{Name: id, Tenant: sharedTenant}.Build(),
				Status:   unreachableTestStatus(),
				Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
				}.Build()}.Build(),
			}.Build()
			projectedSpokes = append(projectedSpokes, &v1alpha1.WorkloadCluster{
				ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "osac"},
				Status:     kubernetesWorkloadClusterStatus(unreachableTestStatus()),
			})
		}
		lastID := fmt.Sprintf("spoke-%03d", previouslyMarked)
		registrations[lastID] = privatev1.WorkloadCluster_builder{
			Id:       lastID,
			Metadata: privatev1.Metadata_builder{Name: lastID, Tenant: sharedTenant}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
			}.Build()}.Build(),
		}.Build()
		projectedSpokes = append(projectedSpokes, &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: lastID, Namespace: "osac"}})

		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		firstErr := errors.New("temporary projected read failure")
		failOnce := true
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
			WithObjects(projectedSpokes...).WithObjects(testObservationHub()).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, obj clnt.Object, opts ...clnt.GetOption) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(200 * time.Millisecond):
				}
				if key.Name == "spoke-001" && failOnce {
					failOnce = false
					<-ctx.Done()
					return errors.Join(firstErr, ctx.Err())
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		reconciler := &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: registrations},
			namespace: "osac",
		}

		attempt := func() error {
			ctx, cancel := context.WithTimeout(t.Context(), maasReconciliationTimeout)
			defer cancel()
			return reconciler.markSpokesUnreachable(ctx, testObservationHub(), "MaaSHubUnreachable", "hub is down")
		}
		firstObservation := time.Now()
		require.ErrorIs(t, attempt(), context.DeadlineExceeded)
		require.ErrorIs(t, attempt(), firstErr, "finish the last page and retry the earlier failure")
		require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", lastID, "Available"))
		require.ErrorIs(t, attempt(), context.DeadlineExceeded)
		require.NoError(t, attempt())
		require.Empty(t, reconciler.probeSweeps)

		alreadyFailed := projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-000", "Available")
		require.Equal(t, firstObservation.Unix(), alreadyFailed.LastObservedTime.Unix(),
			"retrying an outage sweep must not rewrite spokes already marked unreachable")
		require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", lastID, "Available"))
		require.Equal(t, "MaaSHubUnreachable", projectedMaaSTestCondition(t, kubeClient, "osac", lastID, "Available").Reason)
	})
}

func TestMarkSpokesUnreachableSkipsUnmanagedProjectedSpokes(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "spoke-id", Namespace: "osac",
			Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged},
		},
		Status: v1alpha1.WorkloadClusterStatus{Conditions: []v1alpha1.WorkloadClusterCondition{{
			Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
		}}},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(projected, testObservationHub()).Build()
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient,
		WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration},
		},
		namespace: "osac",
	}

	require.NoError(t, reconciler.markSpokesUnreachable(context.Background(), testObservationHub(), "MaaSHubUnreachable", "hub is down"))
	require.Equal(t, workloadClusterStatusTrue, projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "Available"))
}

func TestMarkSpokesUnreachableUsesProjectedStatusWhenFulfillmentStatusLags(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Status:   unreachableTestStatus(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke-id", Namespace: "osac"},
		Status: kubernetesWorkloadClusterStatus(privatev1.WorkloadClusterStatus_builder{
			Conditions: []*privatev1.WorkloadClusterCondition{{
				Type: "Available", Status: workloadClusterStatusTrue, Reason: "ManagedClusterAvailable",
			}},
		}.Build()),
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(projected, testObservationHub()).Build()
	unprojected := proto.CloneOf(registration)
	unprojected.SetId("pending-projection")
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient,
		WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration, unprojected.GetId(): unprojected},
		},
		namespace: "osac",
	}

	require.NoError(t, reconciler.markSpokesUnreachable(context.Background(), testObservationHub(), "MaaSHubUnreachable", "hub is down"))
	require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "Available"))
	require.Equal(t, "MaaSHubUnreachable", projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-id", "Available").Reason)
	require.Equal(t, string(metav1.ConditionUnknown), projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "LabelsReconciled"))
}

func TestWorkloadClusterObservationTimestamp(t *testing.T) {
	for _, stamp := range []string{"2026-12-10T12:00:00Z", "2026-12-10T12:00:00.123456789Z"} {
		var condition v1alpha1.WorkloadClusterCondition
		encoded := `{"lastObservedTime":"` + stamp + `"}`
		require.NoError(t, json.Unmarshal([]byte(encoded), &condition))
		data, err := json.Marshal(condition.DeepCopy())
		require.NoError(t, err)
		require.Contains(t, string(data), `"lastObservedTime":"`+stamp+`"`)
	}
}

func TestSpokeOutageRefreshesObservationAfterSpecEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kube := projectedSpokeTestClient(t, "spoke-id")
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: "osac"}
		started := time.Now()
		publish := func() v1alpha1.WorkloadClusterCondition {
			require.NoError(t, r.updateSpokeFailure(t.Context(), "spoke-id", maasHubWatchUnavailableReason, "watch unavailable", true, started))
			return projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "LabelsReconciled")
		}
		first := publish()
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, first, publish())
		spoke := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: "spoke-id"}, spoke))
		spoke.Generation++
		require.NoError(t, kube.Update(t.Context(), spoke))
		second := publish()
		require.True(t, first.LastObservedTime.Before(second.LastObservedTime.Time))
		require.Equal(t, first.LastTransitionTime, second.LastTransitionTime)
		require.Equal(t, second, publish())

		// The per-name Get finishes before the old sweep reaches this spoke again.
		time.Sleep(100 * time.Millisecond)
		require.NoError(t, r.updateSpokeFailure(t.Context(), "spoke-id", "ManagedClusterNotFound", "missing", false, time.Now()))
		missing := projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "LabelsReconciled")
		require.Equal(t, "ManagedClusterNotFound", missing.Reason)
		require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: "spoke-id"}, spoke))
		spoke.Generation++
		require.NoError(t, kube.Update(t.Context(), spoke))
		require.Equal(t, missing, publish())
	})
}

func unreachableTestStatus() *privatev1.WorkloadClusterStatus {
	return privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
		{Type: "Available", Status: workloadClusterStatusFalse, Reason: "MaaSHubUnreachable"},
		{Type: "Unreachable", Status: workloadClusterStatusTrue, Reason: "MaaSHubUnreachable"},
		{Type: "LabelsReconciled", Status: string(metav1.ConditionUnknown), Reason: "MaaSHubUnreachable"},
	}}.Build()
}

func TestDeletedManagedClusterKeepsRegistrationsAndMarksThemUnavailable(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id: "manual-id", Metadata: privatev1.Metadata_builder{Name: "manual-cluster", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	auto := proto.Clone(registration).(*privatev1.WorkloadCluster)
	auto.SetId("auto-id")
	auto.GetMetadata().SetName("auto-managed-cluster")
	auto.GetSpec().GetMaasSpokeConfig().SetManagedClusterName("manual-cluster")
	auto.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		registration.GetId(): registration, auto.GetId(): auto,
	}}
	kubeClient := projectedSpokeTestClientWithIDs(t, registration.GetId(), auto.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: client, namespace: "osac"}
	hub := testObservationHub()
	hub.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
	require.NoError(t, kubeClient.Create(t.Context(), hub))
	report := func() error {
		return reconciler.reportSpokeReadFailure(t.Context(), hub, "manual-cluster", time.Now(), "ManagedClusterNotFound", "ACM ManagedCluster was not found")
	}
	require.NoError(t, report())
	_, found := projectedMaaSTestConditionIfExists(t, kubeClient, hub.Namespace, registration.GetId(), "Available")
	require.False(t, found, "an opted-out Hub does not report failed reads from its worker")
	delete(hub.Annotations, osacManagementStateAnnotation)
	require.NoError(t, kubeClient.Update(t.Context(), hub))
	require.NoError(t, report())
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", auto.GetId(), "Available").Reason)
	require.Contains(t, client.registrations, registration.GetId())
	require.Contains(t, client.registrations, auto.GetId())
	require.Zero(t, client.deleteCalls)
}

func TestMaaSStatusUpdatesProjectedCRWithoutWritingFulfillment(t *testing.T) {
	kubeClient := projectedSpokeTestClient(t, "spoke-id")
	fulfillmentClient := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: fulfillmentClient, namespace: "osac"}

	require.NoError(t, reconciler.updateSpokeFailure(context.Background(), "spoke-id", "ManagedClusterNotFound", "missing", false, time.Now()))
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-id", "Available").Reason)
	fulfillmentClient.mu.Lock()
	defer fulfillmentClient.mu.Unlock()
	require.Zero(t, fulfillmentClient.updateCalls)
	require.Zero(t, fulfillmentClient.signalCalls)
}

func projectedSpokeTestClient(t *testing.T, id string) clnt.Client {
	return projectedSpokeTestClientWithIdentity(t, id, "")
}

func projectedSpokeTestClientWithIDs(t *testing.T, ids ...string) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	objects := make([]clnt.Object, 0, len(ids))
	for _, id := range ids {
		objects = append(objects, &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "osac"}})
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(objects...).Build()
}

func testObservationHub() *v1alpha1.WorkloadCluster {
	return &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac", UID: "hub-uid"}}
}

func projectedSpokeTestClientWithIdentity(t *testing.T, id, identity string) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(testProjectedSpoke(id, identity), testObservationHub()).Build()
}

func testProjectedSpoke(id, identity string) *v1alpha1.WorkloadCluster {
	return &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "osac"},
		Status:     v1alpha1.WorkloadClusterStatus{ManagedClusterIdentity: identity},
		Spec: v1alpha1.WorkloadClusterSpec{MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{
			Role: v1alpha1.AIGridRoleInference, ManagedClusterLabels: map[string]string{"ai-grid/enabled": "true", "location": "west"},
		}},
	}
}

func projectedMaaSTestCondition(t *testing.T, client clnt.Client, namespace, id, conditionType string) v1alpha1.WorkloadClusterCondition {
	t.Helper()
	condition, found := projectedMaaSTestConditionIfExists(t, client, namespace, id, conditionType)
	require.True(t, found, "condition %q not found", conditionType)
	return condition
}

func projectedMaaSTestConditionIfExists(
	t *testing.T, client clnt.Client, namespace, id, conditionType string,
) (v1alpha1.WorkloadClusterCondition, bool) {
	t.Helper()
	object := &v1alpha1.WorkloadCluster{}
	if err := client.Get(t.Context(), types.NamespacedName{Name: id, Namespace: namespace}, object); err != nil {
		return v1alpha1.WorkloadClusterCondition{}, false
	}
	for _, condition := range object.Status.Conditions {
		if condition.Type == conditionType {
			return condition, true
		}
	}
	return v1alpha1.WorkloadClusterCondition{}, false
}

func projectedMaaSTestConditionStatus(t *testing.T, client clnt.Client, namespace, id, conditionType string) string {
	t.Helper()
	condition, _ := projectedMaaSTestConditionIfExists(t, client, namespace, id, conditionType)
	return string(condition.Status)
}

func waitForMaaSWatch(t *testing.T, watchRequests *atomic.Uint64, previous uint64) {
	t.Helper()
	require.Eventually(t, func() bool { return watchRequests.Load() > previous }, 5*time.Second, 10*time.Millisecond,
		"timed out waiting for the MaaS ManagedCluster informer to start watching")
}

func newMaaSTestOutageAPIServer(
	t *testing.T,
	apiAvailable *atomic.Bool,
	allowWatch chan struct{},
	ordinaryRejected *atomic.Bool,
	watchRequests, healthyWatchRequests *atomic.Uint64,
	interruption *maaSTestWatchInterruption,
	managedClusterMu *sync.Mutex,
	managedCluster map[string]any,
) *httptest.Server {
	writeJSON := func(w http.ResponseWriter, object any) bool {
		if err := json.NewEncoder(w).Encode(object); err != nil {
			t.Errorf("write test API response: %v", err)
			return false
		}
		return true
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		managedClustersPath := "/apis/cluster.open-cluster-management.io/v1/managedclusters"
		managedClusterPath := managedClustersPath + "/spoke-cluster"
		applicationsPath := "/apis/argoproj.io/v1alpha1/namespaces/openshift-gitops/applications"
		if r.URL.Path != managedClustersPath && r.URL.Path != managedClusterPath && r.URL.Path != applicationsPath {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("watch") == "true" {
			watchRequests.Add(1)
			if !apiAvailable.Load() {
				http.Error(w, "MaaS API unavailable", http.StatusServiceUnavailable)
				return
			}
			if interruption.blockHandshake(r.Context()) {
				return
			}
			select {
			case <-allowWatch:
			default:
				if r.URL.Query().Get("sendInitialEvents") == "true" || !ordinaryRejected.Swap(true) {
					http.Error(w, "MaaS watch forbidden", http.StatusForbidden)
					return
				}
				select {
				case <-allowWatch:
				case <-r.Context().Done():
					return
				}
			}
			healthyWatchRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			managedClusterMu.Lock()
			writeSucceeded := writeJSON(w, map[string]any{"type": "ADDED", "object": managedCluster})
			managedClusterMu.Unlock()
			if !writeSucceeded {
				return
			}
			if !writeJSON(w, map[string]any{"type": "BOOKMARK", "object": map[string]any{
				"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
				"metadata": map[string]any{
					"resourceVersion": "1",
					"annotations":     map[string]string{"k8s.io/initial-events-end": "true"},
				},
			}}) {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			interruption.waitForClose(r.Context())
			return
		}
		if !apiAvailable.Load() {
			http.Error(w, "MaaS API unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == applicationsPath {
			w.Header().Set("Content-Type", "application/json")
			writeJSON(w, map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "ApplicationList",
				"metadata": map[string]string{"resourceVersion": "1"}, "items": []any{},
			})
			return
		}
		if r.Method == http.MethodPatch && r.URL.Path == managedClusterPath {
			body, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				http.Error(w, readErr.Error(), http.StatusBadRequest)
				return
			}
			var patch struct {
				Metadata struct {
					ResourceVersion string             `json:"resourceVersion"`
					Labels          map[string]*string `json:"labels"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(body, &patch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			managedClusterMu.Lock()
			metadata := managedCluster["metadata"].(map[string]any)
			if patch.Metadata.ResourceVersion == "" || patch.Metadata.ResourceVersion != metadata["resourceVersion"] {
				managedClusterMu.Unlock()
				http.Error(w, "ManagedCluster resourceVersion precondition failed", http.StatusConflict)
				return
			}
			labels, _ := metadata["labels"].(map[string]any)
			if labels == nil {
				labels = make(map[string]any)
			}
			for key, value := range patch.Metadata.Labels {
				if value == nil {
					delete(labels, key)
				} else {
					labels[key] = *value
				}
			}
			metadata["labels"] = labels
			managedClusterMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			managedClusterMu.Lock()
			writeJSON(w, managedCluster)
			managedClusterMu.Unlock()
			return
		}
		if r.URL.Path == managedClusterPath {
			w.Header().Set("Content-Type", "application/json")
			managedClusterMu.Lock()
			writeJSON(w, managedCluster)
			managedClusterMu.Unlock()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		managedClusterMu.Lock()
		writeJSON(w, map[string]any{
			"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedClusterList",
			"metadata": map[string]string{"resourceVersion": "1"}, "items": []any{managedCluster},
		})
		managedClusterMu.Unlock()
	}))

}
