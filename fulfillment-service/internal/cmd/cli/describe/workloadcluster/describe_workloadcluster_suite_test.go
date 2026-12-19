/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"bytes"
	"errors"
	"testing"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestDescribeWorkloadCluster(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Describe WorkloadCluster command")
}

var _ = Describe("WorkloadCluster description", func() {
	It("returns output writer errors", func() {
		writeErr := errors.New("stdout is closed")
		cluster := privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "cluster"}.Build(),
		}.Build()
		Expect(renderWorkloadCluster(errorWriter{err: writeErr}, cluster)).To(MatchError(writeErr))
	})

	It("renders a generic non-MaaS WorkloadCluster", func() {
		cluster := privatev1.WorkloadCluster_builder{
			Id:       "wc-id",
			Metadata: privatev1.Metadata_builder{Name: "compute-one"}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_VMAAS},
				SourceHub:    privatev1.HubLocalReference_builder{Name: "osac-hub"}.Build(),
			}.Build(),
		}.Build()
		var output bytes.Buffer
		Expect(renderWorkloadCluster(&output, cluster)).To(Succeed())
		Expect(output.String()).To(MatchRegexp(`(?m)^Types:\s+VMaaS$`))
		Expect(output.String()).To(MatchRegexp(`(?m)^Name:\s+compute-one$`))
		Expect(output.String()).NotTo(ContainSubstring("MaaS Hub:"))
		Expect(output.String()).NotTo(ContainSubstring("MaaS namespace:"))
		Expect(output.String()).NotTo(ContainSubstring("Role:"))
	})

	It("renders the MaaS Hub credential Secret", func() {
		cluster := privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "maas-hub"}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
				Secret:        privatev1.SecretLocalReference_builder{Name: "hub-kubeconfig"}.Build(),
				MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
			}.Build(),
		}.Build()
		var output bytes.Buffer
		Expect(renderWorkloadCluster(&output, cluster)).To(Succeed())
		Expect(output.String()).To(MatchRegexp(`Credential Secret:\s+hub-kubeconfig`))
		Expect(output.String()).NotTo(ContainSubstring("ACM Search Endpoint:"))
	})

	It("renders MaaS role, desired labels, and observed conditions clearly", func() {
		cluster := privatev1.WorkloadCluster_builder{
			Id:       "wc-id",
			Metadata: privatev1.Metadata_builder{Name: "spoke-one"}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
				SourceHub:    privatev1.HubLocalReference_builder{Name: "osac-hub"}.Build(),
				MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub: privatev1.WorkloadClusterLocalReference_builder{Name: "maas-hub"}.Build(),
					ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
						Name: proto.String("worker-one"),
						Labels: map[string]string{
							"location": "west", "ai-grid/enabled": "true", "ai-grid/role": "inference",
						},
						Annotations: map[string]string{
							"example.com/control": "line one\nline two\t\x1b[31mred\x1b[0m",
							"example.com/plain":   `ordinary text "stays" as-is`,
						},
					}.Build(),
				}.Build(),
			}.Build(),
			Status: privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{{
				Type: "Available", Status: "True", Reason: "ManagedClusterAvailable", Message: "Cluster is reachable.",
			}}}.Build(),
		}.Build()
		var output bytes.Buffer
		Expect(renderWorkloadCluster(&output, cluster)).To(Succeed())
		Expect(output.String()).To(MatchRegexp(`(?m)^Types:\s+MaaS Spoke$`))
		Expect(output.String()).To(MatchRegexp(`(?m)^Role:\s+Inference$`))
		Expect(output.String()).To(ContainSubstring("Desired labels:"))
		Expect(output.String()).To(MatchRegexp(`(?m)^\s+ai-grid/enabled:\s+true$`))
		Expect(output.String()).To(MatchRegexp(`example\.com/control:\s+line one\\nline two\\t\\x1b\[31mred\\x1b\[0m`))
		Expect(output.String()).To(MatchRegexp(`example\.com/plain:\s+ordinary text "stays" as-is`))
		Expect(output.String()).To(ContainSubstring("Available: True (ManagedClusterAvailable) Cluster is reachable."))
	})
})

type errorWriter struct {
	err error
}

func (w errorWriter) Write([]byte) (int, error) {
	return 0, w.err
}
