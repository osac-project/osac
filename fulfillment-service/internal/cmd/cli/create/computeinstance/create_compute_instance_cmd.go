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
	"embed"
	"errors"
	"fmt"
	"google.golang.org/grpc"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fieldutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/netutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/externalip"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/wait"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/exit"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

//go:embed templates
var templatesFS embed.FS

var runStrategyMap = map[string]publicv1.ComputeInstanceRunStrategy{
	"always": publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS,
	"halted": publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED,
}

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "computeinstance [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.ComputeInstance)(nil)))},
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
	flags.StringVarP(
		&runner.args.template,
		"template",
		"t",
		"",
		templateFlagHelp,
	)
	flags.StringVar(
		&runner.args.catalogItem,
		"catalog-item",
		"",
		catalogItemFlagHelp,
	)
	flags.StringSliceVarP(
		&runner.args.templateParameterValues,
		"template-parameter",
		"p",
		[]string{},
		templateParameterFlagHelp,
	)
	flags.StringSliceVarP(
		&runner.args.templateParameterFiles,
		"template-parameter-file",
		"f",
		[]string{},
		templateParameterFileFlagHelp,
	)
	flags.StringVar(
		&runner.args.instanceType,
		"instance-type",
		"",
		instanceTypeFlagHelp,
	)
	flags.StringVar(
		&runner.args.diskImage,
		"disk-image",
		"",
		diskImageFlagHelp,
	)
	flags.StringVar(
		&runner.args.sshKey,
		"ssh-key",
		"",
		sshKeyFlagHelp,
	)
	flags.Int32Var(
		&runner.args.bootDiskSizeGiB,
		"boot-disk-size",
		0,
		bootDiskSizeFlagHelp,
	)
	flags.StringVar(
		&runner.args.bootDiskStorageTier,
		"boot-disk-storage-tier",
		"",
		bootDiskStorageTierFlagHelp,
	)
	flags.StringArrayVar(
		&runner.args.additionalDisks,
		"additional-disk",
		nil,
		additionalDiskFlagHelp,
	)
	flags.StringVar(
		&runner.args.runStrategy,
		"run-strategy",
		"",
		runStrategyFlagHelp,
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
	flags.StringArrayVar(
		&runner.args.networkAttachments,
		"network-attachment",
		nil,
		networkAttachmentFlagHelp,
	)
	flags.BoolVar(
		&runner.args.externalIPAttachment,
		"external-ip-attachment",
		false,
		externalIPAttachmentFlagHelp,
	)
	flags.StringVar(
		&runner.args.externalIP,
		"externalip",
		"",
		externalIPFlagHelp,
	)
	flags.DurationVar(
		&runner.args.attachTimeout,
		"attach-timeout",
		10*time.Minute,
		attachTimeoutFlagHelp,
	)
	flags.StringArrayVar(
		&runner.args.setFields,
		"set",
		nil,
		setFlagHelp,
	)

	result.MarkFlagsMutuallyExclusive("catalog-item", "template")
	result.MarkFlagsMutuallyExclusive("user-data", "user-data-secret")
	result.MarkFlagsMutuallyExclusive("externalip", "external-ip-attachment")
	result.MarkFlagsOneRequired("catalog-item", "template")
	return result
}

