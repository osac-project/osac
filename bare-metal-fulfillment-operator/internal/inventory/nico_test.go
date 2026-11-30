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
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	"sigs.k8s.io/yaml"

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
		if query.SiteID != "" && machine.SiteID != query.SiteID {
			continue
		}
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

const testNICoTypeID = "2e016c02-2c67-48aa-b289-5d3ca6320c52"

func nicoMachine(id string) *nicoclient.Machine {
	return &nicoclient.Machine{
		ID:             id,
		SiteID:         "site-1",
		Status:         nicoclient.MachineStatusReady,
		InstanceTypeID: testNICoTypeID,
		Labels:         map[string]string{"pool": "osac"},
	}
}

func testNICoClient(api nicoAPI, pool map[string]string) *NICoClient {
	return &NICoClient{api: api, hostClass: "nico", pool: pool, siteID: "site-1"}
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
			_, err := NewNICoClient(GinkgoT().Context(), &Config{Options: options})
			Expect(err).To(MatchError(ContainSubstring("clientSecret")))
		})

		It("requires nico options to be present", func() {
			_, err := ParseNICoOptions(&Config{Options: map[string]any{}})
			Expect(err).To(MatchError(ContainSubstring("nico options not found")))
		})
	})

	Describe("FindFreeHost", func() {
		DescribeTable("requires a NICo Instance Type UUID before listing machines", func(value string) {
			api := newFakeNICoAPI()
			client := testNICoClient(api, map[string]string{"pool": "osac"})
			selector := map[string]string{"rack": "east"}
			if value != "" {
				selector[nicoInstanceTypeKey] = value
			}
			_, err := client.FindFreeHost(GinkgoT().Context(), selector)
			Expect(errors.Is(err, ErrInvalidSelector)).To(BeTrue())
			Expect(api.listQuery.Status).To(BeEmpty())
		}, Entry("missing", ""), Entry("display name", "gpu-large"))

		It("distinguishes absent and empty pool labels at selection and claim", func() {
			m := nicoMachine("m1")
			api := newFakeNICoAPI(m)
			client := testNICoClient(api, map[string]string{"dedicated": ""})
			sel := map[string]string{nicoInstanceTypeKey: testNICoTypeID}
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).To(BeNil())
			m.Labels["dedicated"] = ""
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).NotTo(BeNil())
			delete(m.Labels, "dedicated")
			Expect(client.AssignHost(GinkgoT().Context(), m.ID, "owner", nil)).To(BeNil())
			m.Labels["dedicated"] = ""
			m.SiteID = "different-site"
			Expect(client.AssignHost(GinkgoT().Context(), m.ID, "owner", nil)).To(BeNil())
			Expect(api.patchCalls).To(BeZero())
		})

		It("uses the merged label count at discovery and again if labels change before claim", func() {
			m := nicoMachine("m1")
			for i := 0; i < 7; i++ {
				m.Labels[fmt.Sprintf("admin-%d", i)] = "x"
			}
			api := newFakeNICoAPI(m)
			client := testNICoClient(api, map[string]string{"pool": "osac"})
			sel := map[string]string{nicoInstanceTypeKey: testNICoTypeID}
			profile := map[string]string{"rack": "east"}
			Expect(FindFreeHostForClaim(GinkgoT().Context(), client, sel, profile)).NotTo(BeNil())
			m.Labels["extra"] = "x"
			Expect(FindFreeHostForClaim(GinkgoT().Context(), client, sel, profile)).To(BeNil())
			Expect(client.AssignHost(GinkgoT().Context(), m.ID, "owner", profile)).To(BeNil())
			Expect(api.patchCalls).To(BeZero())
			delete(m.Labels, "extra")
			m.Labels[nicoLabelPrefix+"rack"] = "east"
			Expect(client.AssignHost(GinkgoT().Context(), m.ID, "owner", profile)).NotTo(BeNil())
			Expect(m.Labels).To(HaveLen(10))
		})

		It("rejects profile labels exceeding the provider limit before listing", func() {
			api := newFakeNICoAPI()
			client := testNICoClient(api, map[string]string{"pool": "osac"})
			_, err := FindFreeHostForClaim(GinkgoT().Context(), client, map[string]string{nicoInstanceTypeKey: testNICoTypeID}, map[string]string{"serial": strings.Repeat("x", 256)})
			Expect(errors.Is(err, ErrInvalidSelector)).To(BeTrue())
			Expect(api.listQuery.Status).To(BeEmpty())
		})

		It("reads persistent managedBy and provisionState labels during selection", func() {
			m := nicoMachine("m1")
			api := newFakeNICoAPI(m)
			client := testNICoClient(api, map[string]string{"pool": "osac"})
			sel := map[string]string{nicoInstanceTypeKey: testNICoTypeID, provisionStateKey: shared.OsacDefaultProvisionStateValue}
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).NotTo(BeNil())
			m.Labels[nicoLabelPrefix+provisionStateKey] = "reserved"
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).To(BeNil())
			sel[provisionStateKey] = "reserved"
			m.Labels[nicoLabelPrefix+ManagedByLabel] = "other"
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).To(BeNil())
			sel[ManagedByLabel] = "other"
			Expect(client.FindFreeHost(GinkgoT().Context(), sel)).NotTo(BeNil())
		})

		It("selects a ready unclaimed machine from the pool and forwards filters", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{"instanceTypeId": testNICoTypeID})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).ToNot(BeNil())
			Expect(host.InventoryHostID).To(Equal("m1"))
			Expect(host.HostClass).To(Equal("nico"))
			Expect(host.HostType).To(Equal(testNICoTypeID))
			Expect(host.Available).To(BeFalse())

			Expect(api.listQuery.SiteID).To(Equal("site-1"))
			Expect(api.listQuery.InstanceTypeID).To(Equal(testNICoTypeID))
			Expect(api.listQuery.Status).To(Equal([]string{nicoclient.MachineStatusReady}))
		})

		It("skips machines claimed by another bare metal instance", func() {
			claimed := nicoMachine("m1")
			claimed.Labels[NICoInstanceIDLabel] = "uid-other"
			api := newFakeNICoAPI(claimed)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: testNICoTypeID})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("requires the machine to match the installation pool", func() {
			outside := nicoMachine("m1")
			outside.Labels = map[string]string{"pool": "other"}
			api := newFakeNICoAPI(outside)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: testNICoTypeID})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("requires the machine to match selector labels", func() {
			api := newFakeNICoAPI(nicoMachine("m1"))
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: testNICoTypeID, "gpu": "a100"})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("skips machines owned by another manager", func() {
			foreign := nicoMachine("m1")
			foreign.Labels[ManagedByLabel] = "someone-else"
			api := newFakeNICoAPI(foreign)
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			host, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: testNICoTypeID})
			Expect(err).ToNot(HaveOccurred())
			Expect(host).To(BeNil())
		})

		It("returns nil when the machine list fails", func() {
			api := newFakeNICoAPI()
			api.listErr = errors.New("boom")
			client := testNICoClient(api, map[string]string{"pool": "osac"})

			_, err := client.FindFreeHost(GinkgoT().Context(), map[string]string{nicoInstanceTypeKey: testNICoTypeID})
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
			delete(claimed.Labels, "pool")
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
			api := &verifyingFakeNICoAPI{fakeNICoAPI: newFakeNICoAPI(nicoMachine("m1"))}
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
		It("includes distinct discovered NICs alongside admin NICs and retries empty discovery", func() {
			m := nicoMachine("m1")
			client := testNICoClient(newFakeNICoAPI(m), map[string]string{"pool": "osac"})
			_, err := client.GetHostNICs(GinkgoT().Context(), m.ID)
			Expect(err).To(HaveOccurred())
			m.MachineInterfaces = []nicoclient.MachineInterface{{MACAddress: "AA-BB-CC-DD-EE-01"}}
			m.Metadata = &nicoclient.MachineMetadata{NetworkInterfaces: []nicoclient.NetworkInterface{
				{MACAddress: "aa:bb:cc:dd:ee:01"}, {MACAddress: "aa:bb:cc:dd:ee:02"},
			}}
			Expect(client.GetHostNICs(GinkgoT().Context(), m.ID)).To(ConsistOf(HostNIC{MAC: "aa:bb:cc:dd:ee:01"}, HostNIC{MAC: "aa:bb:cc:dd:ee:02"}))
		})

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
	*fakeNICoAPI
}

func (v *verifyingFakeNICoAPI) PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error) {
	machine, err := v.fakeNICoAPI.PatchMachineLabels(ctx, machineID, labels)
	if err != nil {
		return nil, err
	}
	machine.Labels = map[string]string{"pool": "osac"}
	return machine, nil
}

