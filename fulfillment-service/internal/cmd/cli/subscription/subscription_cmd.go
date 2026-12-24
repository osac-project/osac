/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"sigs.k8s.io/yaml"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/rendering"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Output formats of the list and get commands.
const (
	outputFormatTable = "table"
	outputFormatJSON  = "json"
	outputFormatYAML  = "yaml"
)

var outputFormats = []string{outputFormatTable, outputFormatJSON, outputFormatYAML}

func checkOutputFormat(format string) error {
	if !slices.Contains(outputFormats, format) {
		return fmt.Errorf("unknown output format '%s', should be '%s'", format, strings.Join(outputFormats, "', '"))
	}
	return nil
}

// ListCmd creates `osac get subscriptions`.
func ListCmd() *cobra.Command { return listCmd() }

// GetCmd creates `osac get subscription ID`.
func GetCmd() *cobra.Command { return getCmd() }

// CreateCmd creates `osac create subscription`.
func CreateCmd() *cobra.Command { return createCmd() }

// EditCmd creates `osac edit subscription`.
func EditCmd() *cobra.Command { return editCmd() }

// DeleteCmd creates `osac delete subscription ID`.
func DeleteCmd() *cobra.Command { return deleteCmd() }

func listCmd() *cobra.Command {
	var offset, limit int32
	var filter, order, format string
	result := &cobra.Command{Use: "subscriptions", Short: "List MaaS subscriptions", DisableFlagsInUseLine: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkOutputFormat(format); err != nil {
				return err
			}
			conn, ctx, err := connect(cmd)
			if err != nil {
				return err
			}
			defer conn.Close()
			client := publicv1.NewSubscriptionsClient(conn)
			request := &publicv1.SubscriptionsListRequest{Offset: proto.Int32(offset)}
			if cmd.Flags().Changed("limit") {
				request.Limit = proto.Int32(limit)
			}
			if filter := tenantFilter(config.TenantFromContext(ctx), filter); filter != "" {
				request.Filter = proto.String(filter)
			}
			if order != "" {
				request.Order = proto.String(order)
			}
			response, err := client.List(ctx, request)
			if err != nil {
				return fmt.Errorf("failed to list subscriptions: %w", err)
			}
			switch format {
			case outputFormatJSON:
				return writeJSONList(cmd.OutOrStdout(), response.GetItems())
			case outputFormatYAML:
				return writeYAMLList(cmd.OutOrStdout(), response.GetItems())
			default:
				return renderTable(ctx, cmd, conn, response.GetItems())
			}
		},
	}
	result.Flags().Int32Var(&offset, "offset", 0, "_NUMBER_ - Number of subscriptions to skip.")
	result.Flags().Int32Var(&limit, "limit", 0, "_NUMBER_ - Maximum number of subscriptions to list.")
	result.Flags().StringVar(&filter, "filter", "", "_CEL_ - CEL expression used to filter subscriptions.")
	result.Flags().StringVar(&order, "order", "", "_FIELD_ - Sort by id, -id, priority, -priority, metadata.name, or -metadata.name.")
	result.Flags().StringVarP(&format, "output", "o", outputFormatTable, "_FORMAT_ - Output format: table, json or yaml.")
	return result
}

func getCmd() *cobra.Command {
	var format string
	// The ID of a subscription is always its name, so either one finds it.
	result := &cobra.Command{Use: "subscription ID|NAME", Short: "Get a MaaS subscription", DisableFlagsInUseLine: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutputFormat(format); err != nil {
				return err
			}
			conn, ctx, err := connect(cmd)
			if err != nil {
				return err
			}
			defer conn.Close()
			response, err := publicv1.NewSubscriptionsClient(conn).Get(ctx, &publicv1.SubscriptionsGetRequest{Id: args[0]})
			if err != nil {
				return fmt.Errorf("failed to get subscription %q: %w", args[0], err)
			}
			switch format {
			case outputFormatTable:
				return renderTable(ctx, cmd, conn, []*publicv1.Subscription{response.GetObject()})
			case outputFormatYAML:
				return writeYAML(cmd.OutOrStdout(), response)
			default:
				return writeJSON(cmd.OutOrStdout(), response)
			}
		},
	}
	// JSON stays the default, because it includes the policies and model
	// registrations of the response.
	result.Flags().StringVarP(&format, "output", "o", outputFormatJSON, "_FORMAT_ - Output format: json, yaml or table.")
	return result
}

func createCmd() *cobra.Command {
	var filename string
	result := &cobra.Command{Use: "subscription -f FILE", Short: "Create a MaaS subscription from a JSON object", DisableFlagsInUseLine: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if filename == "" {
				return errors.New("--filename is required")
			}
			object := &publicv1.Subscription{}
			if err := readSubscription(filename, object); err != nil {
				return err
			}
			conn, ctx, err := connect(cmd)
			if err != nil {
				return err
			}
			defer conn.Close()
			client := publicv1.NewSubscriptionsClient(conn)
			response, err := client.Create(ctx, &publicv1.SubscriptionsCreateRequest{Object: object})
			if err != nil {
				return fmt.Errorf("failed to create subscription: %w", err)
			}
			return writeJSON(cmd.OutOrStdout(), response)
		},
	}
	result.Flags().StringVarP(&filename, "filename", "f", "", "_FILE_ - JSON subscription object to create.")
	return result
}