type runnerContext struct {
	args struct {
		name                    string
		template                string
		catalogItem             string
		templateParameterValues []string
		templateParameterFiles  []string
		setFields               []string
		instanceType            string
		diskImage               string
		sshKey                  string
		bootDiskSizeGiB         int32
		bootDiskStorageTier     string
		additionalDisks         []string
		runStrategy             string
		userData                string
		userDataSecret          string
		networkAttachments      []string
		externalIPAttachment    bool
		externalIP              string
		attachTimeout           time.Duration
	}
	logger                      *slog.Logger
	parsedSSHKeyRef             *publicv1.SecretReference
	console                     *terminal.Console
	settings                    *config.Settings
	networkAttachment           *publicv1.ComputeNetworkAttachment
	templatesClient             publicv1.ComputeInstanceTemplatesClient
	catalogItemsClient          publicv1.ComputeInstanceCatalogItemsClient
	computeInstancesClient      publicv1.ComputeInstancesClient
	externalIPsClient           publicv1.ExternalIPsClient
	externalIPAttachmentsClient publicv1.ExternalIPAttachmentsClient
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	var err error

	// Get the context:
	ctx := cmd.Context()

	// Get the logger and console:
	c.logger = logging.LoggerFromContext(ctx)
	c.console = terminal.ConsoleFromContext(ctx)

	// Add the templates file system to the console:
	err = c.console.AddTemplates(templatesFS, "templates")
	if err != nil {
		return fmt.Errorf("failed to load templates: %w", err)
	}

	// Reject template parameters when using catalog item (per D-04):
	if c.args.catalogItem != "" {
		if len(c.args.templateParameterValues) > 0 || len(c.args.templateParameterFiles) > 0 {
			return fmt.Errorf(
				"--template-parameter and --template-parameter-file are not supported with --catalog-item",
			)
		}
	}

	// Reject --set without --catalog-item:
	if c.args.catalogItem == "" && len(c.args.setFields) > 0 {
		return fmt.Errorf("--set is only supported with --catalog-item")
	}

	// Deprecation warning for --template (per D-03):
	if c.args.template != "" {
		fmt.Fprintf(os.Stderr, "Warning: --template is deprecated, use --catalog-item instead\n")
	}

	// Get the configuration:
	c.settings = config.SettingsFromContext(ctx)
	if !c.settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	// Create the gRPC connection from the configuration:
	conn, err := c.settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	// Resolve the names of the network attachment before anything is created:
	if err := c.resolveNetworkAttachment(ctx, conn); err != nil {
		return err
	}

	// Create the reflection helper:
	helper, err := reflection.NewHelper().
		SetLogger(c.logger).
		SetConnection(conn).
		AddPackages(c.settings.Packages()).
		SetTenantFunc(config.TenantFromContext).
		SetProjectFunc(config.ProjectFromContext).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create reflection tool: %w", err)
	}
	c.console.SetHelper(helper)

	// Create the gRPC clients:
	c.templatesClient = publicv1.NewComputeInstanceTemplatesClient(conn)
	c.catalogItemsClient = publicv1.NewComputeInstanceCatalogItemsClient(conn)
	c.computeInstancesClient = publicv1.NewComputeInstancesClient(conn)
	c.externalIPsClient = publicv1.NewExternalIPsClient(conn)
	c.externalIPAttachmentsClient = publicv1.NewExternalIPAttachmentsClient(conn)

	// Resolve the external IP for --externalip (if given) before
	// creating anything, so a mistyped name, an ambiguous name, or an
	// address that is not ALLOCATED fails before the instance exists.
	var attachEIP *publicv1.ExternalIP
	if c.args.externalIP != "" {
		if err := c.validateExternalIPFlags(); err != nil {
			return err
		}
		attachEIP, err = c.resolveAttachableExternalIP(ctx)
		if err != nil {
			return err
		}
	}

	if c.args.catalogItem != "" {
		return c.runCatalogItemPath(cmd, attachEIP)
	}

	// Legacy template path (existing code continues below):

	// Fetch the compute instance template:
	template, err := c.findTemplate(ctx)
	if err != nil {
		return err
	}
	if template == nil {
		return exit.Error(1)
	}

	// Parse the template parameters:
	templateParameterValues, templateParameterIssues := c.parseTemplateParameters(ctx, template)
	if len(templateParameterIssues) > 0 {
		validTemplateParameters := c.validTemplateParameters(template)
		c.console.Render(ctx, "template_parameter_issues.txt", map[string]any{
			"Template":   c.args.template,
			"Parameters": validTemplateParameters,
			"Issues":     templateParameterIssues,
		})
		return exit.Error(1)
	}

	// Build the spec:
	spec, err := c.buildSpec(template.GetId(), templateParameterValues)
	if err != nil {
		return err
	}
	if cmd.Flags().Changed("external-ip-attachment") {
		spec.SetAutoExternalIpAttachment(c.args.externalIPAttachment)
	}
	if err := c.ensureAttachableRunStrategy(spec); err != nil {
		return err
	}

	// Prepare the compute instance:
	computeInstance := publicv1.ComputeInstance_builder{
		Metadata: metautil.ForCreate(ctx, c.args.name).Build(),
		Spec:     spec,
	}.Build()

	// Create the compute instance:
	response, err := c.computeInstancesClient.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
		Object: computeInstance,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create compute instance: %w", err)
	}

	// Display warnings from the server response:
	for _, w := range response.GetWarnings() {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
	}

	// Display the result:
	computeInstance = response.Object
	c.console.Infof(ctx, "Created compute instance '%s'.\n", computeInstance.Id)

	return c.maybeAttachExistingExternalIP(ctx, computeInstance, attachEIP)
}

// runCatalogItemPath handles the `--catalog-item` creation path: it resolves
// the catalog item by ID or visible name, builds the spec from it, creates
// the compute instance and optionally attaches a pre-resolved external IP.
func (c *runnerContext) runCatalogItemPath(cmd *cobra.Command, attachEIP *publicv1.ExternalIP) error {
	ctx := cmd.Context()

	// Catalog item path: resolve an ID or visible name, then skip template lookup (per D-04).
	catalogItem, err := lookup.Find(c.args.catalogItem, "compute instance catalog item",
		func(filter string, limit int32) ([]*publicv1.ComputeInstanceCatalogItem, error) {
			response, err := c.catalogItemsClient.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{
				Filter: proto.String(filter),
				Limit:  proto.Int32(limit),
			}.Build())
			if err != nil {
				return nil, fmt.Errorf("failed to list catalog items: %w", err)
			}
			return response.GetItems(), nil
		})
	if err != nil {
		return err
	}
	specResult, specErr := c.buildSpecFromCatalogItem(catalogItem.GetId())
	if specErr != nil {
		return specErr
	}
	if cmd.Flags().Changed("external-ip-attachment") {
		specResult.SetAutoExternalIpAttachment(c.args.externalIPAttachment)
	}
	if err := fieldutil.ApplyFields(specResult, c.args.setFields); err != nil {
		return err
	}
	if err := c.ensureAttachableRunStrategy(specResult); err != nil {
		return err
	}

	computeInstance := publicv1.ComputeInstance_builder{
		Metadata: metautil.ForCreate(ctx, c.args.name).Build(),
		Spec:     specResult,
	}.Build()

	response, err := c.computeInstancesClient.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
		Object: computeInstance,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create compute instance: %w", err)
	}

	for _, w := range response.GetWarnings() {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
	}

	computeInstance = response.Object
	c.console.Infof(ctx, "Created compute instance '%s'.\n", computeInstance.Id)
	return c.maybeAttachExistingExternalIP(ctx, computeInstance, attachEIP)
}

