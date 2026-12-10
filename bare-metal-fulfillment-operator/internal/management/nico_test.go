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
	"fmt"
	"testing"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/nico"
)

// powerCall captures one Machine power request.
type powerCall struct {
	org       string
	machineID string
	action    string
}

// rebootCall captures one Instance reboot request.
type rebootCall struct {
	org        string
	instanceID string
}

// fakeNICoPowerAPI is an in-memory nicoPowerAPI used to exercise the
// management adapter without HTTP.
type fakeNICoPowerAPI struct {
	machines  map[string]*nico.Machine
	instances map[string]*nico.Instance
	provider  *nico.InfrastructureProvider

	trayPower map[string]string // controllerMachineID -> power state
	trayErr   error

	powerCalls  []powerCall
	powerErr    error
	rebootCalls []rebootCall
	rebootErr   error
}

func newFakeNICoPowerAPI(machine *nico.Machine, provider *nico.InfrastructureProvider) *fakeNICoPowerAPI {
	machines := map[string]*nico.Machine{}
	if machine != nil {
		machines[machine.ID] = machine
	}
	return &fakeNICoPowerAPI{
		machines:  machines,
		instances: map[string]*nico.Instance{},
		provider:  provider,
		trayPower: map[string]string{},
	}
}

func (f *fakeNICoPowerAPI) GetMachine(_ context.Context, machineID string, _ bool) (*nico.Machine, error) {
	machine, ok := f.machines[machineID]
	if !ok {
		return nil, &nico.APIError{StatusCode: 404, Message: "machine not found"}
	}
	return machine, nil
}

func (f *fakeNICoPowerAPI) CurrentInfrastructureProvider(_ context.Context) (*nico.InfrastructureProvider, error) {
	if f.provider == nil {
		return nil, errors.New("no provider configured")
	}
	return f.provider, nil
}

func (f *fakeNICoPowerAPI) MachinePowerControl(_ context.Context, providerOrg, machineID, action string) error {
	f.powerCalls = append(f.powerCalls, powerCall{org: providerOrg, machineID: machineID, action: action})
	if f.powerErr != nil {
		if callCount := len(f.powerCalls); callCount == 1 {
			return f.powerErr
		}
	}
	return nil
}

func (f *fakeNICoPowerAPI) GetTrayPower(_ context.Context, providerOrg, controllerMachineID, _ string) (string, error) {
	if f.trayErr != nil {
		return "", f.trayErr
	}
	state, ok := f.trayPower[controllerMachineID]
	if !ok {
		return "", errors.New("tray not found")
	}
	return state, nil
}

func (f *fakeNICoPowerAPI) GetInstance(_ context.Context, _ string, instanceID string) (*nico.Instance, error) {
	instance, ok := f.instances[instanceID]
	if !ok {
		return nil, &nico.APIError{StatusCode: 404, Message: "instance not found"}
	}
	return instance, nil
}

func (f *fakeNICoPowerAPI) TriggerInstanceReboot(_ context.Context, tenantOrg, instanceID string) error {
	f.rebootCalls = append(f.rebootCalls, rebootCall{org: tenantOrg, instanceID: instanceID})
	if f.rebootErr != nil {
		return f.rebootErr
	}
	return nil
}

func ptr(s string) *string { return &s }

func nicoMachine(id, instanceID, claimUID string) *nico.Machine {
	m := &nico.Machine{
		ID:     id,
		SiteID: "site-1",
		Status: nico.MachineStatusReady,
		Labels: map[string]string{inventory.NICoClaimLabel: claimUID},
	}
	if instanceID != "" {
		m.InstanceID = ptr(instanceID)
	}
	return m
}

func testNICoManagement(api nicoPowerAPI) *NICoManagementClient {
	return &NICoManagementClient{api: api, tenantOrg: "osac"}
}

const (
	testProviderOrg  = "infra"
	testProviderID   = "provider-1"
	testTenantOrg    = "osac"
	testMachineID    = "m1"
	testControllerID = "ctrl-1"
	testInstanceID   = "inst-1"
	testOwnerUID     = "uid-1"
	otherOwnerUID    = "uid-other"
)

