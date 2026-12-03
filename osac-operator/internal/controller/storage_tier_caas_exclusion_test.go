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
	"reflect"
	"testing"

	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

// TestFilterCaasProvisionableTiers verifies only lvms-served tiers are
// dropped from the CaaS tier list; other providers pass through untouched,
// including near-miss provider names that must not count as lvms.
func TestFilterCaasProvisionableTiers(t *testing.T) {
	tiers := []provisioning.TierDefinition{
		{Name: "local", Provider: "lvms"},
		{Name: "local-underscore", Provider: "lvms_storage"},
		{Name: "local-hyphen", Provider: "lvms-storage"},
		{Name: "near-miss", Provider: "lvmsx"},
		{Name: "near-miss-prefix", Provider: "ylvms"},
		{Name: "no-provider", Provider: ""},
		{Name: "block", Provider: "vast"},
		{Name: "archive", Provider: "ceph"},
	}

	got := filterCaasProvisionableTiers(tiers)
	names := make([]string, 0, len(got))
	for _, tier := range got {
		names = append(names, tier.Name)
	}
	if want := []string{"near-miss", "near-miss-prefix", "no-provider", "block", "archive"}; !reflect.DeepEqual(names, want) {
		t.Errorf("filtered tier names = %v, want %v", names, want)
	}

	if got := filterCaasProvisionableTiers(nil); len(got) != 0 {
		t.Errorf("filterCaasProvisionableTiers(nil) = %#v, want empty", got)
	}
}

// TestGetTenantStorageClassesForTiers verifies the tier-restricted resolution
// used for CaaS guest readiness: StorageClasses for tiers outside the
// expected set (a leftover local/lvms class) are ignored, a nil tier list
// resolves every labeled tier, and an empty tier list resolves none.
func TestGetTenantStorageClassesForTiers(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	tenantName := "caas-exclusion-tenant"
	newSC := func(name, tier string) *storagev1.StorageClass {
		return &storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					osacTenantKey:        tenantName,
					osacStorageTierLabel: tier,
				},
			},
			Provisioner: "kubernetes.io/no-provisioner",
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		newSC("local-sc", "local"),
		newSC("block-sc", "block"),
	).Build()

	resolvedTiers := func(result tierResolutionResult) []string {
		tiers := make([]string, 0, len(result.resolved))
		for _, sc := range result.resolved {
			tiers = append(tiers, sc.Tier)
		}
		return tiers
	}

	// nil tiers resolves every labeled tier.
	result, err := getTenantStorageClassesForTiers(context.Background(), c, tenantName, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"block", "local"}; !reflect.DeepEqual(resolvedTiers(result), want) {
		t.Errorf("resolved tiers = %v, want %v", resolvedTiers(result), want)
	}

	// Restricted to the vast tier: the leftover local class is ignored.
	result, err = getTenantStorageClassesForTiers(context.Background(), c, tenantName,
		[]provisioning.TierDefinition{{Name: "block", Provider: "vast"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"block"}; !reflect.DeepEqual(resolvedTiers(result), want) {
		t.Errorf("resolved tiers = %v, want %v", resolvedTiers(result), want)
	}
	if len(result.resolved) != 1 || result.resolved[0].Name != "block-sc" {
		t.Errorf("resolved classes = %#v, want exactly [block-sc]", result.resolved)
	}

	// An empty tier list resolves nothing and reports the missing classes.
	result, err = getTenantStorageClassesForTiers(context.Background(), c, tenantName,
		[]provisioning.TierDefinition{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.resolved) != 0 {
		t.Errorf("resolved classes = %#v, want none", result.resolved)
	}
	if len(result.errorMessages) == 0 {
		t.Error("expected a missing-StorageClasses message when no tier resolves")
	}
}