func editCmd() *cobra.Command {
	var filename, mask string
	var lock bool
	result := &cobra.Command{Use: "subscription -f FILE --update-mask PATH[,PATH...]", Short: "Edit a MaaS subscription", DisableFlagsInUseLine: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if filename == "" {
				return errors.New("--filename is required")
			}
			if strings.TrimSpace(mask) == "" {
				return errors.New("--update-mask is required")
			}
			object := &publicv1.Subscription{}
			if err := readSubscription(filename, object); err != nil {
				return err
			}
			paths := strings.Split(mask, ",")
			for i := range paths {
				paths[i] = strings.TrimSpace(paths[i])
			}
			fieldMask, err := fieldmaskpb.New(object, paths...)
			if err != nil {
				return fmt.Errorf("invalid update mask: %w", err)
			}
			conn, ctx, err := connect(cmd)
			if err != nil {
				return err
			}
			defer conn.Close()
			client := publicv1.NewSubscriptionsClient(conn)
			response, err := client.Update(ctx, &publicv1.SubscriptionsUpdateRequest{Object: object, UpdateMask: fieldMask, Lock: lock})
			if err != nil {
				return fmt.Errorf("failed to update subscription %q: %w", object.GetId(), err)
			}
			return writeJSON(cmd.OutOrStdout(), response.GetObject())
		},
	}
	result.Flags().StringVarP(&filename, "filename", "f", "", "_FILE_ - JSON subscription object to update.")
	result.Flags().StringVar(&mask, "update-mask", "", "_PATHS_ - Comma-separated list of supported update paths.")
	result.Flags().BoolVar(&lock, "lock", true, "Require metadata.version in the file to match the current version.")
	return result
}

func deleteCmd() *cobra.Command {
	result := &cobra.Command{Use: "subscription ID", Short: "Delete a MaaS subscription", DisableFlagsInUseLine: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			conn, ctx, err := connect(cmd)
			if err != nil {
				return err
			}
			defer conn.Close()
			client := publicv1.NewSubscriptionsClient(conn)
			response, err := client.Delete(ctx, &publicv1.SubscriptionsDeleteRequest{Id: args[0]})
			if err != nil {
				return fmt.Errorf("failed to delete subscription %q: %w", args[0], err)
			}
			return writeJSON(cmd.OutOrStdout(), response.GetObject())
		},
	}
	return result
}

func connect(cmd *cobra.Command) (*grpc.ClientConn, context.Context, error) {
	ctx := cmd.Context()
	settings := config.SettingsFromContext(ctx)
	if !settings.Armed() {
		return nil, nil, errors.New("there is no configuration, run the 'login' command")
	}
	connection, err := settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	return connection, ctx, nil
}

// renderTable renders subscriptions with the declarative table layout used by
// the generic get command.
func renderTable(ctx context.Context, cmd *cobra.Command, conn *grpc.ClientConn, items []*publicv1.Subscription) error {
	logger := logging.LoggerFromContext(ctx)
	helper, err := reflection.NewHelper().
		SetLogger(logger).
		SetConnection(conn).
		AddPackages(config.SettingsFromContext(ctx).Packages()).
		SetTenantFunc(config.TenantFromContext).
		SetProjectFunc(config.ProjectFromContext).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create reflection tool: %w", err)
	}
	renderer, err := rendering.NewTableRenderer().
		SetLogger(logger).
		SetHelper(helper).
		SetWriter(cmd.OutOrStdout()).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create table renderer: %w", err)
	}
	return renderer.Render(ctx, items)
}

// tenantFilter scopes a list filter to the selected Tenant. Subscriptions are
// stored in the shared tenant, so the Tenant is spec.organization.id rather
// than metadata.tenant.
func tenantFilter(tenant, filter string) string {
	if tenant == "" {
		return filter
	}
	result := fmt.Sprintf("this.spec.organization.id == %q", tenant)
	if filter != "" {
		result = fmt.Sprintf("%s && (%s)", result, filter)
	}
	return result
}

// readSubscription decodes a Subscription, either bare or inside the "object"
// field of a response that get or create printed.
func readSubscription(filename string, object *publicv1.Subscription) error {
	var data []byte
	var err error
	if filename == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(filename)
	} // #nosec G304 -- CLI caller explicitly selects this local file
	if err != nil {
		return fmt.Errorf("failed to read subscription file %q: %w", filename, err)
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) == nil {
		// A Subscription has no "object" field, so its presence marks a response.
		if inner, ok := envelope["object"]; ok {
			data = inner
		}
	}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(data, object); err != nil {
		return fmt.Errorf("failed to decode subscription JSON: %w", err)
	}
	return nil
}

var marshalOptions = protojson.MarshalOptions{UseProtoNames: true, Indent: "  "}

func writeJSON(w io.Writer, message proto.Message) error {
	data, err := marshalOptions.Marshal(message)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

func writeYAML(w io.Writer, message proto.Message) error {
	data, err := marshalOptions.Marshal(message)
	if err != nil {
		return err
	}
	data, err = yaml.JSONToYAML(data)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// listJSON encodes the items as a JSON array.
func listJSON(items []*publicv1.Subscription) ([]byte, error) {
	values := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		data, err := marshalOptions.Marshal(item)
		if err != nil {
			return nil, err
		}
		values = append(values, data)
	}
	return json.MarshalIndent(values, "", "  ")
}

func writeJSONList(w io.Writer, items []*publicv1.Subscription) error {
	data, err := listJSON(items)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

func writeYAMLList(w io.Writer, items []*publicv1.Subscription) error {
	data, err := listJSON(items)
	if err != nil {
		return err
	}
	data, err = yaml.JSONToYAML(data)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
