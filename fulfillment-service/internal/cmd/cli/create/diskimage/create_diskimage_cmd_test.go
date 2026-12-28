/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package diskimage

import (
	"bytes"
	"context"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fieldutil"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type diskImagesCreateServer struct {
	publicv1.UnimplementedDiskImagesServer
	createRequests chan *publicv1.DiskImagesCreateRequest
}

func (s *diskImagesCreateServer) Create(
	_ context.Context, request *publicv1.DiskImagesCreateRequest,
) (*publicv1.DiskImagesCreateResponse, error) {
	s.createRequests <- request
	return publicv1.DiskImagesCreateResponse_builder{
		Object: request.GetObject(),
	}.Build(), nil
}

var _ = Describe("Create diskimage flag registration", func() {
	It("should create command without error", func() {
		cmd := Cmd()
		Expect(cmd).NotTo(BeNil())
		Expect(cmd.Use).To(Equal("diskimage"))
	})

	It("should register --name flag", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("name")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("Name"))
	})

	It("should register --source-type flag with registry default", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("source-type")
		Expect(flag).NotTo(BeNil())
		Expect(flag.DefValue).To(Equal("registry"))
	})

	It("should register --source-ref flag", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("source-ref")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("Reference"))
	})

	It("should register --guest-os-family flag with linux default", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("guest-os-family")
		Expect(flag).NotTo(BeNil())
		Expect(flag.DefValue).To(Equal("linux"))
	})

	It("should register --architecture flag", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("architecture")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("architecture"))
	})

	It("should register --uefi-secure-boot-compatible flag as optional bool", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("uefi-secure-boot-compatible")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Value.Type()).To(Equal("bool"))
		Expect(flag.DefValue).To(Equal("false"))
		Expect(flag.NoOptDefVal).To(Equal("true"))
		Expect(flag.Usage).To(ContainSubstring("UEFI Secure Boot"))
		Expect(flag.Usage).To(ContainSubstring("omitted"))
		Expect(flag.Usage).To(ContainSubstring("incompatible"))
	})
})

var _ = Describe("Create diskimage request", func() {
	var cliContext context.Context
	var createRequests chan *publicv1.DiskImagesCreateRequest

	BeforeEach(func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		createRequests = make(chan *publicv1.DiskImagesCreateRequest, 1)
		publicv1.RegisterDiskImagesServer(server.Registrar(), &diskImagesCreateServer{
			createRequests: createRequests,
		})
		server.Start()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
		Expect(err).NotTo(HaveOccurred())
		settings.SetAddress(server.Address())
		settings.SetPlaintext(true)

		var stdout, stderr bytes.Buffer
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(&stdout).SetStderr(&stderr).Build()
		Expect(err).NotTo(HaveOccurred())
		cliContext = logging.LoggerIntoContext(context.Background(), logger)
		cliContext = config.SettingsIntoContext(cliContext, settings)
		cliContext = terminal.ConsoleIntoContext(cliContext, console)
	})

	runCreate := func(sourceRef string, extraArgs ...string) error {
		GinkgoHelper()
		cmd := Cmd()
		cmd.SetContext(cliContext)
		cmd.SetArgs(append([]string{
			"--name", "example",
			"--source-ref", sourceRef,
			"--architecture", "amd64",
		}, extraArgs...))
		return cmd.Execute()
	}

	createSpec := func(sourceRef string, extraArgs ...string) *publicv1.DiskImageSpec {
		GinkgoHelper()
		Expect(runCreate(sourceRef, extraArgs...)).To(Succeed())
		var request *publicv1.DiskImagesCreateRequest
		Eventually(createRequests).Should(Receive(&request))
		return request.GetObject().GetSpec()
	}

	DescribeTable("sends the secure boot declaration only when the flag is given",
		func(extraArgs []string, wantSet bool, wantValue bool) {
			spec := createSpec("quay.io/test:v1", extraArgs...)
			if wantSet {
				Expect(spec.HasUefiSecureBootCompatible()).To(BeTrue())
				Expect(spec.GetUefiSecureBootCompatible()).To(Equal(wantValue))
			} else {
				Expect(spec.HasUefiSecureBootCompatible()).To(BeFalse())
			}
		},
		Entry("omits the declaration when the flag is not given", nil, false, false),
		Entry("declares compatibility with --uefi-secure-boot-compatible",
			[]string{"--uefi-secure-boot-compatible"}, true, true),
		Entry("declares incompatibility with --uefi-secure-boot-compatible=false",
			[]string{"--uefi-secure-boot-compatible=false"}, true, false),
	)

	It("registers an optional first-boot declaration", func() {
		Expect(createSpec("quay.io/test:v1").HasFirstBoot()).To(BeFalse())
		cloud := createSpec("quay.io/test:v1", "--first-boot-format", "cloud-config").GetFirstBoot()
		Expect(cloud.GetFormat()).To(Equal(publicv1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG))
		Expect(cloud.HasVersion()).To(BeFalse())
		ignition := createSpec("quay.io/test:v1", "--first-boot-format", "ignition", "--first-boot-version", "3.5.0").GetFirstBoot()
		Expect(ignition.GetFormat()).To(Equal(publicv1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION))
		Expect(ignition.GetVersion()).To(Equal("3.5.0"))
	})

	DescribeTable("rejects incompatible first-boot options before sending a request", func(args []string) {
		Expect(runCreate("quay.io/test:v1", args...)).To(HaveOccurred())
		Expect(createRequests).To(BeEmpty())
	},
		Entry("unknown format", []string{"--first-boot-format", "yaml"}),
		Entry("missing version", []string{"--first-boot-format", "ignition"}),
		Entry("extra version", []string{"--first-boot-format", "cloud-config", "--first-boot-version", "3.5.0"}),
	)

	It("rejects a first-boot version without a format", func() {
		Expect(runCreate("quay.io/test:v1", "--first-boot-version", "3.5.0")).To(MatchError(ContainSubstring("first-boot-format")))
		Expect(createRequests).To(BeEmpty())
	})

	It("sends the selected HTTP URL source and digest", func() {
		const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		const sourceRef = "https://images.example.com/fedora.qcow2"
		spec := createSpec(sourceRef, "--source-type", "http-url", "--sha256-digest", digest)
		Expect(spec.GetSourceType()).To(Equal(publicv1.SourceType_SOURCE_TYPE_HTTP_URL))
		Expect(spec.GetSourceRef()).To(Equal(sourceRef))
		Expect(spec.GetSha256Digest()).To(Equal(digest))
	})

	It("omits the digest for a default registry image", func() {
		spec := createSpec("quay.io/test:v1")
		Expect(spec.GetSourceType()).To(Equal(publicv1.SourceType_SOURCE_TYPE_REGISTRY))
		Expect(spec.HasSha256Digest()).To(BeFalse())
	})

	DescribeTable("rejects missing or blank digests before sending a request",
		func(extraArgs []string, message string) {
			err := runCreate("https://images.example.com/fedora.qcow2", extraArgs...)
			Expect(err).To(MatchError(message))
			Expect(createRequests).To(BeEmpty())
		},
		Entry("HTTP digest omitted", []string{"--source-type", "http-url"},
			"--sha256-digest is required for http-url images"),
		Entry("HTTP digest empty", []string{"--source-type", "http-url", "--sha256-digest="},
			"--sha256-digest must not be empty"),
		Entry("HTTP digest whitespace", []string{"--source-type", "http-url", "--sha256-digest= \t"},
			"--sha256-digest must not be empty"),
		Entry("registry digest empty", []string{"--sha256-digest="},
			"--sha256-digest must not be empty"),
		Entry("registry digest whitespace", []string{"--sha256-digest= \t"},
			"--sha256-digest must not be empty"),
	)
})

