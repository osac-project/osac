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
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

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
