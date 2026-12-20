/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalinstance

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type catalogItemsServer struct {
	publicv1.UnimplementedBareMetalInstanceCatalogItemsServer
}

func (catalogItemsServer) List(context.Context, *publicv1.BareMetalInstanceCatalogItemsListRequest) (*publicv1.BareMetalInstanceCatalogItemsListResponse, error) {
	return &publicv1.BareMetalInstanceCatalogItemsListResponse{
		Items: []*publicv1.BareMetalInstanceCatalogItem{{Id: "catalog-123"}},
	}, nil
}

type bareMetalInstancesServer struct {
	publicv1.UnimplementedBareMetalInstancesServer
	warnings  []string
	createErr error
}

func (s bareMetalInstancesServer) Create(context.Context, *publicv1.BareMetalInstancesCreateRequest) (*publicv1.BareMetalInstancesCreateResponse, error) {
	if s.createErr != nil {
		return nil, s.createErr
	}
	return &publicv1.BareMetalInstancesCreateResponse{
		Object:   &publicv1.BareMetalInstance{Id: "bmi-123"},
		Warnings: s.warnings,
	}, nil
}

var _ = Describe("Create baremetalinstance response output", func() {
	DescribeTable("renders successful creation and server warnings",
		func(warnings []string, createErr error, wantStderr string) {
			server := testing.NewServer()
			DeferCleanup(server.Stop)
			publicv1.RegisterBareMetalInstanceCatalogItemsServer(server.Registrar(), catalogItemsServer{})
			publicv1.RegisterBareMetalInstancesServer(server.Registrar(), bareMetalInstancesServer{
				warnings: warnings, createErr: createErr,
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
			ctx := logging.LoggerIntoContext(context.Background(), logger)
			ctx = config.SettingsIntoContext(ctx, settings)
			ctx = terminal.ConsoleIntoContext(ctx, console)

			cmd := Cmd()
			cmd.SetContext(ctx)
			cmd.SetArgs([]string{"--catalog-item", "catalog-123", "--name", "example"})
			err = cmd.Execute()

			if createErr != nil {
				Expect(err).To(MatchError(ContainSubstring(createErr.Error())))
				Expect(stdout.String()).To(BeEmpty())
				Expect(stderr.String()).NotTo(ContainSubstring("Warning:"))
			} else {
				Expect(err).NotTo(HaveOccurred())
				Expect(stdout.String()).To(Equal("Created bare metal instance 'bmi-123'.\n"))
				Expect(stderr.String()).To(Equal(wantStderr))
			}
		},
		Entry("without warnings", nil, nil, ""),
		Entry("with one warning", []string{"image is deprecated"}, nil, "Warning: image is deprecated\n"),
		Entry("with multiple warnings in server order", []string{"first", "second"}, nil, "Warning: first\nWarning: second\n"),
		Entry("when create fails", nil, errors.New("create failed"), ""),
	)
})

var _ = Describe("parseBareMetalNetworkAttachmentFlag", func() {
	DescribeTable("when input is valid it should parse",
		func(input, wantSubnet string, wantIface *string, wantPrimary *bool, wantSGs []string) {
			got, err := parseBareMetalNetworkAttachmentFlag(input)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetSubnet().GetId()).To(Equal(wantSubnet))
			if wantIface != nil {
				Expect(got.HasInterface()).To(BeTrue())
				Expect(got.GetInterface()).To(Equal(*wantIface))
			} else {
				Expect(got.HasInterface()).To(BeFalse())
			}
			if wantPrimary != nil {
				Expect(got.HasPrimary()).To(BeTrue())
				Expect(got.GetPrimary()).To(Equal(*wantPrimary))
			} else {
				Expect(got.HasPrimary()).To(BeFalse())
			}
			var gotSGs []string
			for _, sg := range got.GetSecurityGroups() {
				gotSGs = append(gotSGs, sg.GetId())
			}
			if wantSGs == nil {
				Expect(gotSGs).To(BeNil())
			} else {
				Expect(gotSGs).To(Equal(wantSGs))
			}
		},
		Entry("bare subnet id",
			"  sub-1  ", "sub-1", nil, nil, nil),
		Entry("subnet=key form",
			"subnet=sub-2", "sub-2", nil, nil, nil),
		Entry("subnet with security_groups alias",
			"subnet=a,security_groups=g1,g2", "a", nil, nil, []string{"g1", "g2"}),
		Entry("subnet with security-groups",
			"subnet=b,security-groups=x", "b", nil, nil, []string{"x"}),
		Entry("subnet with interface",
			"subnet=s1,interface=data-0", "s1", new("data-0"), nil, nil),
		Entry("subnet with interface and primary",
			"subnet=s1,interface=data-0,primary", "s1", new("data-0"), new(true), nil),
		Entry("all fields",
			"subnet=s1,interface=eth0,primary,security-groups=sg1,sg2", "s1", new("eth0"), new(true), []string{"sg1", "sg2"}),
		Entry("order-independent keys",
			"interface=data-1,subnet=s2,primary", "s2", new("data-1"), new(true), nil),
		Entry("bare subnet with security-groups",
			"sub-x,security-groups=g1,g2", "sub-x", nil, nil, []string{"g1", "g2"}),
	)

	DescribeTable("when input is invalid it should error",
		func(input string) {
			_, err := parseBareMetalNetworkAttachmentFlag(input)
			Expect(err).To(HaveOccurred())
		},
		Entry("empty string", "   "),
		Entry("unknown key", "subnet=a,foo=bar"),
		Entry("missing subnet in key=value form", "interface=eth0"),
		Entry("empty value after equals", "subnet="),
		Entry("duplicate subnet", "subnet=a,subnet=b"),
		Entry("duplicate interface", "subnet=a,interface=x,interface=y"),
		Entry("non-keyword bare fragment", "subnet=a,notakeyword"),
	)
})

var _ = Describe("applyNetworkingFlags", func() {
	It("should populate attachments when a single network-attachment flag is set", func() {
		c := &runnerContext{}
		c.args.networkAttachments = []string{
			"subnet=n1,interface=data-0,primary",
		}
		spec := publicv1.BareMetalInstanceSpec_builder{}
		err := c.applyNetworkingFlags(&spec)
		Expect(err).NotTo(HaveOccurred())

		iface0 := "data-0"
		isPrimary := true
		want := publicv1.BareMetalInstanceSpec_builder{
			NetworkAttachments: []*publicv1.BareMetalNetworkAttachment{
				publicv1.BareMetalNetworkAttachment_builder{
					Subnet:    &publicv1.SubnetLocalReference{Id: "n1"},
					Interface: &iface0,
					Primary:   &isPrimary,
				}.Build(),
			},
		}.Build()
		Expect(proto.Equal(spec.Build(), want)).To(BeTrue(), "spec should equal expected spec")
	})

	It("should reject multiple network-attachment flags", func() {
		c := &runnerContext{}
		c.args.networkAttachments = []string{
			"subnet=n1,interface=data-0,primary",
			"subnet=n2,interface=data-1,security-groups=g1",
		}
		spec := publicv1.BareMetalInstanceSpec_builder{}
		err := c.applyNetworkingFlags(&spec)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("at most one --network-attachment"))
	})

	It("should leave attachments nil when no network flags are set", func() {
		c := &runnerContext{}
		spec := publicv1.BareMetalInstanceSpec_builder{}
		err := c.applyNetworkingFlags(&spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.Build().GetNetworkAttachments()).To(BeEmpty())
	})

	It("should return error when network-attachment value is invalid", func() {
		c := &runnerContext{}
		c.args.networkAttachments = []string{"subnet=a,foo=bar"}
		spec := publicv1.BareMetalInstanceSpec_builder{}
		err := c.applyNetworkingFlags(&spec)
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Create baremetalinstance flag registration", func() {
	It("should register --secure-boot flag", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("secure-boot")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("required"))
		Expect(flag.Usage).To(ContainSubstring("preferred"))
		Expect(flag.Usage).To(ContainSubstring("disabled"))
	})

	It("should register --disk-image flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)

		flag := cmd.Flags().Lookup("disk-image")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("DiskImage"))
		Expect(cmd.ParseFlags([]string{"--disk-image", "rhel-9"})).To(Succeed())
	})

	It("should register --instance-type flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)

		flag := cmd.Flags().Lookup("instance-type")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("InstanceType"))
		Expect(cmd.ParseFlags([]string{"--instance-type", "standard-bm"})).To(Succeed())
	})

	It("should not register legacy image flags", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("image")).To(BeNil())
		Expect(cmd.Flags().Lookup("image-source-type")).To(BeNil())
	})

	It("should register --network-attachment flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("network-attachment")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("network attachment"))
	})

	It("should register --user-data-secret flag", func() {
		cmd := Cmd()
		flag := cmd.Flags().Lookup("user-data-secret")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("Secret resource"))
	})

	It("should reject user data and a user data secret together", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"--catalog-item", "cat-001", "--user-data", "data", "--user-data-secret", "cloud-init"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("user-data"))
		Expect(err.Error()).To(ContainSubstring("user-data-secret"))
	})
})

