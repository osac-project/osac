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

package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// ListCmd creates `osac get models`.
func ListCmd() *cobra.Command { return listCmd() }

// GetCmd creates `osac get model ID`.
func GetCmd() *cobra.Command { return getCmd() }

// CreateCmd creates `osac create model`.
func CreateCmd() *cobra.Command { return createCmd() }

// EditCmd creates `osac edit model`.
func EditCmd() *cobra.Command { return editCmd() }

// DeleteCmd creates `osac delete model ID`.
func DeleteCmd() *cobra.Command { return deleteCmd() }

// PlacementClustersCmd creates `osac get model-placement-clusters`.
func PlacementClustersCmd() *cobra.Command { return placementClustersCmd() }

func listCmd() *cobra.Command {
	var offset, limit int32
	result := &cobra.Command{
		Use:                   "models",
		Short:                 "List MaaS model deployments",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (runErr error) {
			client, ctx, done, err := connect(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(done, &runErr)
			request := publicv1.ModelsListRequest_builder{Offset: proto.Int32(offset)}
			if cmd.Flags().Changed("limit") {
				request.Limit = proto.Int32(limit)
			}
			response, err := client.List(ctx, request.Build())
			if err != nil {
				return fmt.Errorf("failed to list models: %w", err)
			}
			return renderList(cmd.OutOrStdout(), response.GetItems())
		},
	}
	result.Flags().Int32Var(&offset, "offset", 0, "_NUMBER_ - Number of models to skip.")
	result.Flags().Int32Var(&limit, "limit", 0, "_NUMBER_ - Maximum number of models to list.")
	return result
}

func getCmd() *cobra.Command {
	return &cobra.Command{
		Use:                   "model ID",
		Short:                 "Get a MaaS model deployment",
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			client, ctx, done, err := connect(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(done, &runErr)
			response, err := client.Get(ctx, publicv1.ModelsGetRequest_builder{Id: args[0]}.Build())
			if err != nil {
				return fmt.Errorf("failed to get model %q: %w", args[0], err)
			}
			return writeJSON(cmd.OutOrStdout(), response.GetObject())
		},
	}
}

func createCmd() *cobra.Command {
	var filename string
	result := &cobra.Command{
		Use:                   "model -f FILE",
		Short:                 "Create a MaaS model deployment from a JSON object",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (runErr error) {
			if filename == "" {
				return errors.New("--filename is required")
			}
			model := &publicv1.Model{}
			if err := readModel(filename, model); err != nil {
				return err
			}
			client, ctx, done, err := connect(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(done, &runErr)
			response, err := client.Create(ctx, publicv1.ModelsCreateRequest_builder{Object: model}.Build())
			if err != nil {
				return fmt.Errorf("failed to create model: %w", err)
			}
			return writeJSON(cmd.OutOrStdout(), response.GetObject())
		},
	}
	result.Flags().StringVarP(&filename, "filename", "f", "", "_FILE_ - JSON model object to create.")
	return result
}

func editCmd() *cobra.Command {
	var filename, mask string
	var lock bool
	result := &cobra.Command{
		Use:                   "model -f FILE --update-mask PATH[,PATH...]",
		Short:                 "Edit supported settings on a MaaS model deployment",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (runErr error) {
			if filename == "" {
				return errors.New("--filename is required")
			}
			if strings.TrimSpace(mask) == "" {
				return errors.New("--update-mask is required")
			}
			model := &publicv1.Model{}
			if err := readModel(filename, model); err != nil {
				return err
			}
			paths := strings.Split(mask, ",")
			for i := range paths {
				paths[i] = strings.TrimSpace(paths[i])
			}
			fieldMask := &fieldmaskpb.FieldMask{Paths: paths}
			client, ctx, done, err := connect(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(done, &runErr)
			response, err := client.Update(ctx, publicv1.ModelsUpdateRequest_builder{Object: model, UpdateMask: fieldMask, Lock: lock}.Build())
			if err != nil {
				return fmt.Errorf("failed to update model %q: %w", model.GetId(), err)
			}
			return writeJSON(cmd.OutOrStdout(), response.GetObject())
		},
	}
	result.Flags().StringVarP(&filename, "filename", "f", "", "_FILE_ - JSON model object to update.")
	result.Flags().StringVar(&mask, "update-mask", "", "_PATHS_ - Comma-separated list of supported update paths.")
	result.Flags().BoolVar(&lock, "lock", true, "Require the model version in the file to match the current version.")
	return result
}

func deleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:                   "model ID",
		Short:                 "Delete a MaaS model deployment",
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			client, ctx, done, err := connect(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(done, &runErr)
			if _, err := client.Delete(ctx, publicv1.ModelsDeleteRequest_builder{Id: args[0]}.Build()); err != nil {
				return fmt.Errorf("failed to delete model %q: %w", args[0], err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted model %q.\n", args[0])
			return err
		},
	}
}

func placementClustersCmd() *cobra.Command {
	return &cobra.Command{
		Use:                   "model-placement-clusters",
		Short:                 "List eligible AI Grid inference clusters",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (runErr error) {
			connection, ctx, err := dial(cmd)
			if err != nil {
				return err
			}
			defer finishConnection(connection.Close, &runErr)
			names, err := listPlacementClusterNames(ctx, publicv1.NewPlacementClustersClient(connection))
			if err != nil {
				return fmt.Errorf("failed to list placement clusters: %w", err)
			}
			for _, name := range names {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), name); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// listPlacementClusterNames reads every page of placement clusters and returns their unique names, sorted. Several
// placement clusters can share a name, and a model placement only refers to the name.
func listPlacementClusterNames(ctx context.Context, client publicv1.PlacementClustersClient) ([]string, error) {
	var names []string
	for offset := int32(0); ; {
		response, err := client.List(ctx, publicv1.PlacementClustersListRequest_builder{
			Offset: proto.Int32(offset),
		}.Build())
		if err != nil {
			return nil, err
		}
		for _, item := range response.GetItems() {
			names = append(names, item.GetMetadata().GetName())
		}
		offset += response.GetSize()
		if response.GetSize() == 0 || offset >= response.GetTotal() {
			break
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func connect(cmd *cobra.Command) (publicv1.ModelsClient, context.Context, func() error, error) {
	connection, ctx, err := dial(cmd)
	if err != nil {
		return nil, nil, nil, err
	}
	return publicv1.NewModelsClient(connection), ctx, connection.Close, nil
}

func dial(cmd *cobra.Command) (*grpc.ClientConn, context.Context, error) {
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

func finishConnection(done func() error, runErr *error) {
	if err := done(); err != nil {
		*runErr = errors.Join(*runErr, fmt.Errorf("failed to close gRPC connection: %w", err))
	}
}

func readModel(filename string, model *publicv1.Model) error {
	var data []byte
	var err error
	if filename == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(filename) // #nosec G304 -- the CLI caller explicitly selects this local file
	}
	if err != nil {
		return fmt.Errorf("failed to read model file %q: %w", filename, err)
	}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(data, model); err != nil {
		return fmt.Errorf("failed to decode model JSON: %w", err)
	}
	return nil
}

func writeJSON(w io.Writer, message proto.Message) error {
	data, err := (protojson.MarshalOptions{UseProtoNames: true, Indent: "  "}).Marshal(message)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

func renderList(w io.Writer, models []*publicv1.Model) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "ID\tNAME\tSTATUS\tINFERENCE CLUSTERS\tSOURCE"); err != nil {
		return err
	}
	for _, model := range models {
		var clusters []string
		placement := model.GetSpec().GetPlacement()
		if selector := placement.GetLabelSelector(); selector != nil {
			if name := selector.GetMatchLabels()["name"]; name != "" {
				clusters = append(clusters, name)
			}
			for _, expression := range selector.GetMatchExpressions() {
				if expression.GetKey() == "name" && expression.GetOperator() == publicv1.ModelLabelSelectorOperator_MODEL_LABEL_SELECTOR_OPERATOR_IN {
					clusters = append(clusters, expression.GetValues()...)
				}
			}
		}
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", model.GetId(), model.GetMetadata().GetName(), model.GetStatus().GetPhase().String(), strings.Join(clusters, ","), model.GetSpec().GetModel().GetUri()); err != nil {
			return err
		}
	}
	return writer.Flush()
}
