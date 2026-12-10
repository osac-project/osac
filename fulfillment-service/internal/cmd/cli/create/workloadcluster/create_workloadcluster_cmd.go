/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	cmd := &cobra.Command{
		Use:                   "workloadcluster",
		Aliases:               []string{string(proto.MessageName((*privatev1.WorkloadCluster)(nil))), "workload-cluster", "WorkloadCluster"},
		Short:                 "Register a workload cluster",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := cmd.Flags()
	flags.StringVar(&runner.name, "name", "", "Registration name")
	flags.StringVar(&runner.sourceHub, "source-hub", "", "OSAC Hub name where the registration is projected")
	flags.StringVar(&runner.types, "types", "", "Comma-separated types: maas-hub, maas-spoke, vmaas, claas")
	runner.maas.addFlags(flags)
	return cmd
}

type runnerContext struct {
	name      string
	sourceHub string
	types     string
	maas      maasCLIOptions
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) (runErr error) {
	ctx := cmd.Context()
	console := terminal.ConsoleFromContext(ctx)
	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}
	if c.name == "" || c.sourceHub == "" || c.types == "" {
		return fmt.Errorf("name, source-hub, and types are required")
	}

	types, err := parseTypes(c.types)
	if err != nil {
		return err
	}
	spec := privatev1.WorkloadClusterSpec_builder{
		SourceHub:    privatev1.HubLocalReference_builder{Name: c.sourceHub}.Build(),
		ClusterTypes: types,
	}.Build()
	if err := c.maas.applyToSpec(types, spec); err != nil {
		return err
	}
	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			runErr = errors.Join(runErr, fmt.Errorf("close gRPC connection: %w", closeErr))
		}
	}()

	object := privatev1.WorkloadCluster_builder{
		Metadata: privatev1.Metadata_builder{Name: c.name, Tenant: "shared"}.Build(),
		Spec:     spec,
	}.Build()
	response, err := privatev1.NewWorkloadClustersClient(conn).Create(ctx,
		privatev1.WorkloadClustersCreateRequest_builder{Object: object}.Build())
	if err != nil {
		return fmt.Errorf("failed to create WorkloadCluster: %w", err)
	}
	console.Infof(ctx, "Created WorkloadCluster `%s`.\n", response.GetObject().GetId())
	return nil
}

func parseTypes(value string) ([]privatev1.ClusterType, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("at least one workload cluster type is required")
	}
	var result []privatev1.ClusterType
	seen := make(map[privatev1.ClusterType]bool)
	for _, item := range strings.Split(value, ",") {
		var clusterType privatev1.ClusterType
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "maas-hub":
			clusterType = privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB
		case "maas-spoke":
			clusterType = privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE
		case "vmaas":
			clusterType = privatev1.ClusterType_CLUSTER_TYPE_VMAAS
		case "claas":
			clusterType = privatev1.ClusterType_CLUSTER_TYPE_CLAAS
		default:
			return nil, fmt.Errorf("unknown workload cluster type %q", strings.TrimSpace(item))
		}
		if seen[clusterType] {
			return nil, fmt.Errorf("workload cluster type %q was specified more than once", strings.TrimSpace(item))
		}
		seen[clusterType] = true
		result = append(result, clusterType)
	}
	return result, nil
}
