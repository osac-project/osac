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
	"fmt"
	"log/slog"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fieldutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/netutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var runStrategyMap = map[string]publicv1.BareMetalInstanceRunStrategy{
	"always": publicv1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS,
	"halted": publicv1.BareMetalInstanceRunStrategy_BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED,
}

var secureBootMap = map[string]publicv1.BareMetalInstanceSecureBootIntention{
	"disabled":  publicv1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED,
	"preferred": publicv1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED,
	"required":  publicv1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED,
}

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "baremetalinstance [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.BareMetalInstance)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(
		&runner.args.name,
		"name",
		"n",
		"",
		nameFlagHelp,
	)
	flags.StringVar(
		&runner.args.catalogItem,
		"catalog-item",
		"",
		catalogItemFlagHelp,
	)
	flags.StringVar(
		&runner.args.sshKey,
		"ssh-key",
		"",
		sshKeyFlagHelp,
	)
	flags.StringVar(
		&runner.args.userData,
		"user-data",
		"",
		userDataFlagHelp,
	)
	flags.StringVar(
		&runner.args.userDataSecret,
		"user-data-secret",
		"",
		userDataSecretFlagHelp,
	)
	flags.StringVar(
		&runner.args.runStrategy,
		"run-strategy",
		"",
		runStrategyFlagHelp,
	)
	flags.StringVar(
		&runner.args.secureBoot,
		"secure-boot",
		"",
		secureBootFlagHelp,
	)
	flags.StringVar(
		&runner.args.diskImage,
		"disk-image",
		"",
		diskImageFlagHelp,
	)
	flags.BoolVar(
		&runner.args.externalIPAttachment,
		"external-ip-attachment",
		false,
		externalIPAttachmentFlagHelp,
	)
	flags.StringArrayVar(
		&runner.args.networkAttachments,
		"network-attachment",
		nil,
		networkAttachmentFlagHelp,
	)
	flags.StringArrayVar(
		&runner.args.setFields,
		"set",
		nil,
		setFlagHelp,
	)
	flags.StringVar(
		&runner.args.instanceType,
		"instance-type",
		"",
		instanceTypeFlagHelp,
	)

	if err := result.MarkFlagRequired("catalog-item"); err != nil {
		panic(fmt.Sprintf("failed to mark catalog-item flag as required: %v", err))
	}
	result.MarkFlagsMutuallyExclusive("user-data", "user-data-secret")
	return result
}

type runnerContext struct {
	args struct {
		name                 string
		catalogItem          string
		setFields            []string
		networkAttachments   []string
		sshKey               string
		userData             string
		userDataSecret       string
		runStrategy          string
		secureBoot           string
		diskImage            string
		instanceType         string
		externalIPAttachment bool
	}
	logger *slog.Logger
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	c.logger = logging.LoggerFromContext(ctx)
	console := terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	catalogItemsClient := publicv1.NewBareMetalInstanceCatalogItemsClient(conn)
	catalogItem, err := lookup.FindScopedOrShared(ctx, c.args.catalogItem, "bare metal instance catalog item",
		func(filter string, limit int32) ([]*publicv1.BareMetalInstanceCatalogItem, error) {
			resp, err := catalogItemsClient.List(ctx, publicv1.BareMetalInstanceCatalogItemsListRequest_builder{
				Filter: proto.String(filter),
				Limit:  proto.Int32(limit),
			}.Build())
			if err != nil {
				return nil, fmt.Errorf("failed to list catalog items: %w", err)
			}
			return resp.GetItems(), nil
		})
	if err != nil {
		return err
	}

	builtSpec, err := c.buildSpec(catalogItem.GetId(), catalogItem.GetMetadata().GetTenant(), cmd.Flags().Changed("external-ip-attachment"))
	if err != nil {
		return err
	}

	bmi := publicv1.BareMetalInstance_builder{
		Metadata: metautil.ForCreate(ctx, c.args.name).Build(),
		Spec:     builtSpec,
	}.Build()

	client := publicv1.NewBareMetalInstancesClient(conn)
	response, err := client.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
		Object: bmi,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create bare metal instance: %w", err)
	}

	for _, warning := range response.GetWarnings() {
		console.Errorf(ctx, "Warning: %s\n", warning)
	}
	console.Infof(ctx, "Created bare metal instance '%s'.\n", response.GetObject().GetId())
	return nil
}

