package it

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/mcpserver"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type mcpWriteDiagnostic struct {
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

var allowedMCPWriteDiagnosticKeys = map[string]struct{}{
	"time": {}, "level": {}, "msg": {}, "request_id": {}, "tool": {},
	"action": {}, "grpc_code": {}, "timestamp": {}, "duration": {},
}

func decodeMCPWriteDiagnostics(logs *bytes.Buffer) []mcpWriteDiagnostic {
	var diagnostics []mcpWriteDiagnostic
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var diagnostic mcpWriteDiagnostic
		Expect(json.Unmarshal([]byte(line), &diagnostic)).To(Succeed(), line)
		var fields map[string]any
		Expect(json.Unmarshal([]byte(line), &fields)).To(Succeed(), line)
		for key := range fields {
			_, allowed := allowedMCPWriteDiagnosticKeys[key]
			Expect(allowed).To(BeTrue(), "unexpected diagnostic key %q in %s", key, line)
		}
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics
}

func mcpWriteErrorRequestID(err error, category, grpcCode string) string {
	GinkgoHelper()
	Expect(err).To(HaveOccurred())
	message := err.Error()
	jsonStart := strings.Index(message, "{")
	Expect(jsonStart).To(BeNumerically(">=", 0), message)
	var envelope struct {
		RequestID string `json:"request_id"`
		Category  string `json:"category"`
		GRPCCode  string `json:"grpc_code"`
	}
	Expect(json.Unmarshal([]byte(message[jsonStart:]), &envelope)).To(Succeed())
	Expect(envelope.Category).To(Equal(category))
	Expect(envelope.GRPCCode).To(Equal(grpcCode))
	Expect(envelope.RequestID).ToNot(BeEmpty())
	return envelope.RequestID
}

func mcpUserID(ctx context.Context, username string) string {
	GinkgoHelper()
	users := privatev1.NewUsersClient(tool.InternalView().AdminConn())
	filter := fmt.Sprintf("this.spec.username == %q", username)
	response, err := users.List(ctx, privatev1.UsersListRequest_builder{
		Filter: &filter, Limit: proto.Int32(1),
	}.Build())
	Expect(err).ToNot(HaveOccurred())
	Expect(response.GetSize()).To(Equal(int32(1)))
	return response.GetItems()[0].GetId()
}

func mcpWriteDiagnosticsByRequestID(
	diagnostics []mcpWriteDiagnostic,
) map[string][]mcpWriteDiagnostic {
	byRequestID := make(map[string][]mcpWriteDiagnostic, len(diagnostics))
	for _, diagnostic := range diagnostics {
		byRequestID[diagnostic.RequestID] = append(
			byRequestID[diagnostic.RequestID], diagnostic,
		)
	}
	return byRequestID
}