func testProvider() *nico.InfrastructureProvider {
	return &nico.InfrastructureProvider{ID: testProviderID, Org: testProviderOrg}
}

func TestNICoGetPowerState(t *testing.T) {
	tests := []struct {
		name          string
		setup         func(*fakeNICoPowerAPI)
		expectedState PowerState
		expectedTrans bool
		expectErr     bool
		errContains   string
	}{
		{
			name: "settled on",
			setup: func(f *fakeNICoPowerAPI) {
				f.trayPower[testControllerID] = nico.TrayPowerStateOn
			},
			expectedState: PowerOn,
		},
		{
			name: "settled off",
			setup: func(f *fakeNICoPowerAPI) {
				f.trayPower[testControllerID] = nico.TrayPowerStateOff
			},
			expectedState: PowerOff,
		},
		{
			name: "powering on is transitioning",
			setup: func(f *fakeNICoPowerAPI) {
				f.trayPower[testControllerID] = nico.TrayPowerStatePoweringOn
			},
			expectedState: PowerOn,
			expectedTrans: true,
		},
		{
			name: "powering off is transitioning",
			setup: func(f *fakeNICoPowerAPI) {
				f.trayPower[testControllerID] = nico.TrayPowerStatePoweringOff
			},
			expectedState: PowerOff,
			expectedTrans: true,
		},
		{
			name: "unknown state is unconfirmed",
			setup: func(f *fakeNICoPowerAPI) {
				f.trayPower[testControllerID] = "SomethingElse"
			},
			expectErr:   true,
			errContains: "not confirmed",
		},
		{
			name:        "tray read failure is unconfirmed",
			expectErr:   true,
			errContains: "not confirmed",
		},
		{
			name: "machine without controller id is unconfirmed",
			setup: func(f *fakeNICoPowerAPI) {
				f.machines[testMachineID].ControllerMachineID = nil
			},
			expectErr:   true,
			errContains: "not confirmed",
		},
		{
			name: "machine from a different provider is an error",
			setup: func(f *fakeNICoPowerAPI) {
				f.machines[testMachineID].InfrastructureProviderID = ptr("other-provider")
			},
			expectErr:   true,
			errContains: "provider",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			machine := nicoMachine(testMachineID, "", testOwnerUID)
			machine.ControllerMachineID = ptr(testControllerID)
			machine.InfrastructureProviderID = ptr(testProviderID)
			api := newFakeNICoPowerAPI(machine, testProvider())
			if tc.setup != nil {
				tc.setup(api)
			}
			client := testNICoManagement(api)
			status, err := client.GetPowerState(context.Background(), testMachineID)
			if tc.expectErr {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.errContains)
				}
				if tc.errContains != "" && !containsStr(err.Error(), tc.errContains) {
					t.Fatalf("expected error containing %q, got %q", tc.errContains, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if status.State != tc.expectedState {
				t.Fatalf("expected state %q, got %q", tc.expectedState, status.State)
			}
			if status.IsTransitioning != tc.expectedTrans {
				t.Fatalf("expected transitioning=%v, got %v", tc.expectedTrans, status.IsTransitioning)
			}
		})
	}
}

func containsStr(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && fmt.Sprintf("%s", s) != "" && indexOf(s, substr) >= 0)
}

