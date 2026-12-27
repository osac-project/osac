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
	"strings"
	"unicode"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func renderMaaSConfig(w io.Writer, cluster *privatev1.WorkloadCluster) error {
	if config := cluster.GetSpec().GetMaasHubConfig(); config != nil {
		if _, err := fmt.Fprintf(w, "Credential Secret:\t%s\n", display(cluster.GetSpec().GetSecret().GetName())); err != nil {
			return err
		}
	}
	if config := cluster.GetSpec().GetMaasSpokeConfig(); config != nil {
		if _, err := fmt.Fprintf(w, "MaaS Hub:\t%s\n", display(config.GetMaasHub().GetName())); err != nil {
			return err
		}
		managed := config.GetManagedCluster()
		name := managed.GetName()
		if name == "" {
			name = cluster.GetMetadata().GetName()
		}
		if _, err := fmt.Fprintf(w, "ManagedCluster:\t%s\n", display(name)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Role:\t%s\n", formatRole(managed.GetLabels()["ai-grid/role"])); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "Auto-discovered:\t%t\n", config.GetAutoDiscovered()); err != nil {
			return err
		}
		if err := writeKeyValues(w, "Desired labels", managed.GetLabels()); err != nil {
			return err
		}
		if err := writeKeyValues(w, "Desired annotations", managed.GetAnnotations()); err != nil {
			return err
		}
		if managed.HasHubAcceptsClient() {
			_, err := fmt.Fprintf(w, "Hub accepts client:\t%t\n", managed.GetHubAcceptsClient())
			return err
		}
	}
	return nil
}

func writeKeyValues(w io.Writer, title string, values map[string]string) error {
	if len(values) == 0 {
		_, err := fmt.Fprintf(w, "%s:\t(none)\n", title)
		return err
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if _, err := fmt.Fprintf(w, "%s:\n", title); err != nil {
		return err
	}
	for _, key := range keys {
		if _, err := fmt.Fprintf(w, "  %s:\t%s\n", key, escapeControlCharacters(values[key])); err != nil {
			return err
		}
	}
	return nil
}

func escapeControlCharacters(value string) string {
	var escaped strings.Builder
	for _, character := range value {
		if !unicode.IsControl(character) {
			escaped.WriteRune(character)
			continue
		}
		switch character {
		case '\n':
			escaped.WriteString(`\n`)
		case '\r':
			escaped.WriteString(`\r`)
		case '\t':
			escaped.WriteString(`\t`)
		default:
			if character <= 0xff {
				fmt.Fprintf(&escaped, `\x%02x`, character)
			} else if character <= 0xffff {
				fmt.Fprintf(&escaped, `\u%04x`, character)
			} else {
				fmt.Fprintf(&escaped, `\U%08x`, character)
			}
		}
	}
	return escaped.String()
}

func formatRole(role string) string {
	switch role {
	case "inference":
		return "Inference"
	case "ingress":
		return "Ingress"
	case "combined":
		return "Combined"
	default:
		return "Unspecified"
	}
}
