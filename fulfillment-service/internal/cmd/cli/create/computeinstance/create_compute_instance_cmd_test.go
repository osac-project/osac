/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package computeinstance

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// lookupID returns the ID that the echo servers give the object that a lookup filter names.
func lookupID(filter string) string {
	return strings.Split(filter, `"`)[1] + "-id"
}

type echoSubnetsServer struct {
	publicv1.UnimplementedSubnetsServer
}

func (s *echoSubnetsServer) List(_ context.Context,
	request *publicv1.SubnetsListRequest) (*publicv1.SubnetsListResponse, error) {
	return publicv1.SubnetsListResponse_builder{
		Items: []*publicv1.Subnet{publicv1.Subnet_builder{Id: lookupID(request.GetFilter())}.Build()}, Size: 1, Total: 1,
	}.Build(), nil
}

type echoSecurityGroupsServer struct {
	publicv1.UnimplementedSecurityGroupsServer
}

func (s *echoSecurityGroupsServer) List(_ context.Context,
	request *publicv1.SecurityGroupsListRequest) (*publicv1.SecurityGroupsListResponse, error) {
	return publicv1.SecurityGroupsListResponse_builder{
		Items: []*publicv1.SecurityGroup{publicv1.SecurityGroup_builder{Id: lookupID(request.GetFilter())}.Build()}, Size: 1, Total: 1,
	}.Build(), nil
}

var _ = Describe("buildSpec", func() {
	It("should populate a registered SSH key reference from the flag", func() {
		c := &runnerContext{}
		c.args.sshKey = "login-key"

		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetSshKey().GetName()).To(Equal("login-key"))
		Expect(spec.GetSshKey().GetId()).To(BeEmpty())
		Expect(spec.GetSshKey().GetProject()).To(BeEmpty())
		Expect(spec.GetSshKey().GetTenant()).ToNot(Equal("shared"))
	})

	It("should parse name-only SSH key syntax for template creation", func() {
		c := &runnerContext{}
		c.args.sshKey = "name=login-key"

		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetSshKey().GetName()).To(Equal("login-key"))
		Expect(spec.GetSshKey().GetProject()).To(BeEmpty())
	})

	It("should preserve the SSH key project from key/value syntax", func() {
		c := &runnerContext{}
		c.args.sshKey = "name=login-key,project=apps"

		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetSshKey().GetName()).To(Equal("login-key"))
		Expect(spec.GetSshKey().GetProject()).To(Equal("apps"))
		Expect(spec.GetSshKey().GetTenant()).ToNot(Equal("shared"))
	})

	It("should send the resolved instance type ID", func() {
		c := &runnerContext{}
		c.args.instanceType = "instance-type-id"
		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetInstanceType().GetId()).To(Equal("instance-type-id"))
	})

	It("should populate attachments when network-attachment flags are set", func() {
		c := &runnerContext{
			networkAttachments: []*publicv1.ComputeNetworkAttachment{
				publicv1.ComputeNetworkAttachment_builder{
					Subnet:         publicv1.SubnetLocalReference_builder{Id: "n2"}.Build(),
					SecurityGroups: []*publicv1.SecurityGroupLocalReference{publicv1.SecurityGroupLocalReference_builder{Id: "g1"}.Build()},
				}.Build(),
				publicv1.ComputeNetworkAttachment_builder{Subnet: publicv1.SubnetLocalReference_builder{Id: "n1"}.Build()}.Build(),
			},
		}
		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())

		want := publicv1.ComputeInstanceSpec_builder{
			Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tmpl", Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{
				publicv1.ComputeNetworkAttachment_builder{
					Subnet:         publicv1.SubnetLocalReference_builder{Id: "n2"}.Build(),
					SecurityGroups: []*publicv1.SecurityGroupLocalReference{publicv1.SecurityGroupLocalReference_builder{Id: "g1"}.Build()},
				}.Build(),
				publicv1.ComputeNetworkAttachment_builder{Subnet: publicv1.SubnetLocalReference_builder{Id: "n1"}.Build()}.Build(),
			},
		}.Build()
		Expect(proto.Equal(spec, want)).To(BeTrue(), "spec should equal expected spec")
	})

	It("should set disk_image when disk-image flag is provided", func() {
		c := &runnerContext{}
		c.args.diskImage = "my-disk-image"
		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.HasDiskImage()).To(BeTrue())
		Expect(spec.GetDiskImage().GetName()).To(Equal("my-disk-image"))
	})

	It("should leave disk_image unset when disk-image flag is empty", func() {
		c := &runnerContext{}
		c.args.diskImage = ""
		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.HasDiskImage()).To(BeFalse())
	})

	It("should set user_data_source.secret when user-data-secret is provided", func() {
		c := &runnerContext{}
		c.args.userDataSecret = "cloud-init"
		spec, err := c.buildSpec("tmpl", "shared", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.GetUserDataSource().GetSecret().GetName()).To(Equal("cloud-init"))
	})
})

