/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package volumes_test

import (
	"context"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	"github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type volumesServer struct {
	publicv1.UnimplementedVolumesServer
	filter        string
	items         []*publicv1.Volume
	createdTenant string
	deleteCalled  bool
	deletedID     string
}

func (s *volumesServer) List(
	_ context.Context, request *publicv1.VolumesListRequest,
) (*publicv1.VolumesListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.VolumesListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

func (s *volumesServer) Create(
	_ context.Context, request *publicv1.VolumesCreateRequest,
) (*publicv1.VolumesCreateResponse, error) {
	s.createdTenant = request.GetObject().GetMetadata().GetTenant()
	return publicv1.VolumesCreateResponse_builder{
		Object: publicv1.Volume_builder{Id: "volume-id"}.Build(),
	}.Build(), nil
}

func (s *volumesServer) Delete(
	_ context.Context, request *publicv1.VolumesDeleteRequest,
) (*publicv1.VolumesDeleteResponse, error) {
	s.deleteCalled = true
	s.deletedID = request.GetId()
	return publicv1.VolumesDeleteResponse_builder{}.Build(), nil
}

func startVolumesServer() (*volumesServer, string) {
	server := testutils.NewServer()
	volumes := &volumesServer{}
	publicv1.RegisterVolumesServer(server.Registrar(), volumes)
	server.Start()
	DeferCleanup(server.Stop)
	return volumes, server.Address()
}

func saveVolumeSettings(tenant, address string) (*config.Settings, context.Context, string) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	configDir := GinkgoT().TempDir()
	settings, err := config.NewSettings().
		SetLogger(logger).
		SetDir(configDir).
		Build()
	Expect(err).NotTo(HaveOccurred())
	settings.SetPlaintext(true)
	settings.SetTenant(tenant)
	settings.SetAddress(address)
	ctx := logging.LoggerIntoContext(context.Background(), logger)
	Expect(settings.Save(ctx)).To(Succeed())
	return settings, ctx, configDir
}