func (c *runnerContext) sshKeyReference() (*publicv1.SecretReference, error) {
	if c.args.sshKey == "" {
		return nil, nil
	}
	if c.parsedSSHKeyRef != nil {
		return c.parsedSSHKeyRef, nil
	}
	ref, err := fieldutil.ParseSSHKeyFlag(c.args.sshKey)
	if err != nil {
		return nil, err
	}
	c.parsedSSHKeyRef = ref
	return ref, nil
}

// findTemplate finds a compute instance template by identifier or name. It tries to find by identifier or name using a
// server-side filter. If there is exactly one match it returns it. If there are multiple matches it displays them to
// the user and returns an error. If there are no matches it displays available templates and returns an error.
func (c *runnerContext) findTemplate(ctx context.Context) (result *publicv1.ComputeInstanceTemplate, err error) {
	// Try to find the template by identifier or name using a filter:
	filter := fmt.Sprintf(
		"this.id == %[1]q || this.metadata.name == %[1]q",
		c.args.template,
	)
	response, err := c.templatesClient.List(ctx, publicv1.ComputeInstanceTemplatesListRequest_builder{
		Filter: proto.String(filter),
		Limit:  proto.Int32(10),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list templates: %w", err)
	}
	total := response.GetTotal()
	matches := response.GetItems()

	// If there is exactly one match, use it:
	if len(matches) == 1 {
		result = matches[0]
		return
	}

	// If there are multiple matches, display them and advise to use the identifier:
	if len(matches) > 1 {
		c.console.Render(ctx, "template_conflict.txt", map[string]any{
			"Matches": matches,
			"Ref":     c.args.template,
			"Total":   total,
		})
		err = exit.Error(1)
		return
	}

	// If we are here then no matches were found, we will show to the user some of the available templates:
	response, err = c.templatesClient.List(ctx, publicv1.ComputeInstanceTemplatesListRequest_builder{
		Limit: proto.Int32(10),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list templates: %w", err)
	}
	examples := response.GetItems()
	c.console.Render(ctx, "template_not_found.txt", map[string]any{
		"Examples": examples,
		"Ref":      c.args.template,
	})
	err = exit.Error(1)
	return
}

// parseTemplateParameters parses the '--template-parameter' and '--template-parameter-file' flags into a map of
// parameter name to value, and a list of issues found. The issues are intended for display to the user.
func (c *runnerContext) parseTemplateParameters(ctx context.Context,
	template *publicv1.ComputeInstanceTemplate) (result map[string]*anypb.Any, issues []string) {
	// Prepare empty results and issues:
	result = map[string]*anypb.Any{}

	// Make a map of parameter definitions indexed by name for quick lookup:
	definitions := map[string]*publicv1.ComputeInstanceTemplateParameterDefinition{}
	for _, definition := range template.GetParameters() {
		definitions[definition.GetName()] = definition
	}

	// Parse '--template-parameter' flags:
	for _, flag := range c.args.templateParameterValues {
		parts := strings.SplitN(flag, "=", 2)
		if len(parts) != 2 {
			name := strings.TrimSpace(flag)
			definition := definitions[name]
			if definition == nil {
				issues = append(
					issues,
					fmt.Sprintf(
						"In '%s' parameter '%s' doesn't exist, and if it existed the value "+
							"would be missing",
						flag, name,
					),
				)
			} else {
				issues = append(
					issues,
					fmt.Sprintf(
						"In '%s' parameter value is missing",
						flag,
					),
				)
			}
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "" {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' parameter name is missing",
					flag,
				),
			)
			continue
		}
		definition := definitions[name]
		if definition == nil {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' parameter '%s' doesn't exist",
					flag, name,
				),
			)
			continue
		}
		text := strings.TrimSpace(parts[1])
		value, issue := c.convertTextToTemplateParameterValue(ctx, text, definition.GetType())
		if issue != "" {
			issues = append(issues, fmt.Sprintf("In '%s' %s", flag, issue))
			continue
		}
		result[name] = value
	}

	// Parse '--template-parameter-file' flags:
	for _, flag := range c.args.templateParameterFiles {
		parts := strings.SplitN(flag, "=", 2)
		if len(parts) != 2 {
			name := strings.TrimSpace(flag)
			definition := definitions[name]
			if definition == nil {
				issues = append(issues, fmt.Sprintf(
					"In '%s' parameter '%s' doesn't exist, and if existed the file would be "+
						"missing",
					flag, name,
				))
			} else {
				issues = append(
					issues,
					fmt.Sprintf(
						"In '%s' file is missing",
						flag,
					))
			}
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "" {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' parameter name is missing",
					flag,
				),
			)
			continue
		}
		definition := definitions[name]
		if definition == nil {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' parameter '%s' doesn't exist",
					flag, name,
				),
			)
			continue
		}
		file := strings.TrimSpace(parts[1])
		if file == "" {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' file is missing",
					flag,
				),
			)
			continue
		}
		data, err := os.ReadFile(filepath.Clean(file))
		if errors.Is(err, os.ErrNotExist) {
			issues = append(
				issues, fmt.Sprintf(
					"In '%s' file '%s' doesn't exist",
					flag, file,
				),
			)
			continue
		}
		if err != nil {
			issues = append(
				issues,
				fmt.Sprintf(
					"In '%s' failed to read file '%s': %v",
					flag, file, err,
				),
			)
			continue
		}
		text := string(data)
		value, issue := c.convertTextToTemplateParameterValue(ctx, text, definition.GetType())
		if issue != "" {
			issues = append(
				issues,
				fmt.Sprintf("In '%s' %s'", flag, issue),
			)
			continue
		}
		result[name] = value
	}

	// Add issues for missing required parameters, at the end of the list and sorted by parameter name:
	var missing []*publicv1.ComputeInstanceTemplateParameterDefinition
	for _, definition := range template.GetParameters() {
		if definition.GetRequired() && result[definition.GetName()] == nil {
			missing = append(missing, definition)
		}
	}
	sort.Slice(missing, func(i, j int) bool {
		return missing[i].GetName() < missing[j].GetName()
	})
	for _, definition := range missing {
		issues = append(
			issues,
			fmt.Sprintf("Parameter '%s' is required", definition.GetName()),
		)
	}

	return
}

