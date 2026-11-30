package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/golang-jwt/jwt/v5"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type capturedWriteDiagnostic struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	Message   string    `json:"msg"`
	RequestID string    `json:"request_id"`
	Tool      string    `json:"tool"`
	Action    string    `json:"action"`
	GRPCCode  string    `json:"grpc_code"`
	Timestamp time.Time `json:"timestamp"`
	Duration  int64     `json:"duration"`
}

var allowedWriteDiagnosticKeys = map[string]struct{}{
	"time": {}, "level": {}, "msg": {}, "request_id": {}, "tool": {},
	"action": {}, "grpc_code": {}, "timestamp": {}, "duration": {},
}

func startWriteDiagnosticsServer(
	validator auth.JwtValidator,
	projects *mockProjectsClient,
	logs *bytes.Buffer,
	exchangeCalls *int,
) *httptest.Server {
	exchanger := TokenExchangerFunc(func(_ context.Context, _ string, _ *jwt.Token) (string, error) {
		*exchangeCalls++
		return "api-token", nil
	})

	handler, err := NewHandler(
		ServerDeps{
			ProjectsClient: projects,
			Logger:         slog.New(slog.NewJSONHandler(logs, nil)),
		},
		validator, "", "", exchanger,
	)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	server := httptest.NewServer(handler)
	DeferCleanup(func() { server.Close() })
	return server
}

func newValidator(ctrl *gomock.Controller) auth.JwtValidator {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": "alice", "exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	validator := auth.NewMockJwtValidator(ctrl)
	validator.EXPECT().Validate(gomock.Any(), "raw-bearer-value").Return(token, nil).AnyTimes()
	return validator
}