var _ = Describe("buildSpecFromCatalogItem", func() {
	DescribeTable("should preserve bare and name-only SSH key values",
		func(value string) {
			c := &runnerContext{}
			c.args.sshKey = value

			spec, err := c.buildSpecFromCatalogItem("cat-001", "shared")
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.GetSshKey().GetName()).To(Equal("login-key"))
			Expect(spec.GetSshKey().GetProject()).To(BeEmpty())
		},
		Entry("bare name", "login-key"),
		Entry("name key", "name=login-key"),
	)

	It("should preserve the SSH key project from key/value syntax", func() {
		c := &runnerContext{}
		c.args.sshKey = "name=login-key,project=apps"

		spec, err := c.buildSpecFromCatalogItem("cat-001", "shared")
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetSshKey().GetName()).To(Equal("login-key"))
		Expect(spec.GetSshKey().GetProject()).To(Equal("apps"))
		Expect(spec.GetSshKey().GetTenant()).ToNot(Equal("shared"))
	})

	It("should send the resolved instance type ID", func() {
		c := &runnerContext{}
		c.args.instanceType = "instance-type-id"
		spec, err := c.buildSpecFromCatalogItem("cat-001", "shared")
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.GetInstanceType().GetId()).To(Equal("instance-type-id"))
	})

	It("should populate attachments when network-attachment flags are set", func() {
		c := &runnerContext{
			networkAttachments: []*publicv1.ComputeNetworkAttachment{
				publicv1.ComputeNetworkAttachment_builder{
					Subnet:         publicv1.SubnetLocalReference_builder{Id: "n2"}.Build(),
					SecurityGroups: []*publicv1.SecurityGroupLocalReference{publicv1.SecurityGroupLocalReference_builder{Id: "g1"}.Build()},
				}.Build(),
				publicv1.ComputeNetworkAttachment_builder{Subnet: publicv1.SubnetLocalReference_builder{Id: "n1"}.Build()}.Build(),
			},
		}
		spec, err := c.buildSpecFromCatalogItem("cat-001", "shared")
		Expect(err).NotTo(HaveOccurred())

		want := publicv1.ComputeInstanceSpec_builder{
			CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: "cat-001", Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{
				publicv1.ComputeNetworkAttachment_builder{
					Subnet:         publicv1.SubnetLocalReference_builder{Id: "n2"}.Build(),
					SecurityGroups: []*publicv1.SecurityGroupLocalReference{publicv1.SecurityGroupLocalReference_builder{Id: "g1"}.Build()},
				}.Build(),
				publicv1.ComputeNetworkAttachment_builder{Subnet: publicv1.SubnetLocalReference_builder{Id: "n1"}.Build()}.Build(),
			},
		}.Build()
		Expect(proto.Equal(spec, want)).To(BeTrue(), "spec should equal expected spec")
	})

	It("should return spec without attachments when no network flags are set", func() {
		c := &runnerContext{}
		spec, err := c.buildSpecFromCatalogItem("cat-002", "shared")
		Expect(err).NotTo(HaveOccurred())

		want := publicv1.ComputeInstanceSpec_builder{
			CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: "cat-002", Tenant: "shared"}.Build(),
		}.Build()
		Expect(proto.Equal(spec, want)).To(BeTrue(), "spec should equal expected spec")
	})

	It("should reject a ninth network-attachment flag before resolving names", func() {
		c := &runnerContext{}
		c.args.networkAttachments = slices.Repeat([]string{"n1"}, 9)
		err := c.resolveNetworkAttachments(context.Background(), nil)
		Expect(err).To(MatchError("at most 8 --network-attachment flags are supported"))
	})

	It("should resolve eight network-attachment flags in flag order", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		publicv1.RegisterSubnetsServer(server.Registrar(), &echoSubnetsServer{})
		publicv1.RegisterSecurityGroupsServer(server.Registrar(), &echoSecurityGroupsServer{})
		server.Start()
		conn, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)

		c := &runnerContext{}
		var expected []string
		for i := range 8 {
			c.args.networkAttachments = append(c.args.networkAttachments, fmt.Sprintf("subnet=n%d,security-groups=a%d,b%d", i, i, i))
			expected = append(expected, fmt.Sprintf("n%d-id a%d-id b%d-id", i, i, i))
		}
		Expect(c.resolveNetworkAttachments(context.Background(), conn)).To(Succeed())
		var resolved []string
		for _, attachment := range c.networkAttachments {
			ids := []string{attachment.GetSubnet().GetId()}
			for _, group := range attachment.GetSecurityGroups() {
				ids = append(ids, group.GetId())
			}
			resolved = append(resolved, strings.Join(ids, " "))
		}
		Expect(resolved).To(Equal(expected))
	})

	It("should reject an invalid network-attachment value before resolving names", func() {
		c := &runnerContext{}
		c.args.networkAttachments = []string{"subnet=a", "subnet=b,foo=bar"}
		err := c.resolveNetworkAttachments(context.Background(), nil)
		Expect(err).To(HaveOccurred())
	})

	It("should set disk_image when disk-image flag is provided", func() {
		c := &runnerContext{}
		c.args.diskImage = "my-disk-image"
		spec, err := c.buildSpecFromCatalogItem("cat-004", "shared")
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.HasDiskImage()).To(BeTrue())
		Expect(spec.GetDiskImage().GetName()).To(Equal("my-disk-image"))
	})

	It("should leave disk_image unset when disk-image flag is empty", func() {
		c := &runnerContext{}
		c.args.diskImage = ""
		spec, err := c.buildSpecFromCatalogItem("cat-005", "shared")
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.HasDiskImage()).To(BeFalse())
	})

	It("should set user_data_source.secret when user-data-secret is provided", func() {
		c := &runnerContext{}
		c.args.userDataSecret = "cloud-init"
		spec, err := c.buildSpecFromCatalogItem("cat-006", "shared")
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.GetUserDataSource().GetSecret().GetName()).To(Equal("cloud-init"))
	})
})

