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

package inventory

import (
	"context"
	"errors"
	"maps"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/nicoclient"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
)

// fakeNICoAPI is an in-memory NICoAPI used to exercise the adapter without HTTP.
type fakeNICoAPI struct {
	machines map[string]*nicoclient.Machine

	listQuery nicoclient.MachineQuery
	listErr   error
	getErr    error
	patchErr  error

	patchCalls int
	lastLabels map[string]string
}

func newFakeNICoAPI(machines ...*nicoclient.Machine) *fakeNICoAPI {
	index := make(map[string]*nicoclient.Machine, len(machines))
	for _, machine := range machines {
		index[machine.ID] = machine
	}
	return &fakeNICoAPI{machines: index}
}

func (f *fakeNICoAPI) ListMachines(_ context.Context, query nicoclient.MachineQuery) ([]nicoclient.Machine, error) {
	f.listQuery = query
	if f.listErr != nil {
		return nil, f.listErr
	}
	result := make([]nicoclient.Machine, 0, len(f.machines))
	for _, machine := range f.machines {
		// Apply the filters the real API applies server-side.
		if query.InstanceTypeID != "" && machine.InstanceTypeID != query.InstanceTypeID {
			continue
		}
		if len(query.Status) > 0 && !statusMatches(query.Status, machine.Status) {
			continue
		}
		result = append(result, *machine)
	}
	return result, nil
}

func statusMatches(want []string, got string) bool {
	for _, status := range want {
		if status == got {
			return true
		}
	}
	return false
}

func (f *fakeNICoAPI) GetMachine(_ context.Context, machineID string, includeMetadata bool) (*nicoclient.Machine, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	machine, ok := f.machines[machineID]
	if !ok {
		return nil, &nicoclient.APIError{StatusCode: 404, Message: "machine not found"}
	}
	copied := *machine
	if !includeMetadata {
		copied.Metadata = nil
	}
	return &copied, nil
}

func (f *fakeNICoAPI) PatchMachineLabels(_ context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error) {
	if f.patchErr != nil {
		return nil, f.patchErr
	}
	machine, ok := f.machines[machineID]
	if !ok {
		return nil, &nicoclient.APIError{StatusCode: 404, Message: "machine not found"}
	}
	f.patchCalls++
	f.lastLabels = maps.Clone(labels)
	machine.Labels = maps.Clone(labels)
	copied := *machine
	return &copied, nil
}

func nicoMachine(id string) *nicoclient.Machine {
	return &nicoclient.Machine{
		ID:             id,
		Status:         nicoclient.MachineStatusReady,
		InstanceTypeID: "type-1",
		Labels:         map[string]string{"pool": "osac"},
	}
}

func testNICoClient(api NICoAPI, pool map[string]string) *NICoClient {
	return NewNICoClientForTest(api, "nico", pool, "site-1")
}

