/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestWorkloadClusterReferenceFlagsDocumentNameOnly(t *testing.T) {
	command := Cmd()
	for name, expected := range map[string]string{
		"source-hub": "OSAC Hub name where the registration is projected",
		"secret":     "Kubeconfig Secret name for a maas-hub",
		"maas-hub":   "MaaS Hub WorkloadCluster name for a spoke",
	} {
		flag := command.Flags().Lookup(name)
		require.NotNil(t, flag)
		assert.Equal(t, expected, flag.Usage)
	}
}

func TestParseTypes(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []privatev1.ClusterType
		wantErr string
	}{
		{
			name:  "MaaS Hub with another type",
			input: "maas-hub, vmaas",
			want:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB, privatev1.ClusterType_CLUSTER_TYPE_VMAAS},
		},
		{
			name:  "MaaS spoke",
			input: "maas-spoke",
			want:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
		},
		{name: "empty", wantErr: "at least one workload cluster type is required"},
		{name: "unknown", input: "unknown", wantErr: `unknown workload cluster type "unknown"`},
		{name: "duplicate", input: "maas-hub,maas-hub", wantErr: `workload cluster type "maas-hub" was specified more than once`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseTypes(test.input)
			if test.wantErr != "" {
				require.EqualError(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}
}

func TestParseRole(t *testing.T) {
	for input, want := range map[string]privatev1.AIGridRole{
		"inference": privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
		"ingress":   privatev1.AIGridRole_AI_GRID_ROLE_INGRESS,
		"combined":  privatev1.AIGridRole_AI_GRID_ROLE_COMBINED,
	} {
		t.Run(input, func(t *testing.T) {
			got, err := parseRole(input)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
	_, err := parseRole("hub")
	require.EqualError(t, err, "role must be ingress, inference, or combined")
}

func TestParseManagedClusterLabels(t *testing.T) {
	labels, err := parseManagedClusterLabels([]string{"ai-grid/enabled=true", "location=us-west", "ai-grid/site=dc1"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"ai-grid/enabled": "true", "location": "us-west", "ai-grid/site": "dc1",
	}, labels)

	_, err = parseManagedClusterLabels([]string{"ai-grid/enabled"})
	require.EqualError(t, err, "managed-cluster-label must use key=value format")
	_, err = parseManagedClusterLabels([]string{"location=west", "location=east"})
	require.EqualError(t, err, `managed-cluster-label "location" was specified more than once`)
}
