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

func TestMaaSOptionsApplyOnlyToMatchingWorkloadClusterTypes(t *testing.T) {
	maasHub := privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB
	maasSpoke := privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE
	vmaas := privatev1.ClusterType_CLUSTER_TYPE_VMAAS
	tests := []struct {
		name      string
		options   maasCLIOptions
		types     []privatev1.ClusterType
		wantHub   bool
		wantSpoke bool
		wantErr   string
	}{
		{
			name:    "unrelated type without MaaS flags",
			options: maasCLIOptions{},
			types:   []privatev1.ClusterType{vmaas},
		},
		{
			name:    "hub-specific options with MaaS Hub and VMaaS types",
			options: maasCLIOptions{secret: "credentials", namespace: "ai-grid"},
			types:   []privatev1.ClusterType{maasHub, vmaas},
			wantHub: true,
		},
		{
			name:      "spoke-specific options with MaaS spoke type",
			options:   maasCLIOptions{maasHub: "hub", role: "inference", managedClusterLabels: []string{"ai-grid/enabled=true"}},
			types:     []privatev1.ClusterType{maasSpoke},
			wantSpoke: true,
		},
		{
			name:    "MaaS flags without a MaaS type",
			options: maasCLIOptions{role: "inference"},
			types:   []privatev1.ClusterType{vmaas},
			wantErr: "MaaS-specific flags require a maas-hub or maas-spoke type",
		},
		{
			name:    "hub rejects spoke-specific flags",
			options: maasCLIOptions{secret: "credentials", namespace: "ai-grid", role: "inference"},
			types:   []privatev1.ClusterType{maasHub},
			wantErr: "maas-hub, role, managed-cluster-name, and managed-cluster-label are only supported for maas-spoke",
		},
		{
			name:    "spoke rejects hub-specific flags",
			options: maasCLIOptions{secret: "credentials", maasHub: "hub", role: "inference"},
			types:   []privatev1.ClusterType{maasSpoke},
			wantErr: "secret and namespace are only supported for maas-hub",
		},
		{
			name:    "MaaS hub and spoke are mutually exclusive",
			options: maasCLIOptions{},
			types:   []privatev1.ClusterType{maasHub, maasSpoke},
			wantErr: "types must include only one of maas-hub or maas-spoke",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := privatev1.WorkloadClusterSpec_builder{}.Build()
			err := test.options.applyToSpec(test.types, spec)
			if test.wantErr != "" {
				require.EqualError(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.wantHub, spec.GetMaasHubConfig() != nil)
			assert.Equal(t, test.wantSpoke, spec.GetMaasSpokeConfig() != nil)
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
