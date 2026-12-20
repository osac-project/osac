/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("REST gateway", func() {
	var (
		ctx             context.Context
		templatesClient privatev1.ClusterTemplatesClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		templatesClient = privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
	})

	It("Should use protobuf field names in JSON representation", Label("area:core"), func() {
		// Create a cluster template:
		templateID := newTemplateID("my")
		_, err := templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:          templateID,
				Title:       "My template",
				Description: "My template.",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := templatesClient.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
				Id: templateID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Retrieve the template via REST API:
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodGet,
			fmt.Sprintf("/api/fulfillment/v1/cluster_templates/%s", templateID),
			nil,
		)
		Expect(err).ToNot(HaveOccurred())
		response, err := tool.ExternalView().UserClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		data, err := io.ReadAll(response.Body)
		Expect(err).ToNot(HaveOccurred())
		var body map[string]any
		err = json.Unmarshal(data, &body)
		Expect(err).ToNot(HaveOccurred())

		// Verify field names:
		Expect(body).NotTo(HaveKey("node_sets"))
	})

	It("Should return the deleted object directly from the public REST gateway", Label("area:core"), func() {
		// Create a cluster template with no finalizers, so the delete is accepted immediately:
		templateID := newTemplateID("rest-delete")
		_, err := templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:          templateID,
				Title:       "REST delete template",
				Description: "REST delete template.",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodDelete,
			fmt.Sprintf("/api/fulfillment/v1/cluster_templates/%s", templateID),
			nil,
		)
		Expect(err).ToNot(HaveOccurred())
		response, err := tool.ExternalView().AdminClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusOK), string(data))

		var body map[string]any
		Expect(json.Unmarshal(data, &body)).To(Succeed())
		Expect(body).To(HaveKeyWithValue("id", templateID))
		metadata, ok := body["metadata"].(map[string]any)
		Expect(ok).To(BeTrue(), string(data))
		deletionTimestamp, ok := metadata["deletion_timestamp"].(string)
		Expect(ok).To(BeTrue(), string(data))
		Expect(deletionTimestamp).ToNot(BeEmpty())
		Expect(body).NotTo(HaveKey("object"))
	})

	It("Should be possible to fetch cluster templates via private REST API", Label("area:core"), func() {
		// Create a cluster template:
		templateID := newTemplateID("my")
		_, err := templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:          templateID,
				Title:       "My private template",
				Description: "My private template.",
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			_, err := templatesClient.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{
				Id: templateID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// Retrieve the template via private REST API:
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodGet,
			fmt.Sprintf("/api/private/v1/cluster_templates/%s", templateID),
			nil,
		)
		Expect(err).ToNot(HaveOccurred())
		response, err := tool.InternalView().AdminClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		data, err := io.ReadAll(response.Body)
		Expect(err).ToNot(HaveOccurred())
		var body map[string]any
		err = json.Unmarshal(data, &body)
		Expect(err).ToNot(HaveOccurred())

		// Verify the response contains the expected fields:
		Expect(body).To(HaveKey("id"))
		Expect(body).To(HaveKey("title"))
		Expect(body).To(HaveKey("description"))
		Expect(body).NotTo(HaveKey("node_sets"))
		Expect(body["id"]).To(Equal(templateID))
		Expect(body["title"]).To(Equal("My private template"))
		Expect(body["description"]).To(Equal("My private template."))

	})

	It("returns an unauthenticated error for an expired Keycloak token", Label("area:core"), func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		_, originalClient, err := getKeycloakClient(ctx, "osac-cli")
		Expect(err).ToNot(HaveOccurred())
		shortLivedClient, err := cloneJSONMap(originalClient)
		Expect(err).ToNot(HaveOccurred())
		testClientName := "rest-expired-" + uuid.New()
		delete(shortLivedClient, "id")
		if protocolMappers, ok := shortLivedClient["protocolMappers"].([]any); ok {
			for _, value := range protocolMappers {
				if mapper, ok := value.(map[string]any); ok {
					delete(mapper, "id")
				}
			}
		}
		shortLivedClient["clientId"] = testClientName
		shortLivedClient["name"] = "Fulfillment expired-token integration test"
		attributes, ok := shortLivedClient["attributes"].(map[string]interface{})
		if !ok {
			attributes = make(map[string]interface{})
			shortLivedClient["attributes"] = attributes
		}
		attributes["access.token.lifespan"] = "1"
		code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodPost, "/clients", shortLivedClient)
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Equal(http.StatusCreated))
		DeferCleanup(func(cleanupCtx context.Context) {
			clientID, _, getErr := getKeycloakClient(cleanupCtx, testClientName)
			Expect(getErr).ToNot(HaveOccurred())
			Expect(deleteKeycloakClient(cleanupCtx, clientID)).To(Succeed())
		})

		token, err := tool.simulateOIDCLogin(
			ctx, testClientName, "http://localhost", "", "", userUsername, usersPassword,
		)
		Expect(err).ToNot(HaveOccurred())
		claims, err := parseJWTClaims(token)
		Expect(err).ToNot(HaveOccurred())
		Expect(claims["iss"]).To(Equal(fmt.Sprintf("https://%s/realms/osac", keycloakAddr)))
		Expect(jwtAudiences(claims)).To(ContainElement("osac-api"))
		issuedAt, err := claims.GetIssuedAt()
		Expect(err).ToNot(HaveOccurred())
		expiresAt, err := claims.GetExpirationTime()
		Expect(err).ToNot(HaveOccurred())
		Expect(expiresAt.Time.Sub(issuedAt.Time)).To(BeNumerically("<=", 3*time.Second))

		staticTokenSource, err := auth.NewStaticTokenSource().
			SetLogger(tool.logger).
			SetToken(&auth.Token{Access: token, Expiry: expiresAt.Time}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		conn, err := tool.makeGrpcConn(externalServiceAddr, staticTokenSource)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(conn.Close()).To(Succeed()) })

		By("waiting for the protected gRPC method to reject the expired bearer")
		clusterTemplates := publicv1.NewClusterTemplatesClient(conn)
		Eventually(func(g Gomega) {
			_, listErr := clusterTemplates.List(ctx, publicv1.ClusterTemplatesListRequest_builder{}.Build())
			g.Expect(grpcstatus.Code(listErr)).To(Equal(grpccodes.Unauthenticated))
			g.Expect(grpcstatus.Convert(listErr).Message()).To(ContainSubstring("token expired"))
		}, 20*time.Second, 250*time.Millisecond).Should(Succeed())

		By("checking that the public REST gateway maps the expired token to HTTP 401")
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodGet,
			"/api/fulfillment/v1/cluster_templates",
			nil,
		)
		Expect(err).ToNot(HaveOccurred())
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := tool.ExternalView().AnonymousClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusUnauthorized))
		body, err := io.ReadAll(response.Body)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(body)).To(ContainSubstring("token expired"))
	})

	// Billing accounts and assignments are private-only, so their public routes do not exist and return 404. The
	// tenant spend status read is the single public billing route: it exists and, with no provider configured,
	// answers 200 with state UNKNOWN instead of failing. The dev deployment configures no billing provider, so the
	// private billing routes that need one carry the disabled-mode error: FAILED_PRECONDITION over gRPC maps to HTTP
	// 400 here.
	It("Should serve the public spend status route and keep the other billing routes private", Label("billing", "area:metering"), func(ctx context.Context) {
		// The read takes a tenant name, not an id, so the generated name is what the routes address.
		tenant := "spend-status-" + uuid.New()
		tenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		tenantID := createTenant(ctx, tenants, tenant)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, tenants, privatev1.NewProjectsClient(tool.InternalView().AdminConn()), tenantID, tenant)
		})

		for _, path := range []string{
			"/api/fulfillment/v1/billing/accounts",
			"/api/fulfillment/v1/billing/tenant_billing_assignments",
		} {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			Expect(err).ToNot(HaveOccurred())
			response, err := tool.ExternalView().AdminClient().Do(request)
			Expect(err).ToNot(HaveOccurred())
			response.Body.Close()
			Expect(response.StatusCode).To(Equal(http.StatusNotFound), path)
		}

		// Unknown is not zero: the disabled answer reports no balance at all. The reason distinguishes a deployment
		// without a provider from a tenant without a billing assignment, and both mean there are no funds to read.
		expectUnknownSpendStatus := func(response *http.Response, path string) {
			GinkgoHelper()
			Expect(response.StatusCode).To(Equal(http.StatusOK), path)
			var status map[string]any
			Expect(json.NewDecoder(response.Body).Decode(&status)).To(Succeed(), path)
			Expect(status).To(HaveKeyWithValue("tenant", tenant), path)
			Expect(status).To(HaveKeyWithValue("status", "SPEND_STATE_UNKNOWN"), path)
			Expect(status["unknown_reason"]).To(BeElementOf(
				"SPEND_UNKNOWN_REASON_NOT_CONFIGURED",
				"SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT",
			), path)
			Expect(status).ToNot(HaveKey("balance"), path)
		}

		publicPath := "/api/fulfillment/v1/spend_status/" + tenant
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, publicPath, nil)
		Expect(err).ToNot(HaveOccurred())
		response, err := tool.ExternalView().AdminClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		expectUnknownSpendStatus(response, publicPath)

		privatePath := "/api/private/v1/spend_status/" + tenant
		request, err = http.NewRequestWithContext(ctx, http.MethodGet, privatePath, nil)
		Expect(err).ToNot(HaveOccurred())
		response, err = tool.InternalView().AdminClient().Do(request)
		Expect(err).ToNot(HaveOccurred())
		defer response.Body.Close()
		expectUnknownSpendStatus(response, privatePath)

		private := map[string]func(*http.Request) (*http.Response, error){
			"/api/private/v1/billing/accounts":                   tool.InternalView().AdminClient().Do,
			"/api/private/v1/billing/tenant_billing_assignments": tool.InternalView().AdminClient().Do,
		}
		for path, do := range private {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			Expect(err).ToNot(HaveOccurred())
			response, err := do(request)
			Expect(err).ToNot(HaveOccurred())
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			Expect(err).ToNot(HaveOccurred())
			Expect(response.StatusCode).To(Equal(http.StatusBadRequest), path)
			Expect(string(data)).To(ContainSubstring("billing is not configured"), path)
		}
	})
})

