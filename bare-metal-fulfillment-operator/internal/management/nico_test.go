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

package management

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/nico"
)

type powerCall struct {
	org       string
	machineID string
	action    string
}

type rebootCall struct {
	org        string
	instanceID string
}

type fakeNICoPowerAPI struct {
	machines      map[string]*nico.Machine
	instances     map[string]*nico.Instance
	trayPower     map[string]*nico.TrayPower
	trayErr       error
	powerCalls    []powerCall
	powerErr      error
	rebootCalls   []rebootCall
	rebootErr     error
	instanceCalls []instanceGetCall
	trayCallOrgs  []string
}

type instanceGetCall struct {
	org        string
	instanceID string
}

func ptr(s string) *string { return &s }

func newFakeNICoPowerAPI(machine *nico.Machine) *fakeNICoPowerAPI {
	machines := map[string]*nico.Machine{}
	if machine != nil {
		machines[machine.ID] = machine
	}
	return &fakeNICoPowerAPI{
		machines:  machines,
		instances: map[string]*nico.Instance{},
		trayPower: map[string]*nico.TrayPower{},
	}
}

func (f *fakeNICoPowerAPI) GetMachine(_ context.Context, machineID string, _ bool) (*nico.Machine, error) {
	machine, ok := f.machines[machineID]
	if !ok {
		return nil, &nico.APIError{StatusCode: 404, Message: "machine not found"}
	}
	return machine, nil
}

func (f *fakeNICoPowerAPI) MachinePowerControl(_ context.Context, org, machineID, action string) error {
	f.powerCalls = append(f.powerCalls, powerCall{org: org, machineID: machineID, action: action})
	if f.powerErr != nil && len(f.powerCalls) == 1 {
		return f.powerErr
	}
	return nil
}

func (f *fakeNICoPowerAPI) GetTrayPower(_ context.Context, org, controllerMachineID, _ string) (*nico.TrayPower, error) {
	f.trayCallOrgs = append(f.trayCallOrgs, org)
	if f.trayErr != nil {
		return nil, f.trayErr
	}
	tray, ok := f.trayPower[controllerMachineID]
	if !ok {
		return nil, errors.New("tray not found")
	}
	return tray, nil
}

func (f *fakeNICoPowerAPI) GetInstance(_ context.Context, org, instanceID string) (*nico.Instance, error) {
	f.instanceCalls = append(f.instanceCalls, instanceGetCall{org: org, instanceID: instanceID})
	instance, ok := f.instances[instanceID]
	if !ok {
		return nil, &nico.APIError{StatusCode: 404, Message: "instance not found"}
	}
	return instance, nil
}

func (f *fakeNICoPowerAPI) TriggerInstanceReboot(_ context.Context, org, instanceID string) error {
	f.rebootCalls = append(f.rebootCalls, rebootCall{org: org, instanceID: instanceID})
	return f.rebootErr
}

const (
	testProviderOrg  = "infra"
	testMachineID    = "m1"
	testControllerID = "ctrl-1"
	testInstanceID   = "inst-1"
	testOwnerUID     = "uid-1"
)

func claimedMachine(claimUID, controllerID string) *nico.Machine {
	m := &nico.Machine{
		ID:          testMachineID,
		SiteID:      "site-1",
		Status:      nico.MachineStatusReady,
		ProviderOrg: testProviderOrg,
		Labels:      map[string]string{inventory.NICoClaimLabel: claimUID},
	}
	if controllerID != "" {
		m.ControllerMachineID = ptr(controllerID)
		m.InfrastructureProviderID = ptr("provider-id")
	}
	return m
}

func assignedMachine(claimUID, instanceUID string) *nico.Machine {
	m := claimedMachine(claimUID, testControllerID)
	m.InstanceID = ptr(testInstanceID)
	return m
}

func testAdapter(fake *fakeNICoPowerAPI, tenantOrg string) *NICoManagementClient {
	if tenantOrg == "" {
		tenantOrg = "osac"
	}
	return &NICoManagementClient{api: fake, tenantOrg: tenantOrg}
}

func ownerCtx(uid string) context.Context {
	return WithOwnerUID(context.Background(), uid)
}

