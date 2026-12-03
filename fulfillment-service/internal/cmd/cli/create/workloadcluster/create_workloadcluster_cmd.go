/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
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
	flags.StringVar(&runner.secret, "secret", "", "Kubeconfig Secret name for a maas-hub")
	flags.StringVar(&runner.namespace, "namespace", "", "MaaS namespace on the registered hub")
	flags.StringVar(&runner.maasHub, "maas-hub", "", "MaaS Hub WorkloadCluster name for a spoke")
	flags.StringVar(&runner.role, "role", "", "AI Grid spoke role: ingress, inference, combined")
	flags.StringVar(&runner.managedClusterName, "managed-cluster-name", "", "ACM ManagedCluster name (defaults to registration name)")
	flags.StringArrayVar(&runner.managedClusterLabels, "managed-cluster-label", nil, "Desired ManagedCluster label (repeatable, key=value; supports ai-grid/* and location)")
	return cmd
}

type runnerContext struct {
	name                 string
	sourceHub            string
	types                string
	secret               string
	namespace            string
	maasHub              string
	role                 string
	managedClusterName   string
	managedClusterLabels []string
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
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
	managedClusterLabels, err := parseManagedClusterLabels(c.managedClusterLabels)
	if err != nil {
		return err
	}
	hubConfig, spokeConfig, err := c.buildTypeConfigs(types, managedClusterLabels)
	if err != nil {
		return err
	}
	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	object := privatev1.WorkloadCluster_builder{
		Metadata: privatev1.Metadata_builder{Name: c.name, Tenant: "shared"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:       privatev1.HubLocalReference_builder{Name: c.sourceHub}.Build(),
			ClusterTypes:    types,
			MaasHubConfig:   hubConfig,
			MaasSpokeConfig: spokeConfig,
		}.Build(),
	}.Build()
	if c.secret != "" {
		object.GetSpec().SetSecret(privatev1.SecretLocalReference_builder{Name: c.secret}.Build())
	}
	response, err := privatev1.NewWorkloadClustersClient(conn).Create(ctx,
		privatev1.WorkloadClustersCreateRequest_builder{Object: object}.Build())
	if err != nil {
		return fmt.Errorf("failed to create WorkloadCluster: %w", err)
	}
	console.Infof(ctx, "Created WorkloadCluster `%s`.\n", response.GetObject().GetId())
	return nil
}

func (c *runnerContext) buildTypeConfigs(types []privatev1.ClusterType, managedLabels map[string]string) (
	*privatev1.MaasHubConfig, *privatev1.MaasSpokeConfig, error,
) {
	var hasMaaSHub, hasMaaSSpoke bool
	for _, clusterType := range types {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			hasMaaSHub = true
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			hasMaaSSpoke = true
		}
	}
	if hasMaaSHub && hasMaaSSpoke {
		return nil, nil, fmt.Errorf("types must include only one of maas-hub or maas-spoke")
	}
	if hasMaaSSpoke && c.maasHub == "" {
		return nil, nil, fmt.Errorf("maas-hub is required for maas-spoke")
	}
	if !hasMaaSHub && c.secret != "" {
		return nil, nil, fmt.Errorf("secret is only supported for maas-hub")
	}
	if !hasMaaSHub && c.namespace != "" {
		return nil, nil, fmt.Errorf("namespace is only supported for maas-hub")
	}
	if !hasMaaSSpoke && (c.maasHub != "" || c.role != "" || c.managedClusterName != "" || len(managedLabels) > 0) {
		return nil, nil, fmt.Errorf("maas-hub, role, managed-cluster-name, and managed-cluster-label are only supported for maas-spoke")
	}
	var hubConfig *privatev1.MaasHubConfig
	var spokeConfig *privatev1.MaasSpokeConfig
	for _, clusterType := range types {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			if c.secret == "" || c.namespace == "" {
				return nil, nil, fmt.Errorf("secret and namespace are required for maas-hub")
			}
			hubConfig = privatev1.MaasHubConfig_builder{Namespace: c.namespace}.Build()
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			role, err := parseRole(c.role)
			if err != nil {
				return nil, nil, err
			}
			spokeConfig = privatev1.MaasSpokeConfig_builder{Role: role, ManagedClusterLabels: managedLabels}.Build()
			spokeConfig.SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Name: c.maasHub}.Build())
			if c.managedClusterName != "" {
				spokeConfig.SetManagedClusterName(c.managedClusterName)
			}
		}
	}
	return hubConfig, spokeConfig, nil
}

func parseManagedClusterLabels(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key, labelValue, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("managed-cluster-label must use key=value format")
		}
		if _, exists := labels[key]; exists {
			return nil, fmt.Errorf("managed-cluster-label %q was specified more than once", key)
		}
		labels[key] = labelValue
	}
	return labels, nil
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

func parseRole(value string) (privatev1.AIGridRole, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "inference":
		return privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, nil
	case "ingress":
		return privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, nil
	case "combined":
		return privatev1.AIGridRole_AI_GRID_ROLE_COMBINED, nil
	default:
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED, fmt.Errorf("role must be ingress, inference, or combined")
	}
}