// convertTextToTemplateParameterValue converts a string value to the appropriate protobuf type based on the kind. It
// returns the value and a string descibing the issue if the conversion fails.
func (c *runnerContext) convertTextToTemplateParameterValue(ctx context.Context, text,
	kind string) (result *anypb.Any, issue string) {
	var wrapper proto.Message
	switch kind {
	case "type.googleapis.com/google.protobuf.StringValue":
		wrapper = &wrapperspb.StringValue{Value: text}
	case "type.googleapis.com/google.protobuf.BoolValue":
		text = strings.TrimSpace(text)
		value, err := strconv.ParseBool(text)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse boolean",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf(
				"value '%s' isn't a valid boolean, valid values are 'true' and 'false'",
				text,
			)
			return
		}
		wrapper = &wrapperspb.BoolValue{Value: value}
	case "type.googleapis.com/google.protobuf.Int32Value":
		text = strings.TrimSpace(text)
		var value int64
		value, err := strconv.ParseInt(text, 10, 32)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse 32-bit integer number",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid 32-bit integer", text)
			return
		}
		wrapper = &wrapperspb.Int32Value{Value: int32(value)}
	case "type.googleapis.com/google.protobuf.Int64Value":
		text = strings.TrimSpace(text)
		var value int64
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse 64-bit integer number",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid 64-bit integer", text)
			return
		}
		wrapper = &wrapperspb.Int64Value{Value: value}
	case "type.googleapis.com/google.protobuf.FloatValue":
		text = strings.TrimSpace(text)
		var value float64
		value, err := strconv.ParseFloat(text, 32)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse 32-bit floating point number",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid 32-bit floating point number", text)
			return
		}
		wrapper = &wrapperspb.FloatValue{Value: float32(value)}
	case "type.googleapis.com/google.protobuf.DoubleValue":
		text = strings.TrimSpace(text)
		var value float64
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse 64-bit floating point number",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid 64-bit floating point numberw", text)
			return
		}
		wrapper = &wrapperspb.DoubleValue{Value: value}
	case "type.googleapis.com/google.protobuf.BytesValue":
		wrapper = &wrapperspb.BytesValue{Value: []byte(text)}
	case "type.googleapis.com/google.protobuf.Timestamp":
		text = strings.TrimSpace(text)
		var value time.Time
		value, err := time.Parse(time.RFC3339, text)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse RFC3339 timestamp",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid RFC3339 timestamp", text)
			return
		}
		wrapper = timestamppb.New(value)
	case "type.googleapis.com/google.protobuf.Duration":
		var value time.Duration
		value, err := time.ParseDuration(text)
		if err != nil {
			c.logger.DebugContext(
				ctx,
				"Failed to parse duration",
				slog.String("text", text),
				slog.Any("error", err),
			)
			issue = fmt.Sprintf("value '%s' isn't a valid duration", text)
			return
		}
		wrapper = durationpb.New(value)
	default:
		issue = fmt.Sprintf("flag has is of an unsupported type '%s'", kind)
		return
	}
	if issue != "" {
		return
	}
	result, err := anypb.New(wrapper)
	if err != nil {
		c.logger.DebugContext(
			ctx,
			"Failed to create protobuf value for template parameter",
			slog.String("text", text),
			slog.String("kind", kind),
			slog.Any("error", err),
		)
		issue = fmt.Sprintf("Failed to create protobuf value for template parameter: %v", err)
		return
	}
	return
}

// buildSpec constructs the ComputeInstanceSpec from template info and CLI flags.
func (c *runnerContext) buildSpec(templateID string,
	templateParams map[string]*anypb.Any) (*publicv1.ComputeInstanceSpec, error) {
	spec := publicv1.ComputeInstanceSpec_builder{
		Template:           &publicv1.ComputeInstanceTemplateReference{Id: templateID},
		TemplateParameters: templateParams,
	}
	if c.args.diskImage != "" {
		spec.DiskImage = &publicv1.DiskImageReference{Name: c.args.diskImage}
	}
	if c.args.instanceType != "" {
		spec.InstanceType = &publicv1.InstanceTypeReference{Id: c.args.instanceType}
	}
	if sshKey, err := c.sshKeyReference(); err != nil {
		return nil, err
	} else if sshKey != nil {
		spec.SshKey = sshKey
	}
	disk, err := c.buildBootDisk()
	if err != nil {
		return nil, err
	}
	if disk != nil {
		spec.BootDisk = disk
	}
	if len(c.args.additionalDisks) > 0 {
		disks, err := parseAdditionalDisks(c.args.additionalDisks)
		if err != nil {
			return nil, err
		}
		spec.AdditionalDisks = disks
	}
	if c.args.runStrategy != "" {
		rs, err := fieldutil.ParseEnum(c.args.runStrategy, runStrategyMap, "run-strategy")
		if err != nil {
			return nil, err
		}
		spec.RunStrategy = &rs
	}
	if c.args.userData != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Inline: proto.String(c.args.userData)}.Build()
	}
	if c.args.userDataSecret != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Secret: publicv1.SecretLocalReference_builder{Name: c.args.userDataSecret}.Build()}.Build()
	}
	if err := c.applyNetworkingFlags(&spec); err != nil {
		return nil, err
	}
	return spec.Build(), nil
}

