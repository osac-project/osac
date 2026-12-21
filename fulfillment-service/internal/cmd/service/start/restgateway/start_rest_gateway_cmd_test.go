/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package restgateway

import (
	"reflect"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func handlerName(h handlerRegistrar) string {
	name := runtime.FuncForPC(reflect.ValueOf(h).Pointer()).Name()
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		if prev := strings.LastIndex(name[:idx], "/"); prev >= 0 {
			idx = prev
		}
		name = name[idx+1:]
	}
	return name
}

func handlerNames(handlers []handlerRegistrar) []string {
	names := make([]string, len(handlers))
	for i, h := range handlers {
		names[i] = handlerName(h)
	}
	return names
}

func containsAll(names []string, expected []string) []string {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	var missing []string
	for _, e := range expected {
		if !set[e] {
			missing = append(missing, e)
		}
	}
	return missing
}

var caasHandlers = []string{
	"public/v1.RegisterClusterTemplatesHandler",
	"public/v1.RegisterAddOnOperatorsHandler",
	"public/v1.RegisterClusterCatalogItemsHandler",
	"public/v1.RegisterClustersHandler",
	"public/v1.RegisterClusterVersionsHandler",
	"private/v1.RegisterClusterTemplatesHandler",
	"private/v1.RegisterAddOnOperatorsHandler",
	"private/v1.RegisterClusterCatalogItemsHandler",
	"private/v1.RegisterClustersHandler",
	"private/v1.RegisterClusterVersionsHandler",
}

var vmaasHandlers = []string{
	"public/v1.RegisterComputeInstanceTemplatesHandler",
	"public/v1.RegisterComputeInstanceCatalogItemsHandler",
	"public/v1.RegisterComputeInstancesHandler",
	"public/v1.RegisterConsoleSessionsHandler",
	"public/v1.RegisterInstanceTypesHandler",
	"private/v1.RegisterComputeInstanceTemplatesHandler",
	"private/v1.RegisterComputeInstanceCatalogItemsHandler",
	"private/v1.RegisterComputeInstancesHandler",
	"private/v1.RegisterInstanceTypesHandler",
	"private/v1.RegisterVolumesHandler",
}

var diskImagesHandlers = []string{
	"public/v1.RegisterDiskImagesHandler",
	"private/v1.RegisterDiskImagesHandler",
}

var bmaasHandlers = []string{
	"public/v1.RegisterBareMetalInstanceTemplatesHandler",
	"public/v1.RegisterBareMetalInstanceCatalogItemsHandler",
	"public/v1.RegisterBareMetalInstancesHandler",
	"public/v1.RegisterBareMetalInstanceTypesHandler",
	"private/v1.RegisterBareMetalInstanceTemplatesHandler",
	"private/v1.RegisterBareMetalInstanceCatalogItemsHandler",
	"private/v1.RegisterBareMetalInstancesHandler",
	"private/v1.RegisterBareMetalInstanceTypesHandler",
}

var sharedHandlers = []string{
	"public/v1.RegisterCapabilitiesHandler",
	"public/v1.RegisterProjectsHandler",
	"public/v1.RegisterVirtualNetworksHandler",
	"public/v1.RegisterSubnetsHandler",
	"public/v1.RegisterSecurityGroupsHandler",
	"public/v1.RegisterNATGatewaysHandler",
	"public/v1.RegisterExternalIPPoolsHandler",
	"public/v1.RegisterExternalIPsHandler",
	"public/v1.RegisterExternalIPAttachmentsHandler",
	"public/v1.RegisterRolesHandler",
	"public/v1.RegisterRoleBindingsHandler",
	"public/v1.RegisterServiceAccountsHandler",
	"public/v1.RegisterUsersHandler",
	"public/v1.RegisterSecretsHandler",
	"public/v1.RegisterJsonWebKeySetHandler",
	"public/v1.RegisterStorageTiersHandler",
	"public/v1.RegisterDocumentsHandler",
	"public/v1.RegisterSelfSubjectAccessReviewsHandler",
	"public/v1.RegisterModelsHandler",
	"public/v1.RegisterPlacementClustersHandler",
	"private/v1.RegisterCapabilitiesHandler",
	"private/v1.RegisterProjectsHandler",
	"private/v1.RegisterBillingAccountsHandler",
	"private/v1.RegisterBillingProviderStatusesHandler",
	"private/v1.RegisterTenantBillingAssignmentsHandler",
	"private/v1.RegisterCatalogPricingInputsHandler",
	"private/v1.RegisterProviderRateCardItemsHandler",
	"private/v1.RegisterEventsHandler",
	"private/v1.RegisterHubsHandler",
	"private/v1.RegisterNetworkClassesHandler",
	"private/v1.RegisterSecretsHandler",
	"private/v1.RegisterStorageBackendsHandler",
	"private/v1.RegisterStorageTiersHandler",
	"private/v1.RegisterDocumentsHandler",
	"private/v1.RegisterVirtualNetworksHandler",
	"private/v1.RegisterSubnetsHandler",
	"private/v1.RegisterSecurityGroupsHandler",
	"private/v1.RegisterNATGatewaysHandler",
	"private/v1.RegisterExternalIPPoolsHandler",
	"private/v1.RegisterExternalIPsHandler",
	"private/v1.RegisterExternalIPAttachmentsHandler",
	"private/v1.RegisterRolesHandler",
	"private/v1.RegisterRoleBindingsHandler",
	"private/v1.RegisterServiceAccountsHandler",
	"private/v1.RegisterUsersHandler",
	"private/v1.RegisterSelfSubjectAccessReviewsHandler",
	"public/v1.RegisterQuotaLimitsHandler",
	"public/v1.RegisterQuotaThresholdsHandler",
	"public/v1.RegisterQuotaLimitRequestsHandler",
	"public/v1.RegisterQuotaUsageHandler",
	"public/v1.RegisterQuotaDefaultLimitsHandler",
	"private/v1.RegisterQuotaLimitsHandler",
	"private/v1.RegisterQuotaThresholdsHandler",
	"private/v1.RegisterQuotaLimitRequestsHandler",
	"private/v1.RegisterQuotaUsageHandler",
	"private/v1.RegisterQuotaDefaultLimitsHandler",
	"private/v1.RegisterModelsHandler",
	"private/v1.RegisterPlacementClustersHandler",
}

var _ = Describe("buildHandlerList", func() {
	It("always registers all tier, DiskImages, and shared handlers", func() {
		handlers := buildHandlerList()
		names := handlerNames(handlers)

		Expect(containsAll(names, caasHandlers)).To(BeEmpty(), "missing CaaS handlers")
		Expect(containsAll(names, vmaasHandlers)).To(BeEmpty(), "missing VMaaS handlers")
		Expect(containsAll(names, bmaasHandlers)).To(BeEmpty(), "missing BMaaS handlers")
		Expect(containsAll(names, diskImagesHandlers)).To(BeEmpty(), "missing DiskImages handlers")
		Expect(containsAll(names, sharedHandlers)).To(BeEmpty(), "missing shared handlers")
	})
})
