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
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"

	gwruntime "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type clusterCreateTestConn struct {
	grpc.ClientConnInterface
	invoke func(string, any, any)
}

func (c clusterCreateTestConn) Invoke(_ context.Context, method string, request, response any, _ ...grpc.CallOption) error {
	c.invoke(method, request, response)
	return nil
}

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
	"public/v1.RegisterAuditRecordsHandler",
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
	"public/v1.RegisterPriceEstimatesHandler",
	"public/v1.RegisterSubscriptionsHandler",
	"private/v1.RegisterCapabilitiesHandler",
	"private/v1.RegisterProjectsHandler",
	"private/v1.RegisterBillingAccountsHandler",
	"private/v1.RegisterBillingProviderStatusesHandler",
	"private/v1.RegisterTenantBillingAssignmentsHandler",
	"private/v1.RegisterCatalogPricingInputsHandler",
	"private/v1.RegisterProviderRateCardItemsHandler",
	"private/v1.RegisterPriceEstimatesHandler",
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
	"private/v1.RegisterSubscriptionsHandler",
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

var _ = Describe("Clusters Create REST binding", func() {
	DescribeTable("reads the selection from the cluster object body",
		func(path, method, body string, wantStatus int, wantPresent bool, wantIDs []string) {
			var invoked bool
			var present bool
			var ids []string
			conn := clusterCreateTestConn{invoke: func(gotMethod string, request, response any) {
				invoked = true
				Expect(gotMethod).To(Equal(method))
				switch req := request.(type) {
				case *publicv1.ClustersCreateRequest:
					object := req.GetObject()
					Expect(object.GetMetadata().GetName()).To(Equal("cluster-order"))
					spec := object.GetSpec()
					present = spec.HasAddOnOperators()
					for _, item := range spec.GetAddOnOperators().GetItems() {
						ids = append(ids, item.GetId())
					}
					response.(*publicv1.ClustersCreateResponse).SetObject(object)
				case *privatev1.ClustersCreateRequest:
					object := req.GetObject()
					Expect(object.GetMetadata().GetName()).To(Equal("cluster-order"))
					spec := object.GetSpec()
					present = spec.HasAddOnOperators()
					for _, item := range spec.GetAddOnOperators().GetItems() {
						ids = append(ids, item.GetId())
					}
					response.(*privatev1.ClustersCreateResponse).SetObject(object)
				default:
					Fail("unexpected Clusters Create request")
				}
			}}
			ctx := context.Background()
			mux := gwruntime.NewServeMux()
			Expect(publicv1.RegisterClustersHandlerClient(ctx, mux, publicv1.NewClustersClient(conn))).To(Succeed())
			Expect(privatev1.RegisterClustersHandlerClient(ctx, mux, privatev1.NewClustersClient(conn))).To(Succeed())

			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)

			Expect(res.Code).To(Equal(wantStatus), res.Body.String())
			Expect(invoked).To(Equal(wantStatus == http.StatusOK))
			if invoked {
				Expect(present).To(Equal(wantPresent))
				Expect(ids).To(ConsistOf(wantIDs))
			}
		},
		Entry("public omission", "/api/fulfillment/v1/clusters", publicv1.Clusters_Create_FullMethodName,
			`{"metadata":{"name":"cluster-order"},"spec":{}}`, http.StatusOK, false, []string{}),
		Entry("public explicit empty", "/api/fulfillment/v1/clusters", publicv1.Clusters_Create_FullMethodName,
			`{"metadata":{"name":"cluster-order"},"spec":{"add_on_operators":{"items":[]}}}`, http.StatusOK, true, []string{}),
		Entry("private explicit empty", "/api/private/v1/clusters", privatev1.Clusters_Create_FullMethodName,
			`{"metadata":{"name":"cluster-order"},"spec":{"add_on_operators":{"items":[]}}}`, http.StatusOK, true, []string{}),
		Entry("private nonempty", "/api/private/v1/clusters", privatev1.Clusters_Create_FullMethodName,
			`{"metadata":{"name":"cluster-order"},"spec":{"add_on_operators":{"items":[{"id":"operator-one"}]}}}`,
			http.StatusOK, true, []string{"operator-one"}),
		Entry("rejects the former array shape", "/api/fulfillment/v1/clusters", publicv1.Clusters_Create_FullMethodName,
			`{"metadata":{"name":"cluster-order"},"spec":{"add_on_operators":[]}}`, http.StatusBadRequest, false, []string{}),
	)
})
