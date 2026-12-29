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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"gopkg.in/yaml.v3"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/baremetalinstance"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/baremetalinstancecatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/baremetalinstancetype"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/cluster"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/clustercatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/clusterversion"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/computeinstance"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/computeinstancecatalogitem"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/diskimage"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/externalip"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/externalipattachment"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fabricdomain"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/hub"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/identityprovider"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/instancetype"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/natgateway"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/role"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/rolebinding"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/secret"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/securitygroup"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/storagebackend"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/storagetier"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/subnet"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/tenant"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/virtualnetwork"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/workloadcluster"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/help"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "create [FLAG...] -f FILE",
		DisableFlagsInUseLine: true,
		Short:                 shortHelp,
		Long:                  longHelp,
		RunE:                  runner.run,
	}
	result.AddCommand(baremetalinstance.Cmd())
	result.AddCommand(baremetalinstancecatalogitem.Cmd())
	result.AddCommand(help.MarkPrivateAPI(baremetalinstancetype.Cmd()))
	result.AddCommand(cluster.Cmd())
	result.AddCommand(clustercatalogitem.Cmd())
	result.AddCommand(help.MarkPrivateAPI(clusterversion.Cmd()))
	result.AddCommand(computeinstance.Cmd())
	result.AddCommand(computeinstancecatalogitem.Cmd())
	result.AddCommand(delegatedAccessCommand())
	result.AddCommand(diskimage.Cmd())
	result.AddCommand(externalip.Cmd())
	result.AddCommand(externalipattachment.Cmd())
	result.AddCommand(fabricdomain.Cmd())
	result.AddCommand(help.MarkPrivateAPI(hub.Cmd()))
	result.AddCommand(identityprovider.Cmd())
	result.AddCommand(help.MarkPrivateAPI(instancetype.Cmd()))
	result.AddCommand(natgateway.Cmd())
	result.AddCommand(role.Cmd())
	result.AddCommand(rolebinding.Cmd())
	result.AddCommand(virtualnetwork.Cmd())
	result.AddCommand(subnet.Cmd())
	result.AddCommand(secret.Cmd())
	result.AddCommand(securitygroup.Cmd())
	result.AddCommand(help.MarkPrivateAPI(tenant.Cmd()))
	result.AddCommand(help.MarkPrivateAPI(storagebackend.Cmd()))
	result.AddCommand(help.MarkPrivateAPI(storagetier.Cmd()))
	result.AddCommand(help.MarkPrivateAPI(workloadcluster.Cmd()))
	flags := result.Flags()
	flags.StringVarP(
		&runner.args.file,
		"filename",
		"f",
		"",
		filenameFlagHelp,
	)
	return result
}

type runnerContext struct {
	args struct {
		file string
	}
	logger   *slog.Logger
	console  *terminal.Console
	settings *config.Settings
	conn     config.TenantConnection
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	// Get the context:
	ctx := cmd.Context()

	// Get the logger and console:
	c.logger = logging.LoggerFromContext(ctx)
	c.console = terminal.ConsoleFromContext(ctx)

	// Get the configuration:
	c.settings = config.SettingsFromContext(ctx)
	if !c.settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	// Create the gRPC connection from the configuration:
	var err error
	c.conn, err = c.settings.ConnectForTenant(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer c.conn.Close()

	// Create the reflection helper:
	helper, err := reflection.NewHelper().
		SetLogger(c.logger).
		SetConnection(c.conn).
		AddPackages(c.settings.PackagesForTenant(ctx)).
		SetTenantFunc(config.TenantFromContext).
		SetProjectFunc(config.ProjectFromContext).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create reflection tool: %w", err)
	}

	// Check the flags:
	if c.args.file == "" {
		return fmt.Errorf("it is mandatory to specify the input file with the '--filename' or '-f' options")
	}

	// Open the input:
	var reader io.ReadCloser
	if c.args.file == "-" {
		reader = os.Stdin
	} else {
		reader, err = os.Open(c.args.file)
		if err != nil {
			return fmt.Errorf("failed to open the file '%s': %w", c.args.file, err)
		}
		defer func() {
			reader.Close()
			if err != nil {
				c.logger.LogAttrs(
					ctx,
					slog.LevelError,
					"Failed to close file",
					slog.String("file", c.args.file),
					slog.Any("error", err),
				)
			}
		}()
	}

	// Convert the input to a list of objects, and then create them:
	objects, err := c.decodeObjects(reader)
	if err != nil {
		return err
	}
	tenant := config.TenantFromContext(ctx)
	project := config.ProjectFromContext(ctx)

	if target := config.DelegatedTenantFromContext(ctx); target != "" {
		if err := validateDelegatedInput(helper, objects, target, project); err != nil {
			return err
		}
	}

	// Pre-validate all objects for project conflicts before creating any object.
	// This prevents partial application when a conflict is detected at index > 0.
	if project != "" {
		for i, object := range objects {
			objectDesc := object.ProtoReflect().Descriptor()
			objectType := string(objectDesc.FullName())
			objectHelper := helper.Lookup(objectType)
			if objectHelper == nil {
				return fmt.Errorf("input object at index %d is of an unknown type '%s'", i, objectType)
			}
			if objectHelper.IsProjectScoped() {
				fileProject := objectHelper.GetProject(object)
				if fileProject != "" && fileProject != project {
					return fmt.Errorf(
						"input object at index %d has metadata.project '%s' which "+
							"conflicts with the --project flag value '%s'",
						i, fileProject, project,
					)
				}
			}
		}
	}

	for i, object := range objects {
		objectDesc := object.ProtoReflect().Descriptor()
		objectType := string(objectDesc.FullName())
		objectHelper := helper.Lookup(objectType)
		if objectHelper == nil {
			return fmt.Errorf("input object at index %d is of an unknown type '%s'", i, objectType)
		}
		if tenant != "" && objectHelper.IsTenantScoped() {
			objectHelper.SetTenant(object, tenant)
		}
		if project != "" && objectHelper.IsProjectScoped() {
			objectHelper.SetProject(object, project)
		}
		object, err = objectHelper.Create(ctx, object)
		if err != nil {
			return fmt.Errorf("failed to create object at index %d: %w", i, err)
		}
		objectSingular := objectHelper.Singular()
		objectId := objectHelper.GetId(object)
		objectName := objectHelper.GetName(object)
		if objectName != "" {
			c.console.Infof(
				ctx,
				"Created %s with name '%s' and identifier '%s'.\n",
				objectSingular, objectName, objectId,
			)
		} else {
			c.console.Infof(
				ctx,
				"Created %s with identifier '%s'.\n",
				objectSingular, objectId,
			)
		}
	}

	return nil
}