func indexOf(s, substr string) int {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

func TestNICoSetPowerState(t *testing.T) {
	machineSetup := func(claimUID, instanceID, instanceUID string) *fakeNICoPowerAPI {
		machine := nicoMachine(testMachineID, instanceID, claimUID)
		machine.ControllerMachineID = ptr(testControllerID)
		machine.InfrastructureProviderID = ptr(testProviderID)
		api := newFakeNICoPowerAPI(machine, testProvider())
		machine.InstanceID = nil
		if instanceID != "" {
			machine.InstanceID = ptr(instanceID)
			api.instances[instanceID] = &nico.Instance{
				ID:     instanceID,
				Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: instanceUID},
			}
		}
		return api
	}

	tests := []struct {
		name        string
		owner       string
		claimUID    string
		instanceID  string
		instanceUID string
		target      PowerState
		expectErr   bool
		errIs       error
		expectCalls int
		expectOrg   string
		expectAct   string
	}{
		{
			name:        "power on passes ownership and target to provider org",
			owner:       testOwnerUID,
			claimUID:    testOwnerUID,
			target:      PowerOn,
			expectCalls: 1,
			expectOrg:   testProviderOrg,
			expectAct:   nico.MachinePowerActionOn,
		},
		{
			name:        "power off uses ForceOff",
			owner:       testOwnerUID,
			claimUID:    testOwnerUID,
			target:      PowerOff,
			expectCalls: 1,
			expectOrg:   testProviderOrg,
			expectAct:   nico.MachinePowerActionForceOff,
		},
		{
			name:      "missing owner is rejected",
			claimUID:  testOwnerUID,
			target:    PowerOn,
			expectErr: true,
		},
		{
			name:      "claim of another bmi is rejected",
			owner:     testOwnerUID,
			claimUID:  otherOwnerUID,
			target:    PowerOn,
			expectErr: true,
			errIs:     ErrNotOwner,
		},
		{
			name:        "instance of another bmi is rejected",
			owner:       testOwnerUID,
			claimUID:    testOwnerUID,
			instanceID:  testInstanceID,
			instanceUID: otherOwnerUID,
			target:      PowerOn,
			expectErr:   true,
			errIs:       ErrNotOwner,
		},
		{
			name:        "assigned instance owned by caller allows power",
			owner:       testOwnerUID,
			claimUID:    testOwnerUID,
			instanceID:  testInstanceID,
			instanceUID: testOwnerUID,
			target:      PowerOff,
			expectCalls: 1,
			expectOrg:   testProviderOrg,
			expectAct:   nico.MachinePowerActionForceOff,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := machineSetup(tc.claimUID, tc.instanceID, tc.instanceUID)
			client := testNICoManagement(api)

			var ctx context.Context = context.Background()
			if tc.owner != "" {
				ctx = WithOwnerUID(ctx, tc.owner)
			}
			err := client.SetPowerState(ctx, testMachineID, tc.target)

			if tc.expectErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.errIs != nil && !errors.Is(err, tc.errIs) {
					t.Fatalf("expected error %v, got %v", tc.errIs, err)
				}
				if len(api.powerCalls) != 0 {
					t.Fatalf("expected no power calls, got %d", len(api.powerCalls))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(api.powerCalls) != tc.expectCalls {
				t.Fatalf("expected %d power calls, got %d", tc.expectCalls, len(api.powerCalls))
			}
			call := api.powerCalls[0]
			if call.org != tc.expectOrg {
				t.Fatalf("expected org %q, got %q", tc.expectOrg, call.org)
			}
			if call.action != tc.expectAct {
				t.Fatalf("expected action %q, got %q", tc.expectAct, call.action)
			}
		})
	}
}

func TestNICoSetPowerStateConflictIsTransitioning(t *testing.T) {
	api := machineSetup2()
	api.powerErr = &nico.APIError{StatusCode: 409, Message: "conflict"}
	client := testNICoManagement(api)
	ctx := WithOwnerUID(context.Background(), testOwnerUID)
	err := client.SetPowerState(ctx, testMachineID, PowerOn)
	if !errors.Is(err, ErrTransitioning) {
		t.Fatalf("expected ErrTransitioning, got %v", err)
	}
}

func machineSetup2() *fakeNICoPowerAPI {
	machine := nicoMachine(testMachineID, "", testOwnerUID)
	machine.ControllerMachineID = ptr(testControllerID)
	machine.InfrastructureProviderID = ptr(testProviderID)
	return newFakeNICoPowerAPI(machine, testProvider())
}