var _ = Describe("Create computeinstance flag registration", func() {
	It("should register --catalog-item flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("catalog-item")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Usage).To(ContainSubstring("Catalog item"))
	})

	It("should still register --template flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("template")
		Expect(flag).NotTo(BeNil())
	})

	It("should register --catalog-item without a short flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("catalog-item")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Shorthand).To(BeEmpty())
	})

	It("should keep -t as shorthand for --template", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("template")
		Expect(flag).NotTo(BeNil())
		Expect(flag.Shorthand).To(Equal("t"))
	})

	It("should register --disk-image flag", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		flag := cmd.Flags().Lookup("disk-image")
		Expect(flag).NotTo(BeNil())
	})

	It("should register --ssh-key and not the removed inline key flag", func() {
		cmd := Cmd()
		Expect(cmd.Flags().Lookup("ssh-key")).NotTo(BeNil())
		Expect(cmd.Flags().Lookup("ssh-public-key")).To(BeNil())
	})
})

var _ = Describe("Create computeinstance flag validation", func() {
	It("should reject user data and a user data secret together", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"--template", "tpl-001", "--user-data", "data", "--user-data-secret", "cloud-init"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("user-data"))
		Expect(err.Error()).To(ContainSubstring("user-data-secret"))
	})

	It("should return error when both --catalog-item and --template are set", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"--catalog-item", "cat-001", "--template", "tpl-001", "--name", "test"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("if any flags in the group"))
		Expect(err.Error()).To(ContainSubstring("catalog-item"))
		Expect(err.Error()).To(ContainSubstring("template"))
	})

	It("should return error when neither --catalog-item nor --template is set", func() {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"--name", "test"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("at least one of the flags"))
		Expect(err.Error()).To(ContainSubstring("catalog-item"))
		Expect(err.Error()).To(ContainSubstring("template"))
	})
})

