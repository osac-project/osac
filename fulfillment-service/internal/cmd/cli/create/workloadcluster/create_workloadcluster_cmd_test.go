/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"strconv"
	"testing"

	"github.com/spf13/pflag"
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
		wantSpoke bool
		wantHub   bool
		wantErr   string
	}{
		{
			name:    "unrelated type without MaaS flags",
			options: maasCLIOptions{},
			types:   []privatev1.ClusterType{vmaas},
		},
		{
			name:    "MaaS Hub with VMaaS type",
			options: maasCLIOptions{secret: "credentials"},
			types:   []privatev1.ClusterType{maasHub, vmaas},
			wantHub: true,
		},
		{
			name: "spoke-specific options with MaaS spoke type",
			options: maasCLIOptions{
				maasHub: "hub", managedClusterLabels: []string{"ai-grid/enabled=true", "ai-grid/role=inference"},
				managedClusterAnnotations: []string{"ai-grid/site-name=west"}, hubAcceptsClient: "false",
			},
			types:     []privatev1.ClusterType{maasSpoke},
			wantSpoke: true,
		},
		{
			name:    "MaaS flags without a MaaS type",
			options: maasCLIOptions{managedClusterLabels: []string{"ai-grid/role=inference"}},
			types:   []privatev1.ClusterType{vmaas},
			wantErr: "MaaS-specific flags require a maas-hub or maas-spoke type",
		},
		{
			name:    "hub rejects spoke-specific flags",
			options: maasCLIOptions{secret: "credentials", managedClusterLabels: []string{"ai-grid/role=inference"}},
			types:   []privatev1.ClusterType{maasHub},
			wantErr: "ManagedCluster configuration flags are only supported for maas-spoke",
		},
		{
			name:    "spoke rejects hub-specific flags",
			options: maasCLIOptions{secret: "credentials", maasHub: "hub"},
			types:   []privatev1.ClusterType{maasSpoke},
			wantErr: "secret is only supported for maas-hub",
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
			assert.Equal(t, test.wantSpoke, spec.GetMaasSpokeConfig() != nil)
			assert.Equal(t, test.wantHub, spec.GetMaasHubConfig() != nil)
			if test.wantSpoke && test.options.hubAcceptsClient != "" {
				managed := spec.GetMaasSpokeConfig().GetManagedCluster()
				assert.Equal(t, map[string]string{"ai-grid/role": "inference", "ai-grid/enabled": "true"}, managed.GetLabels())
				assert.Equal(t, map[string]string{"ai-grid/site-name": "west"}, managed.GetAnnotations())
				assert.True(t, managed.HasHubAcceptsClient())
				assert.False(t, managed.GetHubAcceptsClient())
			}
		})
	}
}

func TestHubAcceptsClientFlagParsesExplicitBooleans(t *testing.T) {
	for _, expected := range []bool{false, true} {
		t.Run(strconv.FormatBool(expected), func(t *testing.T) {
			options := maasCLIOptions{}
			flags := pflag.NewFlagSet("workloadcluster", pflag.ContinueOnError)
			options.addFlags(flags)
			require.NoError(t, flags.Parse([]string{
				"--maas-hub", "hub", "--hub-accepts-client", strconv.FormatBool(expected),
			}))

			spec := privatev1.WorkloadClusterSpec_builder{}.Build()
			require.NoError(t, options.applyToSpec([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE}, spec))
			managedCluster := spec.GetMaasSpokeConfig().GetManagedCluster()
			require.True(t, managedCluster.HasHubAcceptsClient())
			require.Equal(t, expected, managedCluster.GetHubAcceptsClient())
		})
	}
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

func TestParseManagedClusterAnnotations(t *testing.T) {
	annotations, err := parseManagedClusterAnnotations([]string{"ai-grid/site-name=Site A", "ai-grid/latitude=40.7"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ai-grid/site-name": "Site A", "ai-grid/latitude": "40.7"}, annotations)
	_, err = parseManagedClusterAnnotations([]string{"missing-value"})
	require.EqualError(t, err, "managed-cluster-annotation must use key=value format")
	_, err = parseManagedClusterAnnotations([]string{"ai-grid/site-name=one", "ai-grid/site-name=two"})
	require.EqualError(t, err, `managed-cluster-annotation "ai-grid/site-name" was specified more than once`)
}
