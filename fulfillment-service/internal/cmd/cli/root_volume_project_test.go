/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"

	cliv1 "github.com/osac-project/osac/fulfillment-service/internal/cmd/cli"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type projectVolumesServer struct {
	publicv1.UnimplementedVolumesServer

	listFilters []string
	created     []*publicv1.Volume
	deletedIDs  []string

	ambiguous bool
	listErr   error
}

func (s *projectVolumesServer) List(_ context.Context, req *publicv1.VolumesListRequest) (*publicv1.VolumesListResponse, error) {
	filter := req.GetFilter()
	s.listFilters = append(s.listFilters, filter)
	if s.listErr != nil {
		return nil, s.listErr
	}

	inside := projectVolume("vol-inside", "inside-volume", "project-a")
	outside := projectVolume("vol-outside", "outside-volume", "project-b")

	projectA := strings.Contains(filter, `this.metadata.project == "project-a"`)
	projectB := strings.Contains(filter, `this.metadata.project == "project-b"`)
	insideRef := strings.Contains(filter, `"vol-inside"`) ||
		strings.Contains(filter, `"inside-volume"`)
	outsideRef := strings.Contains(filter, `"vol-outside"`) ||
		strings.Contains(filter, `"outside-volume"`)

	var items []*publicv1.Volume
	switch {
	case s.ambiguous && projectA && insideRef:
		items = []*publicv1.Volume{inside, projectVolume("vol-older", "inside-volume", "project-a")}
	case projectA && outsideRef, projectB && insideRef:
		items = nil
	case projectA && insideRef, projectA:
		items = []*publicv1.Volume{inside}
	case projectB && outsideRef, projectB:
		items = []*publicv1.Volume{outside}
	case insideRef:
		items = []*publicv1.Volume{inside}
	case outsideRef:
		items = []*publicv1.Volume{outside}
	default:
		items = []*publicv1.Volume{inside, outside}
	}

	return publicv1.VolumesListResponse_builder{
		Items: items,
		Size:  int32(len(items)),
		Total: int32(len(items)),
	}.Build(), nil
}

func (s *projectVolumesServer) Create(_ context.Context, req *publicv1.VolumesCreateRequest) (*publicv1.VolumesCreateResponse, error) {
	object := req.GetObject()
	s.created = append(s.created, object)
	return publicv1.VolumesCreateResponse_builder{Object: object}.Build(), nil
}

func (s *projectVolumesServer) Delete(_ context.Context, req *publicv1.VolumesDeleteRequest) (*publicv1.VolumesDeleteResponse, error) {
	s.deletedIDs = append(s.deletedIDs, req.GetId())
	return publicv1.VolumesDeleteResponse_builder{}.Build(), nil
}

func projectVolume(id, name, project string) *publicv1.Volume {
	return publicv1.Volume_builder{
		Id: id,
		Metadata: publicv1.Metadata_builder{
			Name:    name,
			Project: project,
		}.Build(),
	}.Build()
}

type projectHarness struct {
	server  *projectVolumesServer
	execute func(args ...string) (string, error)
}

func newProjectHarness(project string) *projectHarness {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = listener.Close() })

	server := &projectVolumesServer{}
	grpcServer := grpc.NewServer()
	publicv1.RegisterVolumesServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	DeferCleanup(grpcServer.Stop)

	configDir, err := os.MkdirTemp("", "osac-project-config-")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = os.RemoveAll(configDir) })

	cacheDir, err := os.MkdirTemp("", "osac-project-cache-")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = os.RemoveAll(cacheDir) })

	settings := map[string]any{
		"address":   listener.Addr().String(),
		"plaintext": true,
	}
	if project != "" {
		settings["project"] = project
	}
	data, err := json.Marshal(settings)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(filepath.Join(configDir, "config.json"), data, 0600)).To(Succeed())

	execute := func(args ...string) (string, error) {
		cmd, err := cliv1.Root()
		Expect(err).NotTo(HaveOccurred())
		cmd.SetArgs(append([]string{"--config", configDir, "--cache", cacheDir}, args...))

		originalStdout := os.Stdout
		reader, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		os.Stdout = writer

		execErr := cmd.Execute()
		closeErr := writer.Close()
		os.Stdout = originalStdout
		output, readErr := io.ReadAll(reader)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(closeErr).NotTo(HaveOccurred())
		return string(output), execErr
	}

	return &projectHarness{server: server, execute: execute}
}

func writeVolumeManifest(name string) string {
	filename := filepath.Join(GinkgoT().TempDir(), "volume.yaml")
	data := fmt.Appendf(nil, `
'@type': type.googleapis.com/osac.public.v1.Volume
metadata:
  name: %s
spec:
  storage_tier: gold
  size_gib: 10
  access_mode: VOLUME_ACCESS_MODE_READ_WRITE_ONCE
`, name)
	Expect(os.WriteFile(filename, data, 0600)).To(Succeed())
	return filename
}