var _ = Describe("buildBootDisk", func() {
	It("should return nil when neither size nor storage tier is set", func() {
		c := &runnerContext{}
		disk, err := c.buildBootDisk()
		Expect(err).NotTo(HaveOccurred())
		Expect(disk).To(BeNil())
	})

	It("should return disk with only storage tier when size is not set", func() {
		c := &runnerContext{}
		c.args.bootDiskStorageTier = "premium"
		disk, err := c.buildBootDisk()
		Expect(err).NotTo(HaveOccurred())
		Expect(disk).NotTo(BeNil())
		Expect(disk.GetStorageTier().GetName()).To(Equal("premium"))
		Expect(disk.HasSizeGib()).To(BeFalse())
	})

	It("should return disk with both fields when both are set", func() {
		c := &runnerContext{}
		c.args.bootDiskSizeGiB = 100
		c.args.bootDiskStorageTier = "premium"
		disk, err := c.buildBootDisk()
		Expect(err).NotTo(HaveOccurred())
		Expect(disk).NotTo(BeNil())
		Expect(disk.GetSizeGib()).To(Equal(int32(100)))
		Expect(disk.GetStorageTier().GetName()).To(Equal("premium"))
	})

	It("should return disk with only size when storage tier is not set", func() {
		c := &runnerContext{}
		c.args.bootDiskSizeGiB = 50
		disk, err := c.buildBootDisk()
		Expect(err).NotTo(HaveOccurred())
		Expect(disk).NotTo(BeNil())
		Expect(disk.GetSizeGib()).To(Equal(int32(50)))
		Expect(disk.HasStorageTier()).To(BeFalse())
	})
})

