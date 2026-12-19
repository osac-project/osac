/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/golang-jwt/jwt/v5"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Cmd", func() {
	It("Has the expected use string", func() {
		cmd := Cmd()
		Expect(cmd.Use).To(Equal("mcp-server [FLAG...]"))
	})

	It("Has the HTTP listener flags", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("http-listener-address")).ToNot(BeNil())
	})

	It("Has the CORS flags", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("http-cors-allowed-origins")).ToNot(BeNil())
	})

	It("Has the gRPC client flags", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("grpc-server-address")).ToNot(BeNil())
	})

	It("Has a --grpc-authn-trusted-token-issuers flag", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("grpc-authn-trusted-token-issuers")).ToNot(BeNil())
	})

	It("Has a --ca-file flag", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("ca-file")).ToNot(BeNil())
	})

	It("Has MCP runtime-limit flags with supported defaults", func() {
		cmd := Cmd()
		flags := cmd.Flags()
		requestBodyLimit := flags.Lookup("mcp-request-body-limit")
		concurrencyLimit := flags.Lookup("mcp-concurrency-limit")
		requestTimeout := flags.Lookup("mcp-request-timeout")
		Expect(requestBodyLimit).ToNot(BeNil())
		Expect(requestBodyLimit.DefValue).To(Equal("1Mi"))
		Expect(concurrencyLimit).ToNot(BeNil())
		Expect(concurrencyLimit.DefValue).To(Equal("100"))
		Expect(concurrencyLimit.Usage).To(Equal("Maximum concurrent in-flight MCP requests per process"))
		Expect(requestTimeout).ToNot(BeNil())
		Expect(requestTimeout.DefValue).To(Equal("30s"))
	})

	It("Has an --oauth-authorization-server flag", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("oauth-authorization-server")).ToNot(BeNil())
	})

	It("Has an --oauth-resource-url flag", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("oauth-resource-url")).ToNot(BeNil())
	})

	It("Has an --oauth-api-audience flag with the canonical default", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("oauth-api-audience")
		Expect(flag).ToNot(BeNil())
		Expect(flag.DefValue).To(Equal(auth.Audience))
	})

	It("Accepts no arguments", func() {
		cmd := Cmd()
		Expect(cmd.Args).ToNot(BeNil())
	})
})

var _ = Describe("runtime limits", func() {
	It("parses positive Kubernetes request-size quantities", func() {
		size, err := parseRequestBodyLimit("64Ki")
		Expect(err).ToNot(HaveOccurred())
		Expect(size).To(Equal(int64(64 * 1024)))
	})

	It("rejects unsupported request-size spellings and non-positive values", func() {
		for _, value := range []string{
			"64ki", "not-a-quantity", "0", "-1Ki", "18446744073709551617",
		} {
			_, err := parseRequestBodyLimit(value)
			Expect(err).To(HaveOccurred(), value)
		}
	})

	It("forwards runtime-limit options through NewHandler", func() {
		validator := auth.NewMockJwtValidator(gomock.NewController(GinkgoT()))
		_, err := NewHandler(
			ServerDeps{}, validator, "", "", testExchanger,
			WithRuntimeLimits(RuntimeLimits{RequestBodySize: 1, Concurrency: 0, Timeout: time.Second}),
		)
		Expect(err).To(MatchError("MCP concurrency limit must be positive"))
	})

	It("rejects invalid runtime limits", func() {
		validator := auth.NewMockJwtValidator(gomock.NewController(GinkgoT()))
		for _, limits := range []RuntimeLimits{
			{RequestBodySize: 0, Concurrency: 1, Timeout: time.Second},
			{RequestBodySize: 1, Concurrency: 0, Timeout: time.Second},
			{RequestBodySize: 1, Concurrency: 1, Timeout: 0},
		} {
			_, err := NewHandlerWithOptions(
				ServerDeps{}, validator, "", "", testExchanger, WithRuntimeLimits(limits),
			)
			Expect(err).To(HaveOccurred())
		}
	})

	It("bounds request duration with the request context", func() {
		handler := newRequestDeadlineMiddleware(10 * time.Millisecond)(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			<-request.Context().Done()
		}))

		completed := make(chan struct{})
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		recorder := httptest.NewRecorder()
		go func() {
			defer close(completed)
			handler.ServeHTTP(recorder, request)
		}()
		Eventually(completed).Should(BeClosed())
	})

	It("interrupts an incomplete request body over a real connection", func() {
		completed := make(chan struct{})
		copyErrors := make(chan error, 1)
		handler := newRequestDeadlineMiddleware(20 * time.Millisecond)(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			defer close(completed)
			_, err := io.Copy(io.Discard, request.Body)
			copyErrors <- err
		}))
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)

		connection, err := net.Dial("tcp", server.Listener.Addr().String())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
		_, err = connection.Write([]byte("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nshort"))
		Expect(err).ToNot(HaveOccurred())

		Eventually(completed).Should(BeClosed())
		var copyErr error
		Eventually(copyErrors).Should(Receive(&copyErr))
		Expect(copyErr).To(MatchError(os.ErrDeadlineExceeded))
	})

	It("closes after an early rejection leaves an unread body", func() {
		handler := newRequestDeadlineMiddleware(time.Second)(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			writer.WriteHeader(http.StatusUnauthorized)
			writer.(http.Flusher).Flush()
		}))
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)

		connection, err := net.Dial("tcp", server.Listener.Addr().String())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
		_, err = connection.Write([]byte("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nshort"))
		Expect(err).ToNot(HaveOccurred())

		Expect(connection.SetReadDeadline(time.Now().Add(2 * time.Second))).To(Succeed())
		response, err := io.ReadAll(connection)
		Expect(err).To(Succeed())
		if len(response) > 0 {
			Expect(string(response)).To(ContainSubstring("401 Unauthorized"))
		}
	})

	It("rejects requests while the concurrency limit is exhausted", func() {
		blocked := make(chan struct{})
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })
		handler := newAdmissionMiddleware(1)(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			close(blocked)
			<-release
		}))

		go func() {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
		}()
		Eventually(blocked).Should(BeClosed())

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", nil))
		Expect(recorder.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(recorder.Header().Get("Retry-After")).To(Equal("1"))
	})

	It("closes a rejected request with an unread body over a real connection", func() {
		blocked := make(chan struct{})
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })
		handler := newRequestDeadlineMiddleware(20 * time.Millisecond)(newAdmissionMiddleware(1)(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			close(blocked)
			<-release
		})))
		go func() {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
		}()
		Eventually(blocked).Should(BeClosed())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)

		connection, err := net.Dial("tcp", server.Listener.Addr().String())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
		_, err = connection.Write([]byte("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nshort"))
		Expect(err).ToNot(HaveOccurred())

		Expect(connection.SetReadDeadline(time.Now().Add(2 * time.Second))).To(Succeed())
		response, err := io.ReadAll(connection)
		Expect(err).To(Succeed())
		if len(response) > 0 {
			Expect(string(response)).To(ContainSubstring("503 Service Unavailable"))
			Expect(string(response)).To(ContainSubstring("Retry-After: 1"))
		}
	})
})