var _ = Describe("NICo Inventory Adapter", func() {
	Describe("ParseNICoOptions", func() {
		valid := func() map[string]any {
			return map[string]any{
				"nico": map[string]any{
					"url": "https://nico.example.com",
					"org": "osac",
					"credentials": map[string]any{
						"tokenUrl":     "https://idp.example.com/token",
						"clientId":     "osac-nico",
						"clientSecret": "secret",
					},
					"machinePoolSelector": map[string]any{"pool": "osac"},
				},
			}
		}

		It("parses a complete configuration", func() {
			opts, err := ParseNICoOptions(&Config{Options: valid()})
			Expect(err).ToNot(HaveOccurred())
			Expect(opts.URL).To(Equal("https://nico.example.com"))
			Expect(opts.MachinePoolSelector).To(HaveKeyWithValue("pool", "osac"))
		})

		It("requires a machine pool selector", func() {
			options := valid()
			delete(options["nico"].(map[string]any), "machinePoolSelector")
			_, err := ParseNICoOptions(&Config{Options: options})
			Expect(err).To(MatchError(ContainSubstring("machinePoolSelector is required")))
		})

		It("requires a client secret", func() {
			options := valid()
			delete(options["nico"].(map[string]any)["credentials"].(map[string]any), "clientSecret")
			_, err := ParseNICoOptions(&Config{Options: options})
			Expect(err).To(MatchError(ContainSubstring("clientSecret")))
		})

		It("requires nico options to be present", func() {
			_, err := ParseNICoOptions(&Config{Options: map[string]any{}})
			Expect(err).To(MatchError(ContainSubstring("nico options not found")))
		})
	})

	Describe("FindFreeHost", func() {
		It("selects a ready unclaimed machine from the pool and forwards filters", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{"instanceTypeId": "type-1"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).ToNot(BeNil())
			Expect(host.InventoryHostID).To(Equal("m1"))
			Expect(host.HostClass).To(Equal("nico"))
			Expect(host.HostType).To(Equal("type-1"))
			Expect(host.Available).To(BeFalse())

			Expect(api.listQuery.SiteID).To(Equal("site-1"))
			Expect(api.listQuery.InstanceTypeID).To(Equal("type-1"))
			Expect(api.listQuery.Status).To(Equal([]string{nicoclient.MachineStatusReady}))
		})

		It("skips machines claimed by another bare metal instance", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-other"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: "type-1"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("requires the machine to match the installation pool", func() {
			outside := nicoMachine("m1")
			outside.Labels = map[string]string{"pool": "other"}
			api := newFakeNICoAPI(outside)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: "type-1"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("requires the machine to match selector labels", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{"gpu": "a100"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("skips machines owned by another manager", func() {
			foreign := nicoMachine("m1")
			foreign.Labels[ManagedByLabel] = "someone-else"
			api := newFakeNICoAPI(foreign)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: "type-1"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("returns nil when the machine list fails", func() {
			api := newFakeNICoAPI()
			api.listErr = errors.New("boom")
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			_, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: "type-1"})
			Expect(err).To(MatchError(ContainSubstring("failed to list nico machines")))
		})
	})

	Describe("AssignHost", func() {
		It("records the claim without dropping existing pool labels", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", map[string]string{"profile": "gpu"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).ToNot(BeNil())
			Expect(host.Available).To(BeTrue())
			Expect(host.BareMetalInstanceID).To(Equal("uid-1"))

			Expect(api.lastLabels).To(HaveKeyWithValue("pool", "osac"))
			Expect(api.lastLabels).To(HaveKeyWithValue(NICoInstanceIDLabel, "uid-1"))
			Expect(api.lastLabels).To(HaveKeyWithValue(shared.OsacPrefix+"/profile", "gpu"))
		})

		It("returns the pool identity written through the prefixed label", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", map[string]string{
				shared.OsacBareMetalPoolIDLabel: "pool-1",
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(host.BareMetalPoolID).To(Equal("pool-1"))
		})

		It("returns nil when an instance already holds the machine", func() {
			assigned := nicoMachine("m1")
			id := "instance-1"
			assigned.InstanceID = &id
			api := newFakeNICoAPI(assigned)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
			Expect(api.patchCalls).To(BeZero())
		})

		It("returns nil when another instance owns the claim", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-other"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
			Expect(api.patchCalls).To(BeZero())
		})

		It("is idempotent for the same owner", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-1"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).ToNot(BeNil())
			Expect(host.BareMetalInstanceID).To(Equal("uid-1"))
		})

		It("refuses a machine that is not ready when nothing claims it", func() {
			maintenance := nicoMachine("m1")
			maintenance.Status = "Maintenance"
			api := newFakeNICoAPI(maintenance)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
			Expect(api.patchCalls).To(BeZero())
		})

		It("is idempotent for our own claim even when an instance is running", func() {
			claimed := nicoMachine("m1")
			claimed.Status = "InUse"
			claimed.Labels[NICoInstanceIDLabel] = "uid-1"
			id := "instance-1"
			claimed.InstanceID = &id
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).ToNot(BeNil())
			Expect(host.BareMetalInstanceID).To(Equal("uid-1"))
			// InUse means provisioned, not ready for another provisioning pass.
			Expect(host.Available).To(BeFalse())
			Expect(api.patchCalls).To(BeZero())
		})

		It("rejects an empty bare metal instance id", func() {
			client := testNICoClient(newFakeNICoAPI(nicoMachine("m1")), map[string]string{"pool": "osac"})

			_, err := client.AssignHost(GinkgoT().Context(), "m1", "", nil)
			Expect(err).To(MatchError(ContainSubstring("bareMetalInstanceID is empty")))
		})

		It("treats a missing machine as unavailable", func() {
			client := testNICoClient(newFakeNICoAPI(), map[string]string{"pool": "osac"})

			host, err := client.AssignHost(GinkgoT().Context(), "missing", "uid-1", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("fails when the claim cannot be verified after the write", func() {
			api := &verifyingFakeNICoAPI{inner: newFakeNICoAPI(nicoMachine("m1"))}
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			_, err := client.AssignHost(GinkgoT().Context(), "m1", "uid-1", nil)
			Expect(err).To(MatchError(ContainSubstring("claim verification failed")))
		})
	})

	Describe("UnassignHost", func() {
		It("does nothing when another instance owns the claim", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-other"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			Expect(client.UnassignHost(GinkgoT().Context(), "m1", "uid-1", nil)).To(Succeed())
			Expect(api.patchCalls).To(BeZero())
		})

		It("clears the claim and profile labels for the owner", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-1"
			claimed.Labels[shared.OsacPrefix+"/profile"] = "gpu"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			Expect(client.UnassignHost(GinkgoT().Context(), "m1", "uid-1", []string{"profile"})).To(Succeed())
			Expect(api.lastLabels).ToNot(HaveKey(NICoInstanceIDLabel))
			Expect(api.lastLabels).ToNot(HaveKey(shared.OsacPrefix + "/profile"))
			Expect(api.lastLabels).To(HaveKeyWithValue("pool", "osac"))
		})
	})

	Describe("GetHostNICs", func() {
		It("returns interface MACs lowercased and deduplicated", func() {
			machine := nicoMachine("m1")
			machine.MachineInterfaces = []nicoclient.MachineInterface{
				{MACAddress: "AA:BB:CC:DD:EE:FF"},
				{MACAddress: "aa:bb:cc:dd:ee:ff"},
				{MACAddress: ""},
				{MACAddress: "11:22:33:44:55:66"},
			}
			client := testNICoClient(newFakeNICoAPI(machine), map[string]string{"pool": "osac"})

			nics, err := client.GetHostNICs(GinkgoT().Context(), "m1")
			Expect(err).ToNot(HaveOccurred())
			Expect(nics).To(Equal([]HostNIC{
				{MAC: "aa:bb:cc:dd:ee:ff"},
				{MAC: "11:22:33:44:55:66"},
			}))
		})

		It("falls back to machine metadata when interfaces are absent", func() {
			machine := nicoMachine("m1")
			machine.Metadata = &nicoclient.MachineMetadata{
				NetworkInterfaces: []nicoclient.NetworkInterface{{MACAddress: "aa:bb:cc:dd:ee:01"}},
			}
			client := testNICoClient(newFakeNICoAPI(machine), map[string]string{"pool": "osac"})

			nics, err := client.GetHostNICs(GinkgoT().Context(), "m1")
			Expect(err).ToNot(HaveOccurred())
			Expect(nics).To(Equal([]HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}))
		})
	})

	Describe("GetHostLogicalPortMACs", func() {
		It("returns an empty map when no mapping is configured", func() {
			client := testNICoClient(newFakeNICoAPI(nicoMachine("m1")), map[string]string{"pool": "osac"})

			mapping, err := client.GetHostLogicalPortMACs(GinkgoT().Context(), "m1")
			Expect(err).ToNot(HaveOccurred())
			Expect(mapping).To(BeEmpty())
		})

		It("parses the configured mapping", func() {
			machine := nicoMachine("m1")
			machine.Labels[NICoInterfaceMACsLabel] = `{"data-0":"52:54:00:16:04:83"}`
			client := testNICoClient(newFakeNICoAPI(machine), map[string]string{"pool": "osac"})

			mapping, err := client.GetHostLogicalPortMACs(GinkgoT().Context(), "m1")
			Expect(err).ToNot(HaveOccurred())
			Expect(mapping).To(Equal(map[string]string{"data-0": "52:54:00:16:04:83"}))
		})

		It("rejects a malformed mapping", func() {
			machine := nicoMachine("m1")
			machine.Labels[NICoInterfaceMACsLabel] = "not-json"
			client := testNICoClient(newFakeNICoAPI(machine), map[string]string{"pool": "osac"})

			_, err := client.GetHostLogicalPortMACs(GinkgoT().Context(), "m1")
			Expect(err).To(MatchError(ContainSubstring("malformed")))
		})
	})
})

// verifyingFakeNICoAPI drops the claim label on write, simulating a lost update.
type verifyingFakeNICoAPI struct {
	inner *fakeNICoAPI
}

func (v *verifyingFakeNICoAPI) ListMachines(ctx context.Context, query nicoclient.MachineQuery) ([]nicoclient.Machine, error) {
	return v.inner.ListMachines(ctx, query)
}

func (v *verifyingFakeNICoAPI) GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*nicoclient.Machine, error) {
	return v.inner.GetMachine(ctx, machineID, includeMetadata)
}

func (v *verifyingFakeNICoAPI) PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error) {
	machine, err := v.inner.PatchMachineLabels(ctx, machineID, labels)
	if err != nil {
		return nil, err
	}
	machine.Labels = map[string]string{"pool": "osac"}
	return machine, nil
}

var _ NICoAPI = (*fakeNICoAPI)(nil)
var _ NICoAPI = (*verifyingFakeNICoAPI)(nil)
