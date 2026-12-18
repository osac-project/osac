/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package it

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/mcpserver"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

var _ = Describe("MCP normalized outcomes", Label("area:ai-sdlc"), func() {
	var ctx context.Context

	BeforeEach(func() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		DeferCleanup(cancel)
	})

	It("reconstructs the same public Project outcome from replacement servers and fresh sessions", func() {
		revokeAdamTenantAdmin := grantMCPDiscoveryTenantAdmin(ctx, "adam", "engineering")

		adamConn, err := tool.MakeUserConnection(ctx, "adam", usersPassword)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(adamConn.Close()).To(Succeed()) })
		_, err = publicv1.NewProjectsClient(adamConn).List(ctx, publicv1.ProjectsListRequest_builder{
			Limit: new(int32(1)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		adminConn := tool.InternalView().AdminConn()
		projectID := createMCPDiscoveryProject(
			ctx,
			publicv1.NewProjectsClient(adamConn),
			privatev1.NewProjectsClient(adminConn),
			privatev1.NewProjectMembershipsClient(adminConn),
			privatev1.NewUsersClient(adminConn),
			"adam",
			"engineering",
		)
		_, err = publicv1.NewProjectsClient(adamConn).Update(ctx, publicv1.ProjectsUpdateRequest_builder{
			Object: publicv1.Project_builder{
				Id: projectID,
				Spec: publicv1.ProjectSpec_builder{
					Title:       "sensitive project title",
					Description: proto.String("sensitive project description"),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.title", "spec.description"},
			},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		revokeAdamTenantAdmin(ctx)

		firstServer := startInProcessMCPServer(ctx, "fulfillment-mcp-outcome-it-1")
		firstSession := connectMCPCaller(ctx, firstServer.URL, "it-mcp-adam-outcome-1", "adam")
		firstResult := callMCPResourceOutcome(ctx, firstSession, mcpserver.ResourceTypeProject, projectID)
		assertMCPResponseRedaction(
			firstResult, "sensitive project title", "sensitive project description",
		)
		firstOutcome := decodeMCPResourceOutcome(firstResult)
		Expect(firstSession.Close()).To(Succeed())

		secondEndpoint := startSeparateMCPServer(ctx)
		tokenSource, err := tool.makeKeycloakTokenSource(ctx, "adam", usersPassword)
		Expect(err).ToNot(HaveOccurred())
		secondSession := connectMCPCallerWithTokenSource(
			ctx, secondEndpoint, "it-mcp-adam-outcome-2", tokenSource,
		)
		secondResult := callMCPResourceOutcome(ctx, secondSession, mcpserver.ResourceTypeProject, projectID)
		assertMCPResponseRedaction(
			secondResult, "sensitive project title", "sensitive project description",
		)
		secondOutcome := decodeMCPResourceOutcome(secondResult)

		Expect(firstOutcome.Resource).To(Equal(mcpserver.ResourceOutcomeResource{
			Type: "project", ID: projectID, Version: firstOutcome.Resource.Version,
		}))
		Expect(firstOutcome.Resource.Version).To(BeNumerically(">", 0))
		Expect(firstOutcome.LifecycleState).To(Equal("PROJECT_STATE_ACTIVE"))
		Expect(firstOutcome.Conditions).To(BeEmpty())
		Expect(firstOutcome.Facts).To(BeEmpty())
		Expect(firstOutcome.Unknowns).To(BeEmpty())
		Expect(firstOutcome.NextActions).To(BeEmpty())

		firstOutcome.Timing.ObservedAt = ""
		secondOutcome.Timing.ObservedAt = ""
		Expect(secondOutcome).To(Equal(firstOutcome))

		encoded, err := json.Marshal(secondOutcome)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(encoded)).ToNot(ContainSubstring("sensitive"))
	})
})

func callMCPResourceOutcome(
	ctx context.Context, session *mcp.ClientSession, resourceType mcpserver.ResourceType, resourceID string,
) *mcp.CallToolResult {
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_resource_outcome",
		Arguments: mcpserver.GetResourceOutcomeInput{
			ResourceType: resourceType,
			ResourceID:   resourceID,
		},
	})
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	ExpectWithOffset(1, result.IsError).To(BeFalse())
	return result
}