func (c *runnerContext) buildSpec(catalogItemID, catalogItemTenant string, externalIPAttachmentSet bool) (*publicv1.BareMetalInstanceSpec, error) {
	spec := publicv1.BareMetalInstanceSpec_builder{
		CatalogItem: &publicv1.BareMetalInstanceCatalogItemReference{Id: catalogItemID, Tenant: catalogItemTenant},
	}
	if c.args.sshKey != "" {
		sshKeyRef, err := fieldutil.ParseSSHKeyFlag(c.args.sshKey)
		if err != nil {
			return nil, err
		}
		spec.SshKey = sshKeyRef
	}
	c.applyUserDataFlags(&spec)
	if c.args.diskImage != "" {
		spec.DiskImage = &publicv1.DiskImageReference{Name: c.args.diskImage}
	}
	if c.args.instanceType != "" {
		spec.InstanceType = &publicv1.BareMetalInstanceTypeReference{
			Name: c.args.instanceType, Tenant: auth.SharedTenant,
		}
	}
	if c.args.runStrategy != "" {
		rs, err := fieldutil.ParseEnum(c.args.runStrategy, runStrategyMap, "run-strategy")
		if err != nil {
			return nil, err
		}
		spec.RunStrategy = &rs
	}
	if c.args.secureBoot != "" {
		secureBoot, err := fieldutil.ParseEnum(c.args.secureBoot, secureBootMap, "secure-boot")
		if err != nil {
			return nil, err
		}
		spec.SecureBoot = secureBoot
	}
	if externalIPAttachmentSet {
		spec.AutoExternalIpAttachment = proto.Bool(c.args.externalIPAttachment)
	}

	if err := c.applyNetworkingFlags(&spec); err != nil {
		return nil, err
	}

	builtSpec := spec.Build()
	if err := fieldutil.ApplyFields(builtSpec, c.args.setFields); err != nil {
		return nil, err
	}

	return builtSpec, nil
}

const shortHelp = `Create a bare metal instance`

const longHelp = `
Create a bare metal instance.
`

const nameFlagHelp = `
_NAME_ - Name of the bare metal instance.
`

const catalogItemFlagHelp = `
_ID_OR_NAME_ - Catalog item identifier or name. If a name matches more than
one visible item, use its identifier. Required.
`

const sshKeyFlagHelp = `
_NAME_ or {{ bt }}name=<name>[,project=<project>]{{ bt }} - Name of a registered
SSH public-key Secret. A bare name selects the tenant's default project.
Immutable after creation.
`

const userDataFlagHelp = `
_DATA_ - User data passed to the OS at first boot (e.g. cloud-init).
Maximum 64 KB. Immutable after creation.
`

const userDataSecretFlagHelp = `
_NAME_ - Name of a Secret resource containing user data passed to the OS at
first boot. The secret must exist in the same tenant. See also
{{ bt }}osac create secret{{ bt }}. Mutually exclusive with
{{ bt }}--user-data{{ bt }}.
`

const runStrategyFlagHelp = `
_STRATEGY_ - Run strategy controlling the power state. Valid values are
{{ bt }}Always{{ bt }} (keep powered on) and {{ bt }}Halted{{ bt }}
(power off).
`

const secureBootFlagHelp = `
_INTENTION_ - Secure Boot provisioning intention. Valid values are
{{ bt }}required{{ bt }}, {{ bt }}preferred{{ bt }}, and {{ bt }}disabled{{ bt }}.
`

const diskImageFlagHelp = `
_NAME_ - DiskImage resource name to use for this bare metal instance. When
omitted, the catalog item must provide a default.
`

const instanceTypeFlagHelp = `
_NAME_ - InstanceType resource name to use for this bare metal instance. When
omitted, the catalog item must provide a default.
`

const externalIPAttachmentFlagHelp = `
_[BOOLEAN]_ - When set, the system auto-selects an ExternalIPPool and
creates an ExternalIP with an ExternalIPAttachment for this instance
atomically during creation. Immutable after creation.
`

const networkAttachmentFlagHelp = `
_SPEC_ - Per-NIC network attachment. The value can be a plain subnet ID, or a
comma-separated specification in the format
{{ bt }}subnet=ID[,interface=NAME][,primary][,security-groups=ID,ID...]{{ bt }}.
The {{ bt }}interface{{ bt }} field maps a physical NIC from the bare metal
instance type. The {{ bt }}primary{{ bt }} keyword (bare, no value) designates
the default gateway for multi-NIC instances. Can be specified multiple times
to attach multiple NICs.
`

