/*
Copyright 2025.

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
	"fmt"
	"regexp"
	"sort"
	"strings"

	storagev1 "k8s.io/api/storage/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

type tierResolutionResult struct {
	resolved          []v1alpha1.ResolvedStorageClass
	resolvedMessages  []string
	errorMessages     []string
	duplicateMessages []string
	// ambiguousTiers holds the name of every tier excluded from resolved because
	// multiple StorageClasses matched it — a distinct, separately-reported problem
	// from a tier having no StorageClass at all.
	ambiguousTiers []string
}

func (r *tierResolutionResult) conditionMessage() string {
	parts := make([]string, 0, len(r.resolvedMessages)+len(r.errorMessages))
	parts = append(parts, r.resolvedMessages...)
	parts = append(parts, r.errorMessages...)
	return strings.Join(parts, "; ")
}

var tierLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)

// joinStorageClassNames renders the names of one tier's StorageClasses, sorted: the
// client's List returns them in no defined order, and a condition or event message
// that reorders its names between reconciles reads as a new problem.
func joinStorageClassNames(items []storagev1.StorageClass) (joined string, names []string) {
	names = make([]string, len(items))
	for i := range items {
		names[i] = items[i].GetName()
	}
	sort.Strings(names)
	return strings.Join(names, ", "), names
}

const (
	osacManagedByLabel          = "osac.openshift.io/managed-by"
	osacCSIDriverManagedByValue = "osac-csi-driver"
	osacCSITierParameter        = "osac.tier"
	legacyCSITierParameter      = "tier"
)

func groupByTier(scList []storagev1.StorageClass) map[string][]storagev1.StorageClass {
	groups := make(map[string][]storagev1.StorageClass)
	for _, sc := range scList {
		raw, exists := sc.GetLabels()[osacStorageTierLabel]
		if !exists || raw == "" {
			continue
		}
		tier := strings.ToLower(raw)
		if !tierLabelPattern.MatchString(tier) {
			continue
		}
		groups[tier] = append(groups[tier], sc)
	}
	return groups
}

func caasStorageClassTier(sc storagev1.StorageClass) (string, bool) {
	raw := sc.Parameters[osacCSITierParameter]
	if raw == "" {
		raw = sc.Parameters[legacyCSITierParameter]
	}
	if raw == "" {
		raw = sc.GetLabels()[osacStorageTierLabel]
	}
	tier := strings.ToLower(raw)
	if tier == "" || !tierLabelPattern.MatchString(tier) {
		return "", false
	}
	return tier, true
}

func groupCaaSByTier(scList []storagev1.StorageClass) map[string][]storagev1.StorageClass {
	groups := make(map[string][]storagev1.StorageClass)
	for _, sc := range scList {
		tier, ok := caasStorageClassTier(sc)
		if !ok {
			continue
		}
		groups[tier] = append(groups[tier], sc)
	}
	return groups
}

// resolvedStorageClassMessage renders the condition message for one resolved
// StorageClass, naming the scope it was resolved in.
func resolvedStorageClassMessage(sc v1alpha1.ResolvedStorageClass, scope string) string {
	return fmt.Sprintf("tier %q: StorageClass %q (%s)", sc.Tier, sc.Name, scope)
}

func resolveTierGroups(
	ctx context.Context,
	byTier map[string][]storagev1.StorageClass,
	tenantLabelValue, resolvedScope, duplicateScope string,
	expectedTiers map[string]struct{},
) tierResolutionResult {
	log := ctrllog.FromContext(ctx)

	sortedTiers := make([]string, 0, len(byTier))
	for tier := range byTier {
		if expectedTiers != nil {
			if _, ok := expectedTiers[tier]; !ok {
				continue
			}
		}
		sortedTiers = append(sortedTiers, tier)
	}
	sort.Strings(sortedTiers)

	var result tierResolutionResult
	for _, tier := range sortedTiers {
		scs := byTier[tier]
		if len(scs) == 1 {
			resolved := v1alpha1.ResolvedStorageClass{
				Name: scs[0].GetName(),
				Tier: tier,
			}
			result.resolved = append(result.resolved, resolved)
			result.resolvedMessages = append(result.resolvedMessages,
				resolvedStorageClassMessage(resolved, resolvedScope))
		} else {
			joined, names := joinStorageClassNames(scs)
			msg := fmt.Sprintf("tier %q: multiple %s StorageClasses [%s]", tier, duplicateScope, joined)
			log.Info(msg, "tenant", tenantLabelValue, "tier", tier, "storageClasses", names)
			result.errorMessages = append(result.errorMessages, msg)
			result.duplicateMessages = append(result.duplicateMessages, msg)
			result.ambiguousTiers = append(result.ambiguousTiers, tier)
		}
	}

	return result
}

func resolveLabeledStorageClasses(
	ctx context.Context,
	targetClient client.Client,
	tenantLabelValue, resolvedScope, duplicateScope string,
	expectedTiers map[string]struct{},
) (tierResolutionResult, error) {
	scList := &storagev1.StorageClassList{}
	if err := targetClient.List(ctx, scList, client.MatchingLabels{osacTenantKey: tenantLabelValue}); err != nil {
		return tierResolutionResult{}, err
	}

	return resolveTierGroups(ctx, groupByTier(scList.Items), tenantLabelValue, resolvedScope, duplicateScope, expectedTiers), nil
}

// getCaaSStorageClasses discovers OSAC-managed StorageClasses on a single-tenant
// CaaS guest cluster with a single List call. It matches classes labeled
// osac.openshift.io/managed-by=osac-csi-driver as well as tenant-labeled
// classes (LVMS, VAST and OSAC CSI classes from earlier releases), and reads
// the tier from parameters["osac.tier"] (falling back to parameters["tier"]
// and the osac.openshift.io/storage-tier label).
func getCaaSStorageClasses(ctx context.Context, caasClient client.Client, tenantName string) (tierResolutionResult, error) {
	scList := &storagev1.StorageClassList{}
	if err := caasClient.List(ctx, scList); err != nil {
		return tierResolutionResult{}, err
	}

	items := make([]storagev1.StorageClass, 0, len(scList.Items))
	for _, sc := range scList.Items {
		labels := sc.GetLabels()
		if labels[osacManagedByLabel] == osacCSIDriverManagedByValue || (tenantName != "" && labels[osacTenantKey] == tenantName) {
			items = append(items, sc)
		}
	}

	result := resolveTierGroups(ctx, groupCaaSByTier(items), tenantName, "tenant-specific", "tenant", nil)
	if len(result.resolved) == 0 && len(result.errorMessages) == 0 {
		result.errorMessages = append(result.errorMessages,
			fmt.Sprintf("no OSAC StorageClasses found on CaaS cluster for tenant %q", tenantName))
	}

	return result, nil
}

func getTenantStorageClasses(ctx context.Context, targetClient client.Client, tenantName string) (tierResolutionResult, error) {
	result, err := resolveLabeledStorageClasses(ctx, targetClient, tenantName, "tenant-specific", "tenant", nil)
	if err != nil {
		return tierResolutionResult{}, err
	}

	if len(result.resolved) == 0 && len(result.errorMessages) == 0 {
		result.errorMessages = append(result.errorMessages,
			fmt.Sprintf("no StorageClasses with %s label found for tenant %q", osacStorageTierLabel, tenantName))
	}

	return result, nil
}

func tierNameSet(tiers []provisioning.TierDefinition) map[string]struct{} {
	set := make(map[string]struct{}, len(tiers))
	for _, t := range tiers {
		set[strings.ToLower(t.Name)] = struct{}{}
	}
	return set
}

// getCSPStorageClasses resolves StorageClasses labeled osac.openshift.io/tenant=csp-managed
// for the configured CSP-managed storage tiers.
func getCSPStorageClasses(
	ctx context.Context,
	targetClient client.Client,
	cspTiers []provisioning.TierDefinition,
) (tierResolutionResult, error) {
	return resolveLabeledStorageClasses(ctx, targetClient, cspManagedTenantValue, cspManagedTenantValue, cspManagedTenantValue, tierNameSet(cspTiers))
}

// getTenantCSPStorageClasses resolves StorageClasses labeled
// osac.openshift.io/tenant=<tenant-name> for the configured CSP-managed
// storage tiers of that one tenant.
func getTenantCSPStorageClasses(
	ctx context.Context,
	targetClient client.Client,
	tenantName string,
	cspTiers []provisioning.TierDefinition,
) (tierResolutionResult, error) {
	return resolveLabeledStorageClasses(ctx, targetClient, tenantName, "tenant-specific", "tenant", tierNameSet(cspTiers))
}

// mergeCSPStorageClassScopes merges the shared-scope (osac.openshift.io/tenant=csp-managed)
// and tenant-scope resolution results for one tenant's CSP-managed tiers. A tier resolved in
// both scopes keeps the tenant-specific StorageClass, shadowing the shared one; duplicate and
// ambiguous reporting from either scope is preserved.
func mergeCSPStorageClassScopes(shared, tenantSpecific tierResolutionResult) tierResolutionResult {
	if len(tenantSpecific.resolved) == 0 && len(tenantSpecific.duplicateMessages) == 0 &&
		len(tenantSpecific.errorMessages) == 0 {
		return shared
	}

	shadowed := make(map[string]struct{}, len(tenantSpecific.resolved))
	for _, sc := range tenantSpecific.resolved {
		shadowed[sc.Tier] = struct{}{}
	}

	// scopes tracks the resolution scope of each merged entry so
	// resolvedMessages can be regenerated in lockstep after sorting.
	scopes := make(map[string]string, len(tenantSpecific.resolved)+len(shared.resolved))
	merged := tierResolutionResult{
		resolved: make([]v1alpha1.ResolvedStorageClass, 0, len(tenantSpecific.resolved)+len(shared.resolved)),
	}
	for _, sc := range tenantSpecific.resolved {
		merged.resolved = append(merged.resolved, sc)
		scopes[sc.Tier] = "tenant-specific"
	}
	for _, sc := range shared.resolved {
		if _, ok := shadowed[sc.Tier]; ok {
			continue
		}
		merged.resolved = append(merged.resolved, sc)
		scopes[sc.Tier] = cspManagedTenantValue
	}

	sort.Slice(merged.resolved, func(i, j int) bool {
		return merged.resolved[i].Tier < merged.resolved[j].Tier
	})
	for _, sc := range merged.resolved {
		merged.resolvedMessages = append(merged.resolvedMessages,
			resolvedStorageClassMessage(sc, scopes[sc.Tier]))
	}

	merged.errorMessages = append(merged.errorMessages, shared.errorMessages...)
	merged.errorMessages = append(merged.errorMessages, tenantSpecific.errorMessages...)
	merged.duplicateMessages = append(merged.duplicateMessages, shared.duplicateMessages...)
	merged.duplicateMessages = append(merged.duplicateMessages, tenantSpecific.duplicateMessages...)
	merged.ambiguousTiers = append(merged.ambiguousTiers, shared.ambiguousTiers...)
	merged.ambiguousTiers = append(merged.ambiguousTiers, tenantSpecific.ambiguousTiers...)

	return merged
}
