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
	"io"
	"sort"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func renderMaaSConfig(w io.Writer, cluster *privatev1.WorkloadCluster) error {
	if config := cluster.GetSpec().GetMaasHubConfig(); config != nil {
		if _, err := fmt.Fprintf(w, "MaaS namespace:\t%s\n", display(config.GetNamespace())); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Credential Secret:\t%s\n", display(cluster.GetSpec().GetSecret().GetName())); err != nil {
			return err
		}
	}
	if config := cluster.GetSpec().GetMaasSpokeConfig(); config != nil {
		if _, err := fmt.Fprintf(w, "MaaS Hub:\t%s\n", display(config.GetMaasHub().GetName())); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "ManagedCluster:\t%s\n", display(config.GetManagedClusterName())); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Role:\t%s\n", formatRole(config.GetRole())); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Auto-discovered:\t%t\n", config.GetAutoDiscovered()); err != nil {
			return err
		}
		return writeLabels(w, config.GetManagedClusterLabels())
	}
	return nil
}

func writeLabels(w io.Writer, labels map[string]string) error {
	if len(labels) == 0 {
		_, err := fmt.Fprintln(w, "Desired labels:\t(none)")
		return err
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if _, err := fmt.Fprintln(w, "Desired labels:"); err != nil {
		return err
	}
	for _, key := range keys {
		if _, err := fmt.Fprintf(w, "  %s:\t%s\n", key, labels[key]); err != nil {
			return err
		}
	}
	return nil
}

func formatRole(role privatev1.AIGridRole) string {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE:
		return "Inference"
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return "Ingress"
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return "Combined"
	default:
		return "Unspecified"
	}
}