const setFlagHelp = `
_KEY=VALUE_ - Set a spec field or template parameter on the resource.
Use dot notation for nested fields (e.g.
{{ bt }}template_parameters.vpc_id=vpc-123{{ bt }}). Can be specified
multiple times.
`

func (c *runnerContext) applyNetworkingFlags(spec *publicv1.BareMetalInstanceSpec_builder) error {
	if len(c.args.networkAttachments) == 0 {
		return nil
	}
	if len(c.args.networkAttachments) > 1 {
		return fmt.Errorf("at most one --network-attachment is supported")
	}
	attachments := make([]*publicv1.BareMetalNetworkAttachment, 0, len(c.args.networkAttachments))
	for _, raw := range c.args.networkAttachments {
		na, err := parseBareMetalNetworkAttachmentFlag(raw)
		if err != nil {
			return err
		}
		attachments = append(attachments, na)
	}
	spec.NetworkAttachments = attachments
	return nil
}

func (c *runnerContext) applyUserDataFlags(spec *publicv1.BareMetalInstanceSpec_builder) {
	if c.args.userData != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Inline: proto.String(c.args.userData)}.Build()
	}
	if c.args.userDataSecret != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Secret: publicv1.SecretLocalReference_builder{Name: c.args.userDataSecret}.Build()}.Build()
	}
}

func parseBareMetalNetworkAttachmentFlag(s string) (*publicv1.BareMetalNetworkAttachment, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty --network-attachment value")
	}

	prefix, securityGroups, _ := netutil.ExtractSecurityGroupListSuffix(s)

	if !strings.Contains(prefix, "=") && !strings.EqualFold(prefix, "primary") {
		builder := publicv1.BareMetalNetworkAttachment_builder{
			Subnet: &publicv1.SubnetLocalReference{Id: prefix},
		}
		if len(securityGroups) > 0 {
			sgRefs := make([]*publicv1.SecurityGroupLocalReference, len(securityGroups))
			for i, sg := range securityGroups {
				sgRefs[i] = &publicv1.SecurityGroupLocalReference{Id: sg}
			}
			builder.SecurityGroups = sgRefs
		}
		return builder.Build(), nil
	}

	var subnet, iface string
	var primary bool
	var subnetSeen, ifaceSeen bool

	for _, fragment := range strings.Split(prefix, ",") {
		fragment = strings.TrimSpace(fragment)
		if fragment == "" {
			continue
		}
		if strings.EqualFold(fragment, "primary") {
			primary = true
			continue
		}
		key, val, ok := strings.Cut(fragment, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --network-attachment fragment %q (expected key=value or bare keyword 'primary')", fragment)
		}
		key = strings.TrimSpace(strings.ToLower(key))
		val = strings.TrimSpace(val)
		if val == "" {
			return nil, fmt.Errorf("invalid --network-attachment fragment %q (value is empty)", fragment)
		}
		switch key {
		case "subnet":
			if subnetSeen {
				return nil, fmt.Errorf("subnet appears more than once in --network-attachment %q", prefix)
			}
			subnet = val
			subnetSeen = true
		case "interface":
			if ifaceSeen {
				return nil, fmt.Errorf("interface appears more than once in --network-attachment %q", prefix)
			}
			iface = val
			ifaceSeen = true
		default:
			return nil, fmt.Errorf("unknown key %q in --network-attachment (use subnet, interface, primary, or security-groups)", key)
		}
	}

	if subnet == "" {
		return nil, fmt.Errorf("--network-attachment must include a subnet or subnet=<id>")
	}

	sgRefs := make([]*publicv1.SecurityGroupLocalReference, len(securityGroups))
	for i, sg := range securityGroups {
		sgRefs[i] = &publicv1.SecurityGroupLocalReference{Id: sg}
	}

	builder := publicv1.BareMetalNetworkAttachment_builder{
		Subnet:         &publicv1.SubnetLocalReference{Id: subnet},
		SecurityGroups: sgRefs,
	}
	if iface != "" {
		builder.Interface = &iface
	}
	if primary {
		builder.Primary = &primary
	}
	return builder.Build(), nil
}