var _ nicoAPI = (*fakeNICoAPI)(nil)
var _ nicoAPI = (*verifyingFakeNICoAPI)(nil)

// TestNICoSimulatorInventory exercises a dedicated single-Machine fixture.
func TestNICoSimulatorInventory(t *testing.T) {
	path := os.Getenv("OSAC_NICO_SIMULATOR_CONFIG")
	if path == "" {
		t.Skip("set OSAC_NICO_SIMULATOR_CONFIG to run against a simulator")
	}
	g := NewWithT(t)
	data, err := os.ReadFile(path)
	g.Expect(err).NotTo(HaveOccurred())
	var config Config
	g.Expect(yaml.Unmarshal(data, &config)).To(Succeed())
	expected := os.Getenv("OSAC_NICO_SIMULATOR_MACHINE_ID")
	g.Expect(expected).NotTo(BeEmpty())
	selector := map[string]string{nicoInstanceTypeKey: os.Getenv("OSAC_NICO_SIMULATOR_TYPE_ID")}
	ctx := t.Context()
	client, err := NewNICoClient(ctx, &config)
	g.Expect(err).NotTo(HaveOccurred())
	host, err := client.FindFreeHost(ctx, selector)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(host).NotTo(BeNil())
	g.Expect(host.InventoryHostID).To(Equal(expected))
	uid := uuid.NewString()
	defer func() { g.Expect(client.UnassignHost(ctx, expected, uid, nil)).To(Succeed()) }()
	g.Expect(client.AssignHost(ctx, expected, uid, nil)).NotTo(BeNil())
	g.Expect(client.FindFreeHost(ctx, selector)).To(BeNil())
	g.Expect(client.UnassignHost(ctx, expected, uuid.NewString(), nil)).To(Succeed())
	host, err = client.AssignHost(ctx, expected, uid, nil)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(host).NotTo(BeNil())
	g.Expect(host.BareMetalInstanceID).To(Equal(uid))
	g.Expect(client.GetHostNICs(ctx, expected)).NotTo(BeEmpty())
	g.Expect(client.UnassignHost(ctx, expected, uid, nil)).To(Succeed())
	host, err = client.FindFreeHost(ctx, selector)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(host).NotTo(BeNil())
	g.Expect(host.InventoryHostID).To(Equal(expected))
}