var _ = Describe("MCP write diagnostics", func() {
	It("logs the immediate status of a remapped project write", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		projects := &mockProjectsClient{createFunc: func(
			_ context.Context, _ *publicv1.ProjectsCreateRequest, _ ...grpc.CallOption,
		) (*publicv1.ProjectsCreateResponse, error) {
			return nil, status.Error(codes.Internal, "private upstream project detail")
		}}
		logs := &bytes.Buffer{}
		exchangeCalls := 0
		server := startWriteDiagnosticsServer(newValidator(ctrl), projects, logs, &exchangeCalls)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "create_project",
			Arguments: CreateProjectInput{Name: "remapped.project", Title: "Remapped title"},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.IsError).To(BeTrue())
		text, ok := result.Content[0].(*mcp.TextContent)
		Expect(ok).To(BeTrue())
		var envelope map[string]any
		Expect(json.Unmarshal([]byte(text.Text), &envelope)).To(Succeed())
		requestID, ok := envelope["request_id"].(string)
		Expect(ok).To(BeTrue())
		Expect(requestID).ToNot(BeEmpty())
		Expect(envelope["category"]).To(Equal("upstream_failure"))
		Expect(envelope["grpc_code"]).To(Equal("Unknown"))

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].RequestID).To(Equal(requestID))
		Expect(diagnostics[0].Tool).To(Equal("create_project"))
		Expect(diagnostics[0].Action).To(Equal("create"))
		Expect(diagnostics[0].GRPCCode).To(Equal("Internal"))
		Expect(logs.String()).ToNot(ContainSubstring("private upstream project detail"))
	})

	It("logs the immediate status of a compute create recovered by read-back", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		instances := &mockComputeInstancesClient{
			createFunc: func(
				_ context.Context, request *publicv1.ComputeInstancesCreateRequest, _ ...grpc.CallOption,
			) (*publicv1.ComputeInstancesCreateResponse, error) {
				return nil, status.Error(codes.ResourceExhausted, "private response-limit detail")
			},
			getFunc: func(
				_ context.Context, request *publicv1.ComputeInstancesGetRequest, _ ...grpc.CallOption,
			) (*publicv1.ComputeInstancesGetResponse, error) {
				return publicv1.ComputeInstancesGetResponse_builder{
					Object: publicv1.ComputeInstance_builder{
						Id: request.GetId(),
						Metadata: publicv1.Metadata_builder{
							Version: 3,
						}.Build(),
						Status: publicv1.ComputeInstanceStatus_builder{
							State: publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
						}.Build(),
					}.Build(),
				}.Build(), nil
			},
		}
		catalogItems := &mockComputeInstanceCatalogItemsClient{
			getFunc: func(
				_ context.Context, request *publicv1.ComputeInstanceCatalogItemsGetRequest, _ ...grpc.CallOption,
			) (*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
				return publicv1.ComputeInstanceCatalogItemsGetResponse_builder{
					Object: publicv1.ComputeInstanceCatalogItem_builder{
						Id: request.GetId(), Published: true,
					}.Build(),
				}.Build(), nil
			},
		}
		logs := &bytes.Buffer{}
		exchanger := TokenExchangerFunc(func(_ context.Context, _ string, _ *jwt.Token) (string, error) {
			return "api-token", nil
		})
		handler, err := NewHandler(
			ServerDeps{
				ComputeInstanceCatalogItemsClient: catalogItems,
				ComputeInstancesClient:            instances,
				Logger:                            slog.New(slog.NewJSONHandler(logs, nil)),
			},
			newValidator(ctrl), "", "", exchanger,
		)
		Expect(err).ToNot(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "create_compute_instance",
			Arguments: CreateComputeInstanceInput{
				Name: "recovered-vm", CatalogItem: "catalog-item",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.IsError).To(BeFalse())
		encoded, err := json.Marshal(result.StructuredContent)
		Expect(err).ToNot(HaveOccurred())
		var output CreateComputeInstanceOutput
		Expect(json.Unmarshal(encoded, &output)).To(Succeed())
		Expect(output.RequestID).ToNot(BeEmpty())
		Expect(output.ID).ToNot(BeEmpty())

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].RequestID).To(Equal(output.RequestID))
		Expect(diagnostics[0].Tool).To(Equal("create_compute_instance"))
		Expect(diagnostics[0].Action).To(Equal("create"))
		Expect(diagnostics[0].GRPCCode).To(Equal("ResourceExhausted"))
		Expect(logs.String()).ToNot(ContainSubstring("private response-limit detail"))
	})

	It("exchanges each write through the production OAuth client", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		incoming := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"iss": "https://issuer.example.com", "sub": "alice",
			"exp": float64(time.Now().Add(time.Hour).Unix()),
		})
		validator := auth.NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, token string) (*jwt.Token, error) {
				switch token {
				case "raw-bearer-value", "api-token-1", "api-token-2":
					return incoming, nil
				default:
					return nil, fmt.Errorf("unexpected token %q", token)
				}
			},
		).AnyTimes()

		var subjectTokens []string
		oauthServer := httptest.NewTLSServer(http.HandlerFunc(func(
			writer http.ResponseWriter, request *http.Request,
		) {
			Expect(request.ParseForm()).To(Succeed())
			subjectTokens = append(subjectTokens, request.Form.Get("subject_token"))
			apiToken := fmt.Sprintf("api-token-%d", len(subjectTokens))
			writer.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(writer).Encode(map[string]string{
				"access_token":      apiToken,
				"token_type":        "Bearer",
				"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			})).To(Succeed())
		}))
		DeferCleanup(oauthServer.Close)

		exchanger, err := newOAuthTokenExchanger(
			oauthServer.URL, "mcp-client", "oauth-secret", oauthServer.Client(), validator,
		)
		Expect(err).ToNot(HaveOccurred())

		var forwardedTokens []string
		projects := &mockProjectsClient{createFunc: func(
			ctx context.Context, request *publicv1.ProjectsCreateRequest, _ ...grpc.CallOption,
		) (*publicv1.ProjectsCreateResponse, error) {
			forwardedTokens = append(forwardedTokens, forwardedToken(ctx))
			return publicv1.ProjectsCreateResponse_builder{
				Object: publicv1.Project_builder{
					Id: "project-" + request.GetObject().GetMetadata().GetName(),
					Metadata: publicv1.Metadata_builder{
						Name: request.GetObject().GetMetadata().GetName(), Version: 1,
					}.Build(),
				}.Build(),
			}.Build(), nil
		}}
		logs := &bytes.Buffer{}
		handler, err := NewHandler(
			ServerDeps{
				ProjectsClient: projects,
				Logger:         slog.New(slog.NewJSONHandler(logs, nil)),
			},
			validator, "", "", exchanger,
		)
		Expect(err).ToNot(HaveOccurred())
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		first, firstResult := callWriteDiagnosticsProject(ctx, session, "first.project")
		second, secondResult := callWriteDiagnosticsProject(ctx, session, "second.project")

		Expect(firstResult.IsError).To(BeFalse())
		Expect(secondResult.IsError).To(BeFalse())
		Expect(subjectTokens).To(Equal([]string{"raw-bearer-value", "raw-bearer-value"}))
		Expect(forwardedTokens).To(Equal([]string{
			"Bearer api-token-1", "Bearer api-token-2",
		}))
		Expect(first.RequestID).ToNot(Equal(second.RequestID))
		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(2))
		Expect(diagnostics[0].RequestID).To(Equal(first.RequestID))
		Expect(diagnostics[1].RequestID).To(Equal(second.RequestID))
		Expect(logs.String()).ToNot(ContainSubstring("raw-bearer-value"))
		Expect(logs.String()).ToNot(ContainSubstring("api-token-1"))
		Expect(logs.String()).ToNot(ContainSubstring("api-token-2"))
	})

})