var _ = Describe("Projects REST gateway", Label("projects-rest", "area:core"), func() {
	It("serves tenant-filtered Lists and administrator Gets through public and private routes", func(ctx context.Context) {
		projects := privatev1.NewProjectsClient(tool.InternalView().AdminConn())
		filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.name == ''", usersGroup)
		roots, err := projects.List(ctx, privatev1.ProjectsListRequest_builder{Filter: &filter}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.OK))
		rootCount := len(roots.GetItems())
		Expect(rootCount).To(Equal(1))
		rootID := roots.GetItems()[0].GetId()

		for _, view := range []struct {
			prefix     string
			listClient *http.Client
			getClient  *http.Client
		}{
			{prefix: "/api/fulfillment/v1/projects", listClient: tool.ExternalView().UserClient(), getClient: tool.ExternalView().AdminClient()},
			{prefix: "/api/private/v1/projects", listClient: tool.InternalView().AdminClient(), getClient: tool.InternalView().AdminClient()},
		} {
			By("listing the root through " + view.prefix)
			request, requestErr := http.NewRequestWithContext(ctx, http.MethodGet,
				view.prefix+"?filter="+url.QueryEscape(filter), nil)
			Expect(requestErr).ToNot(HaveOccurred())
			response, requestErr := view.listClient.Do(request)
			if requestErr != nil {
				Fail("Project List REST request failed")
			}
			DeferCleanup(response.Body.Close)
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			var list struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
			}
			Expect(json.NewDecoder(response.Body).Decode(&list)).To(Succeed())
			Expect(list.Items).To(HaveLen(1))
			Expect(list.Items[0].ID).To(Equal(rootID))

			By("getting the same root as an administrator through " + view.prefix)
			request, requestErr = http.NewRequestWithContext(ctx, http.MethodGet, view.prefix+"/"+rootID, nil)
			Expect(requestErr).ToNot(HaveOccurred())
			response, requestErr = view.getClient.Do(request)
			if requestErr != nil {
				Fail("Project Get REST request failed")
			}
			DeferCleanup(response.Body.Close)
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			var object struct {
				ID string `json:"id"`
			}
			Expect(json.NewDecoder(response.Body).Decode(&object)).To(Succeed())
			Expect(object.ID).To(Equal(rootID))
		}
	})

	It("preserves anonymous and foreign-tenant denial through the public routes", func(ctx context.Context) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "/api/fulfillment/v1/projects", nil)
		Expect(err).ToNot(HaveOccurred())
		response, err := tool.ExternalView().AnonymousClient().Do(request)
		if err != nil {
			Fail("Anonymous Projects REST request failed")
		}
		DeferCleanup(response.Body.Close)
		Expect(response.StatusCode).To(Equal(http.StatusUnauthorized))

		projects := privatev1.NewProjectsClient(tool.InternalView().AdminConn())
		filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.name == ''", auth.SystemTenant)
		roots, err := projects.List(ctx, privatev1.ProjectsListRequest_builder{Filter: &filter}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.OK))
		rootCount := len(roots.GetItems())
		Expect(rootCount).To(Equal(1))
		foreignID := roots.GetItems()[0].GetId()
		_, err = publicv1.NewProjectsClient(tool.ExternalView().UserConn()).Get(ctx,
			publicv1.ProjectsGetRequest_builder{Id: foreignID}.Build())
		code := grpcstatus.Code(err)
		Expect(code).To(BeElementOf(grpccodes.PermissionDenied, grpccodes.NotFound))
		want := http.StatusForbidden
		if code == grpccodes.NotFound {
			want = http.StatusNotFound
		}
		request, err = http.NewRequestWithContext(ctx, http.MethodGet,
			"/api/fulfillment/v1/projects/"+foreignID, nil)
		Expect(err).ToNot(HaveOccurred())
		response, err = tool.ExternalView().UserClient().Do(request)
		if err != nil {
			Fail("Foreign Projects REST request failed")
		}
		DeferCleanup(response.Body.Close)
		Expect(response.StatusCode).To(Equal(want))
	})
})
