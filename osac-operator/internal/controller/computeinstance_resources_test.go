/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestResolveVMNamespace(t *testing.T) {
	const (
		instanceID          = "vm-id"
		networkingNamespace = "networking"
		vmNamespace         = "vm-placement"
	)
	tenantKey := client.ObjectKey{Namespace: "tenants", Name: "tenant-a"}
	attachment := &v1alpha1.NetworkAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "computeinstance-vm-id",
			Namespace:   networkingNamespace,
			Annotations: map[string]string{osacTenantKey: tenantKey.Name},
		},
		Spec: v1alpha1.NetworkAttachmentSpec{
			Target: v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetComputeInstance, ID: instanceID},
		},
		Status: v1alpha1.NetworkAttachmentStatus{
			VMAttachment: &v1alpha1.NetworkAttachmentVMAttachment{Namespace: vmNamespace},
			Conditions: []metav1.Condition{{
				Type: "Ready", Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonProgressing,
			}},
		},
	}
	pending := attachment.DeepCopy()
	pending.Status.VMAttachment = nil
	emptyNamespace := attachment.DeepCopy()
	emptyNamespace.Status.VMAttachment.Namespace = ""
	terminating := attachment.DeepCopy()
	deletionTime := metav1.Now()
	terminating.DeletionTimestamp = &deletionTime
	terminating.Finalizers = []string{osacComputeInstanceFinalizer}
	foreignTenant := attachment.DeepCopy()
	foreignTenant.Annotations[osacTenantKey] = "tenant-b"
	wrongTarget := attachment.DeepCopy()
	wrongTarget.Spec.Target.ID = "other-id"
	wrongKind := attachment.DeepCopy()
	wrongKind.Spec.Target.Kind = v1alpha1.NetworkAttachmentTargetBareMetalInstance

	tenant := &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantKey.Name, Namespace: tenantKey.Namespace},
		Status:     v1alpha1.TenantStatus{Phase: v1alpha1.TenantPhaseReady, Namespace: "tenant-workloads"},
	}
	tenantFallback := tenant.DeepCopy()
	tenantFallback.Status.Namespace = ""
	unreadyTenant := tenant.DeepCopy()
	unreadyTenant.Status.Phase = v1alpha1.TenantPhaseProgressing
	deletingTenant := tenant.DeepCopy()
	deletingTenant.DeletionTimestamp = &deletionTime
	deletingTenant.Finalizers = []string{"osac.openshift.io/tenant-test"}

	readErr := errors.New("hub read failed")
	scheme := runtime.NewScheme()
	NewWithT(t).Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	for _, tc := range []struct {
		name              string
		networkingEnabled bool
		object            client.Object
		readError         error
		wantNamespace     string
		wantError         types.GomegaMatcher
	}{
		{name: "uses accepted placement while attachment is progressing", networkingEnabled: true, object: attachment, wantNamespace: vmNamespace},
		{name: "waits for a missing attachment", networkingEnabled: true},
		{name: "waits for an unaccepted attachment", networkingEnabled: true, object: pending},
		{name: "waits for a namespace in the attachment result", networkingEnabled: true, object: emptyNamespace},
		{name: "waits while the attachment is terminating", networkingEnabled: true, object: terminating},
		{name: "rejects another tenant's attachment", networkingEnabled: true, object: foreignTenant, wantError: MatchError(ContainSubstring("does not match the owner and tenant"))},
		{name: "rejects an attachment targeting another instance", networkingEnabled: true, object: wrongTarget, wantError: MatchError(ContainSubstring("does not match the owner and tenant"))},
		{name: "rejects an attachment targeting another kind", networkingEnabled: true, object: wrongKind, wantError: MatchError(ContainSubstring("does not match the owner and tenant"))},
		{name: "propagates attachment reader errors", networkingEnabled: true, readError: readErr, wantError: MatchError(readErr)},
		{name: "uses the tenant status namespace with networking disabled", object: tenant, wantNamespace: "tenant-workloads"},
		{name: "falls back to the tenant name with networking disabled", object: tenantFallback, wantNamespace: tenantKey.Name},
		{name: "waits for tenant readiness with networking disabled", object: unreadyTenant},
		{name: "reports a missing tenant with networking disabled", wantError: MatchError(apierrors.IsNotFound, "a Kubernetes NotFound error")},
		{name: "rejects a deleting tenant with networking disabled", object: deletingTenant, wantError: MatchError(ErrTenantBeingDeleted)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if tc.object != nil {
				builder.WithObjects(tc.object)
			}
			if tc.readError != nil {
				builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
						return tc.readError
					},
				})
			}
			wantError := tc.wantError
			if wantError == nil {
				wantError = Succeed()
			}
			namespace, err := resolveVMNamespace(t.Context(), builder.Build(), instanceID, tenantKey, networkingNamespace, tc.networkingEnabled)
			g.Expect(err).To(wantError)
			g.Expect(namespace).To(Equal(tc.wantNamespace))
		})
	}

	t.Run("requires the ComputeInstance ID before reading placement", func(t *testing.T) {
		g := NewWithT(t)
		for _, networkingEnabled := range []bool{true, false} {
			namespace, err := resolveVMNamespace(t.Context(), nil, "", tenantKey, networkingNamespace, networkingEnabled)
			g.Expect(err).To(MatchError(ContainSubstring("ComputeInstance ID is required")))
			g.Expect(namespace).To(BeEmpty())
		}
	})
}
