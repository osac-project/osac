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
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	return &cobra.Command{
		Use:                   "workloadcluster [FLAG...] ID|NAME",
		Aliases:               []string{"workloadclusters", "WorkloadCluster"},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  runner.run,
	}
}

type runnerContext struct{}

func (c *runnerContext) run(cmd *cobra.Command, args []string) (runErr error) {
	ctx := cmd.Context()
	console := terminal.ConsoleFromContext(ctx)
	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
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
	client := privatev1.NewWorkloadClustersClient(conn)
	matched, err := lookup.Find(args[0], "WorkloadCluster", func(filter string, limit int32) ([]*privatev1.WorkloadCluster, error) {
		response, err := client.List(ctx, privatev1.WorkloadClustersListRequest_builder{
			Filter: proto.String(filter), Limit: proto.Int32(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe WorkloadCluster: %w", err)
		}
		return response.GetItems(), nil
	})
	if err != nil {
		return err
	}
	return renderWorkloadCluster(console, matched)
}

func renderWorkloadCluster(w io.Writer, cluster *privatev1.WorkloadCluster) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintf(writer, "ID:\t%s\n", cluster.GetId()); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, "Name:\t%s\n", display(cluster.GetMetadata().GetName())); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, "Types:\t%s\n", strings.Join(formatTypes(cluster.GetSpec().GetClusterTypes()), ", ")); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, "Source Hub:\t%s\n", display(cluster.GetSpec().GetSourceHub().GetName())); err != nil {
		return err
	}
	if err := renderMaaSConfig(writer, cluster); err != nil {
		return err
	}
	if len(cluster.GetStatus().GetConditions()) == 0 && cluster.GetStatus().GetManagedClusterIdentity() == "" {
		if _, err := fmt.Fprintln(writer, "Status:  (not observed)"); err != nil {
			return err
		}
		return writer.Flush()
	}
	if _, err := fmt.Fprintln(writer, "\nStatus:"); err != nil {
		return err
	}
	if identity := cluster.GetStatus().GetManagedClusterIdentity(); identity != "" {
		if _, err := fmt.Fprintf(writer, "  ManagedCluster identity: %s\n", identity); err != nil {
			return err
		}
	}
	conditions := append([]*privatev1.WorkloadClusterCondition(nil), cluster.GetStatus().GetConditions()...)
	sort.Slice(conditions, func(i, j int) bool { return conditions[i].GetType() < conditions[j].GetType() })
	for _, condition := range conditions {
		if _, err := fmt.Fprintf(writer, "  %s: %s (%s) %s\n", condition.GetType(), condition.GetStatus(), condition.GetReason(), condition.GetMessage()); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func formatTypes(types []privatev1.ClusterType) []string {
	result := make([]string, 0, len(types))
	for _, clusterType := range types {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			result = append(result, "MaaS Hub")
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			result = append(result, "MaaS Spoke")
		case privatev1.ClusterType_CLUSTER_TYPE_VMAAS:
			result = append(result, "VMaaS")
		case privatev1.ClusterType_CLUSTER_TYPE_CLAAS:
			result = append(result, "CLaaS")
		default:
			result = append(result, clusterType.String())
		}
	}
	return result
}

func display(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

const shortHelp = `Describe a WorkloadCluster`

const longHelp = `
Display a WorkloadCluster registration, its type-specific configuration, and
observed status.

Examples:

{{ bt 3 }}shell
{{ binary }} describe workloadcluster maas-demo-hub
{{ bt 3 }}
`