func assertMCPResponseRedaction(result *mcp.CallToolResult, values ...string) {
	GinkgoHelper()
	structured, err := json.Marshal(result.StructuredContent)
	ExpectWithOffset(1, err).To(Succeed())
	content, err := json.Marshal(result.Content)
	ExpectWithOffset(1, err).To(Succeed())
	for _, value := range values {
		ExpectWithOffset(1, string(structured)).ToNot(ContainSubstring(value))
		ExpectWithOffset(1, string(content)).ToNot(ContainSubstring(value))
	}
}

func decodeMCPResourceOutcome(result *mcp.CallToolResult) mcpserver.GetResourceOutcomeOutput {
	GinkgoHelper()
	raw, err := json.Marshal(result.StructuredContent)
	ExpectWithOffset(1, err).To(Succeed())
	var output mcpserver.GetResourceOutcomeOutput
	ExpectWithOffset(1, json.Unmarshal(raw, &output)).To(Succeed())
	return output
}

func startSeparateMCPServer(ctx context.Context) string {
	GinkgoHelper()
	helperPath := filepath.Join(GinkgoT().TempDir(), "mcp-restart-helper")
	build := exec.CommandContext(ctx, "go", "build", "-o", helperPath, "./it/testdata/mcp-restart-helper")
	build.Dir = tool.ProjectDir()
	buildOutput, err := build.CombinedOutput()
	ExpectWithOffset(1, err).ToNot(HaveOccurred(), string(buildOutput))

	server := exec.CommandContext(ctx, helperPath)
	server.Env = append(os.Environ(),
		"MCP_CA_FILES="+strings.Join(tool.CAFiles(), ","),
		"MCP_GRPC_ADDRESS="+externalServiceAddr,
		"MCP_ISSUER="+keycloakIssuer(ctx),
	)
	stdout, err := server.StdoutPipe()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	server.Stderr = os.Stderr
	ExpectWithOffset(1, server.Start()).To(Succeed())
	DeferCleanup(func() {
		var killErr error
		if server.Process != nil && server.ProcessState == nil {
			killErr = server.Process.Kill()
			Expect(errors.Is(killErr, os.ErrProcessDone) || killErr == nil).To(BeTrue())
		}
		waitErr := server.Wait()
		if errors.Is(killErr, os.ErrProcessDone) {
			Expect(waitErr).To(Succeed())
		} else {
			var exitErr *exec.ExitError
			Expect(errors.As(waitErr, &exitErr)).To(BeTrue())
			waitStatus, ok := exitErr.Sys().(syscall.WaitStatus)
			Expect(ok).To(BeTrue())
			Expect(waitStatus.Signaled()).To(BeTrue())
			Expect(waitStatus.Signal()).To(Equal(syscall.SIGKILL))
		}
	})

	type readinessResult struct {
		endpoint string
		err      error
	}

	readiness := make(chan readinessResult, 2)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if endpoint, found := strings.CutPrefix(line, "READY "); found {
				readiness <- readinessResult{endpoint: strings.TrimSpace(endpoint)}
			}
		}
		if err := scanner.Err(); err != nil {
			readiness <- readinessResult{err: err}
		}
	}()

	var result readinessResult
	EventuallyWithOffset(1, readiness).
		WithContext(ctx).
		WithTimeout(30 * time.Second).
		Should(Receive(&result))
	if result.err != nil {
		Fail(result.err.Error())
	}
	if result.endpoint == "" {
		Fail("MCP server did not report a readiness endpoint")
	}
	return result.endpoint
}
