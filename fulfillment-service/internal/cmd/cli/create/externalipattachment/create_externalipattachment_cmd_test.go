/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package externalipattachment

import (
	"context"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type attachmentExternalIPsServer struct {
	publicv1.UnimplementedExternalIPsServer
	filter string
	items  []*publicv1.ExternalIP
}

func (s *attachmentExternalIPsServer) List(
	_ context.Context, request *publicv1.ExternalIPsListRequest,
) (*publicv1.ExternalIPsListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.ExternalIPsListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type attachmentComputeInstancesServer struct {
	publicv1.UnimplementedComputeInstancesServer
	filter string
	items  []*publicv1.ComputeInstance
}

func (s *attachmentComputeInstancesServer) List(
	_ context.Context, request *publicv1.ComputeInstancesListRequest,
) (*publicv1.ComputeInstancesListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.ComputeInstancesListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type attachmentAttachmentsServer struct {
	publicv1.UnimplementedExternalIPAttachmentsServer
	request *publicv1.ExternalIPAttachmentsCreateRequest
}

func (s *attachmentAttachmentsServer) Create(
	_ context.Context, request *publicv1.ExternalIPAttachmentsCreateRequest,
) (*publicv1.ExternalIPAttachmentsCreateResponse, error) {
	s.request = request
	return publicv1.ExternalIPAttachmentsCreateResponse_builder{
		Object: request.GetObject(),
	}.Build(), nil
}

var _ = Describe("Create external IP attachment", func() {
	runCreate := func(computeInstances []*publicv1.ComputeInstance) (
		*attachmentExternalIPsServer, *attachmentComputeInstancesServer, *attachmentAttachmentsServer, error,
	) {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		eips := &attachmentExternalIPsServer{
			items: []*publicv1.ExternalIP{publicv1.ExternalIP_builder{Id: "eip-id"}.Build()},
		}
		instances := &attachmentComputeInstancesServer{items: computeInstances}
		attachments := &attachmentAttachmentsServer{}
		publicv1.RegisterExternalIPsServer(server.Registrar(), eips)
		publicv1.RegisterComputeInstancesServer(server.Registrar(), instances)
		publicv1.RegisterExternalIPAttachmentsServer(server.Registrar(), attachments)
		server.Start()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
		Expect(err).NotTo(HaveOccurred())
		settings.SetAddress(server.Address())
		settings.SetPlaintext(true)

		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(io.Discard).SetStderr(io.Discard).Build()
		Expect(err).NotTo(HaveOccurred())
		ctx := logging.LoggerIntoContext(context.Background(), logger)
		ctx = config.SettingsIntoContext(ctx, settings)
		ctx = terminal.ConsoleIntoContext(ctx, console)
		ctx = config.TenantIntoContext(ctx, "tenant-a")
		ctx = config.ProjectIntoContext(ctx, "project-a")

		cmd := Cmd()
		cmd.SetContext(ctx)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{
			"--name", "attachment",
			"--externalip", "tenant-eip",
			"--compute-instance", "tenant-vm",
		})
		return eips, instances, attachments, cmd.Execute()
	}

	It("scopes the external IP and target to the selected tenant", func() {
		eips, instances, attachments, err := runCreate(
			[]*publicv1.ComputeInstance{publicv1.ComputeInstance_builder{Id: "vm-id"}.Build()},
		)
		Expect(err).NotTo(HaveOccurred())

		Expect(eips.filter).To(Equal(
			`(this.id == "tenant-eip" || this.metadata.name == "tenant-eip") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(instances.filter).To(Equal(
			`(this.id == "tenant-vm" || this.metadata.name == "tenant-vm") && this.metadata.tenant == "tenant-a"`,
		))

		Expect(attachments.request).NotTo(BeNil())
		Expect(attachments.request.GetObject().GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(attachments.request.GetObject().GetMetadata().GetProject()).To(Equal("project-a"))
		Expect(attachments.request.GetObject().GetSpec().GetExternalIp().GetId()).To(Equal("eip-id"))
		Expect(attachments.request.GetObject().GetSpec().GetComputeInstance().GetId()).To(Equal("vm-id"))
	})

	It("does not create an attachment when the target is outside the selected tenant", func() {
		eips, instances, attachments, err := runCreate(nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not found"))

		Expect(eips.filter).To(Equal(
			`(this.id == "tenant-eip" || this.metadata.name == "tenant-eip") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(instances.filter).To(Equal(
			`(this.id == "tenant-vm" || this.metadata.name == "tenant-vm") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(attachments.request).To(BeNil())
	})
})