var _ = Describe("newServer", func() {
	It("publishes portable schemas for slice fields", func() {
		ctx := context.Background()
		server := newServer(ServerDeps{}, "https://mcp.example.com/")
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
		serverTransport, clientTransport := mcp.NewInMemoryTransports()

		serverSession, err := server.Connect(ctx, serverTransport, nil)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(serverSession.Close()).To(Succeed()) })

		clientSession, err := client.Connect(ctx, clientTransport, nil)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(clientSession.Close()).To(Succeed()) })
		Expect(clientSession.InitializeResult().Instructions).To(Equal(serverInstructions))
		Expect(len(serverInstructions)).To(BeNumerically("<=", 512))
		Expect(serverInstructions).To(ContainSubstring("authoritative interface"))
		Expect(serverInstructions).To(ContainSubstring("ask before using another interface"))

		response, err := clientSession.ListTools(ctx, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.Tools).To(HaveLen(18))

		tools := make(map[string]*mcp.Tool, len(response.Tools))
		for _, tool := range response.Tools {
			tools[tool.Name] = tool
			Expect(hasMultiTypeSchema(tool.InputSchema)).To(BeFalse(), tool.Name+" input schema")
			Expect(hasMultiTypeSchema(tool.OutputSchema)).To(BeFalse(), tool.Name+" output schema")
		}
		Expect(tools).To(HaveKey("check_connection"))
		Expect(tools["check_connection"].Description).To(ContainSubstring(
			"ComputeInstances List, Create, and Update permissions",
		))
		Expect(tools["check_connection"].Description).To(ContainSubstring(
			"does not verify Get or Delete permissions",
		))
		Expect(tools).To(HaveKey("list_resources"))
		Expect(tools).To(HaveKey("get_resource"))
		Expect(tools).To(HaveKey("get_resource_outcome"))
		expectResourceTypeSchema(tools["get_resource_outcome"].InputSchema, newResourceRegistry(ServerDeps{}).resourceTypes())
		Expect(tools).To(HaveKey("create_network_resource"))
		Expect(tools).To(HaveKey("expose_network_resource"))
		Expect(tools).To(HaveKey("delete_network_resource"))
		Expect(tools).To(HaveKey("create_compute_instance"))
		Expect(tools).To(HaveKey("update_compute_instance"))
		Expect(tools).To(HaveKey("set_compute_instance_power"))
		Expect(tools).To(HaveKey("restart_compute_instance"))
		Expect(tools).To(HaveKey("delete_compute_instance"))
		Expect(tools).To(HaveKey("create_project"))
		Expect(tools).To(HaveKey("update_project"))
		Expect(tools).To(HaveKey("create_catalog_offering"))
		Expect(tools).To(HaveKey("update_catalog_offering"))
		Expect(tools).To(HaveKey("publish_catalog_offering"))
		Expect(tools).To(HaveKey("delete_catalog_offering"))
		Expect(tools["list_resources"].Description).To(ContainSubstring("Use this tool to discover"))
		Expect(tools["get_resource"].Description).To(ContainSubstring("Use this tool to inspect"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("only after the user confirms"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("canonical IPv4"))
		Expect(tools["expose_network_resource"].Description).To(ContainSubstring("only after the user confirms"))
		Expect(tools["expose_network_resource"].Description).To(ContainSubstring("external_ip"))
		Expect(tools["expose_network_resource"].Description).To(ContainSubstring("nat_gateway"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("replacement"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("omit id from the create input"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("Create response returns the new resource ID"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("one write at a time"))
		Expect(tools["create_network_resource"].Description).To(ContainSubstring("Never infer deletion"))
		Expect(tools["create_network_resource"].Description).To(
			ContainSubstring("Tenant default resources cannot be deleted individually"),
		)
		Expect(tools["delete_network_resource"].Description).To(ContainSubstring("only when the user explicitly requests"))
		Expect(tools["delete_network_resource"].Description).To(ContainSubstring("never inferred from a replacement"))
		Expect(tools["delete_network_resource"].Description).To(
			ContainSubstring("Tenant default resources cannot be deleted individually"),
		)
		Expect(tools).ToNot(HaveKey("update_network_resource"))
		Expect(tools["get_resource"].Description).To(ContainSubstring("Only resource types with Get support are accepted"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("only after the user confirms"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("get_resource"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("boot_disk"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("storage_tier_id"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("network_attachments"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("subnet_id"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("disk_image_id"))
		Expect(tools["create_compute_instance"].Description).To(ContainSubstring("project_id"))
		Expect(tools["update_compute_instance"].Description).To(ContainSubstring("current metadata.version"))
		Expect(tools["set_compute_instance_power"].Description).To(ContainSubstring("run_strategy"))
		Expect(tools["restart_compute_instance"].Description).To(ContainSubstring("restart"))
		Expect(tools["create_project"].Description).To(ContainSubstring("existing tenant"))
		Expect(tools["update_project"].Description).To(ContainSubstring("last-write-wins"))
		Expect(tools["update_project"].Description).To(ContainSubstring("title"))
		Expect(tools["update_project"].Description).To(ContainSubstring("description"))
		Expect(tools["delete_compute_instance"].Description).To(ContainSubstring("only when the user explicitly requests"))
		Expect(tools["create_catalog_offering"].Description).To(ContainSubstring("unpublished catalog offering"))
		Expect(tools["create_catalog_offering"].Description).To(ContainSubstring("template_tenant"))
		Expect(tools["publish_catalog_offering"].Description).To(ContainSubstring("separate from update and delete"))
		expectToolAnnotations(tools["check_connection"], "Check OSAC MCP connection", true, false, true, true)
		expectToolAnnotations(tools["list_resources"], "List OSAC deployment resources", true, false, true, true)
		expectToolAnnotations(tools["get_resource"], "Get OSAC deployment resource", true, false, true, true)
		expectToolAnnotations(tools["create_network_resource"], "Create OSAC network resource", false, false, false, true)
		expectToolAnnotations(tools["expose_network_resource"], "Expose OSAC network resource", false, true, false, true)
		expectToolAnnotations(tools["delete_network_resource"], "Delete OSAC network resource", false, true, false, true)
		expectToolAnnotations(tools["create_compute_instance"], "Create OSAC compute instance", false, false, false, true)
		expectToolAnnotations(tools["update_compute_instance"], "Update OSAC compute instance", false, true, false, true)
		expectToolAnnotations(tools["set_compute_instance_power"], "Set OSAC compute instance power", false, false, true, true)
		expectToolAnnotations(tools["restart_compute_instance"], "Restart OSAC compute instance", false, true, false, true)
		expectToolAnnotations(tools["delete_compute_instance"], "Delete OSAC compute instance", false, true, false, true)
		expectToolAnnotations(tools["create_project"], "Create OSAC project", false, false, false, true)
		expectToolAnnotations(tools["update_project"], "Update OSAC project", false, true, false, true)
		expectToolAnnotations(tools["create_catalog_offering"], "Create OSAC catalog offering", false, false, false, true)
		expectToolAnnotations(tools["update_catalog_offering"], "Update OSAC catalog offering", false, true, false, true)
		expectToolAnnotations(tools["publish_catalog_offering"], "Publish OSAC catalog offering", false, true, false, true)
		expectToolAnnotations(tools["delete_catalog_offering"], "Delete OSAC catalog offering", false, true, false, true)
		expectComputeInstanceCreateSchema(tools["create_compute_instance"].InputSchema)
		expectTypedWriteSchema(tools["create_network_resource"].InputSchema, "resource_type", "name")
		expectNetworkCreateSchema(tools["create_network_resource"].InputSchema)
		expectTypedWriteSchema(tools["expose_network_resource"].InputSchema, "resource_type", "name")
		expectTypedWriteSchema(tools["delete_network_resource"].InputSchema, "resource_type", "id")
		expectComputeInstanceUpdateSchema(tools["update_compute_instance"].InputSchema)
		expectComputeInstancePowerSchema(tools["set_compute_instance_power"].InputSchema)
		expectComputeInstanceRestartSchema(tools["restart_compute_instance"].InputSchema)
		expectTypedWriteSchema(tools["create_compute_instance"].InputSchema, "name", "catalog_item")
		expectTypedWriteSchema(tools["update_compute_instance"].InputSchema, "id", "version")
		expectTypedWriteSchema(tools["set_compute_instance_power"].InputSchema, "id", "version", "action")
		expectTypedWriteSchema(tools["restart_compute_instance"].InputSchema, "id", "version")
		expectTypedWriteSchema(tools["delete_compute_instance"].InputSchema, "id")
		expectTypedWriteSchema(tools["create_project"].InputSchema, "name")
		expectTypedWriteSchema(tools["update_project"].InputSchema, "id")
		expectTypedWriteSchema(tools["create_catalog_offering"].InputSchema, "kind", "name", "template_id")
		createOfferingSchema := tools["create_catalog_offering"].InputSchema.(map[string]any)
		createOfferingProperties := createOfferingSchema["properties"].(map[string]any)
		templateTenant := createOfferingProperties["template_tenant"].(map[string]any)
		Expect(templateTenant["type"]).To(Equal("string"))
		expectTypedWriteSchema(tools["update_catalog_offering"].InputSchema, "kind", "id", "version")
		expectTypedWriteSchema(tools["publish_catalog_offering"].InputSchema, "kind", "id", "version")
		expectTypedWriteSchema(tools["delete_catalog_offering"].InputSchema, "kind", "id")
		for _, toolName := range []string{
			"create_catalog_offering", "update_catalog_offering",
			"publish_catalog_offering", "delete_catalog_offering",
		} {
			schema, ok := tools[toolName].InputSchema.(map[string]any)
			Expect(ok).To(BeTrue())
			properties, ok := schema["properties"].(map[string]any)
			Expect(ok).To(BeTrue())
			kind, ok := properties["kind"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(kind["enum"]).To(Equal([]any{
				"compute_instance", "cluster", "bare_metal_instance",
			}))
		}
		expectNullableArraySchema(tools["list_resources"].OutputSchema, "items")
		expectResourceTypeSchema(tools["list_resources"].InputSchema, []ResourceType{
			ResourceTypeComputeInstanceCatalogItem,
			ResourceTypeClusterCatalogItem,
			ResourceTypeBareMetalInstanceCatalogItem,
			ResourceTypeComputeInstanceTemplate,
			ResourceTypeClusterTemplate,
			ResourceTypeBareMetalInstanceTemplate,
			ResourceTypeInstanceType,
			ResourceTypeDiskImage,
			ResourceTypeStorageTier,
			ResourceTypeVirtualNetwork,
			ResourceTypeSubnet,
			ResourceTypeSecurityGroup,
			ResourceTypeComputeInstance,
			ResourceTypeExternalIP,
			ResourceTypeExternalIPPool,
			ResourceTypeExternalIPAttachment,
			ResourceTypeNATGateway,
			ResourceTypeProject,
			ResourceTypeSecretReference,
		})
		expectResourcePaginationSchema(tools["list_resources"].InputSchema)
		expectResourceTypeSchema(tools["get_resource"].InputSchema, []ResourceType{
			ResourceTypeComputeInstanceCatalogItem,
			ResourceTypeClusterCatalogItem,
			ResourceTypeBareMetalInstanceCatalogItem,
			ResourceTypeComputeInstanceTemplate,
			ResourceTypeClusterTemplate,
			ResourceTypeBareMetalInstanceTemplate,
			ResourceTypeInstanceType,
			ResourceTypeDiskImage,
			ResourceTypeStorageTier,
			ResourceTypeVirtualNetwork,
			ResourceTypeSubnet,
			ResourceTypeSecurityGroup,
			ResourceTypeComputeInstance,
			ResourceTypeExternalIP,
			ResourceTypeExternalIPPool,
			ResourceTypeExternalIPAttachment,
			ResourceTypeNATGateway,
			ResourceTypeProject,
		})
	})

	It("returns a safe error for list-only get_resource calls without advertising them", func() {
		ctx := context.Background()
		server := newServer(ServerDeps{}, "https://mcp.example.com/")
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
		serverTransport, clientTransport := mcp.NewInMemoryTransports()

		serverSession, err := server.Connect(ctx, serverTransport, nil)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(serverSession.Close()).To(Succeed()) })
		clientSession, err := client.Connect(ctx, clientTransport, nil)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(clientSession.Close()).To(Succeed()) })

		result, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
			Name: "get_resource",
			Arguments: GetResourceInput{
				ResourceType: ResourceTypeSecretReference,
				ID:           "secret-1",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.IsError).To(BeTrue())
		var errorText string
		for _, content := range result.Content {
			if textContent, ok := content.(*mcp.TextContent); ok {
				errorText += textContent.Text
			}
		}
		Expect(errorText).To(ContainSubstring(`"category":"invalid_request"`))
		Expect(errorText).To(ContainSubstring(`"grpc_code":"InvalidArgument"`))
		Expect(errorText).To(ContainSubstring("get_resource does not support secret_reference"))

		invalidResult, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
			Name: "get_resource",
			Arguments: map[string]any{
				"resource_type": "cluster",
				"id":            "cluster-1",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(invalidResult.IsError).To(BeTrue())
		invalidText := ""
		for _, content := range invalidResult.Content {
			if textContent, ok := content.(*mcp.TextContent); ok {
				invalidText += textContent.Text
			}
		}
		Expect(invalidText).To(ContainSubstring(`"category":"invalid_request"`))
		Expect(invalidText).To(ContainSubstring(`"grpc_code":"InvalidArgument"`))

		listedTools, err := clientSession.ListTools(ctx, nil)
		Expect(err).ToNot(HaveOccurred())
		tools := make(map[string]*mcp.Tool, len(listedTools.Tools))
		for _, tool := range listedTools.Tools {
			tools[tool.Name] = tool
		}
		expectResourceTypeSchema(tools["get_resource"].InputSchema, []ResourceType{
			ResourceTypeComputeInstanceCatalogItem,
			ResourceTypeClusterCatalogItem,
			ResourceTypeBareMetalInstanceCatalogItem,
			ResourceTypeComputeInstanceTemplate,
			ResourceTypeClusterTemplate,
			ResourceTypeBareMetalInstanceTemplate,
			ResourceTypeInstanceType,
			ResourceTypeDiskImage,
			ResourceTypeStorageTier,
			ResourceTypeVirtualNetwork,
			ResourceTypeSubnet,
			ResourceTypeSecurityGroup,
			ResourceTypeComputeInstance,
			ResourceTypeExternalIP,
			ResourceTypeExternalIPPool,
			ResourceTypeExternalIPAttachment,
			ResourceTypeNATGateway,
			ResourceTypeProject,
		})
	})

	It("Derives deterministic tool names from the typed registry", func() {
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
		registry := newTypedToolRegistry(server)
		newHandler := func() mcp.ToolHandlerFor[DeleteComputeInstanceInput, DeleteComputeInstanceOutput] {
			return func(
				_ context.Context, _ *mcp.CallToolRequest, _ DeleteComputeInstanceInput,
			) (*mcp.CallToolResult, DeleteComputeInstanceOutput, error) {
				return nil, DeleteComputeInstanceOutput{}, nil
			}
		}
		newTool := func(name string) *mcp.Tool {
			return &mcp.Tool{
				Name:        name,
				Description: "typed tool",
				Annotations: &mcp.ToolAnnotations{
					Title:           name,
					ReadOnlyHint:    false,
					DestructiveHint: toolAnnotationBool(true),
					IdempotentHint:  false,
					OpenWorldHint:   toolAnnotationBool(true),
				},
				InputSchema:  compatibleToolSchema[DeleteComputeInstanceInput](),
				OutputSchema: compatibleToolSchema[DeleteComputeInstanceOutput](),
			}
		}

		registerWriteTool(
			registry, newTool("zeta_tool"), writeToolContract{Destructive: true}, newHandler(),
		)
		registerWriteTool(
			registry, newTool("alpha_tool"), writeToolContract{Destructive: true}, newHandler(),
		)

		Expect(registry.toolNames()).To(Equal([]string{"alpha_tool", "zeta_tool"}))
	})

	Describe("Rejects typed tool registrations with unsafe or inconsistent metadata", func() {
		newHandler := func() mcp.ToolHandlerFor[DeleteComputeInstanceInput, DeleteComputeInstanceOutput] {
			return func(
				_ context.Context, _ *mcp.CallToolRequest, _ DeleteComputeInstanceInput,
			) (*mcp.CallToolResult, DeleteComputeInstanceOutput, error) {
				return nil, DeleteComputeInstanceOutput{}, nil
			}
		}
		baseTool := func() *mcp.Tool {
			return &mcp.Tool{
				Name:        "delete_compute_instance",
				Description: "typed delete",
				Annotations: &mcp.ToolAnnotations{
					Title:           "Delete",
					ReadOnlyHint:    false,
					DestructiveHint: toolAnnotationBool(true),
					IdempotentHint:  false,
					OpenWorldHint:   toolAnnotationBool(true),
				},
				InputSchema:  compatibleToolSchema[DeleteComputeInstanceInput](),
				OutputSchema: compatibleToolSchema[DeleteComputeInstanceOutput](),
			}
		}

		DescribeTable("Registration metadata failures",
			func(mutate func(tool *mcp.Tool)) {
				server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
				registry := newTypedToolRegistry(server)
				tool := baseTool()
				mutate(tool)
				Expect(func() {
					registerWriteTool(registry, tool, writeToolContract{Destructive: true}, newHandler())
				}).To(Panic())
			},
			Entry("missing open-world hint", func(tool *mcp.Tool) {
				tool.Annotations.OpenWorldHint = nil
			}),
			Entry("write marked read-only", func(tool *mcp.Tool) {
				tool.Annotations.ReadOnlyHint = true
			}),
			Entry("destructive write marked non-destructive", func(tool *mcp.Tool) {
				tool.Annotations.DestructiveHint = toolAnnotationBool(false)
			}),
			Entry("missing input schema", func(tool *mcp.Tool) {
				tool.InputSchema = nil
			}),
		)

		It("Rejects duplicate tool names", func() {
			server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
			registry := newTypedToolRegistry(server)
			registerWriteTool(registry, baseTool(), writeToolContract{Destructive: true}, newHandler())
			Expect(func() {
				registerWriteTool(registry, baseTool(), writeToolContract{Destructive: true}, newHandler())
			}).To(Panic())
		})
	})
})

func expectToolAnnotations(
	tool *mcp.Tool,
	title string,
	readOnly bool,
	destructive bool,
	idempotent bool,
	openWorld bool,
) {
	annotations := tool.Annotations
	Expect(annotations).ToNot(BeNil(), tool.Name+" annotations")
	Expect(annotations.Title).To(Equal(title), tool.Name+" annotation title")
	Expect(annotations.ReadOnlyHint).To(Equal(readOnly), tool.Name+" readOnlyHint")
	Expect(annotations.DestructiveHint).ToNot(BeNil(), tool.Name+" destructiveHint")
	Expect(*annotations.DestructiveHint).To(Equal(destructive), tool.Name+" destructiveHint")
	Expect(annotations.IdempotentHint).To(Equal(idempotent), tool.Name+" idempotentHint")
	Expect(annotations.OpenWorldHint).ToNot(BeNil(), tool.Name+" openWorldHint")
	Expect(*annotations.OpenWorldHint).To(Equal(openWorld), tool.Name+" openWorldHint")
}

func hasMultiTypeSchema(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		if _, ok := typed["type"].([]any); ok {
			return true
		}
		for _, child := range typed {
			if hasMultiTypeSchema(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if hasMultiTypeSchema(child) {
				return true
			}
		}
	}
	return false
}

func expectResourceTypeSchema(schema any, expected []ResourceType) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	resourceType, ok := properties["resource_type"].(map[string]any)
	Expect(ok).To(BeTrue())
	expectedNames := make([]string, len(expected))
	for i, resourceType := range expected {
		expectedNames[i] = string(resourceType)
	}
	Expect(resourceType["enum"]).To(ConsistOf(expectedNames))
}

func expectResourcePaginationSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	offset, ok := properties["offset"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(offset["minimum"]).To(BeNumerically("==", 0))
	pageSize, ok := properties["page_size"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(pageSize["minimum"]).To(BeNumerically("==", 0))
	Expect(pageSize["maximum"]).To(BeNumerically("==", maxResourcePageSize))
}

func expectNetworkCreateSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	for _, name := range []string{"ingress_rules", "egress_rules"} {
		property, ok := properties[name].(map[string]any)
		Expect(ok).To(BeTrue(), name)
		Expect(property["maxItems"]).To(BeNumerically("==", maxNetworkSecurityRules), name)
	}
}

func expectComputeInstanceCreateSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(properties).To(HaveKey("instance_type_id"))
	Expect(properties).To(HaveKey("boot_disk"))
	Expect(properties).To(HaveKey("network_attachments"))
	Expect(properties).ToNot(HaveKey("set"))
	expectNullableArraySchema(schema, "network_attachments")
	for _, name := range []string{"name", "catalog_item", "instance_type_id"} {
		property, ok := properties[name].(map[string]any)
		Expect(ok).To(BeTrue(), name)
		Expect(property["type"]).To(Equal("string"), name)
	}

	// The create input is not the safe resource summary returned by
	// get_resource.
	bootDisk, ok := properties["boot_disk"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(bootDisk["description"]).To(ContainSubstring("size_gib"))
	Expect(bootDisk["description"]).To(ContainSubstring("storage_tier_id"))
	Expect(bootDisk["description"]).To(ContainSubstring("list_resources(storage_tier)"))
	bootDiskProperties, ok := bootDisk["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(bootDiskProperties).To(HaveKey("size_gib"))
	Expect(bootDiskProperties).To(HaveKey("storage_tier_id"))
	Expect(bootDiskProperties).ToNot(HaveKey("sizeGib"))
	Expect(bootDiskProperties).ToNot(HaveKey("storageTier"))
	sizeGiB, ok := bootDiskProperties["size_gib"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(sizeGiB["anyOf"]).To(ConsistOf(
		map[string]any{"type": "null"},
		map[string]any{"type": "integer"},
	))
	storageTier, ok := bootDiskProperties["storage_tier_id"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(storageTier["type"]).To(Equal("string"))

	// Check the advertised item shape, not only the outer array type.
	attachments, ok := properties["network_attachments"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(attachments["description"]).To(ContainSubstring("maximum one"))
	Expect(attachments["description"]).To(ContainSubstring("subnet_id"))
	item, ok := attachments["items"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(item["type"]).To(Equal("object"))
	itemProperties, ok := item["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(itemProperties).To(HaveKey("subnet_id"))
	Expect(itemProperties).To(HaveKey("security_group_ids"))
	subnet, ok := itemProperties["subnet_id"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(subnet["type"]).To(Equal("string"))
	securityGroups, ok := itemProperties["security_group_ids"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(securityGroups["items"]).To(HaveKeyWithValue("type", "string"))
}

func expectComputeInstanceUpdateSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(properties).To(HaveKey("instance_type_id"))
	Expect(properties).To(HaveKey("run_strategy"))
	Expect(properties).ToNot(HaveKey("boot_disk"))
	Expect(properties).ToNot(HaveKey("display_name"))
	Expect(properties).ToNot(HaveKey("description"))
	Expect(properties).ToNot(HaveKey("catalog_item"))
	Expect(properties).ToNot(HaveKey("disk_image_id"))
	Expect(properties).ToNot(HaveKey("network_attachments"))
	Expect(properties).ToNot(HaveKey("user_data"))
	Expect(properties).ToNot(HaveKey("ssh_key"))
	Expect(properties).ToNot(HaveKey("status"))
	for _, name := range []string{"id", "instance_type_id", "run_strategy"} {
		property, ok := properties[name].(map[string]any)
		Expect(ok).To(BeTrue(), name)
		Expect(property["type"]).To(Equal("string"), name)
	}
	version, ok := properties["version"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(version["type"]).To(Equal("integer"))
	Expect(version["minimum"]).To(Equal(float64(1)))
}

// expectComputeInstancePowerSchema asserts the typed power tool's input contract.
func expectComputeInstancePowerSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	id, ok := properties["id"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(id["type"]).To(Equal("string"))
	action, ok := properties["action"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(action["type"]).To(Equal("string"))
	Expect(action["enum"]).To(ConsistOf("start", "stop"))
	version, ok := properties["version"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(version["type"]).To(Equal("integer"))
	Expect(version["minimum"]).To(Equal(float64(1)))
	Expect(properties).ToNot(HaveKey("run_strategy"))
}

// expectComputeInstanceRestartSchema asserts the typed restart tool's input contract.
func expectComputeInstanceRestartSchema(schema any) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	id, ok := properties["id"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(id["type"]).To(Equal("string"))
	version, ok := properties["version"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(version["type"]).To(Equal("integer"))
	Expect(version["minimum"]).To(Equal(float64(1)))
	Expect(properties).ToNot(HaveKey("action"))
	Expect(properties).ToNot(HaveKey("restart_requested_at"))
}

func expectTypedWriteSchema(schema any, required ...string) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(properties).ToNot(HaveKey("service"))
	Expect(properties).ToNot(HaveKey("method"))
	Expect(properties).ToNot(HaveKey("payload"))
	Expect(document["required"]).To(ConsistOf(required))
	Expect(document["additionalProperties"]).To(BeFalse())
}

func expectNullableArraySchema(schema any, name string) {
	document, ok := schema.(map[string]any)
	Expect(ok).To(BeTrue())
	properties, ok := document["properties"].(map[string]any)
	Expect(ok).To(BeTrue())
	property, ok := properties[name].(map[string]any)
	Expect(ok).To(BeTrue())
	Expect(property).ToNot(HaveKey("type"))
	Expect(property["anyOf"]).To(ConsistOf(
		map[string]any{"type": "null"},
		map[string]any{"type": "array"},
	))
}

var _ = Describe("newTokenVerifier", func() {
	var ctrl *gomock.Controller

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("Maps a validated token to a caller-specific API token source", func() {
		expiration := time.Now().Add(time.Hour)
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub":                "alice",
			"preferred_username": "alice",
			"organization":       map[string]any{"tenant-1": map[string]any{"groups": []any{"/tenant-1/system:viewers"}}},
			"realm_access":       map[string]any{"roles": []any{"tenant-user"}},
			"exp":                float64(expiration.Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), "raw-bearer-value").Return(token, nil)

		verifier := newTokenVerifier(validator, testExchanger)
		info, err := verifier(context.Background(), "raw-bearer-value", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(info.UserID).To(Equal("alice"))
		Expect(info.Expiration.Unix()).To(Equal(expiration.Unix()))
		caller, ok := info.Extra[callerContextExtraKey].(safeCallerContext)
		Expect(ok).To(BeTrue())
		Expect(caller).To(Equal(safeCallerContext{
			Subject: "alice", Tenants: []string{"tenant-1"},
		}))
		source, ok := info.Extra[exchangeTokenExtraKey].(apiTokenSource)
		Expect(ok).To(BeTrue())
		apiToken, err := source(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(apiToken).To(Equal("api-bearer-value"))
	})

	It("Wraps a validation failure with sdkauth.ErrInvalidToken", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), gomock.Any()).Return(nil, errors.New("token signature is not valid"))

		verifier := newTokenVerifier(validator, testExchanger)
		_, err := verifier(context.Background(), "bad-token", nil)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, sdkauth.ErrInvalidToken)).To(BeTrue())
	})

	It("Does not treat generic groups as tenant names", func() {
		expiration := time.Now().Add(time.Hour)
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub":    "alice",
			"groups": []any{"employees", "platform-viewers"},
			"exp":    float64(expiration.Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), "raw-bearer-value").Return(token, nil)

		verifier := newTokenVerifier(validator, testExchanger)
		info, err := verifier(context.Background(), "raw-bearer-value", nil)
		Expect(err).ToNot(HaveOccurred())
		caller, ok := info.Extra[callerContextExtraKey].(safeCallerContext)
		Expect(ok).To(BeTrue())
		Expect(caller.Tenants).To(BeEmpty())
	})

	It("Rejects a validated token with no subject claim", func() {
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"exp": float64(time.Now().Add(time.Hour).Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), gomock.Any()).Return(token, nil)

		verifier := newTokenVerifier(validator, testExchanger)
		_, err := verifier(context.Background(), "raw-bearer-value", nil)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, sdkauth.ErrInvalidToken)).To(BeTrue())
	})

	It("Rejects a validated token with no expiration claim", func() {
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "alice",
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), gomock.Any()).Return(token, nil)

		verifier := newTokenVerifier(validator, testExchanger)
		_, err := verifier(context.Background(), "raw-bearer-value", nil)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, sdkauth.ErrInvalidToken)).To(BeTrue())
	})
})

var testExchanger = TokenExchangerFunc(func(_ context.Context, _ string, _ *jwt.Token) (string, error) {
	return "api-bearer-value", nil
})

var _ = Describe("forwardAPIToken", func() {
	It("Adds only the exchanged API bearer token to outgoing gRPC metadata", func() {
		ctx := context.Background()
		req := &mcp.CallToolRequest{
			Extra: &mcp.RequestExtra{
				TokenInfo: &sdkauth.TokenInfo{
					Extra: map[string]any{
						exchangeTokenExtraKey: apiTokenSource(func(context.Context) (string, error) {
							return "api-bearer-value", nil
						}),
					},
				},
			},
		}

		result, err := forwardAPIToken(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		md, ok := metadata.FromOutgoingContext(result)
		Expect(ok).To(BeTrue())
		Expect(md.Get("authorization")).To(Equal([]string{"Bearer api-bearer-value"}))
	})

	It("logs a safe exchange failure reason correlated with the tool error", func() {
		var output bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&output, nil))
		delegate := TokenExchangerFunc(func(context.Context, string, *jwt.Token) (string, error) {
			return "", errOAuthTokenExchangeCallerPermissionsChanged
		})
		exchanger := withTokenExchangeLogging(delegate, logger)
		req := &mcp.CallToolRequest{
			Extra: &mcp.RequestExtra{
				TokenInfo: &sdkauth.TokenInfo{
					Extra: map[string]any{
						exchangeTokenExtraKey: apiTokenSource(func(ctx context.Context) (string, error) {
							return exchanger.Exchange(ctx, "sensitive-subject-token", nil)
						}),
					},
				},
			},
		}

		_, err := forwardAPIToken(context.Background(), req)
		Expect(err).To(HaveOccurred())
		envelope := decodeToolError(err)
		Expect(envelope.Message).To(Equal("MCP authentication failed. Sign in again and retry."))
		Expect(output.String()).To(ContainSubstring(`"request_id":"` + envelope.RequestID + `"`))
		Expect(output.String()).To(ContainSubstring(`"reason_category":"caller_permissions_mismatch"`))
		Expect(output.String()).NotTo(ContainSubstring("sensitive-subject-token"))
		Expect(output.String()).NotTo(ContainSubstring("OAuth token exchange changed the caller permissions"))
	})

	It("Fails closed when the request has no Extra", func() {
		ctx := context.Background()
		_, err := forwardAPIToken(ctx, &mcp.CallToolRequest{})
		Expect(err).To(HaveOccurred())
	})

	It("Fails closed when Extra has no TokenInfo", func() {
		ctx := context.Background()
		req := &mcp.CallToolRequest{Extra: &mcp.RequestExtra{}}
		_, err := forwardAPIToken(ctx, req)
		Expect(err).To(HaveOccurred())
	})

	It("Fails closed when TokenInfo has no exchange source", func() {
		ctx := context.Background()
		req := &mcp.CallToolRequest{
			Extra: &mcp.RequestExtra{
				TokenInfo: &sdkauth.TokenInfo{},
			},
		}
		_, err := forwardAPIToken(ctx, req)
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("NewHandler", func() {
	var ctrl *gomock.Controller

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("Propagates the request deadline to MCP tools for supported protocols", func() {
		for _, protocolVersion := range []string{"2026-07-28", "2025-03-26"} {
			toolStarted := make(chan struct{}, 2)
			cancelled := make(chan struct{})
			var cancelledOnce sync.Once
			tenantsClient := &mockTenantsClient{
				listFunc: func(
					ctx context.Context, _ *publicv1.TenantsListRequest, _ ...grpc.CallOption,
				) (*publicv1.TenantsListResponse, error) {
					toolStarted <- struct{}{}
					<-ctx.Done()
					cancelledOnce.Do(func() { close(cancelled) })
					return nil, ctx.Err()
				},
			}
			expiration := time.Now().Add(time.Hour)
			token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
				"sub": "alice",
				"exp": float64(expiration.Unix()),
			})
			validator := auth.NewMockJwtValidator(ctrl)
			validator.EXPECT().Validate(gomock.Any(), "valid-token").Return(token, nil).AnyTimes()
			handler, err := NewHandler(
				ServerDeps{TenantsClient: tenantsClient}, validator, "", "", testExchanger,
				WithRuntimeLimits(RuntimeLimits{
					RequestBodySize: 1024,
					Concurrency:     1,
					Timeout:         20 * time.Millisecond,
				}),
			)
			Expect(err).ToNot(HaveOccurred())
			server := httptest.NewServer(handler)
			DeferCleanup(server.Close)

			newRequest := func() *http.Request {
				params := `{"name":"check_connection","arguments":{}}`
				if protocolVersion == "2026-07-28" {
					params = `{"name":"check_connection","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}`
				}
				request, err := http.NewRequest(
					http.MethodPost,
					server.URL,
					strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`),
				)
				Expect(err).ToNot(HaveOccurred())
				request.Header.Set("Authorization", "Bearer valid-token")
				request.Header.Set("Accept", "application/json, text/event-stream")
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("MCP-Protocol-Version", protocolVersion)
				if protocolVersion == "2026-07-28" {
					request.Header.Set("MCP-Method", "tools/call")
					request.Header.Set("MCP-Name", "check_connection")
				}
				return request
			}

			response, err := server.Client().Do(newRequest())
			if err != nil {
				Expect(err.Error()).To(ContainSubstring("EOF"))
			} else {
				Expect(response.StatusCode).ToNot(Equal(http.StatusServiceUnavailable))
				Expect(response.Body.Close()).To(Succeed())
			}
			Eventually(toolStarted).Should(Receive())
			Eventually(cancelled).Should(BeClosed())

			secondResponse, err := server.Client().Do(newRequest())
			if err != nil {
				Expect(err.Error()).To(ContainSubstring("EOF"))
			} else {
				Expect(secondResponse.StatusCode).ToNot(Equal(http.StatusServiceUnavailable))
				Expect(secondResponse.Body.Close()).To(Succeed())
			}
			Eventually(toolStarted).Should(Receive())
		}
	})

	It("Adds CORS headers to admission rejections", func() {
		toolStarted := make(chan struct{}, 1)
		release := make(chan struct{})
		reviewsClient := &mockSelfSubjectAccessReviewsClient{
			createFunc: func(
				_ context.Context,
				_ *publicv1.SelfSubjectAccessReviewsCreateRequest,
				_ ...grpc.CallOption,
			) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
				select {
				case toolStarted <- struct{}{}:
				default:
				}
				<-release
				return nil, errors.New("test request released")
			},
		}
		expiration := time.Now().Add(time.Hour)
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "alice",
			"exp": float64(expiration.Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), "valid-token").Return(token, nil).AnyTimes()
		corsMiddleware, err := network.NewCorsMiddleware().
			SetLogger(slog.Default()).
			AddAllowedOrigins("https://mcp.example.com").
			RejectDisallowedOrigins().
			Build()
		Expect(err).ToNot(HaveOccurred())
		handler, err := NewHandler(
			ServerDeps{
				TenantsClient:                  tenantListClient("tenant"),
				SelfSubjectAccessReviewsClient: reviewsClient,
			},
			validator, "", "", testExchanger,
			WithRuntimeLimits(RuntimeLimits{
				RequestBodySize: 1024,
				Concurrency:     1,
				Timeout:         time.Minute,
			}),
			WithHandlerMiddleware(corsMiddleware),
		)
		Expect(err).ToNot(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)
		DeferCleanup(func() { close(release) })
		requestContext, cancelRequest := context.WithCancel(context.Background())
		DeferCleanup(cancelRequest)

		newRequest := func(origin string) *http.Request {
			request, err := http.NewRequest(
				http.MethodPost,
				server.URL,
				strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"check_connection","arguments":{}}}`),
			)
			Expect(err).ToNot(HaveOccurred())
			request = request.WithContext(requestContext)
			request.Header.Set("Authorization", "Bearer valid-token")
			request.Header.Set("Accept", "application/json, text/event-stream")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("MCP-Protocol-Version", "2025-03-26")
			if origin != "" {
				request.Header.Set("Origin", origin)
			}
			return request
		}

		go func() {
			response, err := server.Client().Do(newRequest(""))
			if err == nil {
				defer response.Body.Close()
			}
		}()
		Eventually(toolStarted).Should(Receive())

		response, err := server.Client().Do(newRequest("https://mcp.example.com"))
		Expect(err).ToNot(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusServiceUnavailable))
		Expect(response.Header.Get("Access-Control-Allow-Origin")).To(Equal("https://mcp.example.com"))
		Expect(response.Body.Close()).To(Succeed())
	})

	It("Bounds a disallowed-Origin rejection with the runtime deadline", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		corsMiddleware, err := network.NewCorsMiddleware().
			SetLogger(slog.Default()).
			AddAllowedOrigins("https://mcp.example.com").
			RejectDisallowedOrigins().
			Build()
		Expect(err).ToNot(HaveOccurred())
		handler, err := NewHandler(
			ServerDeps{}, validator, "", "", testExchanger,
			WithRuntimeLimits(RuntimeLimits{
				RequestBodySize: 1024,
				Concurrency:     1,
				Timeout:         20 * time.Millisecond,
			}),
			WithHandlerMiddleware(corsMiddleware),
		)
		Expect(err).ToNot(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)

		connection, err := net.Dial("tcp", server.Listener.Addr().String())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
		_, err = connection.Write([]byte(
			"POST / HTTP/1.1\r\nHost: localhost\r\nOrigin: https://disallowed.example.com\r\nContent-Length: 10\r\n\r\nshort",
		))
		Expect(err).ToNot(HaveOccurred())
		Expect(connection.SetReadDeadline(time.Now().Add(2 * time.Second))).To(Succeed())
		closedAt := time.Now()
		response, err := io.ReadAll(connection)
		Expect(err).To(Succeed())
		Expect(time.Since(closedAt)).To(BeNumerically("<", time.Second))
		if len(response) > 0 {
			Expect(string(response)).To(ContainSubstring("403 Forbidden"))
		}
	})

	It("Applies CORS before admission saturation", func() {
		blocked := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
		tenantsClient := &mockTenantsClient{
			listFunc: func(
				_ context.Context, _ *publicv1.TenantsListRequest, _ ...grpc.CallOption,
			) (*publicv1.TenantsListResponse, error) {
				close(blocked)
				<-release
				return nil, errors.New("tenant list released")
			},
		}
		expiration := time.Now().Add(time.Hour)
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "alice",
			"exp": float64(expiration.Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), "valid-token").Return(token, nil).AnyTimes()
		corsMiddleware, err := network.NewCorsMiddleware().
			SetLogger(slog.Default()).
			AddAllowedOrigins("https://mcp.example.com").
			RejectDisallowedOrigins().
			Build()
		Expect(err).ToNot(HaveOccurred())
		handler, err := NewHandler(
			ServerDeps{TenantsClient: tenantsClient}, validator, "", "", testExchanger,
			WithRuntimeLimits(RuntimeLimits{
				RequestBodySize: 1024,
				Concurrency:     1,
				Timeout:         time.Minute,
			}),
			WithHandlerMiddleware(corsMiddleware),
		)
		Expect(err).ToNot(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)
		DeferCleanup(closeRelease)

		newRequest := func() *http.Request {
			request, err := http.NewRequest(
				http.MethodPost,
				server.URL,
				strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"check_connection","arguments":{}}}`),
			)
			Expect(err).ToNot(HaveOccurred())
			request.Header.Set("Authorization", "Bearer valid-token")
			request.Header.Set("Origin", "https://mcp.example.com")
			request.Header.Set("Accept", "application/json, text/event-stream")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("MCP-Protocol-Version", "2025-03-26")
			return request
		}

		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			response, err := server.Client().Do(newRequest())
			if err == nil {
				Expect(response.Body.Close()).To(Succeed())
			}
		}()
		Eventually(blocked).Should(BeClosed())

		response, err := server.Client().Do(newRequest())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusServiceUnavailable))
		Expect(response.Header.Get("Access-Control-Allow-Origin")).To(Equal("https://mcp.example.com"))
		Expect(response.Body.Close()).To(Succeed())
		closeRelease()
		Eventually(firstDone).Should(BeClosed())
	})

	It("accepts MCP-audience tokens and rejects API tokens at HTTP ingress", func() {
		const issuer = "https://issuer.example.com"
		jwksCache := auth.NewMockJwksCache(ctrl)
		jwksCache.EXPECT().Get(gomock.Any(), issuer, "123").Return(testutils.JwtPublicKey(), nil).AnyTimes()
		validator, err := newMCPJWTValidator(slog.Default(), jwksCache, "https://mcp.example.com")
		Expect(err).ToNot(HaveOccurred())
		handler, err := NewHandler(ServerDeps{}, validator, "", "", testExchanger)
		Expect(err).ToNot(HaveOccurred())

		for _, tc := range []struct {
			audience string
			accepted bool
		}{
			{audience: "https://mcp.example.com/", accepted: true},
			{audience: "https://mcp.example.com", accepted: false},
			{audience: auth.Audience, accepted: false},
		} {
			token := testutils.MakeTokenObject(nil, jwt.MapClaims{"iss": issuer, "aud": tc.audience})
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request.Header.Set("Authorization", "Bearer "+token.Raw)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if tc.accepted {
				Expect(recorder.Code).ToNot(Equal(http.StatusUnauthorized))
			} else {
				Expect(recorder.Code).To(Equal(http.StatusUnauthorized))
			}
		}
	})

	It("Rejects an unauthenticated request with no resource_metadata hint when OAuth discovery is unconfigured", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		handler, err := NewHandler(ServerDeps{}, validator, "", "", testExchanger)
		Expect(err).ToNot(HaveOccurred())

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		handler.ServeHTTP(recorder, request)

		Expect(recorder.Code).To(Equal(http.StatusUnauthorized))
		Expect(recorder.Header().Get("WWW-Authenticate")).ToNot(ContainSubstring("resource_metadata"))
	})

	It("Rejects configuration with only one of the two OAuth discovery flags set", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		_, err := NewHandler(ServerDeps{}, validator, "https://keycloak.example.com/realms/osac", "", testExchanger)
		Expect(err).To(HaveOccurred())

		_, err = NewHandler(ServerDeps{}, validator, "", "https://mcp.example.com", testExchanger)
		Expect(err).To(HaveOccurred())
	})

	It("Rejects malformed OAuth authorization-server issuer URLs", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		authorizationServerWithUserInfo := (&url.URL{
			Scheme: "https",
			Host:   "keycloak.example.com",
			Path:   "/realms/osac",
			User:   url.UserPassword("test-user", uuid.New()),
		}).String()
		for _, authorizationServer := range []string{
			"http://keycloak.example.com/realms/osac",
			authorizationServerWithUserInfo,
			"https://keycloak.example.com/realms/osac?tenant=one",
			"https://keycloak.example.com/realms/osac#fragment",
		} {
			_, err := NewHandler(
				ServerDeps{}, validator, authorizationServer, "https://mcp.example.com", testExchanger,
			)
			Expect(err).To(MatchError(ContainSubstring("HTTPS issuer URL")), authorizationServer)
		}
	})

	It("Binds OAuth discovery to a configured trusted issuer", func() {
		err := validateOAuthAuthorizationServerURL(
			"https://keycloak.example.com/realms/osac",
			[]string{"https://other-issuer.example.com/realms/osac"},
		)
		Expect(err).To(MatchError("OAuth authorization server must be a configured trusted token issuer"))
	})

	It("Rejects path-prefixed and noncanonical OAuth resource URLs", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		for _, resourceURL := range []string{
			"https://mcp.example.com/mcp",
			"https://mcp.example.com/?tenant=one",
			"https://mcp.example.com/#fragment",
			"http://mcp.example.com",
		} {
			_, err := NewHandler(ServerDeps{}, validator, "https://keycloak.example.com/realms/osac", resourceURL, testExchanger)
			Expect(err).To(MatchError(ContainSubstring("root HTTPS URL")), resourceURL)
		}
	})

	It("Adds a resource_metadata hint to 401s and serves the metadata document, unauthenticated, when both flags are set", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		handler, err := NewHandler(
			ServerDeps{}, validator, "https://keycloak.example.com/realms/osac", "https://mcp.example.com", testExchanger,
		)
		Expect(err).ToNot(HaveOccurred())

		// The main endpoint's 401 now carries a discovery hint:
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		handler.ServeHTTP(recorder, request)
		Expect(recorder.Code).To(Equal(http.StatusUnauthorized))
		Expect(recorder.Header().Get("WWW-Authenticate")).To(ContainSubstring(
			`resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource"`,
		))

		// The metadata document itself is served without requiring a bearer token:
		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
		handler.ServeHTTP(recorder, request)
		Expect(recorder.Code).To(Equal(http.StatusOK))
		var metadata struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		Expect(json.Unmarshal(recorder.Body.Bytes(), &metadata)).ToNot(HaveOccurred())
		Expect(metadata.Resource).To(Equal("https://mcp.example.com/"))
		Expect(metadata.AuthorizationServers).To(Equal([]string{"https://keycloak.example.com/realms/osac"}))
	})

	It("Keeps the canonical trailing slash in resource metadata while using the root well-known hint", func() {
		validator := auth.NewMockJwtValidator(ctrl)
		handler, err := NewHandler(
			ServerDeps{}, validator, "https://keycloak.example.com/realms/osac", "https://mcp.example.com/", testExchanger,
		)
		Expect(err).ToNot(HaveOccurred())

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		handler.ServeHTTP(recorder, request)
		Expect(recorder.Header().Get("WWW-Authenticate")).To(ContainSubstring(
			`resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource"`,
		))

		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
		handler.ServeHTTP(recorder, request)
		var metadata struct {
			Resource string `json:"resource"`
		}
		Expect(json.Unmarshal(recorder.Body.Bytes(), &metadata)).ToNot(HaveOccurred())
		Expect(metadata.Resource).To(Equal("https://mcp.example.com/"))
	})

	It("Still routes an authenticated request through to the streamable transport when both flags are set", func() {
		expiration := time.Now().Add(time.Hour)
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": "alice",
			"exp": float64(expiration.Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), "valid-token").Return(token, nil)
		handler, err := NewHandler(
			ServerDeps{}, validator, "https://keycloak.example.com/realms/osac", "https://mcp.example.com", testExchanger,
		)
		Expect(err).ToNot(HaveOccurred())

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		request.Header.Set("Authorization", "Bearer valid-token")
		handler.ServeHTTP(recorder, request)

		// A valid token clears bearer-token verification, so the request reaches the streamable handler and fails
		// for a reason specific to that layer (an empty/non-JSON-RPC body), not for lack of authentication.
		Expect(recorder.Code).ToNot(Equal(http.StatusUnauthorized))
	})
})