var _ = Describe("volumes effective tenant", func() {
	table.DescribeTable("lists volumes using the effective tenant",
		func(args []string, savedTenant, expected string) {
			GinkgoT().Setenv("HOME", GinkgoT().TempDir())

			By("starting a server that records the volume list filter")
			volumes, address := startVolumesServer()

			By("saving CLI settings with the requested tenant")
			_, ctx, configDir := saveVolumeSettings(savedTenant, address)

			By("running get volumes with the effective tenant")
			root, err := cli.Root()
			Expect(err).NotTo(HaveOccurred())
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			cliArgs := []string{"--config", configDir, "--cache", GinkgoT().TempDir()}
			cliArgs = append(cliArgs, args...)
			cliArgs = append(cliArgs, "get", "volumes")
			root.SetArgs(cliArgs)
			Expect(root.ExecuteContext(ctx)).To(Succeed())

			Expect(volumes.filter).To(Equal(expected))
		},
		table.Entry("inline flag scopes list to selected tenant",
			[]string{"--tenant", "tenant-command-line"},
			"tenant-settings",
			`this.metadata.tenant == "tenant-command-line"`),
		table.Entry("omitted flag uses saved tenant",
			nil,
			"tenant-settings",
			`this.metadata.tenant == "tenant-settings"`),
		table.Entry("no tenant leaves the list unscoped",
			nil,
			"",
			""),
	)

	It("creates volumes using the effective tenant", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		By("starting a server that records the created volume tenant")
		volumes, address := startVolumesServer()

		By("saving CLI settings with a saved tenant")
		_, ctx, configDir := saveVolumeSettings("tenant-settings", address)

		By("creating a volume with an inline tenant")
		root, err := cli.Root()
		Expect(err).NotTo(HaveOccurred())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{
			"--config", configDir,
			"--cache", GinkgoT().TempDir(),
			"--tenant", "tenant-command-line",
			"create", "volume",
			"--name", "tenant-volume",
			"--storage-tier", "gold",
			"--size-gib", "1",
		})
		Expect(root.ExecuteContext(ctx)).To(Succeed())

		Expect(volumes.createdTenant).To(Equal("tenant-command-line"))
	})

	It("gets volumes using the effective tenant", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		By("starting a server that records the volume lookup filter")
		volumes, address := startVolumesServer()
		volumes.items = []*publicv1.Volume{publicv1.Volume_builder{
			Id:       "volume-id",
			Metadata: publicv1.Metadata_builder{Name: "tenant-volume"}.Build(),
		}.Build()}

		By("saving CLI settings with a saved tenant")
		_, ctx, configDir := saveVolumeSettings("tenant-settings", address)

		By("getting a volume with an inline tenant")
		root, err := cli.Root()
		Expect(err).NotTo(HaveOccurred())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{
			"--config", configDir,
			"--cache", GinkgoT().TempDir(),
			"--tenant", "tenant-command-line",
			"get", "volume", "tenant-volume",
		})
		Expect(root.ExecuteContext(ctx)).To(Succeed())

		Expect(volumes.filter).To(Equal(
			`this.metadata.tenant == "tenant-command-line" && (this.id in ["tenant-volume"] || this.metadata.name in ["tenant-volume"])`,
		))
	})

	It("deletes volumes using the effective tenant", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		By("starting a server that records the volume lookup and delete request")
		volumes, address := startVolumesServer()
		volumes.items = []*publicv1.Volume{publicv1.Volume_builder{
			Id:       "volume-id",
			Metadata: publicv1.Metadata_builder{Name: "tenant-volume"}.Build(),
		}.Build()}

		By("saving CLI settings with a saved tenant")
		_, ctx, configDir := saveVolumeSettings("tenant-settings", address)

		By("deleting a volume with an inline tenant")
		root, err := cli.Root()
		Expect(err).NotTo(HaveOccurred())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{
			"--config", configDir,
			"--cache", GinkgoT().TempDir(),
			"--tenant", "tenant-command-line",
			"delete", "volume", "tenant-volume",
		})
		Expect(root.ExecuteContext(ctx)).To(Succeed())

		Expect(volumes.filter).To(Equal(
			`this.metadata.tenant == "tenant-command-line" && (this.id in ["tenant-volume"] || this.metadata.name in ["tenant-volume"])`,
		))
		Expect(volumes.deleteCalled).To(BeTrue())
		Expect(volumes.deletedID).To(Equal("volume-id"))
	})

	It("does not delete a volume when the selected tenant has no match", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		By("starting a server with no matching volumes")
		volumes, address := startVolumesServer()

		By("saving CLI settings with a saved tenant")
		_, ctx, configDir := saveVolumeSettings("tenant-settings", address)

		By("deleting a volume with an inline tenant")
		root, err := cli.Root()
		Expect(err).NotTo(HaveOccurred())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{
			"--config", configDir,
			"--cache", GinkgoT().TempDir(),
			"--tenant", "tenant-command-line",
			"delete", "volume", "tenant-volume",
		})
		err = root.ExecuteContext(ctx)
		Expect(err).To(MatchError(ContainSubstring("not found")))

		Expect(volumes.filter).To(Equal(
			`this.metadata.tenant == "tenant-command-line" && (this.id in ["tenant-volume"] || this.metadata.name in ["tenant-volume"])`,
		))
		Expect(volumes.deleteCalled).To(BeFalse())
	})

	It("combines tenant and project filters", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		By("starting a server that records the volume list filter")
		volumes, address := startVolumesServer()

		By("saving CLI settings with a saved tenant")
		_, ctx, configDir := saveVolumeSettings("tenant-settings", address)

		By("listing volumes with an inline tenant and project")
		root, err := cli.Root()
		Expect(err).NotTo(HaveOccurred())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{
			"--config", configDir,
			"--cache", GinkgoT().TempDir(),
			"--tenant", "tenant-command-line",
			"get", "volumes",
			"--project", "team-a",
		})
		Expect(root.ExecuteContext(ctx)).To(Succeed())

		expected := `this.metadata.project == "team-a" && (this.metadata.tenant == "tenant-command-line")`
		Expect(volumes.filter).To(Equal(expected))
	})
})