var _ = Describe("Enum parsing", func() {
	Describe("parseEnum for source type", func() {
		It("parses valid source type", func() {
			result, err := fieldutil.ParseEnum("registry", sourceTypeMap, "source-type")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.SourceType_SOURCE_TYPE_REGISTRY))
		})

		It("parses case-insensitively", func() {
			result, err := fieldutil.ParseEnum("Registry", sourceTypeMap, "source-type")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.SourceType_SOURCE_TYPE_REGISTRY))
		})

		It("rejects invalid source type", func() {
			_, err := fieldutil.ParseEnum("s3", sourceTypeMap, "source-type")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid source-type"))
			Expect(err.Error()).To(ContainSubstring("registry"))
		})
	})

	Describe("parseEnum for guest OS family", func() {
		It("parses linux", func() {
			result, err := fieldutil.ParseEnum("linux", guestOsFamilyMap, "guest-os-family")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.GuestOSFamily_GUEST_OS_FAMILY_LINUX))
		})

		It("parses windows", func() {
			result, err := fieldutil.ParseEnum("windows", guestOsFamilyMap, "guest-os-family")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS))
		})

		It("rejects invalid family", func() {
			_, err := fieldutil.ParseEnum("macos", guestOsFamilyMap, "guest-os-family")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid guest-os-family"))
			Expect(err.Error()).To(ContainSubstring("linux"))
			Expect(err.Error()).To(ContainSubstring("windows"))
		})
	})

	Describe("parseEnum for architecture", func() {
		It("parses amd64", func() {
			result, err := fieldutil.ParseEnum("amd64", architectureMap, "architecture")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.Architecture_ARCHITECTURE_AMD64))
		})

		It("parses arm64", func() {
			result, err := fieldutil.ParseEnum("arm64", architectureMap, "architecture")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.Architecture_ARCHITECTURE_ARM64))
		})

		It("parses s390x", func() {
			result, err := fieldutil.ParseEnum("s390x", architectureMap, "architecture")
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(publicv1.Architecture_ARCHITECTURE_S390X))
		})

		It("rejects invalid architecture", func() {
			_, err := fieldutil.ParseEnum("ppc64le", architectureMap, "architecture")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid architecture"))
		})
	})
})

type tenantScopedDiskImagesServer struct {
	publicv1.UnimplementedDiskImagesServer
	request *publicv1.DiskImagesCreateRequest
}

func (s *tenantScopedDiskImagesServer) Create(
	_ context.Context, request *publicv1.DiskImagesCreateRequest,
) (*publicv1.DiskImagesCreateResponse, error) {
	s.request = request
	return publicv1.DiskImagesCreateResponse_builder{
		Object: request.GetObject(),
	}.Build(), nil
}

var _ = Describe("Create diskimage metadata", func() {
	It("uses the effective tenant and project", func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		images := &tenantScopedDiskImagesServer{}
		publicv1.RegisterDiskImagesServer(server.Registrar(), images)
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
			"--name", "tenant-image",
			"--source-ref", "quay.io/example/image:latest",
			"--architecture", "amd64",
		})
		Expect(cmd.Execute()).To(Succeed())

		Expect(images.request).NotTo(BeNil())
		Expect(images.request.GetObject().GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(images.request.GetObject().GetMetadata().GetProject()).To(Equal("project-a"))
		Expect(images.request.GetObject().GetMetadata().GetName()).To(Equal("tenant-image"))
	})
})
