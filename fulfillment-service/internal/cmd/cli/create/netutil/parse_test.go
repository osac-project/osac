/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package netutil

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("ExtractSecurityGroupListSuffix", func() {
	DescribeTable("when input contains security groups it should extract them",
		func(input, wantPrefix string, wantGroups []string) {
			prefix, groups, ok := ExtractSecurityGroupListSuffix(input)
			Expect(ok).To(BeTrue())
			Expect(prefix).To(Equal(wantPrefix))
			Expect(groups).To(Equal(wantGroups))
		},
		Entry("security-groups with hyphen",
			"subnet=b,security-groups=x", "subnet=b", []string{"x"}),
		Entry("security_groups with underscore",
			"subnet=a,security_groups=g1,g2", "subnet=a", []string{"g1", "g2"}),
		Entry("preserves case in prefix and groups",
			"subnet=Sub-1,interface=Eth0,security-groups=SG-A,SG-B",
			"subnet=Sub-1,interface=Eth0", []string{"SG-A", "SG-B"}),
	)

	It("should return the original string unchanged when no security groups are present", func() {
		prefix, groups, ok := ExtractSecurityGroupListSuffix("subnet=s1,interface=data-0")
		Expect(ok).To(BeFalse())
		Expect(prefix).To(Equal("subnet=s1,interface=data-0"))
		Expect(groups).To(BeNil())
	})
})

var _ = Describe("ParseNetworkAttachmentFlag", func() {
	DescribeTable("when input is valid it should parse",
		func(input string, allowInterface bool, want NetworkAttachmentFlag) {
			got, err := ParseNetworkAttachmentFlag(input, allowInterface)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("bare subnet name", "  sub-1  ", false, NetworkAttachmentFlag{Subnet: "sub-1"}),
		Entry("subnet key", "subnet=sub-2", false, NetworkAttachmentFlag{Subnet: "sub-2"}),
		Entry("only security groups selects the default subnet", "security-groups=g1,g2", false,
			NetworkAttachmentFlag{SecurityGroups: []string{"g1", "g2"}}),
		Entry("subnet and security groups", "subnet=a,security_groups=g1", false,
			NetworkAttachmentFlag{Subnet: "a", SecurityGroups: []string{"g1"}}),
		Entry("bare subnet and security groups", "a,security-groups=g1", false,
			NetworkAttachmentFlag{Subnet: "a", SecurityGroups: []string{"g1"}}),
		Entry("interface allowed", "interface=data-0,subnet=s1", true,
			NetworkAttachmentFlag{Subnet: "s1", Interface: "data-0"}),
		Entry("interface only", "interface=data-0", true, NetworkAttachmentFlag{Interface: "data-0"}),
	)

	DescribeTable("when input is invalid it should error",
		func(input string, allowInterface bool) {
			_, err := ParseNetworkAttachmentFlag(input, allowInterface)
			Expect(err).To(HaveOccurred())
		},
		Entry("empty", "   ", false),
		Entry("unknown key", "subnet=a,foo=bar", false),
		Entry("interface not allowed", "subnet=a,interface=x", false),
		Entry("empty value", "subnet=", false),
		Entry("duplicate subnet", "subnet=a,subnet=b", false),
		Entry("duplicate interface", "subnet=a,interface=x,interface=y", true),
		Entry("primary keyword removed", "subnet=a,primary", true),
		Entry("empty security groups", "subnet=a,security-groups=", false),
	)
})

type tenantSubnetsServer struct {
	publicv1.UnimplementedSubnetsServer
	filter string
	items  []*publicv1.Subnet
}

func (s *tenantSubnetsServer) List(
	_ context.Context, request *publicv1.SubnetsListRequest,
) (*publicv1.SubnetsListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.SubnetsListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type tenantSecurityGroupsServer struct {
	publicv1.UnimplementedSecurityGroupsServer
	filter string
	items  []*publicv1.SecurityGroup
}

func (s *tenantSecurityGroupsServer) List(
	_ context.Context, request *publicv1.SecurityGroupsListRequest,
) (*publicv1.SecurityGroupsListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.SecurityGroupsListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

var _ = Describe("ResolveNetworkAttachment", func() {
	It("scopes subnet and security-group lookups to the selected tenant", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		subnets := &tenantSubnetsServer{
			items: []*publicv1.Subnet{publicv1.Subnet_builder{Id: "subnet-id"}.Build()},
		}
		groups := &tenantSecurityGroupsServer{
			items: []*publicv1.SecurityGroup{publicv1.SecurityGroup_builder{Id: "sg-id"}.Build()},
		}
		publicv1.RegisterSubnetsServer(server.Registrar(), subnets)
		publicv1.RegisterSecurityGroupsServer(server.Registrar(), groups)
		server.Start()

		conn, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)

		ctx := config.TenantIntoContext(context.Background(), "tenant-a")
		subnet, securityGroups, err := ResolveNetworkAttachment(ctx, conn, NetworkAttachmentFlag{
			Subnet:         "tenant-subnet",
			SecurityGroups: []string{"tenant-sg"},
		})
		Expect(err).NotTo(HaveOccurred())

		Expect(subnets.filter).To(Equal(
			`(this.id == "tenant-subnet" || this.metadata.name == "tenant-subnet") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(groups.filter).To(Equal(
			`(this.id == "tenant-sg" || this.metadata.name == "tenant-sg") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(subnet.GetId()).To(Equal("subnet-id"))
		Expect(securityGroups).To(HaveLen(1))
		Expect(securityGroups[0].GetId()).To(Equal("sg-id"))
	})
})