func connectWriteDiagnosticsClient(ctx context.Context, endpoint string) *mcp.ClientSession {
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		request.Header.Set("Authorization", "Bearer raw-bearer-value")
		return http.DefaultTransport.RoundTrip(request)
	})}
	client := mcp.NewClient(&mcp.Implementation{Name: "write-diagnostics-test", Version: "test"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: httpClient,
	}, nil)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	DeferCleanup(func() { ExpectWithOffset(1, session.Close()).To(Succeed()) })
	return session
}

func callWriteDiagnosticsProject(
	ctx context.Context, session *mcp.ClientSession, name string,
) (ProjectOutput, *mcp.CallToolResult) {
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "create_project",
		Arguments: CreateProjectInput{
			Name: name, Title: "Diagnostics title",
		},
	})
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	encoded, err := json.Marshal(result.StructuredContent)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	var output ProjectOutput
	ExpectWithOffset(1, json.Unmarshal(encoded, &output)).To(Succeed())
	return output, result
}

func decodeWriteDiagnostics(logs *bytes.Buffer) []capturedWriteDiagnostic {
	var diagnostics []capturedWriteDiagnostic
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var diagnostic capturedWriteDiagnostic
		ExpectWithOffset(1, json.Unmarshal([]byte(line), &diagnostic)).To(Succeed(), line)
		var fields map[string]any
		ExpectWithOffset(1, json.Unmarshal([]byte(line), &fields)).To(Succeed(), line)
		for key := range fields {
			_, allowed := allowedWriteDiagnosticKeys[key]
			ExpectWithOffset(1, allowed).To(BeTrue(), "unexpected diagnostic key %q in %s", key, line)
		}
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics
}

