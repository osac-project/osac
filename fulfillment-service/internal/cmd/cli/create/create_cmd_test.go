/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package create

import (
	"context"
	"errors"
	"io"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/baremetalinstancecatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/baremetalinstancetype"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/cluster"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/clustercatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/clusterversion"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/computeinstance"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/computeinstancecatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/externalip"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/externalipattachment"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fabricdomain"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/hub"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/identityprovider"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/natgateway"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/priceestimate"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/role"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/rolebinding"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/secret"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/securitygroup"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/subnet"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/tenant"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/virtualnetwork"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/workloadcluster"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Create command", func() {
	DescribeTable("file decoding preserves user_data_source presence",
		func(input string, sourcePresent bool) {
			runner := &runnerContext{}
			objects, err := runner.decodeObjects(strings.NewReader(input))
			Expect(err).ToNot(HaveOccurred())
			Expect(objects).To(HaveLen(1))
			instance, ok := objects[0].(*publicv1.ComputeInstance)
			Expect(ok).To(BeTrue())
			Expect(instance.GetSpec().HasUserDataSource()).To(Equal(sourcePresent))
			if sourcePresent {
				source := instance.GetSpec().GetUserDataSource()
				Expect(source.HasInline()).To(BeFalse())
				Expect(source.GetSecret()).To(BeNil())
			}
		},
		Entry("YAML explicit opt-out", `
'@type': type.googleapis.com/osac.public.v1.ComputeInstance
spec:
  user_data_source: {}
`, true),
		Entry("YAML omitted source", `
'@type': type.googleapis.com/osac.public.v1.ComputeInstance
spec: {}
`, false),
		Entry("JSON explicit opt-out", `{
  "@type": "type.googleapis.com/osac.public.v1.ComputeInstance",
  "spec": {"user_data_source": {}}
}`, true),
		Entry("JSON omitted source", `{
  "@type": "type.googleapis.com/osac.public.v1.ComputeInstance",
  "spec": {}
}`, false),
	)

	DescribeTable("Subcommand aliases",
		func(cmdFunc func() *cobra.Command, protoMsg proto.Message) {
			cmd := cmdFunc()
			expectedAlias := string(proto.MessageName(protoMsg))
			Expect(cmd.Aliases).To(ContainElement(expectedAlias))
		},
		Entry("baremetalinstancecatalogitem", baremetalinstancecatalogitem.Cmd, (*publicv1.BareMetalInstanceCatalogItem)(nil)),
		Entry("baremetalinstancetype", baremetalinstancetype.Cmd, (*privatev1.BareMetalInstanceType)(nil)),
		Entry("cluster", cluster.Cmd, (*publicv1.Cluster)(nil)),
		Entry("clustercatalogitem", clustercatalogitem.Cmd, (*publicv1.ClusterCatalogItem)(nil)),
		Entry("clusterversion", clusterversion.Cmd, (*privatev1.ClusterVersion)(nil)),
		Entry("computeinstance", computeinstance.Cmd, (*publicv1.ComputeInstance)(nil)),
		Entry("computeinstancecatalogitem", computeinstancecatalogitem.Cmd, (*publicv1.ComputeInstanceCatalogItem)(nil)),
		Entry("externalip", externalip.Cmd, (*publicv1.ExternalIP)(nil)),
		Entry("externalipattachment", externalipattachment.Cmd, (*publicv1.ExternalIPAttachment)(nil)),
		Entry("fabricdomain", fabricdomain.Cmd, (*publicv1.FabricDomain)(nil)),
		Entry("hub", hub.Cmd, (*privatev1.Hub)(nil)),
		Entry("identityprovider", identityprovider.Cmd, (*publicv1.IdentityProvider)(nil)),
		Entry("natgateway", natgateway.Cmd, (*publicv1.NATGateway)(nil)),
		Entry("priceestimate", priceestimate.Cmd, (*publicv1.PriceEstimate)(nil)),
		Entry("role", role.Cmd, (*publicv1.Role)(nil)),
		Entry("rolebinding", rolebinding.Cmd, (*publicv1.RoleBinding)(nil)),
		Entry("virtualnetwork", virtualnetwork.Cmd, (*publicv1.VirtualNetwork)(nil)),
		Entry("workloadcluster", workloadcluster.Cmd, (*privatev1.WorkloadCluster)(nil)),
		Entry("subnet", subnet.Cmd, (*publicv1.Subnet)(nil)),
		Entry("secret", secret.Cmd, (*publicv1.Secret)(nil)),
		Entry("securitygroup", securitygroup.Cmd, (*publicv1.SecurityGroup)(nil)),
		Entry("tenant", tenant.Cmd, (*privatev1.Tenant)(nil)),
	)

	Describe("Subcommands", func() {
		It("should have all expected subcommands", func() {
			cmd := Cmd()
			subcommands := cmd.Commands()

			var subcommandNames []string
			for _, subcmd := range subcommands {
				subcommandNames = append(subcommandNames, subcmd.Name())
			}

			Expect(subcommandNames).To(ContainElements(
				"baremetalinstancecatalogitem",
				"baremetalinstancetype",
				"cluster",
				"clustercatalogitem",
				"clusterversion",
				"computeinstance",
				"computeinstancecatalogitem",
				"externalip",
				"externalipattachment",
				"fabricdomain",
				"hub",
				"identityprovider",
				"natgateway",
				"priceestimate",
				"role",
				"rolebinding",
				"virtualnetwork",
				"subnet",
				"secret",
				"securitygroup",
				"tenant",
				"workloadcluster",
			))
		})
	})

	Describe("Private API annotations", func() {
		It("should annotate private-API subcommands", func() {
			cmd := Cmd()
			privateNames := map[string]bool{
				"baremetalinstancetype": true, "hub": true, "instancetype": true, "clusterversion": true,
				"storagebackend": true, "storagetier": true, "tenant": true, "workloadcluster": true,
			}
			for _, sub := range cmd.Commands() {
				if privateNames[sub.Name()] {
					Expect(sub.Annotations).To(HaveKeyWithValue("api", "private"),
						"subcommand %s should be annotated as private", sub.Name())
				} else {
					if sub.Annotations != nil {
						Expect(sub.Annotations).ToNot(HaveKey("api"),
							"subcommand %s should not be annotated as private", sub.Name())
					}
				}
			}
		})
	})
})

