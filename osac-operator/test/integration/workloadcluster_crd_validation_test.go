/*
Copyright 2026.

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

package integration

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega" //nolint:revive,staticcheck
)

var _ = Describe("WorkloadCluster CRD validation", Label("maas", "crd"), func() {
	It("requires a registration spec", func() {
		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-no-spec"), nil)), "spec")
	})

	It("requires nonempty Hub and credential references", func() {
		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-empty-source"), map[string]any{
			"sourceHub": "", "clusterTypes": []any{"VMAAS"},
		})), "sourceHub")
		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-empty-secret"), map[string]any{
			"sourceHub": "source-hub-id", "clusterTypes": []any{"MAAS_HUB"},
			"secret": "", "maasHubConfig": map[string]any{},
		})), "secret")
	})

	It("rejects a registration with both MaaS roles", func() {
		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-role"), map[string]any{
			"sourceHub":     "source-hub-id",
			"secret":        "credential-secret-id",
			"clusterTypes":  []any{"MAAS_HUB", "MAAS_SPOKE"},
			"maasHubConfig": map[string]any{},
			"maasSpokeConfig": map[string]any{
				"maasHub":        "hub-id",
				"managedCluster": map[string]any{"labels": map[string]any{"ai-grid/role": "inference"}},
			},
		})), "a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke")
	})

	It("requires the MaaS Hub config marker exactly for a MaaS Hub", func() {
		name := crdName("wc-hub-config")
		mustCreate(unmanaged(newObject("WorkloadCluster", name, map[string]any{
			"sourceHub": "source-hub-id", "secret": "credential-secret-id",
			"clusterTypes":  []any{"MAAS_HUB"},
			"maasHubConfig": map[string]any{},
		})))

		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-non-hub-config"), map[string]any{
			"sourceHub": "source-hub-id", "clusterTypes": []any{"VMAAS"},
			"maasHubConfig": map[string]any{},
		})), "maasHubConfig is required exactly for the MaaS Hub type")
	})

	It("preserves spoke discovery provenance across config changes", func() {
		name := crdName("wc-discovered")
		mustCreate(unmanaged(newObject("WorkloadCluster", name, map[string]any{
			"sourceHub":    "source-hub-id",
			"clusterTypes": []any{"MAAS_SPOKE"},
			"maasSpokeConfig": map[string]any{
				"maasHub": "hub-id", "autoDiscovered": true,
				"managedCluster": map[string]any{"labels": map[string]any{"ai-grid/role": "inference"}},
			},
		})))
		patch := `{"spec":{"maasSpokeConfig":{"managedCluster":{"labels":{"ai-grid/role":"ingress"}}}}}`
		expectPatchAccepted("WorkloadCluster", name, patch)
		stored, err := getObject("WorkloadCluster", name)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Object["spec"]).To(HaveKeyWithValue("maasSpokeConfig", And(
			HaveKeyWithValue("managedCluster", HaveKeyWithValue("labels", HaveKeyWithValue("ai-grid/role", "ingress"))),
			HaveKeyWithValue("autoDiscovered", true),
		)))
		expectPatchRejected("WorkloadCluster", name,
			`{"spec":{"clusterTypes":["VMAAS"],"maasSpokeConfig":null}}`, "autoDiscovered is immutable")
		expectPatchRejected("WorkloadCluster", name, `{"spec":null}`, "spec")
	})
})