var _ = Describe("volume project context", func() {
	It("lists only volumes in the saved project", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volumes")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a"`))
		Expect(output).To(ContainSubstring("vol-inside"))
		Expect(output).NotTo(ContainSubstring("vol-outside"))
	})

	It("uses an explicit project after the list subcommand", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volumes", "--project", "project-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-b"`))
		Expect(output).To(ContainSubstring("vol-outside"))
		Expect(output).NotTo(ContainSubstring("vol-inside"))
	})

	It("uses an explicit project before the list subcommand", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("--project", "project-b", "get", "volumes")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-b"`))
		Expect(output).To(ContainSubstring("vol-outside"))
		Expect(output).NotTo(ContainSubstring("vol-inside"))
	})

	It("does not add a project filter when no project is selected for list", func() {
		h := newProjectHarness("")
		output, err := h.execute("get", "volumes")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(""))
		Expect(output).To(ContainSubstring("vol-inside"))
		Expect(output).To(ContainSubstring("vol-outside"))
	})

	It("gets an in-project volume by name", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volume", "inside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["inside-volume"] || this.metadata.name in ["inside-volume"])`))
		Expect(output).To(ContainSubstring("vol-inside"))
		Expect(output).NotTo(ContainSubstring("vol-outside"))
	})

	It("does not get an out-of-project volume by name", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volume", "outside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("no objects matching"))
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"])`))
	})

	It("gets an in-project volume by ID", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volume", "vol-inside")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["vol-inside"] || this.metadata.name in ["vol-inside"])`))
		Expect(output).To(ContainSubstring("vol-inside"))
		Expect(output).NotTo(ContainSubstring("vol-outside"))
	})

	It("does not get an out-of-project volume by ID", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volume", "vol-outside")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("no objects matching"))
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["vol-outside"] || this.metadata.name in ["vol-outside"])`))
	})

	It("uses an explicit project for get", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("get", "volume", "outside-volume", "--project", "project-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-b" && (this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"])`))
		Expect(output).To(ContainSubstring("vol-outside"))
	})

	It("keeps get unscoped when no project is selected", func() {
		h := newProjectHarness("")
		output, err := h.execute("get", "volume", "outside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"]`))
		Expect(output).To(ContainSubstring("vol-outside"))
	})

	It("creates a volume in the saved project", func() {
		h := newProjectHarness("project-a")
		_, err := h.execute("create", "-f", writeVolumeManifest("new-volume"))
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.created).To(HaveLen(1))
		Expect(h.server.created[0].GetMetadata().GetProject()).To(Equal("project-a"))
		Expect(h.server.created[0].GetSpec().GetAccessMode()).To(Equal(publicv1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE))
	})

	It("creates a volume in an explicitly selected project", func() {
		h := newProjectHarness("project-a")
		_, err := h.execute("create", "-f", writeVolumeManifest("new-volume"), "--project", "project-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.created).To(HaveLen(1))
		Expect(h.server.created[0].GetMetadata().GetProject()).To(Equal("project-b"))
	})

	It("does not set a project on create when none is selected", func() {
		h := newProjectHarness("")
		_, err := h.execute("create", "-f", writeVolumeManifest("new-volume"))
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.created).To(HaveLen(1))
		Expect(h.server.created[0].GetMetadata().GetProject()).To(BeEmpty())
	})

	It("deletes an in-project volume by name", func() {
		h := newProjectHarness("project-a")
		_, err := h.execute("delete", "volume", "inside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["inside-volume"] || this.metadata.name in ["inside-volume"])`))
		Expect(h.server.deletedIDs).To(ConsistOf("vol-inside"))
	})

	It("does not delete an out-of-project volume by name", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("delete", "volume", "outside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("No objects of type 'volume' were found matching identifier or name 'outside-volume'."))
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"])`))
		Expect(h.server.deletedIDs).To(BeEmpty())
	})

	It("deletes an in-project volume by ID", func() {
		h := newProjectHarness("project-a")
		_, err := h.execute("delete", "volume", "vol-inside")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["vol-inside"] || this.metadata.name in ["vol-inside"])`))
		Expect(h.server.deletedIDs).To(ConsistOf("vol-inside"))
	})

	It("does not delete an out-of-project volume by ID", func() {
		h := newProjectHarness("project-a")
		output, err := h.execute("delete", "volume", "vol-outside")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("No objects of type 'volume' were found matching identifier or name 'vol-outside'."))
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-a" && (this.id in ["vol-outside"] || this.metadata.name in ["vol-outside"])`))
		Expect(h.server.deletedIDs).To(BeEmpty())
	})

	It("uses an explicit project for delete", func() {
		h := newProjectHarness("project-a")
		_, err := h.execute("delete", "volume", "outside-volume", "--project", "project-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.metadata.project == "project-b" && (this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"])`))
		Expect(h.server.deletedIDs).To(ConsistOf("vol-outside"))
	})

	It("keeps delete unscoped when no project is selected", func() {
		h := newProjectHarness("")
		_, err := h.execute("delete", "volume", "outside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(h.server.listFilters).To(ConsistOf(`this.id in ["outside-volume"] || this.metadata.name in ["outside-volume"]`))
		Expect(h.server.deletedIDs).To(ConsistOf("vol-outside"))
	})

	It("does not delete an ambiguous in-project match", func() {
		h := newProjectHarness("project-a")
		h.server.ambiguous = true
		output, err := h.execute("delete", "volume", "inside-volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Name or identifier 'inside-volume' is ambiguous."))
		Expect(h.server.deletedIDs).To(BeEmpty())
	})

	It("does not delete when volume lookup fails", func() {
		h := newProjectHarness("project-a")
		h.server.listErr = errors.New("lookup failed")
		_, err := h.execute("delete", "volume", "inside-volume")
		Expect(err).To(MatchError(ContainSubstring("lookup failed")))
		Expect(h.server.deletedIDs).To(BeEmpty())
	})
})