var _ = Describe("Secure Boot intention parsing", func() {
	It("should reject an invalid Secure Boot intention", func() {
		c := &runnerContext{}
		c.args.secureBoot = "sometimes"

		_, err := c.buildSpec("catalog-123", "tenant-123", false)

		Expect(err).To(MatchError(And(ContainSubstring("invalid secure-boot"), ContainSubstring("disabled"), ContainSubstring("preferred"), ContainSubstring("required"))))
	})
})

var _ = Describe("applyUserDataFlags", func() {
	It("should set a secret reference", func() {
		c := &runnerContext{}
		c.args.userDataSecret = "cloud-init"
		spec := publicv1.BareMetalInstanceSpec_builder{}

		c.applyUserDataFlags(&spec)

		Expect(spec.Build().GetUserDataSource().GetSecret().GetName()).To(Equal("cloud-init"))
	})
})

var _ = Describe("buildSpec", func() {
	It("sets --ssh-key as a registered Secret reference", func() {
		c := &runnerContext{}
		c.args.sshKey = "tenant-login"

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetCatalogItem().GetTenant()).To(Equal("tenant-a"))
		Expect(spec.GetSshKey().GetName()).To(Equal("tenant-login"))
	})

	It("parses a qualified --ssh-key with a project", func() {
		c := &runnerContext{}
		c.args.sshKey = "name=tenant-login,project=apps"

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetSshKey().GetName()).To(Equal("tenant-login"))
		Expect(spec.GetSshKey().GetProject()).To(Equal("apps"))
	})

	It("rejects a malformed --ssh-key before API access", func() {
		c := &runnerContext{}
		c.args.sshKey = "tenant-login,apps"

		_, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).To(MatchError(
			`invalid --ssh-key value "tenant-login,apps": expected a bare name or name=<name>[,project=<project>]`))
	})

	It("should set disk_image from the disk-image flag", func() {
		c := &runnerContext{}
		c.args.diskImage = "rhel-9"

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetDiskImage().GetName()).To(Equal("rhel-9"))
	})

	It("should leave disk_image unset when the disk-image flag is empty", func() {
		c := &runnerContext{}

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.HasDiskImage()).To(BeFalse())
	})

	It("should apply an instance type reference through the set flag", func() {
		c := &runnerContext{}
		c.args.setFields = []string{"instance_type.name=bare-metal.large", "instance_type.tenant=shared"}

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetInstanceType().GetName()).To(Equal("bare-metal.large"))
		Expect(spec.GetInstanceType().GetTenant()).To(Equal("shared"))
	})

	It("should set instance_type from the instance-type flag", func() {
		c := &runnerContext{}
		c.args.instanceType = "standard-bm"

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetInstanceType().GetName()).To(Equal("standard-bm"))
		Expect(spec.GetInstanceType().GetTenant()).To(Equal("shared"))
		Expect(spec.GetInstanceType().GetTenant()).To(Equal("shared"))
	})

	It("should leave instance_type unset when the instance-type flag is empty", func() {
		c := &runnerContext{}

		spec, err := c.buildSpec("catalog-item-id", "tenant-a", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.HasInstanceType()).To(BeFalse())
	})
})

//go:fix inline
func strPtr(s string) *string {
	return new(s)
}

//go:fix inline
func boolPtr(b bool) *bool {
	return new(b)
}
