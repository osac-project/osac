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

func renderMaaSConfig(w io.Writer, cluster *privatev1.WorkloadCluster) {
	if config := cluster.GetSpec().GetMaasHubConfig(); config != nil {
		fmt.Fprintf(w, "MaaS namespace:\t%s\n", display(config.GetNamespace()))
		fmt.Fprintf(w, "Credential Secret:\t%s\n", display(cluster.GetSpec().GetSecret().GetName()))
	}
	if config := cluster.GetSpec().GetMaasSpokeConfig(); config != nil {
		fmt.Fprintf(w, "MaaS Hub:\t%s\n", display(config.GetMaasHub().GetName()))
		fmt.Fprintf(w, "ManagedCluster:\t%s\n", display(config.GetManagedClusterName()))
		fmt.Fprintf(w, "Role:\t%s\n", formatRole(config.GetRole()))
		fmt.Fprintf(w, "Auto-discovered:\t%t\n", config.GetAutoDiscovered())
		writeLabels(w, config.GetManagedClusterLabels())
	}
}

func writeLabels(w io.Writer, labels map[string]string) {
	if len(labels) == 0 {
		fmt.Fprintln(w, "Desired labels:\t(none)")
		return
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fmt.Fprintln(w, "Desired labels:")
	for _, key := range keys {
		fmt.Fprintf(w, "  %s:\t%s\n", key, labels[key])
	}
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
