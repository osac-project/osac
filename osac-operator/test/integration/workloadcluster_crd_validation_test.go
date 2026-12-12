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
			"secret": "", "maasHubConfig": map[string]any{"namespace": "ai-grid"},
		})), "secret")
	})

	It("rejects a registration with both MaaS roles", func() {
		expectCreateRejected(unmanaged(newObject("WorkloadCluster", crdName("wc-role"), map[string]any{
			"sourceHub":    "source-hub-id",
			"secret":       "credential-secret-id",
			"clusterTypes": []any{"MAAS_HUB", "MAAS_SPOKE"},
			"maasHubConfig": map[string]any{
				"namespace": "ai-grid",
			},
			"maasSpokeConfig": map[string]any{
				"maasHub": "hub-id",
				"role":    "INFERENCE",
			},
		})), "a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke")
	})

	It("preserves spoke discovery provenance across config changes", func() {
		name := crdName("wc-discovered")
		mustCreate(unmanaged(newObject("WorkloadCluster", name, map[string]any{
			"sourceHub":    "source-hub-id",
			"clusterTypes": []any{"MAAS_SPOKE"},
			"maasSpokeConfig": map[string]any{
				"maasHub": "hub-id", "role": "INFERENCE", "autoDiscovered": true,
			},
		})))
		expectPatchAccepted("WorkloadCluster", name, `{"spec":{"maasSpokeConfig":{"role":"INGRESS"}}}`)
		stored, err := getObject("WorkloadCluster", name)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Object["spec"]).To(HaveKeyWithValue("maasSpokeConfig", And(
			HaveKeyWithValue("role", "INGRESS"), HaveKeyWithValue("autoDiscovered", true),
		)))
		expectPatchRejected("WorkloadCluster", name,
			`{"spec":{"clusterTypes":["VMAAS"],"maasSpokeConfig":null}}`, "autoDiscovered is immutable")
		expectPatchRejected("WorkloadCluster", name, `{"spec":null}`, "spec")
	})
})
