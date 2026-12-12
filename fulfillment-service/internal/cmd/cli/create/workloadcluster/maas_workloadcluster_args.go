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

	"github.com/spf13/pflag"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// maasCLIOptions owns MaaS-specific flags and builds the config for either a
// MaaS Hub or a MaaS Spoke. The generic WorkloadCluster command provides the
// shared registration fields and dispatches through this type-specific helper.
type maasCLIOptions struct {
	secret               string
	namespace            string
	maasHub              string
	role                 string
	managedClusterName   string
	managedClusterLabels []string
}

func (c *maasCLIOptions) addFlags(flags *pflag.FlagSet) {
	flags.StringVar(&c.secret, "secret", "", "Kubeconfig Secret name for a maas-hub")
	flags.StringVar(&c.namespace, "namespace", "", "MaaS namespace on the registered hub")
	flags.StringVar(&c.maasHub, "maas-hub", "", "MaaS Hub WorkloadCluster name for a spoke")
	flags.StringVar(&c.role, "role", "", "AI Grid spoke role: ingress, inference, combined")
	flags.StringVar(&c.managedClusterName, "managed-cluster-name", "", "ACM ManagedCluster name (defaults to registration name)")
	flags.StringArrayVar(&c.managedClusterLabels, "managed-cluster-label", nil, "Desired ManagedCluster label (repeatable, key=value; supports ai-grid/* and location)")
}

func (c *maasCLIOptions) applyToSpec(types []privatev1.ClusterType, spec *privatev1.WorkloadClusterSpec) error {
	hubConfig, spokeConfig, err := c.buildTypeConfigs(types)
	if err != nil {
		return err
	}
	if hubConfig != nil {
		spec.SetMaasHubConfig(hubConfig)
	}
	if spokeConfig != nil {
		spec.SetMaasSpokeConfig(spokeConfig)
	}
	if c.secret != "" {
		spec.SetSecret(privatev1.SecretLocalReference_builder{Name: c.secret}.Build())
	}
	return nil
}

func (c *maasCLIOptions) buildTypeConfigs(types []privatev1.ClusterType) (
	*privatev1.MaasHubConfig, *privatev1.MaasSpokeConfig, error,
) {
	managedLabels, err := parseManagedClusterLabels(c.managedClusterLabels)
	if err != nil {
		return nil, nil, err
	}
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
	var hubConfig *privatev1.MaasHubConfig
	var spokeConfig *privatev1.MaasSpokeConfig
	for _, clusterType := range types {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			if c.maasHub != "" || c.role != "" || c.managedClusterName != "" || len(managedLabels) > 0 {
				return nil, nil, fmt.Errorf("maas-hub, role, managed-cluster-name, and managed-cluster-label are only supported for maas-spoke")
			}
			if c.secret == "" || c.namespace == "" {
				return nil, nil, fmt.Errorf("secret and namespace are required for maas-hub")
			}
			hubConfig = privatev1.MaasHubConfig_builder{Namespace: c.namespace}.Build()
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			if c.secret != "" || c.namespace != "" {
				return nil, nil, fmt.Errorf("secret and namespace are only supported for maas-hub")
			}
			if c.maasHub == "" {
				return nil, nil, fmt.Errorf("maas-hub is required for maas-spoke")
			}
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
	hasMaaSType := hasMaaSHub || hasMaaSSpoke
	hasMaaSOptions := c.secret != "" || c.namespace != "" || c.maasHub != "" || c.role != "" ||
		c.managedClusterName != "" || len(managedLabels) > 0
	// Reject MaaS-only options when no MaaS type handled them; otherwise they
	// would be silently ignored beside an unrelated type such as VMaaS.
	if !hasMaaSType && hasMaaSOptions {
		return nil, nil, fmt.Errorf("MaaS-specific flags require a maas-hub or maas-spoke type")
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
