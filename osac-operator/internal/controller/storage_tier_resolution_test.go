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
	"slices"
	"testing"

	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestGetCaaSStorageClasses(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add storagev1 to scheme: %v", err)
	}

	makeSC := func(name string, labels, params map[string]string) *storagev1.StorageClass {
		return &storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Name:   name,
				Labels: labels,
			},
			Provisioner: "csi.osac.openshift.io",
			Parameters:  params,
		}
	}

	tests := []struct {
		name              string
		objects           []client.Object
		tenantName        string
		wantResolved      []v1alpha1.ResolvedStorageClass
		wantAmbiguous     []string
		wantErrorNonEmpty bool
	}{
		{
			name:       "pared-down managed-by label and osac.tier parameter",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("osac-tenant-a-gold",
					map[string]string{osacManagedByLabel: osacCSIDriverManagedByValue},
					map[string]string{"osac.tier": "gold"}),
			},
			wantResolved: []v1alpha1.ResolvedStorageClass{
				{Name: "osac-tenant-a-gold", Tier: "gold"},
			},
		},
		{
			name:       "legacy tier parameter fallback",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("osac-tenant-a-silver",
					map[string]string{osacManagedByLabel: osacCSIDriverManagedByValue},
					map[string]string{"tier": "silver"}),
			},
			wantResolved: []v1alpha1.ResolvedStorageClass{
				{Name: "osac-tenant-a-silver", Tier: "silver"},
			},
		},
		{
			name:       "legacy tenant and storage-tier labels",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("osac-tenant-a-bronze",
					map[string]string{
						osacTenantKey:        "tenant-a",
						osacStorageTierLabel: "bronze",
					},
					nil),
			},
			wantResolved: []v1alpha1.ResolvedStorageClass{
				{Name: "osac-tenant-a-bronze", Tier: "bronze"},
			},
		},
		{
			name:       "class carrying both managed-by and tenant labels is not double-counted",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("osac-tenant-a-gold",
					map[string]string{
						osacManagedByLabel:   osacCSIDriverManagedByValue,
						osacTenantKey:        "tenant-a",
						osacStorageTierLabel: "gold",
					},
					map[string]string{"osac.tier": "gold"}),
			},
			wantResolved: []v1alpha1.ResolvedStorageClass{
				{Name: "osac-tenant-a-gold", Tier: "gold"},
			},
		},
		{
			name:       "duplicate classes for the same osac.tier are flagged ambiguous",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("osac-tenant-a-gold-1",
					map[string]string{osacManagedByLabel: osacCSIDriverManagedByValue},
					map[string]string{"osac.tier": "gold"}),
				makeSC("osac-tenant-a-gold-2",
					map[string]string{osacManagedByLabel: osacCSIDriverManagedByValue},
					map[string]string{"osac.tier": "gold"}),
			},
			wantAmbiguous:     []string{"gold"},
			wantErrorNonEmpty: true,
		},
		{
			name:       "unmanaged StorageClass is ignored",
			tenantName: "tenant-a",
			objects: []client.Object{
				makeSC("user-custom-sc",
					map[string]string{"example.com/owner": "user"},
					map[string]string{"osac.tier": "gold"}),
			},
			wantErrorNonEmpty: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			got, err := getCaaSStorageClasses(context.Background(), fakeClient, tc.tenantName)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got.resolved, tc.wantResolved) {
				t.Errorf("resolved = %+v, want %+v", got.resolved, tc.wantResolved)
			}
			if !slices.Equal(got.ambiguousTiers, tc.wantAmbiguous) {
				t.Errorf("ambiguousTiers = %+v, want %+v", got.ambiguousTiers, tc.wantAmbiguous)
			}
			if tc.wantErrorNonEmpty && len(got.errorMessages) == 0 {
				t.Errorf("expected non-empty errorMessages, got none")
			}
			if !tc.wantErrorNonEmpty && len(got.errorMessages) > 0 {
				t.Errorf("unexpected errorMessages: %v", got.errorMessages)
			}
		})
	}
}