// buildBootDisk returns a boot disk from CLI flags, or nil if neither size nor storage tier was set.
// Either field alone is allowed because the server may resolve the missing field from a catalog item or template.
func (c *runnerContext) buildBootDisk() (*publicv1.ComputeInstanceDisk, error) {
	if c.args.bootDiskSizeGiB <= 0 && c.args.bootDiskStorageTier == "" {
		return nil, nil
	}
	builder := publicv1.ComputeInstanceDisk_builder{}
	if c.args.bootDiskSizeGiB < 0 {
		return nil, fmt.Errorf("--boot-disk-size must be greater than zero")
	}
	if c.args.bootDiskSizeGiB > 0 {
		builder.SizeGib = proto.Int32(c.args.bootDiskSizeGiB)
	}
	if c.args.bootDiskStorageTier != "" {
		builder.StorageTier = publicv1.StorageTierReference_builder{
			Name: c.args.bootDiskStorageTier,
		}.Build()
	}
	return builder.Build(), nil
}

// resolveNetworkAttachment parses the --network-attachment flag, at most once, and resolves its names to IDs.
func (c *runnerContext) resolveNetworkAttachment(ctx context.Context, conn grpc.ClientConnInterface) error {
	if len(c.args.networkAttachments) == 0 {
		return nil
	}
	if len(c.args.networkAttachments) > 1 {
		return fmt.Errorf("at most one --network-attachment is supported")
	}
	flag, err := netutil.ParseNetworkAttachmentFlag(c.args.networkAttachments[0], false)
	if err != nil {
		return err
	}
	subnet, groups, err := netutil.ResolveNetworkAttachment(ctx, conn, flag)
	if err != nil {
		return err
	}
	c.networkAttachment = publicv1.ComputeNetworkAttachment_builder{
		Subnet:         subnet,
		SecurityGroups: groups,
	}.Build()
	return nil
}

// applyNetworkingFlags sets spec.network_attachments from the resolved --network-attachment flag.
func (c *runnerContext) applyNetworkingFlags(spec *publicv1.ComputeInstanceSpec_builder) error {
	if c.networkAttachment != nil {
		spec.NetworkAttachments = []*publicv1.ComputeNetworkAttachment{c.networkAttachment}
	}
	return nil
}

// buildSpecFromCatalogItem builds the spec for catalog-item-based creation.
func (c *runnerContext) buildSpecFromCatalogItem(catalogItemID string) (*publicv1.ComputeInstanceSpec, error) {
	spec := publicv1.ComputeInstanceSpec_builder{
		CatalogItem: &publicv1.ComputeInstanceCatalogItemReference{Id: catalogItemID},
	}
	if c.args.diskImage != "" {
		spec.DiskImage = &publicv1.DiskImageReference{Name: c.args.diskImage}
	}
	if c.args.instanceType != "" {
		spec.InstanceType = &publicv1.InstanceTypeReference{Id: c.args.instanceType}
	}
	if sshKey, err := c.sshKeyReference(); err != nil {
		return nil, err
	} else if sshKey != nil {
		spec.SshKey = sshKey
	}
	disk, err := c.buildBootDisk()
	if err != nil {
		return nil, err
	}
	if disk != nil {
		spec.BootDisk = disk
	}
	if len(c.args.additionalDisks) > 0 {
		disks, diskErr := parseAdditionalDisks(c.args.additionalDisks)
		if diskErr != nil {
			return nil, diskErr
		}
		spec.AdditionalDisks = disks
	}
	if c.args.runStrategy != "" {
		rs, err := fieldutil.ParseEnum(c.args.runStrategy, runStrategyMap, "run-strategy")
		if err != nil {
			return nil, err
		}
		spec.RunStrategy = &rs
	}
	if c.args.userData != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Inline: proto.String(c.args.userData)}.Build()
	}
	if c.args.userDataSecret != "" {
		spec.UserDataSource = publicv1.UserDataSource_builder{Secret: publicv1.SecretLocalReference_builder{Name: c.args.userDataSecret}.Build()}.Build()
	}
	if err := c.applyNetworkingFlags(&spec); err != nil {
		return nil, err
	}
	return spec.Build(), nil
}