func TestNICoTriggerRestart(t *testing.T) {
	machineBuilder := func(instanceID, instanceUID string) *fakeNICoPowerAPI {
		machine := nicoMachine(testMachineID, instanceID, testOwnerUID)
		machine.ControllerMachineID = ptr(testControllerID)
		machine.InfrastructureProviderID = ptr(testProviderID)
		api := newFakeNICoPowerAPI(machine, testProvider())
		machine.InstanceID = nil
		if instanceID != "" {
			machine.InstanceID = ptr(instanceID)
			api.instances[instanceID] = &nico.Instance{
				ID:     instanceID,
				Status: nico.InstanceStatusReady,
				Labels: map[string]string{inventory.NICoClaimLabel: instanceUID},
			}
		}
		return api
	}

	t.Run("reboot sends triggerReboot to tenant org instance", func(t *testing.T) {
		api := machineBuilder(testInstanceID, testOwnerUID)
		client := testNICoManagement(api)
		ctx := WithOwnerUID(context.Background(), testOwnerUID)
		if err := client.TriggerRestart(ctx, testMachineID); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(api.rebootCalls) != 1 {
			t.Fatalf("expected 1 reboot call, got %d", len(api.rebootCalls))
		}
		call := api.rebootCalls[0]
		if call.org != testTenantOrg {
			t.Fatalf("expected tenant org %q, got %q", testTenantOrg, call.org)
		}
		if call.instanceID != testInstanceID {
			t.Fatalf("expected instance %q, got %q", testInstanceID, call.instanceID)
		}
	})

	t.Run("unassigned machine cannot restart", func(t *testing.T) {
		api := machineBuilder("", "")
		client := testNICoManagement(api)
		ctx := WithOwnerUID(context.Background(), testOwnerUID)
		err := client.TriggerRestart(ctx, testMachineID)
		if err == nil {
			t.Fatal("expected error for machine without instance")
		}
	})

	t.Run("missing owner is rejected", func(t *testing.T) {
		api := machineBuilder(testInstanceID, testOwnerUID)
		client := testNICoManagement(api)
		err := client.TriggerRestart(context.Background(), testMachineID)
		if err == nil {
			t.Fatal("expected error without owner context")
		}
	})
}

func TestNICoIsRestartComplete(t *testing.T) {
	t.Run("ready instance is restart complete", func(t *testing.T) {
		machine := nicoMachine(testMachineID, testInstanceID, testOwnerUID)
		api := newFakeNICoPowerAPI(machine, testProvider())
		api.instances[testInstanceID] = &nico.Instance{
			ID:     testInstanceID,
			Status: nico.InstanceStatusReady,
			Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
		}
		client := testNICoManagement(api)
		complete, err := client.IsRestartComplete(context.Background(), testMachineID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !complete {
			t.Fatal("expected restart complete")
		}
	})

	t.Run("provisioning instance is not complete", func(t *testing.T) {
		machine := nicoMachine(testMachineID, testInstanceID, testOwnerUID)
		api := newFakeNICoPowerAPI(machine, testProvider())
		api.instances[testInstanceID] = &nico.Instance{
			ID:     testInstanceID,
			Status: "Provisioning",
			Labels: map[string]string{inventory.NICoClaimLabel: testOwnerUID},
		}
		client := testNICoManagement(api)
		complete, err := client.IsRestartComplete(context.Background(), testMachineID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if complete {
			t.Fatal("expected restart not complete")
		}
	})
}

func TestNICoCapabilities(t *testing.T) {
	client := testNICoManagement(machineSetup2())
	if client.Capabilities().SecureBoot != SecureBootSupportUnsupported {
		t.Fatal("expected Secure Boot unsupported for NICo")
	}
}

func TestNewNICoManagementClient(t *testing.T) {
	t.Run("valid config creates a client", func(t *testing.T) {
		cfg := &Config{
			Name: "nico-management",
			Type: "nico",
			Options: map[string]any{
				"nico": map[string]any{
					"url": "http://nico.example.com",
					"org": "osac",
					"credentials": map[string]any{
						"tokenUrl":     "http://idp.example.com/token",
						"clientId":     "osac-nico",
						"clientSecret": "secret",
					},
				},
			},
		}
		client, err := NewNICoManagementClient(context.Background(), cfg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if client == nil {
			t.Fatal("expected a client")
		}
	})

	t.Run("missing nico options is an error", func(t *testing.T) {
		cfg := &Config{Name: "nico-management", Type: "nico", Options: map[string]any{}}
		_, err := NewNICoManagementClient(context.Background(), cfg)
		if err == nil {
			t.Fatal("expected error without nico options")
		}
	})
}
