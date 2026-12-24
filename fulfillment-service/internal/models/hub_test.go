/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package models

import (
	"context"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type workloadClustersListTestServer struct {
	privatev1.UnimplementedWorkloadClustersServer
	hub     *privatev1.WorkloadCluster
	spokes  []*privatev1.WorkloadCluster
	filters []string
}

type pagedWorkloadClustersLister struct {
	clusters []*privatev1.WorkloadCluster
	offsets  []int32
}

func (l *pagedWorkloadClustersLister) List(_ context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	offset, limit := request.GetOffset(), request.GetLimit()
	l.offsets = append(l.offsets, offset)
	end := offset + limit
	if end > int32(len(l.clusters)) {
		end = int32(len(l.clusters))
	}
	return privatev1.WorkloadClustersListResponse_builder{
		Total: int32(len(l.clusters)), Items: l.clusters[offset:end],
	}.Build(), nil
}

func (s *workloadClustersListTestServer) List(_ context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	filter := request.GetFilter()
	s.filters = append(s.filters, filter)
	items := s.spokes
	if strings.Contains(filter, "1 in this.spec.cluster_types") {
		items = []*privatev1.WorkloadCluster{s.hub}
	}
	return privatev1.WorkloadClustersListResponse_builder{Total: int32(len(items)), Items: items}.Build(), nil
}

var _ = Describe("Model placement clusters", func() {
	It("lists eligible Model clusters from fulfillment WorkloadClusters", func(ctx SpecContext) {
		hub := privatev1.WorkloadCluster_builder{
			Id:       "maas-hub-registration",
			Metadata: privatev1.Metadata_builder{Name: "maas-hub-registration"}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				SourceHub:    privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			}.Build(),
		}.Build()
		server := &workloadClustersListTestServer{
			hub: hub,
			spokes: []*privatev1.WorkloadCluster{
				placementWorkloadCluster("inference", "inference", true, "True", "False", "True", "west", ""),
				placementWorkloadCluster("combined", "combined", true, "True", "False", "True", "", "east"),
				placementWorkloadCluster("ingress", "ingress", true, "True", "False", "True", "", ""),
				placementWorkloadCluster("not-ready", "inference", true, "True", "False", "Unknown", "", ""),
			},
		}

		clusters, err := ListEligibleModelClusters(ctx, server)
		Expect(err).ToNot(HaveOccurred(), "list eligible Model placements")
		wantCombined := PlacementCluster{
			ID: "combined", Name: "combined", Role: "combined", Location: "east", Site: "east",
		}
		wantInference := PlacementCluster{
			ID: "inference", Name: "inference", Role: "inference", Location: "west",
		}
		Expect(clusters).To(Equal([]PlacementCluster{wantCombined, wantInference}),
			"want inference and combined spokes with locations, filters = %#v", server.filters)
		// A direct MaaS Spoke type query:
		Expect(server.filters).To(HaveLen(1))
		Expect(server.filters[0]).To(ContainSubstring("2 in this.spec.cluster_types"))
	})

	It("reads every page of WorkloadClusters", func(ctx SpecContext) {
		server := &pagedWorkloadClustersLister{}
		for i := 0; i < 250; i++ {
			id := fmt.Sprintf("cluster-%03d", i)
			server.clusters = append(server.clusters, privatev1.WorkloadCluster_builder{
				Id: id, Metadata: privatev1.Metadata_builder{Name: id}.Build(),
			}.Build())
		}

		clusters, err := listWorkloadClusters(ctx, server, "")
		Expect(err).ToNot(HaveOccurred(), "list WorkloadClusters")
		Expect(clusters).To(HaveLen(250))
		Expect(server.offsets).To(Equal([]int32{0, 100, 200}))
	})

	DescribeTable("decides Model placement eligibility",
		func(enabled bool, role, available, reachable, labelsReconciled string, want bool) {
			cluster := placementWorkloadCluster("site-a", role, enabled, available, reachable, labelsReconciled, "", "")
			Expect(isEligibleModelPlacement(cluster)).To(Equal(want))
		},
		Entry("inference ready", true, "inference", "True", "False", "True", true),
		Entry("combined ready", true, "combined", "True", "False", "True", true),
		Entry("disabled", false, "inference", "True", "False", "True", false),
		Entry("ingress only", true, "ingress", "True", "False", "True", false),
		Entry("labels not reconciled", true, "inference", "True", "False", "False", false),
		Entry("labels pending", true, "inference", "True", "False", "Unknown", false),
		Entry("unavailable", true, "inference", "False", "False", "True", false),
		Entry("hub unreachable", true, "inference", "True", "True", "True", false),
	)

	Context("when spec fallback is enabled", func() {
		BeforeEach(func() {
			saved := spokeSpecFallbackEnabled
			spokeSpecFallbackEnabled = true
			DeferCleanup(func() { spokeSpecFallbackEnabled = saved })
		})

		conditions := []*privatev1.WorkloadClusterCondition{
			privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
			privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
			privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
		}
		specCluster := func(labels map[string]string, observed *privatev1.MaasManagedClusterStatus) *privatev1.WorkloadCluster {
			spec := privatev1.WorkloadClusterSpec_builder{
				MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: labels}.Build(),
				}.Build(),
			}
			status := privatev1.WorkloadClusterStatus_builder{Conditions: conditions}
			if observed != nil {
				status.MaasSpokeStatus = privatev1.MaasSpokeStatus_builder{ManagedCluster: observed}.Build()
			}
			return privatev1.WorkloadCluster_builder{
				Id: "spoke-a", Metadata: privatev1.Metadata_builder{Name: "spoke-a"}.Build(),
				Spec: spec.Build(), Status: status.Build(),
			}.Build()
		}

		DescribeTable("falls back to spec when unobserved",
			func(cluster *privatev1.WorkloadCluster, want bool) {
				Expect(isEligibleModelPlacement(cluster)).To(Equal(want))
			},
			Entry("unobserved spoke falls back to spec labels and role",
				specCluster(map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"}, nil), true),
			Entry("unobserved spoke without enabled label is not eligible",
				specCluster(map[string]string{"ai-grid/site": "dc1", "ai-grid/role": "inference"}, nil), false),
			Entry("explicitly observed disabled state wins over spec",
				specCluster(map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
					privatev1.MaasManagedClusterStatus_builder{AiGridMember: false, Role: "inference"}.Build()), false),
			Entry("observed disabled state with unspecified role wins over spec",
				specCluster(map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
					privatev1.MaasManagedClusterStatus_builder{AiGridMember: false}.Build()), false),
			Entry("observed enabled spoke ignores spec",
				specCluster(map[string]string{"ai-grid/enabled": "false", "ai-grid/role": "inference"},
					privatev1.MaasManagedClusterStatus_builder{AiGridMember: true, Role: "inference"}.Build()), true),
		)
	})

	Context("when spec fallback is disabled", func() {
		BeforeEach(func() {
			saved := spokeSpecFallbackEnabled
			spokeSpecFallbackEnabled = false
			DeferCleanup(func() { spokeSpecFallbackEnabled = saved })
		})

		It("uses controller observations only", func() {
			// With AI_GRID_SPOKE_SPEC_FALLBACK=0 (spokeSpecFallbackEnabled false),
			// eligibility must come from controller observations only: unobserved
			// spokes are ineligible even when their spec declares inference intent.
			unobserved := privatev1.WorkloadCluster_builder{
				Id:       "spoke-a",
				Metadata: privatev1.Metadata_builder{Name: "spoke-a"}.Build(),
				Spec: privatev1.WorkloadClusterSpec_builder{
					MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
						ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
							Labels: map[string]string{"ai-grid/enabled": "true", "ai-grid/role": "inference"},
						}.Build(),
					}.Build(),
				}.Build(),
				Status: privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
					privatev1.WorkloadClusterCondition_builder{Type: "Available", Status: "True"}.Build(),
					privatev1.WorkloadClusterCondition_builder{Type: "Unreachable", Status: "False"}.Build(),
					privatev1.WorkloadClusterCondition_builder{Type: "LabelsReconciled", Status: "True"}.Build(),
				}}.Build(),
			}.Build()
			Expect(isEligibleModelPlacement(unobserved)).To(BeFalse(),
				"unobserved spoke eligible while spec fallback is disabled")
			// Observed spokes keep working regardless of the gate.
			observed := privatev1.WorkloadCluster_builder{
				Id:       "spoke-b",
				Metadata: privatev1.Metadata_builder{Name: "spoke-b"}.Build(),
				Status: privatev1.WorkloadClusterStatus_builder{
					MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{
						ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
							AiGridMember: true, Role: "inference",
						}.Build(),
					}.Build(),
					Conditions: unobserved.GetStatus().GetConditions(),
				}.Build(),
			}.Build()
			Expect(isEligibleModelPlacement(observed)).To(BeTrue(),
				"observed inference spoke ineligible while spec fallback is disabled")
		})
	})
})

func placementWorkloadCluster(
	name, role string, enabled bool, available, reachable, labelsReconciled, location, site string,
) *privatev1.WorkloadCluster {
	condition := func(kind, value string) *privatev1.WorkloadClusterCondition {
		return privatev1.WorkloadClusterCondition_builder{Type: kind, Status: value}.Build()
	}
	return privatev1.WorkloadCluster_builder{
		Id:       name,
		Metadata: privatev1.Metadata_builder{Name: name}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Name: &name}.Build(),
			}.Build(),
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			Conditions: []*privatev1.WorkloadClusterCondition{
				condition("Available", available), condition("Unreachable", reachable), condition("LabelsReconciled", labelsReconciled),
			},
			MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{
				ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
					AiGridMember: enabled, Role: role, LocationLabel: location, Site: site,
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}