var _ = Describe("--additional-disk flag parsing", func() {
	// rawDisks parses the given args on a fresh command and returns the
	// --additional-disk values exactly as Cobra stored them. It reads through
	// pflag's SliceValue interface, which both StringSlice and StringArray
	// implement, so the assertions below can catch the difference in how those
	// two types split (or preserve) the value during Parse().
	rawDisks := func(args ...string) []string {
		cmd := Cmd()
		cmd.SetOut(GinkgoWriter)
		cmd.SetErr(GinkgoWriter)
		Expect(cmd.Flags().Parse(args)).To(Succeed())
		val, ok := cmd.Flags().Lookup("additional-disk").Value.(pflag.SliceValue)
		Expect(ok).To(BeTrue(), "additional-disk flag must expose a slice value")
		return val.GetSlice()
	}

	It("should preserve an explicitly empty value to opt out of catalog defaults", func() {
		raw := rawDisks("--additional-disk", "")
		Expect(raw).To(Equal([]string{""}))

		disks, err := parseAdditionalDisks(raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(disks).NotTo(BeNil())
		Expect(disks.GetItems()).To(BeEmpty())
	})

	It("should keep a single comma-joined key=value spec as one element", func() {
		raw := rawDisks("--additional-disk", "size=50,storage-tier=e2e-x")
		Expect(raw).To(Equal([]string{"size=50,storage-tier=e2e-x"}))

		disks, err := parseAdditionalDisks(raw)
		Expect(err).ToNot(HaveOccurred())
		Expect(disks.GetItems()).To(HaveLen(1))
		Expect(disks.GetItems()[0].GetSizeGib()).To(Equal(int32(50)))
		Expect(disks.GetItems()[0].GetStorageTier().GetName()).To(Equal("e2e-x"))
	})

	It("should parse multiple disks with different storage tiers", func() {
		raw := rawDisks(
			"--additional-disk", "size=50,storage-tier=fast",
			"--additional-disk", "size=100,storage-tier=archive",
		)
		Expect(raw).To(Equal([]string{
			"size=50,storage-tier=fast",
			"size=100,storage-tier=archive",
		}))

		disks, err := parseAdditionalDisks(raw)
		Expect(err).ToNot(HaveOccurred())
		Expect(disks.GetItems()).To(HaveLen(2))
		Expect(disks.GetItems()[0].GetSizeGib()).To(Equal(int32(50)))
		Expect(disks.GetItems()[0].GetStorageTier().GetName()).To(Equal("fast"))
		Expect(disks.GetItems()[1].GetSizeGib()).To(Equal(int32(100)))
		Expect(disks.GetItems()[1].GetStorageTier().GetName()).To(Equal("archive"))
	})

	It("should reject a bare integer additional disk", func() {
		raw := rawDisks(
			"--additional-disk", "size=50,storage-tier=e2e-x",
			"--additional-disk", "100",
		)
		Expect(raw).To(Equal([]string{"size=50,storage-tier=e2e-x", "100"}))

		_, err := parseAdditionalDisks(raw)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("storage-tier=<name>"))
	})

	It("should reject an additional disk without a storage tier", func() {
		_, err := parseAdditionalDisks([]string{"size=100"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("storage-tier=<name>"))
	})

	It("should reject an additional disk with an empty storage tier", func() {
		_, err := parseAdditionalDisks([]string{"size=100,storage-tier="})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("value is empty"))
	})
})

type tenantScopedTemplatesServer struct {
	publicv1.UnimplementedComputeInstanceTemplatesServer
	filters []string
	first   []*publicv1.ComputeInstanceTemplate
	second  []*publicv1.ComputeInstanceTemplate
	calls   int
}

func (s *tenantScopedTemplatesServer) List(
	_ context.Context, request *publicv1.ComputeInstanceTemplatesListRequest,
) (*publicv1.ComputeInstanceTemplatesListResponse, error) {
	s.calls++
	s.filters = append(s.filters, request.GetFilter())
	items := s.first
	if s.calls > 1 {
		items = s.second
	}
	return publicv1.ComputeInstanceTemplatesListResponse_builder{
		Items: items,
		Size:  int32(len(items)),
		Total: int32(len(items)),
	}.Build(), nil
}