var _ = Describe("MCP write diagnostics", Label("area:ai-sdlc"), func() {
	It("correlates sanitized write diagnostics with caller-facing results", func(ctx context.Context) {
		tenant, username, tokenSource := createMCPTenantAdmin(ctx)
		token, err := tokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		rawToken := token.Access

		logs := &bytes.Buffer{}
		httpServer := startInProcessMCPServerWithDeps(
			ctx, "fulfillment-mcp-write-diagnostics-it",
			func(deps mcpserver.ServerDeps) mcpserver.ServerDeps {
				deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
				return deps
			},
		)
		session := connectMCPTokenSource(ctx, httpServer.URL, "write-diagnostics", tokenSource)

		projectTitle := "Private model-context project title"
		projectName := ndUniqueName("mcp-write-diagnostics-project")
		createdProject, err := callMCPTool[mcpserver.ProjectOutput](ctx, session, "create_project", mcpserver.CreateProjectInput{
			Name:  projectName,
			Title: projectTitle,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(createdProject.RequestID).ToNot(BeEmpty())
		Expect(createdProject.ID).ToNot(BeEmpty())

		adminConn := tool.InternalView().AdminConn()
		adminProjects := privatev1.NewProjectsClient(adminConn)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteProject(cleanupCtx, adminProjects, createdProject.ID)
		})

		userID := mcpUserID(ctx, username)

		initialProject, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(initialProject.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(initialProject.GetObject().GetMetadata().GetCreator()).To(Equal(userID))

		updatedProject, err := callMCPTool[mcpserver.ProjectOutput](ctx, session, "update_project", mcpserver.UpdateProjectInput{
			ID:    createdProject.ID,
			Title: projectStringPointer("Updated private model-context title"),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(updatedProject.RequestID).ToNot(BeEmpty())
		Expect(updatedProject.ID).To(Equal(createdProject.ID))

		afterUpdate, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(afterUpdate.GetObject().GetMetadata().GetCreator()).To(Equal(userID))

		networkClasses := privatev1.NewNetworkClassesClient(adminConn)
		networkClass, err := sharedNetworkClass(ctx, networkClasses)
		Expect(err).ToNot(HaveOccurred())
		networkClassID := networkClass.GetObject().GetId()
		waitForNetworkClassReady(ctx, networkClasses, networkClassID)
		err = updateNetworkClassStatusWithRetry(ctx, networkClasses, networkClassID, privatev1.NetworkClassStatus_builder{
			State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
			Hub:   hubId,
		}.Build(), &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.hub"}})
		Expect(err).ToNot(HaveOccurred())
		waitForNetworkClassReady(ctx, networkClasses, networkClassID)

		networkName := ndUniqueName("mcp-write-diagnostics-vn")
		createdNetwork, err := callMCPTool[mcpserver.CreateNetworkResourceOutput](
			ctx, session, "create_network_resource", mcpserver.CreateNetworkResourceInput{
				ResourceType: mcpserver.NetworkResourceTypeVirtualNetwork,
				Name:         networkName,
				IPv4Cidr:     ndVirtualNetworkCIDR(),
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(createdNetwork.RequestID).ToNot(BeEmpty())
		Expect(createdNetwork.ID).ToNot(BeEmpty())

		virtualNetworks := privatev1.NewVirtualNetworksClient(adminConn)
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(cleanupVirtualNetworkFixture(cleanupCtx, virtualNetworks, createdNetwork.ID)).To(Succeed())
		})
		networkResponse, err := virtualNetworks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{
			Id: createdNetwork.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(networkResponse.GetObject().GetId()).To(Equal(createdNetwork.ID))

		_, err = callMCPTool[mcpserver.ProjectOutput](ctx, session, "create_project", mcpserver.CreateProjectInput{
			Name: " ",
		})
		failedRequestID := mcpWriteErrorRequestID(err, "invalid_request", "InvalidArgument")

		deletedNetwork, err := callMCPTool[mcpserver.DeleteNetworkResourceOutput](
			ctx, session, "delete_network_resource", mcpserver.DeleteNetworkResourceInput{
				ResourceType: mcpserver.NetworkResourceTypeVirtualNetwork,
				ID:           createdNetwork.ID,
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(deletedNetwork.RequestID).ToNot(BeEmpty())
		Expect(deletedNetwork.ID).To(Equal(createdNetwork.ID))

		diagnostics := decodeMCPWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(5))
		requestIDs := []string{
			createdProject.RequestID, updatedProject.RequestID, createdNetwork.RequestID,
			failedRequestID, deletedNetwork.RequestID,
		}
		uniqueRequestIDs := make(map[string]struct{}, len(requestIDs))
		for _, requestID := range requestIDs {
			uniqueRequestIDs[requestID] = struct{}{}
		}
		Expect(uniqueRequestIDs).To(HaveLen(len(requestIDs)))
		for index, requestID := range requestIDs {
			Expect(diagnostics[index].RequestID).To(Equal(requestID))
			Expect(diagnostics[index].Message).To(Equal("MCP write result"))
			Expect(diagnostics[index].Timestamp).ToNot(BeZero())
			Expect(diagnostics[index].Duration).To(BeNumerically(">", 0))
		}
		Expect(diagnostics[0].Tool).To(Equal("create_project"))
		Expect(diagnostics[0].Action).To(Equal("create"))
		Expect(diagnostics[0].GRPCCode).To(Equal("OK"))
		Expect(diagnostics[1].Tool).To(Equal("update_project"))
		Expect(diagnostics[1].Action).To(Equal("update"))
		Expect(diagnostics[1].GRPCCode).To(Equal("OK"))
		Expect(diagnostics[2].Tool).To(Equal("create_network_resource"))
		Expect(diagnostics[2].Action).To(Equal("create"))
		Expect(diagnostics[2].GRPCCode).To(Equal("OK"))
		Expect(diagnostics[3].Tool).To(Equal("create_project"))
		Expect(diagnostics[3].Action).To(Equal("create"))
		Expect(diagnostics[3].GRPCCode).To(Equal("InvalidArgument"))
		Expect(diagnostics[4].Tool).To(Equal("delete_network_resource"))
		Expect(diagnostics[4].Action).To(Equal("delete"))
		Expect(diagnostics[4].GRPCCode).To(Equal("OK"))

		logContents := logs.String()
		Expect(logContents).ToNot(ContainSubstring(rawToken))
		Expect(logContents).ToNot(ContainSubstring(username))
		Expect(logContents).ToNot(ContainSubstring(tenant))
		Expect(logContents).ToNot(ContainSubstring(createdProject.ID))
		Expect(logContents).ToNot(ContainSubstring(createdNetwork.ID))
		Expect(logContents).ToNot(ContainSubstring(projectTitle))
		Expect(logContents).ToNot(ContainSubstring(networkName))
		if config.Secret != "" {
			Expect(logContents).ToNot(ContainSubstring(config.Secret))
		}
	})

	It("correlates writes across independent MCP instances and writers", func(ctx context.Context) {
		tenant, username, tokenSource := createMCPTenantAdmin(ctx)
		rawToken, err := tokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())

		logs := &bytes.Buffer{}
		configureLogger := func(deps mcpserver.ServerDeps) mcpserver.ServerDeps {
			deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			return deps
		}
		initialServer := startInProcessMCPServerWithDeps(
			ctx, "fulfillment-mcp-write-diagnostics-initial", configureLogger,
		)
		creatorSession := connectMCPTokenSource(
			ctx, initialServer.URL, "write-diagnostics-creator", tokenSource,
		)

		projectTitle := "Independent instance project title"
		projectName := ndUniqueName("mcp-write-diagnostics-independent")
		createdProject, err := callMCPTool[mcpserver.ProjectOutput](
			ctx, creatorSession, "create_project", mcpserver.CreateProjectInput{
				Name: projectName, Title: projectTitle,
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(createdProject.RequestID).ToNot(BeEmpty())

		adminConn := tool.InternalView().AdminConn()
		adminProjects := privatev1.NewProjectsClient(adminConn)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteProject(cleanupCtx, adminProjects, createdProject.ID)
		})
		creatorID := mcpUserID(ctx, username)
		initialProject, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(initialProject.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(initialProject.GetObject().GetMetadata().GetCreator()).To(Equal(creatorID))

		secondWriterUsername := sshKeyProjectOwnerUsername
		grantMCPDiscoveryTenantAdmin(ctx, secondWriterUsername, usersGroup)
		secondWriterTokenSource, err := tool.makeKeycloakTokenSource(
			ctx, secondWriterUsername, usersPassword,
		)
		Expect(err).ToNot(HaveOccurred())
		secondServer := startInProcessMCPServerWithDeps(
			ctx, "fulfillment-mcp-write-diagnostics-second", configureLogger,
		)
		secondWriterSession := connectMCPTokenSource(
			ctx, secondServer.URL, "write-diagnostics-second-writer", secondWriterTokenSource,
		)

		secondWriterUpdate, err := callMCPTool[mcpserver.ProjectOutput](
			ctx, secondWriterSession, "update_project", mcpserver.UpdateProjectInput{
				ID:    createdProject.ID,
				Title: projectStringPointer("Second writer updated title"),
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(secondWriterUpdate.RequestID).ToNot(BeEmpty())
		secondWriterID := mcpUserID(ctx, secondWriterUsername)
		Expect(secondWriterID).ToNot(Equal(creatorID))
		afterSecondWriter, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(afterSecondWriter.GetObject().GetMetadata().GetCreator()).To(Equal(creatorID))

		Expect(secondWriterSession.Close()).To(Succeed())
		secondServer.Close()
		replacementServer := startInProcessMCPServerWithDeps(
			ctx, "fulfillment-mcp-write-diagnostics-replacement", configureLogger,
		)
		replacementSession := connectMCPTokenSource(
			ctx, replacementServer.URL, "write-diagnostics-replacement", tokenSource,
		)
		replacementUpdate, err := callMCPTool[mcpserver.ProjectOutput](
			ctx, replacementSession, "update_project", mcpserver.UpdateProjectInput{
				ID:    createdProject.ID,
				Title: projectStringPointer("Replacement instance updated title"),
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(replacementUpdate.RequestID).ToNot(BeEmpty())
		afterReplacement, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(afterReplacement.GetObject().GetMetadata().GetCreator()).To(Equal(creatorID))

		diagnostics := decodeMCPWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(3))
		requestIDs := []string{
			createdProject.RequestID, secondWriterUpdate.RequestID,
			replacementUpdate.RequestID,
		}
		uniqueRequestIDs := make(map[string]struct{}, len(requestIDs))
		for _, requestID := range requestIDs {
			uniqueRequestIDs[requestID] = struct{}{}
		}
		Expect(uniqueRequestIDs).To(HaveLen(len(requestIDs)))
		byRequestID := mcpWriteDiagnosticsByRequestID(diagnostics)
		Expect(byRequestID).To(HaveLen(len(requestIDs)))
		for _, requestID := range requestIDs {
			Expect(byRequestID[requestID]).To(HaveLen(1))
			Expect(byRequestID[requestID][0].Message).To(Equal("MCP write result"))
			Expect(byRequestID[requestID][0].GRPCCode).To(Equal("OK"))
		}

		logContents := logs.String()
		Expect(logContents).ToNot(ContainSubstring(rawToken.Access))
		Expect(logContents).ToNot(ContainSubstring(username))
		Expect(logContents).ToNot(ContainSubstring(secondWriterUsername))
		Expect(logContents).ToNot(ContainSubstring(tenant))
		Expect(logContents).ToNot(ContainSubstring(createdProject.ID))
		Expect(logContents).ToNot(ContainSubstring(projectTitle))
	})

	It("keeps cross-tenant write denial in a separate diagnostic", func(ctx context.Context) {
		tenant, username, tokenSource := createMCPTenantAdmin(ctx)
		rawToken, err := tokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())

		logs := &bytes.Buffer{}
		httpServer := startInProcessMCPServerWithDeps(
			ctx, "fulfillment-mcp-write-diagnostics-cross-tenant", func(
				deps mcpserver.ServerDeps,
			) mcpserver.ServerDeps {
				deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
				return deps
			},
		)
		creatorSession := connectMCPTokenSource(
			ctx, httpServer.URL, "write-diagnostics-cross-tenant-creator", tokenSource,
		)

		projectTitle := "Cross-tenant denial project title"
		projectName := ndUniqueName("mcp-write-diagnostics-cross-tenant")
		createdProject, err := callMCPTool[mcpserver.ProjectOutput](
			ctx, creatorSession, "create_project", mcpserver.CreateProjectInput{
				Name: projectName, Title: projectTitle,
			},
		)
		Expect(err).ToNot(HaveOccurred())

		adminConn := tool.InternalView().AdminConn()
		adminProjects := privatev1.NewProjectsClient(adminConn)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteProject(cleanupCtx, adminProjects, createdProject.ID)
		})
		creatorID := mcpUserID(ctx, username)

		benTokenSource, err := tool.makeKeycloakTokenSource(ctx, "ben", usersPassword)
		Expect(err).ToNot(HaveOccurred())
		benSession := connectMCPTokenSource(
			ctx, httpServer.URL, "write-diagnostics-cross-tenant-ben", benTokenSource,
		)
		_, err = callMCPTool[mcpserver.ProjectOutput](ctx, benSession, "update_project", mcpserver.UpdateProjectInput{
			ID:    createdProject.ID,
			Title: projectStringPointer("Rejected cross-tenant title"),
		})
		deniedRequestID := mcpWriteErrorRequestID(err, "authorization", "PermissionDenied")

		afterDenial, err := adminProjects.Get(ctx, privatev1.ProjectsGetRequest_builder{
			Id: createdProject.ID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(afterDenial.GetObject().GetMetadata().GetCreator()).To(Equal(creatorID))
		Expect(afterDenial.GetObject().GetSpec().GetTitle()).To(Equal(projectTitle))

		diagnostics := decodeMCPWriteDiagnostics(logs)
		Expect(diagnostics).To(HaveLen(2))
		byRequestID := mcpWriteDiagnosticsByRequestID(diagnostics)
		Expect(byRequestID).To(HaveLen(2))
		Expect(byRequestID[createdProject.RequestID]).To(HaveLen(1))
		Expect(byRequestID[createdProject.RequestID][0].GRPCCode).To(Equal("OK"))
		Expect(byRequestID[deniedRequestID]).To(HaveLen(1))
		Expect(byRequestID[deniedRequestID][0].Tool).To(Equal("update_project"))
		Expect(byRequestID[deniedRequestID][0].Action).To(Equal("update"))
		Expect(byRequestID[deniedRequestID][0].GRPCCode).To(Equal("PermissionDenied"))

		logContents := logs.String()
		Expect(logContents).ToNot(ContainSubstring(rawToken.Access))
		Expect(logContents).ToNot(ContainSubstring(username))
		Expect(logContents).ToNot(ContainSubstring(tenant))
		Expect(logContents).ToNot(ContainSubstring(createdProject.ID))
		Expect(logContents).ToNot(ContainSubstring(projectTitle))
	})
})