var _ = Describe("MCP write diagnostics", func() {
	It("returns fresh request IDs and sanitized diagnostics for successful writes", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		var forwardedTokens []string
		projects := &mockProjectsClient{createFunc: func(
			ctx context.Context, request *publicv1.ProjectsCreateRequest, _ ...grpc.CallOption,
		) (*publicv1.ProjectsCreateResponse, error) {
			forwardedTokens = append(forwardedTokens, forwardedToken(ctx))
			return publicv1.ProjectsCreateResponse_builder{
				Object: publicv1.Project_builder{
					Id: "project-" + request.GetObject().GetMetadata().GetName(),
					Metadata: publicv1.Metadata_builder{
						Name: request.GetObject().GetMetadata().GetName(), Version: 1,
					}.Build(),
					Status: publicv1.ProjectStatus_builder{
						State: publicv1.ProjectState_PROJECT_STATE_ACTIVE,
					}.Build(),
				}.Build(),
			}.Build(), nil
		}}
		logs := &bytes.Buffer{}
		exchangeCalls := 0
		server := startWriteDiagnosticsServer(newValidator(ctrl), projects, logs, &exchangeCalls)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		first, firstResult := callWriteDiagnosticsProject(ctx, session, "first.project")
		second, secondResult := callWriteDiagnosticsProject(ctx, session, "second.project")

		Expect(firstResult.IsError).To(BeFalse())
		Expect(secondResult.IsError).To(BeFalse())
		Expect(first.RequestID).ToNot(BeEmpty())
		Expect(second.RequestID).ToNot(BeEmpty())
		Expect(first.RequestID).ToNot(Equal(second.RequestID))
		Expect(first.ID).To(Equal("project-first.project"))
		Expect(second.ID).To(Equal("project-second.project"))
		Expect(exchangeCalls).To(Equal(2))
		Expect(forwardedTokens).To(Equal([]string{"Bearer api-token", "Bearer api-token"}))

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(2))
		Expect(diagnostics[0].RequestID).To(Equal(first.RequestID))
		Expect(diagnostics[1].RequestID).To(Equal(second.RequestID))
		for _, diagnostic := range diagnostics {
			Expect(diagnostic.Message).To(Equal("MCP write result"))
			Expect(diagnostic.Tool).To(Equal("create_project"))
			Expect(diagnostic.Action).To(Equal("create"))
			Expect(diagnostic.GRPCCode).To(Equal("OK"))
			Expect(diagnostic.Timestamp).ToNot(BeZero())
			Expect(diagnostic.Duration).To(BeNumerically(">", 0))
		}
		Expect(logs.String()).ToNot(ContainSubstring("raw-bearer-value"))
		Expect(logs.String()).ToNot(ContainSubstring("api-token"))
		Expect(logs.String()).ToNot(ContainSubstring("project-first.project"))
		Expect(logs.String()).ToNot(ContainSubstring("project-second.project"))
	})

	It("returns the request ID for a failed write without a resource outcome", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		projects := &mockProjectsClient{createFunc: func(
			_ context.Context, _ *publicv1.ProjectsCreateRequest, _ ...grpc.CallOption,
		) (*publicv1.ProjectsCreateResponse, error) {
			Fail("Create should not be called for an invalid request")
			return nil, nil
		}}
		logs := &bytes.Buffer{}
		exchangeCalls := 0
		server := startWriteDiagnosticsServer(newValidator(ctrl), projects, logs, &exchangeCalls)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "create_project",
			Arguments: CreateProjectInput{Name: " "},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.IsError).To(BeTrue())
		Expect(result.Content).To(HaveLen(1))
		text, ok := result.Content[0].(*mcp.TextContent)
		Expect(ok).To(BeTrue())
		var envelope map[string]any
		Expect(json.Unmarshal([]byte(text.Text), &envelope)).To(Succeed())
		requestID, ok := envelope["request_id"].(string)
		Expect(ok).To(BeTrue())
		Expect(requestID).ToNot(BeEmpty())
		Expect(envelope).ToNot(HaveKey("resource"))
		Expect(envelope).ToNot(HaveKey("id"))
		Expect(exchangeCalls).To(Equal(0), "invalid input is rejected before token exchange")

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].RequestID).To(Equal(requestID))
		Expect(diagnostics[0].GRPCCode).To(Equal("InvalidArgument"))
		Expect(diagnostics[0].Tool).To(Equal("create_project"))
		Expect(diagnostics[0].Action).To(Equal("create"))
		Expect(diagnostics[0].Timestamp).ToNot(BeZero())
		Expect(diagnostics[0].Duration).To(BeNumerically(">", 0))
	})

	It("correlates SDK schema validation failures", func(ctx context.Context) {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		projects := &mockProjectsClient{createFunc: func(
			_ context.Context, _ *publicv1.ProjectsCreateRequest, _ ...grpc.CallOption,
		) (*publicv1.ProjectsCreateResponse, error) {
			Fail("Create should not be called for an invalid schema")
			return nil, nil
		}}
		logs := &bytes.Buffer{}
		exchangeCalls := 0
		server := startWriteDiagnosticsServer(newValidator(ctrl), projects, logs, &exchangeCalls)
		session := connectWriteDiagnosticsClient(ctx, server.URL)

		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "create_project",
			Arguments: map[string]any{"name": 7},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.IsError).To(BeTrue())
		Expect(result.Content).To(HaveLen(1))
		text, ok := result.Content[0].(*mcp.TextContent)
		Expect(ok).To(BeTrue())
		var envelope map[string]any
		Expect(json.Unmarshal([]byte(text.Text), &envelope)).To(Succeed())
		requestID, ok := envelope["request_id"].(string)
		Expect(ok).To(BeTrue())
		Expect(requestID).ToNot(BeEmpty())
		Expect(envelope["category"]).To(Equal("invalid_request"))
		Expect(envelope["grpc_code"]).To(Equal("InvalidArgument"))
		Expect(envelope["details"]).To(ContainElement(ContainSubstring("/properties/name")))
		Expect(exchangeCalls).To(Equal(0))

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].RequestID).To(Equal(requestID))
		Expect(diagnostics[0].Tool).To(Equal("create_project"))
		Expect(diagnostics[0].Action).To(Equal("create"))
		Expect(diagnostics[0].GRPCCode).To(Equal("InvalidArgument"))
	})

	It("logs the original gRPC code when a safe error maps it", func() {
		logs := &bytes.Buffer{}
		handler := withWriteDiagnostics(
			slog.New(slog.NewJSONHandler(logs, nil)), "create_compute_instance",
			func(
				_ context.Context, _ *mcp.CallToolRequest, _ CreateComputeInstanceInput,
			) (*mcp.CallToolResult, CreateComputeInstanceOutput, error) {
				return nil, CreateComputeInstanceOutput{}, safeComputeInstanceWriteAPIError(
					status.Error(codes.InvalidArgument, "there is no secret with identifier or name 'missing'"),
				)
			},
		)

		_, _, err := handler(context.Background(), nil, CreateComputeInstanceInput{})
		var envelope *toolError
		Expect(errors.As(err, &envelope)).To(BeTrue())
		Expect(envelope.GRPCCode).To(Equal("NotFound"))
		Expect(envelope.OriginalGRPCCode).To(Equal("InvalidArgument"))

		diagnostics := decodeWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].GRPCCode).To(Equal("InvalidArgument"))
		Expect(logs.String()).ToNot(ContainSubstring("missing"))
	})
})