var _ = Describe("NICo Management Adapter", func() {
	var fake *fakeNICoPowerAPI

	BeforeEach(func() {
		fake = newFakeNICoPowerAPI(claimedMachine(testOwnerUID, testControllerID))
	})

	Describe("GetPowerState", func() {
		DescribeTable("maps tray observations to PowerStatus",
			func(trayState string, expectedState PowerState, expectedTransitioning bool) {
				fake.trayPower[testControllerID] = &nico.TrayPower{State: trayState, DesiredStatus: nico.PowerPolicyStatusUnavailable}
				status, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
				Expect(err).NotTo(HaveOccurred())
				Expect(status.State).To(Equal(expectedState))
				Expect(status.IsTransitioning).To(Equal(expectedTransitioning))
			},
			Entry("settled On", nico.TrayPowerStateOn, PowerOn, false),
			Entry("settled Off", nico.TrayPowerStateOff, PowerOff, false),
			Entry("PoweringOn is transitioning", nico.TrayPowerStatePoweringOn, PowerOn, true),
			Entry("PoweringOff is transitioning", nico.TrayPowerStatePoweringOff, PowerOff, true),
		)

		DescribeTable("reports a pending change while the stored policy disagrees with the observation",
			func(actual, desiredState string, expected bool) {
				fake.trayPower[testControllerID] = &nico.TrayPower{
					State: actual, DesiredStatus: nico.PowerPolicyStatusAvailable, DesiredState: desiredState,
				}
				status, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
				Expect(err).NotTo(HaveOccurred())
				Expect(status.PendingChange).NotTo(BeNil())
				Expect(*status.PendingChange).To(Equal(expected))
			},
			Entry("accepted ForceOff not yet applied", nico.TrayPowerStateOn, nico.TrayPowerStateOff, true),
			Entry("accepted On not yet applied", nico.TrayPowerStateOff, nico.TrayPowerStateOn, true),
			Entry("policy converged Off", nico.TrayPowerStateOff, nico.TrayPowerStateOff, false),
			Entry("policy converged On", nico.TrayPowerStateOn, nico.TrayPowerStateOn, false),
		)

		DescribeTable("reports no pending change when the policy cannot queue one",
			func(policyStatus, desiredState string) {
				fake.trayPower[testControllerID] = &nico.TrayPower{
					State: nico.TrayPowerStateOn, DesiredStatus: policyStatus, DesiredState: desiredState,
				}
				status, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
				Expect(err).NotTo(HaveOccurred())
				Expect(status.PendingChange).NotTo(BeNil())
				Expect(*status.PendingChange).To(BeFalse())
			},
			Entry("disabled power management", nico.PowerPolicyStatusAvailable, nico.PowerPolicyStatePowerManagerDisabled),
			Entry("non-compute policy", nico.PowerPolicyStatusNotApplicable, ""),
		)

		It("treats an unrecognized policy state as pending", func() {
			fake.trayPower[testControllerID] = &nico.TrayPower{
				State: nico.TrayPowerStateOn, DesiredStatus: nico.PowerPolicyStatusAvailable, DesiredState: "SomethingElse",
			}
			status, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(status.PendingChange).NotTo(BeNil())
			Expect(*status.PendingChange).To(BeTrue())
		})

		It("treats an unreadable policy as pending", func() {
			fake.trayPower[testControllerID] = &nico.TrayPower{State: nico.TrayPowerStateOff, DesiredStatus: nico.PowerPolicyStatusUnavailable}
			status, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(status.PendingChange).NotTo(BeNil())
			Expect(*status.PendingChange).To(BeTrue())
		})

		It("returns unconfirmed for an unknown tray state", func() {
			fake.trayPower[testControllerID] = &nico.TrayPower{State: "SomethingElse"}
			_, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).To(MatchError(ErrPowerUnconfirmed))
		})

		It("returns unconfirmed when the tray read fails", func() {
			fake.trayErr = &nico.APIError{StatusCode: 404, Message: "tray not found"}
			_, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).To(MatchError(ErrPowerUnconfirmed))
		})

		It("returns unconfirmed when the machine has no controller hardware", func() {
			fake.machines[testMachineID] = claimedMachine(testOwnerUID, "")
			_, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).To(MatchError(ErrPowerUnconfirmed))
		})

		It("returns unconfirmed when the machine has no provider org", func() {
			machine := claimedMachine(testOwnerUID, testControllerID)
			machine.ProviderOrg = ""
			fake.machines[testMachineID] = machine
			_, err := testAdapter(fake, "").GetPowerState(context.Background(), testMachineID)
			Expect(err).To(MatchError(ErrPowerUnconfirmed))
		})

	})

	Describe("SetPowerState", func() {
		It("powers on through the provider org", func() {
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.powerCalls).To(HaveLen(1))
			Expect(fake.powerCalls[0].org).To(Equal(testProviderOrg))
			Expect(fake.powerCalls[0].action).To(Equal(nico.MachinePowerActionOn))
		})

		It("powers off with ForceOff", func() {
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOff)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.powerCalls[0].action).To(Equal(nico.MachinePowerActionForceOff))
		})

		It("refuses a write when the machine has no provider org", func() {
			machine := assignedMachine(testOwnerUID, testOwnerUID)
			machine.ProviderOrg = ""
			fake.machines[testMachineID] = machine
			fake.instances[testInstanceID] = &nico.Instance{
				ID: testInstanceID, Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
			}
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(err).To(MatchError(ContainSubstring("no infrastructure provider org")))
			Expect(fake.powerCalls).To(BeEmpty())
		})

		It("refuses a write without owner context", func() {
			err := testAdapter(fake, "").SetPowerState(context.Background(), testMachineID, PowerOn)
			Expect(err).To(MatchError(ContainSubstring("UID in the context")))
			Expect(fake.powerCalls).To(BeEmpty())
		})

		It("refuses a machine claimed by another BMI", func() {
			fake.machines[testMachineID] = claimedMachine("uid-other", testControllerID)
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(errors.Is(err, ErrNotOwner)).To(BeTrue())
			Expect(fake.powerCalls).To(BeEmpty())
		})

		It("refuses when the attached Instance belongs to another BMI", func() {
			fake.machines[testMachineID] = assignedMachine(testOwnerUID, "uid-other")
			fake.instances[testInstanceID] = &nico.Instance{
				ID: testInstanceID, Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: "uid-other"},
			}
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(errors.Is(err, ErrNotOwner)).To(BeTrue())
			Expect(fake.powerCalls).To(BeEmpty())
		})

		It("allows power when an owned Instance is attached", func() {
			fake.machines[testMachineID] = assignedMachine(testOwnerUID, testOwnerUID)
			fake.instances[testInstanceID] = &nico.Instance{
				ID: testInstanceID, Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
			}
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOff)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.powerCalls).To(HaveLen(1))
		})

		It("maps a 409 conflict to ErrTransitioning", func() {
			fake.powerErr = &nico.APIError{StatusCode: 409, Message: "conflict"}
			err := testAdapter(fake, "").SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(errors.Is(err, ErrTransitioning)).To(BeTrue())
		})
	})

	Describe("TriggerRestart", func() {
		It("reboots the Instance through the tenant org", func() {
			fake.machines[testMachineID] = assignedMachine(testOwnerUID, testOwnerUID)
			fake.instances[testInstanceID] = &nico.Instance{
				ID: testInstanceID, Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
			}
			err := testAdapter(fake, "").TriggerRestart(ownerCtx(testOwnerUID), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.rebootCalls).To(HaveLen(1))
			Expect(fake.rebootCalls[0].org).To(Equal("osac"))
			Expect(fake.rebootCalls[0].instanceID).To(Equal(testInstanceID))
		})

		It("refuses a machine without an Instance", func() {
			err := testAdapter(fake, "").TriggerRestart(ownerCtx(testOwnerUID), testMachineID)
			Expect(err).To(MatchError(ContainSubstring("no attached instance")))
		})

		It("refuses without owner context", func() {
			err := testAdapter(fake, "").TriggerRestart(context.Background(), testMachineID)
			Expect(err).To(MatchError(ContainSubstring("UID in the context")))
		})
	})

	Describe("IsRestartComplete", func() {
		BeforeEach(func() {
			fake.machines[testMachineID] = assignedMachine(testOwnerUID, testOwnerUID)
		})

		It("reports complete when the Instance is Ready", func() {
			fake.instances[testInstanceID] = &nico.Instance{ID: testInstanceID, Status: nico.InstanceStatusReady}
			complete, err := testAdapter(fake, "").IsRestartComplete(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(complete).To(BeTrue())
		})

		It("reports incomplete when the Instance is still provisioning", func() {
			fake.instances[testInstanceID] = &nico.Instance{ID: testInstanceID, Status: "Provisioning"}
			complete, err := testAdapter(fake, "").IsRestartComplete(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(complete).To(BeFalse())
		})
	})

	Describe("Capabilities", func() {
		It("reports Secure Boot as unsupported", func() {
			Expect(testAdapter(fake, "").Capabilities().SecureBoot).To(Equal(SecureBootSupportUnsupported))
		})
	})

	Describe("NewNICoManagementClient", func() {
		It("builds a client from valid options", func() {
			cfg := &Config{
				Name: "nico-management", Type: "nico",
				Options: map[string]any{
					"nico": map[string]any{
						"url": "http://nico.example.com", "org": "osac",
						"credentials": map[string]any{
							"tokenUrl": "http://idp.example.com/token",
							"clientId": "osac-nico", "clientSecret": "secret",
						},
					},
				},
			}
			client, err := NewNICoManagementClient(context.Background(), cfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(client).NotTo(BeNil())
		})

		It("fails without nico options", func() {
			cfg := &Config{Name: "nico-management", Type: "nico", Options: map[string]any{}}
			_, err := NewNICoManagementClient(context.Background(), cfg)
			Expect(err).To(MatchError(ContainSubstring("nico options not found")))
		})

		It("requires org", func() {
			cfg := &Config{
				Name: "nico-management", Type: "nico",
				Options: map[string]any{
					"nico": map[string]any{
						"url": "http://nico.example.com",
						"credentials": map[string]any{
							"tokenUrl": "http://idp.example.com/token",
							"clientId": "osac-nico", "clientSecret": "secret",
						},
					},
				},
			}
			_, err := NewNICoManagementClient(context.Background(), cfg)
			Expect(err).To(MatchError(ContainSubstring("org is required")))
		})

		It("uses org as the tenant org", func() {
			cfg := &Config{
				Name: "nico-management", Type: "nico",
				Options: map[string]any{
					"nico": map[string]any{
						"url": "http://nico.example.com", "org": "tenant-1",
						"credentials": map[string]any{
							"tokenUrl": "http://idp.example.com/token",
							"clientId": "osac-nico", "clientSecret": "secret",
						},
					},
				},
			}
			client, err := NewNICoManagementClient(context.Background(), cfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(client.(*NICoManagementClient).tenantOrg).To(Equal("tenant-1"))
		})
	})

	Describe("org routing", func() {
		const tenantOrg = "tenant-1"

		assignedSetup := func(fake *fakeNICoPowerAPI) {
			fake.machines[testMachineID] = assignedMachine(testOwnerUID, testOwnerUID)
			fake.instances[testInstanceID] = &nico.Instance{
				ID: testInstanceID, Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
			}
		}

		It("reads the attached Instance from the tenant org during SetPowerState", func() {
			assignedSetup(fake)
			err := testAdapter(fake, tenantOrg).SetPowerState(ownerCtx(testOwnerUID), testMachineID, PowerOn)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.instanceCalls).To(HaveLen(1))
			Expect(fake.instanceCalls[0].org).To(Equal(tenantOrg),
				"verifyOwner must read the Instance from the tenant org, not the provider org")
		})

		It("sends the reboot to the tenant org", func() {
			assignedSetup(fake)
			err := testAdapter(fake, tenantOrg).TriggerRestart(ownerCtx(testOwnerUID), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.rebootCalls).To(HaveLen(1))
			Expect(fake.rebootCalls[0].org).To(Equal(tenantOrg))
		})

		It("reads the Instance status from the tenant org", func() {
			assignedSetup(fake)
			_, err := testAdapter(fake, tenantOrg).IsRestartComplete(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.instanceCalls).To(HaveLen(1))
			Expect(fake.instanceCalls[0].org).To(Equal(tenantOrg))
		})

		It("reads the tray from the provider org, not the tenant org", func() {
			fake.trayPower[testControllerID] = &nico.TrayPower{State: nico.TrayPowerStateOn}
			_, err := testAdapter(fake, tenantOrg).GetPowerState(context.Background(), testMachineID)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.trayCallOrgs).To(HaveLen(1))
			Expect(fake.trayCallOrgs[0]).To(Equal(testProviderOrg),
				"tray reads must use the provider org from the config")
		})
	})
})