// maybeAttachExistingExternalIP is a no-op unless --externalip is provided. When set it:
//  1. Resolves the named ExternalIP by name or ID and fails early if it is
//     not in ALLOCATED state (call resolveAttachableExternalIP before
//     creating the instance).
//  2. Polls until the ComputeInstance is ready for attachment.
//  3. Creates an ExternalIPAttachment linking the two resources.
//
// The HALTED run strategy is rejected before the instance is created (see
// ensureAttachableRunStrategy).
func (c *runnerContext) maybeAttachExistingExternalIP(ctx context.Context, ci *publicv1.ComputeInstance, eip *publicv1.ExternalIP) error {
	if c.args.externalIP == "" {
		return nil
	}

	// The attachment API wants the instance RUNNING, READY, and with
	// a network address. RUNNING alone is not enough, the network
	// can still be coming up.
	c.console.Infof(ctx, "Waiting for compute instance to become ready for attachment...\n")

	// wait.Poll gives back a zero object on error, keep the created
	// one for error reporting.
	ready, err := wait.Poll(ctx, wait.Options[*publicv1.ComputeInstance]{
		Fetch: func(ctx context.Context) (*publicv1.ComputeInstance, error) {
			resp, err := c.computeInstancesClient.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{
				Id: ci.GetId(),
			}.Build())
			if err != nil {
				return nil, fmt.Errorf("failed to poll compute instance: %w", err)
			}
			return resp.GetObject(), nil
		},
		StateOf: func(r *publicv1.ComputeInstance) string {
			if computeInstanceAttachable(r) {
				return "ATTACHABLE"
			}
			return r.GetStatus().GetState().String()
		},
		TargetState: "ATTACHABLE",
		FailureStates: []string{
			publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED.String(),
			publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING.String(),
		},
		Timeout: c.args.attachTimeout,
		OnProgress: func(r *publicv1.ComputeInstance) {
			c.console.Infof(ctx, "  compute instance state: %s\n",
				r.GetStatus().GetState().String())
		},
	})
	if err != nil {
		return fmt.Errorf("compute instance '%s' (ID: %s) did not become ready for attachment: %w",
			ci.GetMetadata().GetName(), ci.GetId(), err)
	}
	ci = ready

	// The API requires a name, build one from the external IP.
	attachName := externalip.AttachmentName(eip)

	// The attachment Create RPC is not covered by the poll above: give it
	// its own bounded context derived from --attach-timeout instead of the
	// unbounded command context.
	createCtx, cancel := context.WithTimeout(ctx, c.args.attachTimeout)
	defer cancel()
	_, err = c.externalIPAttachmentsClient.Create(createCtx, publicv1.ExternalIPAttachmentsCreateRequest_builder{
		Object: publicv1.ExternalIPAttachment_builder{
			Metadata: metautil.ForCreate(ctx, attachName).Build(),
			Spec: publicv1.ExternalIPAttachmentSpec_builder{
				ExternalIp:      &publicv1.ExternalIPLocalReference{Id: eip.GetId()},
				ComputeInstance: &publicv1.ComputeInstanceLocalReference{Id: ci.GetId()},
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf(
			"compute instance '%s' is RUNNING but attachment of external IP '%s' failed: %w",
			ci.GetMetadata().GetName(), eip.GetMetadata().GetName(), err,
		)
	}

	// The attachment is created in PENDING state and becomes effective
	// asynchronously; keep the message generic (no names, IDs, or
	// addresses) per the logging policy.
	c.console.Infof(ctx, "Created external IP attachment, pending until it becomes ready.\n")
	return nil
}

// computeInstanceAttachable mirrors the server-side validation performed
// when creating an attachment (validateComputeInstanceReference in the
// private external IP attachments server): the instance must be RUNNING,
// READY, and with a network address reported. The backend programs the
// attachment against the instance's live network interface, so a halted
// instance cannot receive one. Polling to this state lets the command
// report progress instead of failing the attachment create immediately.
func computeInstanceAttachable(ci *publicv1.ComputeInstance) bool {
	if ci.GetStatus().GetState() != publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING {
		return false
	}
	ready := false
	for _, condition := range ci.GetStatus().GetConditions() {
		if condition.GetType() == publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY &&
			condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_TRUE {
			ready = true
			break
		}
	}
	for _, status := range ci.GetStatus().GetComputeNetworkAttachmentStatuses() {
		if status.GetIpAddress() != "" {
			return ready
		}
	}
	return false
}

// validateExternalIPFlags rejects flag combinations that cannot work:
// attaching an external IP requires the instance to reach RUNNING, so a
// halted run strategy would leave the command waiting until timeout.
func (c *runnerContext) validateExternalIPFlags() error {
	if c.args.externalIP != "" && strings.EqualFold(c.args.runStrategy, "halted") {
		return fmt.Errorf(
			"--run-strategy halted cannot be combined with --externalip:" +
				" a halted instance never reaches RUNNING, so the external IP" +
				" attachment would wait until the command times out",
		)
	}
	return nil
}

// ensureAttachableRunStrategy rejects a HALTED run strategy before the
// instance is created. The flag-level check in validateExternalIPFlags only
// sees --run-strategy; the strategy can also arrive via --set fields or
// catalog defaults, so verify the assembled spec too. Failing here keeps
// the command from creating an instance that could never receive the
// requested attachment.
func (c *runnerContext) ensureAttachableRunStrategy(spec *publicv1.ComputeInstanceSpec) error {
	if c.args.externalIP == "" {
		return nil
	}
	if spec.GetRunStrategy() == publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED {
		return fmt.Errorf(
			"compute instance '%s' cannot use --externalip with run strategy HALTED:"+
				" a halted instance never reaches RUNNING, so the external IP"+
				" attachment cannot proceed",
			c.args.name,
		)
	}
	return nil
}

// resolveAttachableExternalIP resolves the --externalip value by name or ID
// and verifies the address is ALLOCATED and not already attached (including
// via a pending attachment). Call it before creating the compute instance so
// an unusable external IP fails before any resource exists.
//
// This occupancy check is an early-exit convenience, not the correctness
// guard: the window between it and the attachment create spans the whole
// instance startup, and another client can attach the IP in it. The server
// enforces one attachment per external IP under a row lock (the attachment
// create validates availability after locking the external IP, and a
// database trigger backstops it), so a lost race fails the attachment
// create with a clear error rather than producing a duplicate attachment.
func (c *runnerContext) resolveAttachableExternalIP(ctx context.Context) (*publicv1.ExternalIP, error) {
	eip, err := externalip.Find(ctx, c.externalIPsClient, c.args.externalIP)
	if err != nil {
		return nil, err
	}

	state := eip.GetStatus().GetState()
	if state != publicv1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED {
		return nil, fmt.Errorf(
			"external IP %q is in state %s, must be ALLOCATED before attaching to a new compute instance",
			eip.GetMetadata().GetName(), state.String(),
		)
	}

	// ALLOCATED alone does not mean unattached: the IP keeps its state
	// while an attachment holds it, and only one attachment per external
	// IP is allowed. status.attached covers attachments that reached
	// READY; a pending attachment also blocks the create, so list them
	// explicitly.
	if eip.GetStatus().GetAttached() {
		return nil, fmt.Errorf(
			"external IP %q is already attached to another resource, detach it before attaching it to a new compute instance",
			eip.GetMetadata().GetName(),
		)
	}
	attachments, err := c.externalIPAttachmentsClient.List(ctx, publicv1.ExternalIPAttachmentsListRequest_builder{
		Filter: proto.String(fmt.Sprintf("this.spec.external_ip.id == %q", eip.GetId())),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to check existing attachments for external IP %q: %w",
			eip.GetMetadata().GetName(), err)
	}
	if len(attachments.GetItems()) > 0 {
		return nil, fmt.Errorf(
			"external IP %q already has a pending attachment, wait for it to complete or delete it first",
			eip.GetMetadata().GetName(),
		)
	}
	return eip, nil
}

// parseAdditionalDisks parses disk specifications in key=value format:
// "size=100,storage-tier=standard".
func parseAdditionalDisks(diskArgs []string) (*publicv1.ComputeInstanceDiskList, error) {
	if len(diskArgs) == 1 && strings.TrimSpace(diskArgs[0]) == "" {
		return publicv1.ComputeInstanceDiskList_builder{}.Build(), nil
	}
	disks := make([]*publicv1.ComputeInstanceDisk, 0, len(diskArgs))
	for _, arg := range diskArgs {
		arg = strings.TrimSpace(arg)
		if arg == "" {
			return nil, fmt.Errorf("empty --additional-disk value")
		}

		// Additional disks must name their storage tier because they have no catalog or
		// template defaulting step at the CLI boundary.
		if !strings.Contains(arg, "=") {
			return nil, fmt.Errorf("invalid --additional-disk value %q: use size=<GiB>,storage-tier=<name>", arg)
		}

		// Key=value format
		disk := publicv1.ComputeInstanceDisk_builder{}
		var hasSize bool
		var storageTier string

		for _, fragment := range strings.Split(arg, ",") {
			fragment = strings.TrimSpace(fragment)
			if fragment == "" {
				continue
			}

			key, value, found := strings.Cut(fragment, "=")
			if !found {
				return nil, fmt.Errorf("invalid --additional-disk fragment %q (expected key=value)", fragment)
			}

			key = strings.TrimSpace(key)
			value = strings.TrimSpace(value)

			if value == "" {
				return nil, fmt.Errorf("invalid --additional-disk fragment %q (value is empty)", fragment)
			}

			switch key {
			case "size":
				sizeGiB, err := strconv.ParseInt(value, 10, 32)
				if err != nil {
					return nil, fmt.Errorf("invalid size value %q: expected an integer number of GiB", value)
				}
				disk.SizeGib = proto.Int32(int32(sizeGiB))
				hasSize = true
			case "storage-tier":
				disk.StorageTier = publicv1.StorageTierReference_builder{
					Name: value,
				}.Build()
				storageTier = value
			default:
				return nil, fmt.Errorf("unknown --additional-disk key %q (expected 'size' or 'storage-tier')", key)
			}
		}

		if !hasSize {
			return nil, fmt.Errorf("--additional-disk %q must include size=<value>", arg)
		}
		if strings.TrimSpace(storageTier) == "" {
			return nil, fmt.Errorf("--additional-disk %q must include storage-tier=<name>", arg)
		}

		disks = append(disks, disk.Build())
	}
	return publicv1.ComputeInstanceDiskList_builder{Items: disks}.Build(), nil
}

// validTemplateParameter contains the information about a valid template parameter, for use in the error messages that
// display them.
type validTemplateParameter struct {
	// Name is the name of the parameter.
	Name string

	// Type is the type of the parameter.
	Type string

	// Title is the title of the parameter.
	Title string
}

// validTemplateParameters returns the list of valid template parameters for the given template.
func (c *runnerContext) validTemplateParameters(template *publicv1.ComputeInstanceTemplate) []validTemplateParameter {
	// Prepare the results:
	results := []validTemplateParameter{}
	for _, parameter := range template.GetParameters() {
		result := validTemplateParameter{
			Name:  parameter.GetName(),
			Title: parameter.GetTitle(),
		}
		switch parameter.GetType() {
		case "type.googleapis.com/google.protobuf.StringValue":
			result.Type = "string"
		case "type.googleapis.com/google.protobuf.BoolValue":
			result.Type = "boolean"
		case "type.googleapis.com/google.protobuf.Int32Value":
			result.Type = "int32"
		case "type.googleapis.com/google.protobuf.Int64Value":
			result.Type = "int64"
		case "type.googleapis.com/google.protobuf.FloatValue":
			result.Type = "float"
		case "type.googleapis.com/google.protobuf.DoubleValue":
			result.Type = "double"
		case "type.googleapis.com/google.protobuf.BytesValue":
			result.Type = "bytes"
		case "type.googleapis.com/google.protobuf.Timestamp":
			result.Type = "timestamp"
		case "type.googleapis.com/google.protobuf.Duration":
			result.Type = "duration"
		default:
			result.Type = "unknown"
		}
		results = append(results, result)
	}

	// Sort the result by name so that the output will be predictable:
	sort.Slice(results, func(i, j int) bool {
		return results[i].Name < results[j].Name
	})

	return results
}

const shortHelp = `Create a compute instance`

const longHelp = `
Create a compute instance.
`

const nameFlagHelp = `
_NAME_ - Name of the compute instance.
`

const templateFlagHelp = `
_TEMPLATE_ - Template identifier or name. Mutually exclusive with
{{ bt }}--catalog-item{{ bt }}. If a name matches more than one visible template,
use its identifier.
`

const catalogItemFlagHelp = `
_ID_OR_NAME_ - Catalog item identifier or name. If a name matches more than
one visible item, use its identifier. Mutually exclusive with
{{ bt }}--template{{ bt }}.
`

const templateParameterFlagHelp = `
_NAME=VALUE_ - Template parameter in the format
{{ bt }}name=value{{ bt }}. Can be specified multiple times.
`

const templateParameterFileFlagHelp = `
_NAME=FILE_ - Template parameter whose value is read from a file, in the
format {{ bt }}name=filename{{ bt }}. Can be specified multiple
times.
`

const instanceTypeFlagHelp = `
_ID_OR_NAME_ - Instance type identifier or name. Specifies the compute resource
configuration for this instance. Instance type identifiers are their names.
`

const diskImageFlagHelp = `
_NAME_ - DiskImage resource name to use for this compute instance.
`

const sshKeyFlagHelp = `
_NAME_ or {{ bt }}name=<name>[,project=<project>]{{ bt }} - Secret name containing an SSH public key.
A bare name is equivalent to {{ bt }}name=<name>,project=""{{ bt }} and selects the tenant's unnamed project.
`

const bootDiskSizeFlagHelp = `
_SIZE_ - Boot disk size in GiB.
`

const bootDiskStorageTierFlagHelp = `
_TIER_ - Storage tier for the boot disk.
`

const additionalDiskFlagHelp = `
_SPEC_ - Additional disk specification. Accepts two formats:
{{ bt }}size=<GiB>,storage-tier=<name>{{ bt }} specifies disk size and storage tier name.
The storage tier is required for every additional disk.

Can be specified multiple times to add more than one disk. With a Catalog Item,
{{ bt }}--additional-disk ""{{ bt }} requests no additional disks and ignores the item default.
`

const runStrategyFlagHelp = `
_STRATEGY_ - Run strategy, for example {{ bt }}Always{{ bt }} or
{{ bt }}Halted{{ bt }}.
`

const userDataFlagHelp = `
_DATA_ - User data for the compute instance. For Linux DiskImages, this is
cloud-init or ignition configuration. For Windows DiskImages, the content is
treated as an Unattend.xml answer file and must be well-formed XML.
`

const userDataSecretFlagHelp = `
_NAME_ - Name of a Secret resource containing user data for the compute
instance. For Linux DiskImages, content is cloud-init or ignition configuration.
For Windows DiskImages, the content is treated as an Unattend.xml answer file
and must be well-formed XML. The Secret must have type {{ bt }}user-data{{ bt }},
including for Windows, and must exist in the same tenant. See also
{{ bt }}osac create secret{{ bt }}. Mutually exclusive with
{{ bt }}--user-data{{ bt }}.
`

const networkAttachmentFlagHelp = `
_SPEC_ - Network attachment of the instance, at most one. The value can be a
plain subnet name or ID, or a comma-separated specification in the format
{{ bt }}[subnet=NAME][,security-groups=NAME,NAME...]{{ bt }}; names and IDs
are accepted. Every part is optional: without a subnet the tenant's default
subnet is used, and without security groups the tenant's default security
group is used when the subnet is in the tenant's default virtual network.
Without the flag the tenant defaults are used.
`

const externalIPAttachmentFlagHelp = `
_[BOOLEAN]_ - When set, the system auto-selects an ExternalIPPool and
creates an ExternalIP with an ExternalIPAttachment for this instance
atomically during creation. Immutable after creation.
`

const setFlagHelp = `
_KEY=VALUE_ - Set a spec field or template parameter on the resource.
Use dot notation for nested fields (e.g.
{{ bt }}template_parameters.vpc_id=vpc-123{{ bt }}). Only supported
with {{ bt }}--catalog-item{{ bt }}. Can be specified multiple times.
`

const externalIPFlagHelp = `
_ID|NAME_ - ID or name of an existing ExternalIP to attach once the compute
instance reaches RUNNING state. The ExternalIP must already be in ALLOCATED
state; the command fails immediately if it is not. Mutually exclusive with
{{ bt }}--external-ip-attachment{{ bt }}.
`

const attachTimeoutFlagHelp = `
_DURATION_ - Maximum time to wait for the compute instance to become ready
for external IP attachment and for the attachment request to complete when
{{ bt }}--externalip{{ bt }} is provided (e.g. "10m", "30m"). Defaults to 10
minutes.
`