var _ = Describe("findTemplate tenant scoping", func() {
	newTemplateRunner := func(address string) (*runnerContext, context.Context, func()) {
		conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(io.Discard).SetStderr(io.Discard).Build()
		Expect(err).NotTo(HaveOccurred())
		Expect(console.AddTemplates(templatesFS, "templates")).To(Succeed())

		ctx := logging.LoggerIntoContext(context.Background(), logger)
		ctx = terminal.ConsoleIntoContext(ctx, console)
		ctx = config.TenantIntoContext(ctx, "tenant-a")

		runner := &runnerContext{console: console}
		runner.args.template = "shared-template"
		runner.templatesClient = publicv1.NewComputeInstanceTemplatesClient(conn)
		return runner, ctx, func() { Expect(conn.Close()).To(Succeed()) }
	}

	It("scopes template lookup to the selected tenant or shared", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		templates := &tenantScopedTemplatesServer{
			first: []*publicv1.ComputeInstanceTemplate{
				publicv1.ComputeInstanceTemplate_builder{Id: "template-id"}.Build(),
			},
		}
		publicv1.RegisterComputeInstanceTemplatesServer(server.Registrar(), templates)
		server.Start()

		runner, ctx, closeConn := newTemplateRunner(server.Address())
		DeferCleanup(closeConn)

		template, err := runner.findTemplate(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(template.GetId()).To(Equal("template-id"))
		Expect(templates.filters).To(ConsistOf(
			`(this.id == "shared-template" || this.metadata.name == "shared-template") && this.metadata.tenant in ["tenant-a", "shared"]`,
		))
	})

	It("scopes fallback template suggestions to the selected tenant or shared", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		templates := &tenantScopedTemplatesServer{
			second: []*publicv1.ComputeInstanceTemplate{
				publicv1.ComputeInstanceTemplate_builder{Id: "suggestion-id"}.Build(),
			},
		}
		publicv1.RegisterComputeInstanceTemplatesServer(server.Registrar(), templates)
		server.Start()

		runner, ctx, closeConn := newTemplateRunner(server.Address())
		DeferCleanup(closeConn)

		_, err := runner.findTemplate(ctx)
		Expect(err).To(HaveOccurred())
		Expect(templates.calls).To(Equal(2))
		Expect(templates.filters).To(ConsistOf(
			`(this.id == "shared-template" || this.metadata.name == "shared-template") && this.metadata.tenant in ["tenant-a", "shared"]`,
			`this.metadata.tenant in ["tenant-a", "shared"]`,
		))
	})
})

type tenantScopedCatalogItemsServer struct {
	publicv1.UnimplementedComputeInstanceCatalogItemsServer
	filter string
	items  []*publicv1.ComputeInstanceCatalogItem
}

func (s *tenantScopedCatalogItemsServer) List(
	_ context.Context, request *publicv1.ComputeInstanceCatalogItemsListRequest,
) (*publicv1.ComputeInstanceCatalogItemsListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.ComputeInstanceCatalogItemsListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type tenantScopedComputeInstancesServer struct {
	publicv1.UnimplementedComputeInstancesServer
	request *publicv1.ComputeInstancesCreateRequest
}

func (s *tenantScopedComputeInstancesServer) Create(
	_ context.Context, request *publicv1.ComputeInstancesCreateRequest,
) (*publicv1.ComputeInstancesCreateResponse, error) {
	s.request = request
	return publicv1.ComputeInstancesCreateResponse_builder{
		Object: request.GetObject(),
	}.Build(), nil
}

var _ = Describe("Create compute instance catalog-item tenant scoping", func() {
	It("scopes the catalog item to the selected tenant or shared", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		catalogItems := &tenantScopedCatalogItemsServer{
			items: []*publicv1.ComputeInstanceCatalogItem{
				publicv1.ComputeInstanceCatalogItem_builder{Id: "catalog-item-id"}.Build(),
			},
		}
		instances := &tenantScopedComputeInstancesServer{}
		publicv1.RegisterComputeInstanceCatalogItemsServer(server.Registrar(), catalogItems)
		publicv1.RegisterComputeInstancesServer(server.Registrar(), instances)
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
			"--name", "tenant-vm",
			"--catalog-item", "tenant-item",
		})
		Expect(cmd.Execute()).To(Succeed())

		Expect(catalogItems.filter).To(Equal(
			`(this.id == "tenant-item" || this.metadata.name == "tenant-item") && this.metadata.tenant in ["tenant-a", "shared"]`,
		))
		Expect(instances.request).NotTo(BeNil())
		Expect(instances.request.GetObject().GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(instances.request.GetObject().GetMetadata().GetProject()).To(Equal("project-a"))
		Expect(instances.request.GetObject().GetSpec().GetCatalogItem().GetId()).To(Equal("catalog-item-id"))
	})
})