type grantClient struct {
	publicv1.RoleBindingsClient
	existing    []*publicv1.RoleBinding
	created     []*publicv1.AccountUse
	grantErr    error
	previewErr  error
	roleCreated bool
}

func (c *grantClient) List(_ context.Context, req *publicv1.RoleBindingsListRequest, _ ...grpc.CallOption) (*publicv1.RoleBindingsListResponse, error) {
	total := int32(len(c.existing))
	start := min(req.GetOffset(), total)
	end := min(start+req.GetLimit(), total)
	return publicv1.RoleBindingsListResponse_builder{
		Items: c.existing[start:end], Size: end - start, Total: total,
	}.Build(), nil
}

func (c *grantClient) Create(ctx context.Context, req *publicv1.RoleBindingsCreateRequest, _ ...grpc.CallOption) (*publicv1.RoleBindingsCreateResponse, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	if req.GetObject().GetSpec().HasAccountUse() {
		if len(md.Get("x-dry-run")) != 0 {
			Expect(md.Get("x-dry-run")).To(Equal([]string{"true"}))
			Expect(c.roleCreated).To(BeFalse())
			return &publicv1.RoleBindingsCreateResponse{}, c.previewErr
		}
		if c.grantErr != nil {
			return nil, c.grantErr
		}
		c.created = append(c.created, req.GetObject().GetSpec().GetAccountUse())
		return publicv1.RoleBindingsCreateResponse_builder{Object: publicv1.RoleBinding_builder{Id: "new-use-id"}.Build()}.Build(), nil
	}
	Expect(md.Get("x-dry-run")).To(BeEmpty())
	c.roleCreated = true
	return publicv1.RoleBindingsCreateResponse_builder{Object: publicv1.RoleBinding_builder{Id: "new-role-id"}.Build()}.Build(), nil
}

var _ = Describe("Delegated access setup", func() {
	useFor := func(ids ...string) *publicv1.AccountUse {
		use := publicv1.AccountUse_builder{
			Issuer: "https://provider.example", Subject: "admin",
			ServiceAccount: publicv1.ServiceAccountReference_builder{Id: "support"}.Build(),
		}.Build()
		for _, id := range ids {
			use.SetProjects(append(use.GetProjects(), publicv1.ProjectReference_builder{Id: id}.Build()))
		}
		return use
	}
	binding := func(ids ...string) *publicv1.RoleBinding {
		return publicv1.RoleBinding_builder{
			Id:       "existing-use-id",
			Metadata: publicv1.Metadata_builder{Tenant: "tenant-a"}.Build(),
			Spec:     publicv1.RoleBindingSpec_builder{AccountUse: useFor(ids...)}.Build(),
		}.Build()
	}

	DescribeTable("creates a new grant instead of reusing an inapplicable binding",
		func(ctx SpecContext, project string, deleted bool) {
			existing := binding(project)
			if deleted {
				existing.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
			}
			client := &grantClient{existing: []*publicv1.RoleBinding{existing}}
			var out strings.Builder
			err := ensureSupportBindings(config.TenantIntoContext(ctx, "tenant-a"), client, &out, useFor("blue"), "")
			Expect(err).NotTo(HaveOccurred())
			Expect(client.created).To(HaveLen(1))
			Expect(proto.Equal(client.created[0], useFor("blue"))).To(BeTrue())
			Expect(out.String()).To(Equal("Account use binding: new-use-id\n"))
		},
		Entry("different project set", "red", false),
		Entry("matching grant pending deletion", "blue", true),
	)

	It("reuses a matching grant on a later page regardless of project order", func(ctx SpecContext) {
		client := &grantClient{}
		for range 100 {
			client.existing = append(client.existing, binding("red"))
		}
		client.existing = append(client.existing, binding("red", "blue"))
		var out strings.Builder
		err := ensureSupportBindings(config.TenantIntoContext(ctx, "tenant-a"), client, &out, useFor("blue", "red"), "")
		Expect(err).NotTo(HaveOccurred())
		Expect(client.created).To(BeEmpty())
		Expect(out.String()).To(Equal("Account use binding: existing-use-id\n"))
	})

	It("validates scope before changing roles and identifies a partial grant on failure", func(ctx SpecContext) {
		client := &grantClient{previewErr: errors.New("invalid scope")}
		use := publicv1.AccountUse_builder{ServiceAccount: publicv1.ServiceAccountReference_builder{Id: "support"}.Build()}.Build()
		grant := func() error { return ensureSupportBindings(ctx, client, io.Discard, use, "compute-instance-viewer") }
		Expect(grant()).To(MatchError(ContainSubstring("invalid scope")))
		Expect(client.roleCreated).To(BeFalse())
		client.previewErr = nil
		client.grantErr = errors.New("grant failed")
		Expect(grant()).To(MatchError(And(ContainSubstring("new-role-id"), ContainSubstring("grant failed"))))
		Expect(client.roleCreated).To(BeTrue())
	})
})
