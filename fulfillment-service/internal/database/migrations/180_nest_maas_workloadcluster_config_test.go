/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Nest MaaS WorkloadCluster configuration", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 178)).To(Succeed())
	})

	It("moves flat spoke fields and removes the unused Hub namespace", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data) values
			('maas-hub', 'maas-hub', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_HUB"],"maas_hub_config":{"namespace":"ai-grid"}}}'),
			('maas-spoke', 'spoke-registration', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"role":"AI_GRID_ROLE_INFERENCE","managed_cluster_name":"site-a","managed_cluster_labels":{"ai-grid/enabled":"true","location":"west"},"managed_cluster_annotations":{"ai-grid/site-name":"West"},"hub_accepts_client":false}},"status":{"managed_cluster_identity":"legacy-uid","conditions":[{"type":"Available","status":"True","reason":"ManagedClusterAvailable"}]}}'),
		('legacy-alpha', 'alpha', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"managed_cluster_name":"beta"}}}'),
		('legacy-beta', 'beta', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"managed_cluster_name":"alpha"}}}'),
		('legacy-role-1', 'role-1', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"role":1}}}'),
		('legacy-role-2', 'role-2', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"role":2}}}'),
		('legacy-role-3', 'role-3', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"role":3}}}')`)
		Expect(err).NotTo(HaveOccurred())

		Expect(tool.Migrate(ctx, 180)).To(Succeed())

		var hubConfig, spokeConfig, spokeStatus []byte
		Expect(conn.QueryRow(ctx, `select data#>'{spec,maas_hub_config}' from workload_clusters where id = 'maas-hub'`).Scan(&hubConfig)).To(Succeed())
		Expect(conn.QueryRow(ctx, `select data#>'{spec,maas_spoke_config}' from workload_clusters where id = 'maas-spoke'`).Scan(&spokeConfig)).To(Succeed())
		Expect(conn.QueryRow(ctx, `select data->'status' from workload_clusters where id = 'maas-spoke'`).Scan(&spokeStatus)).To(Succeed())
		var hub, spoke map[string]any
		Expect(json.Unmarshal(hubConfig, &hub)).To(Succeed())
		Expect(json.Unmarshal(spokeConfig, &spoke)).To(Succeed())
		var status privatev1.WorkloadClusterStatus
		Expect(protojson.Unmarshal(spokeStatus, &status)).To(Succeed())
		Expect(hub).To(BeEmpty(), "the MaaS Hub config remains present after removing its unused namespace")
		Expect(spoke).NotTo(HaveKey("role"))
		Expect(spoke).NotTo(HaveKey("managed_cluster_name"))
		Expect(spoke).NotTo(HaveKey("managed_cluster_labels"))
		Expect(spoke).NotTo(HaveKey("managed_cluster_annotations"))
		Expect(spoke).NotTo(HaveKey("hub_accepts_client"))
		Expect(spoke["managed_cluster"]).To(Equal(map[string]any{
			"name": "site-a",
			"labels": map[string]any{
				"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
			},
			"annotations":        map[string]any{"ai-grid/site-name": "West"},
			"hub_accepts_client": false,
		}))
		Expect(status.GetMaasSpokeStatus().GetManagedCluster().GetIdentity()).To(Equal("legacy-uid"))
		Expect(status.GetConditions()).To(HaveLen(1), "migration must preserve generic WorkloadCluster conditions")
		for _, test := range []struct{ id, role string }{
			{id: "legacy-role-1", role: "inference"},
			{id: "legacy-role-2", role: "ingress"},
			{id: "legacy-role-3", role: "combined"},
		} {
			var role string
			Expect(conn.QueryRow(ctx,
				`select data#>>'{spec,maas_spoke_config,managed_cluster,labels,ai-grid/role}' from workload_clusters where id = $1`,
				test.id).Scan(&role)).To(Succeed())
			Expect(role).To(Equal(test.role), "numeric AiGridRole enum values must retain their original meanings")
		}

		var indexDefinition string
		Expect(conn.QueryRow(ctx, `select pg_get_indexdef('workload_clusters_unique_maas_spoke_per_hub_and_managed_cluster'::regclass)`).Scan(&indexDefinition)).To(Succeed())
		Expect(indexDefinition).To(ContainSubstring("managed_cluster"))
		Expect(indexDefinition).NotTo(ContainSubstring("managed_cluster_name"))

		_, err = conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data)
			values ('duplicate-spoke', 'other-registration', 'shared',
			'{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"maas-hub"},"managed_cluster":{"name":"site-a"}}}}')`)
		Expect(err).To(HaveOccurred(), "the updated unique index must use managed_cluster.name")
	})
})
