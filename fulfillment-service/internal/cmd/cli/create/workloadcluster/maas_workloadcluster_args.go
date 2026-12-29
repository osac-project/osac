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
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// maasCLIOptions owns MaaS-specific flags and builds the config for either a
// MaaS Hub or a MaaS Spoke. The generic WorkloadCluster command provides the
// shared registration fields and dispatches through this type-specific helper.
type maasCLIOptions struct {
	secret                    string
	maasHub                   string
	managedClusterName        string
	managedClusterLabels      []string
	managedClusterAnnotations []string
	hubAcceptsClient          string
}

func (c *maasCLIOptions) addFlags(flags *pflag.FlagSet) {
	flags.StringVar(&c.secret, "secret", "", "Kubeconfig Secret name for a maas-hub")
	flags.StringVar(&c.maasHub, "maas-hub", "", "MaaS Hub WorkloadCluster name for a spoke")
	flags.StringVar(&c.managedClusterName, "managed-cluster-name", "", "ACM ManagedCluster name (defaults to registration name)")
	flags.StringArrayVar(&c.managedClusterLabels, "managed-cluster-label", nil, "Desired ManagedCluster label (repeatable, key=value; supports ai-grid/* and location)")
	flags.StringArrayVar(&c.managedClusterAnnotations, "managed-cluster-annotation", nil, "Desired ManagedCluster annotation (repeatable, key=value; supports ai-grid/*)")
	flags.StringVar(&c.hubAcceptsClient, "hub-accepts-client", "", "Desired ACM ManagedCluster acceptance: true or false (omitted leaves unchanged)")
}

func (c *maasCLIOptions) applyToSpec(types []privatev1.ClusterType, spec *privatev1.WorkloadClusterSpec) error {
	spokeConfig, err := c.buildTypeConfigs(types)
	if err != nil {
		return err
	}
	if spokeConfig != nil {
		spec.SetMaasSpokeConfig(spokeConfig)
	}
	for _, clusterType := range types {
		if clusterType == privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB {
			spec.SetMaasHubConfig(privatev1.MaasHubConfig_builder{}.Build())
			break
		}
	}
	if c.secret != "" {
		spec.SetSecret(privatev1.SecretLocalReference_builder{Name: c.secret}.Build())
	}
	return nil
}

func (c *maasCLIOptions) buildTypeConfigs(types []privatev1.ClusterType) (*privatev1.MaasSpokeConfig, error) {
	managedLabels, err := parseManagedClusterLabels(c.managedClusterLabels)
	if err != nil {
		return nil, err
	}
	managedAnnotations, err := parseManagedClusterAnnotations(c.managedClusterAnnotations)
	if err != nil {
		return nil, err
	}
	var hubAcceptsClient *bool
	if c.hubAcceptsClient != "" {
		value, err := strconv.ParseBool(c.hubAcceptsClient)
		if err != nil {
			return nil, fmt.Errorf("hub-accepts-client must be true or false")
		}
		hubAcceptsClient = &value
	}
	var hasMaaSHub, hasMaaSSpoke bool
	for _, clusterType := range types {
		hasMaaSHub = hasMaaSHub || clusterType == privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB
		hasMaaSSpoke = hasMaaSSpoke || clusterType == privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE
	}
	if hasMaaSHub && hasMaaSSpoke {
		return nil, fmt.Errorf("types must include only one of maas-hub or maas-spoke")
	}
	for _, clusterType := range types {
		if clusterType == privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB {
			return nil, c.validateHubOptions(managedLabels, managedAnnotations, hubAcceptsClient)
		}
		if clusterType == privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE {
			return c.buildSpokeConfig(managedLabels, managedAnnotations, hubAcceptsClient)
		}
	}
	// Reject MaaS-only options when no MaaS type handled them; otherwise they
	// would be silently ignored beside an unrelated type such as VMaaS.
	if c.hasMaaSOptions(managedLabels, managedAnnotations, hubAcceptsClient) {
		return nil, fmt.Errorf("MaaS-specific flags require a maas-hub or maas-spoke type")
	}
	return nil, nil
}

func (c *maasCLIOptions) validateHubOptions(labels, annotations map[string]string, hubAcceptsClient *bool) error {
	if c.maasHub != "" || c.managedClusterName != "" || len(labels) > 0 || len(annotations) > 0 || hubAcceptsClient != nil {
		return fmt.Errorf("ManagedCluster configuration flags are only supported for maas-spoke")
	}
	if c.secret == "" {
		return fmt.Errorf("secret is required for maas-hub")
	}
	return nil
}

func (c *maasCLIOptions) buildSpokeConfig(labels, annotations map[string]string, hubAcceptsClient *bool) (*privatev1.MaasSpokeConfig, error) {
	if c.secret != "" {
		return nil, fmt.Errorf("secret is only supported for maas-hub")
	}
	if c.maasHub == "" {
		return nil, fmt.Errorf("maas-hub is required for maas-spoke")
	}
	spokeConfig := privatev1.MaasSpokeConfig_builder{
		MaasHub: privatev1.WorkloadClusterLocalReference_builder{Name: c.maasHub}.Build(),
	}.Build()
	managedCluster := privatev1.MaasManagedClusterConfig_builder{Labels: labels, Annotations: annotations}.Build()
	hasManagedClusterConfig := len(labels) > 0 || len(annotations) > 0
	if c.managedClusterName != "" {
		managedCluster.SetName(c.managedClusterName)
		hasManagedClusterConfig = true
	}
	if hubAcceptsClient != nil {
		managedCluster.SetHubAcceptsClient(*hubAcceptsClient)
		hasManagedClusterConfig = true
	}
	if hasManagedClusterConfig {
		spokeConfig.SetManagedCluster(managedCluster)
	}
	return spokeConfig, nil
}

func (c *maasCLIOptions) hasMaaSOptions(labels, annotations map[string]string, hubAcceptsClient *bool) bool {
	return c.secret != "" || c.maasHub != "" || c.managedClusterName != "" ||
		len(labels) > 0 || len(annotations) > 0 || hubAcceptsClient != nil
}

func parseManagedClusterAnnotations(values []string) (map[string]string, error) {
	annotations, err := parseKeyValuePairs(values, "managed-cluster-annotation")
	if err != nil {
		return nil, err
	}
	return annotations, nil
}

func parseManagedClusterLabels(values []string) (map[string]string, error) {
	return parseKeyValuePairs(values, "managed-cluster-label")
}

func parseKeyValuePairs(values []string, flag string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key, labelValue, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%s must use key=value format", flag)
		}
		if _, exists := labels[key]; exists {
			return nil, fmt.Errorf("%s %q was specified more than once", flag, key)
		}
		labels[key] = labelValue
	}
	return labels, nil
}