// Reject a conflicting tenant anywhere in the batch instead of overwriting it.
func validateDelegatedInput(helper reflection.Helper, objects []proto.Message, target, project string) error {
	for i, obj := range objects {
		h := helper.Lookup(string(obj.ProtoReflect().Descriptor().FullName()))
		if h == nil || !delegation.Supported(string(h.ServiceName()), "Create") {
			return fmt.Errorf("unsupported delegated object at index %d", i)
		}
		if t := h.GetTenant(obj); t != "" && t != target {
			return fmt.Errorf("tenant at index %d conflicts with --as-tenant", i)
		}
		if project == "" && h.GetProject(obj) == "" {
			return fmt.Errorf("delegated create requires a project at index %d", i)
		}
	}
	return nil
}

// decode reads the given input, which may contain multiple YAML or JSON documents, each of them being a single object
// or alist, and returns the corresponding list of protocol buffers messages
func (c *runnerContext) decodeObjects(input io.Reader) (result []proto.Message, err error) {
	// Parse the input file assuming it is a YAML file. As JSON is a subset of YAML, this will also work for JSON.
	decoder := yaml.NewDecoder(input)
	var items []any
	for {
		var item any
		err = decoder.Decode(&item)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return
		}
		items = append(items, item)
	}

	// Items may be a single object or a list of objects. Those that are a list need to be converted to single
	// objects.
	list := make([]any, 0, len(items))
	for _, item := range items {
		switch item := item.(type) {
		case []any:
			list = append(list, item...)
		default:
			list = append(list, item)
		}
	}

	// We assume that input objects are protocol buffers any objects, and we need to convert them to the
	// appropriate type.
	objects := make([]proto.Message, len(list))
	for i, item := range list {
		var data []byte
		data, err = json.Marshal(item)
		if err != nil {
			err = fmt.Errorf("failed to convert item at index %d to JSON: %w", i, err)
			return
		}
		value := &anypb.Any{}
		err = protojson.Unmarshal(data, value)
		if err != nil {
			err = fmt.Errorf(
				"failed to unmarshal item at index %d to a protocol buffers any: %w",
				i, err,
			)
			return
		}
		var object proto.Message
		object, err = value.UnmarshalNew()
		if err != nil {
			err = fmt.Errorf(
				"failed to unmarshal object at index %d to a protocol buffers object: %w",
				i, err,
			)
			return
		}
		objects[i] = object
	}

	result = objects
	return
}

const shortHelp = `Create objects`

const longHelp = `
Create objects from a YAML or JSON file. The input file must contain one or more objects encoded as protocol buffers
{{ bt }}Any{{ bt }} messages, which include the {{ bt }}@type{{ bt }} field to identify the object type.

To create an object from a file:

{{ bt 3 }}shell
{{ binary }} create -f my-cluster.yaml
{{ bt 3 }}

To read the object from standard input:

{{ bt 3 }}shell
cat my-cluster.yaml | {{ binary }} create -f -
{{ bt 3 }}

The input file can contain multiple documents separated by {{ bt }}---{{ bt }}, and each document can be a single object
or a list of objects. All objects are created in order.

There are also subcommands for creating specific types of objects with dedicated flags instead of a file. Use {{ bt
}}--help{{ bt }} on any subcommand for details.
`

const filenameFlagHelp = `
_FILE_ - Name of the file containing the object to create. Use {{ bt }}-{{ bt }} to read from standard input.
`
