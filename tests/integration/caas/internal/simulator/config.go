// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package simulator

import (
	"fmt"
	"slices"

	"k8s.io/client-go/rest"
)

// Config supplies the connection and native namespace scopes.
type Config struct {
	RESTConfig           *rest.Config
	AgentNamespaces      []string
	SettingsNamespace    string
	Metal3Namespace      string
	DefaultIngressDomain string
}

// validate requires a connection and namespace scopes.
// Run checks these settings before opening clients or starting controllers.
func (c Config) validate() error {
	if c.RESTConfig == nil || c.SettingsNamespace == "" || len(c.AgentNamespaces) == 0 {
		return fmt.Errorf("cluster connection, settings namespace and Agent namespaces are required")
	}

	if slices.Contains(c.AgentNamespaces, "") {
		return fmt.Errorf("empty Agent namespace")
	}

	if c.Metal3Namespace == "" {
		return fmt.Errorf("Metal3 inventory namespace is required")
	}

	return nil
}

// releaseVersions builds synthetic registry metadata for release and architecture tags.
func releaseVersions() map[string]string {
	images := make(map[string]string)
	architectures := []string{"multi", "x86_64", "aarch64", "ppc64le", "s390x"}

	for series, maxPatch := range map[string]int{
		"4.17": 62,
		"4.18": 64,
		"4.19": 61,
		"4.20": 52,
		"4.21": 48,
		"4.22": 28,
		"5.0":  7,
	} {
		for patch := range maxPatch + 1 {
			version := fmt.Sprintf("%s.%d", series, patch)

			for _, arch := range architectures {
				image := fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-%s", version, arch)
				images[image] = version
			}
		}
	}

	return images
}
