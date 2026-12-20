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
	"encoding/json"
	"errors"
	"fmt"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/nico"
)

var (
	_ Client        = (*NICoManagementClient)(nil)
	_ NewClientFunc = NewClientFunc(NewNICoManagementClient)
)

// ErrPowerUnconfirmed means the reading was transitional or unavailable;
// the caller must observe again before acting.
var ErrPowerUnconfirmed = errors.New("nico power state is not confirmed")

// ErrNotOwner means the Machine or its attached Instance belongs to
// a different BareMetalInstance.
var ErrNotOwner = errors.New("nico allocation is not owned by the requesting bare metal instance")

type ownerKey struct{}

// WithOwnerUID returns a context carrying the UID of the BareMetalInstance
// making the request.
func WithOwnerUID(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, ownerKey{}, uid)
}

// OwnerUIDFromContext returns the BareMetalInstance UID making the request.
func OwnerUIDFromContext(ctx context.Context) (string, bool) {
	uid, ok := ctx.Value(ownerKey{}).(string)
	return uid, ok
}

func init() {
	newClientFuncs["nico"] = NewNICoManagementClient
}

// nicoPowerAPI is the subset of the NICo REST client the adapter needs.
type nicoPowerAPI interface {
	GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*nico.Machine, error)
	MachinePowerControl(ctx context.Context, providerOrg, machineID, action string) error
	GetTrayPower(ctx context.Context, providerOrg, controllerMachineID, siteID string) (*nico.TrayPower, error)
	GetInstance(ctx context.Context, tenantOrg, instanceID string) (*nico.Instance, error)
	TriggerInstanceReboot(ctx context.Context, tenantOrg, instanceID string) error
}

// NICoManagementClient implements management.Client for NICo.
// Machine, tray, and power calls use the provider org discovered from the
// Machine; Instance calls use the tenant org.
type NICoManagementClient struct {
	api       nicoPowerAPI
	tenantOrg string
}

type nicoManagementOptions struct {
	URL         string                    `json:"url"`
	Org         string                    `json:"org"`
	Credentials nicoManagementCredentials `json:"credentials"`
}

type nicoManagementCredentials struct {
	TokenURL         string `json:"tokenUrl"`
	ClientID         string `json:"clientId"`
	ClientSecret     string `json:"clientSecret"`
	ClientSecretFile string `json:"clientSecretFile"`
	CAFile           string `json:"caFile"`
}

func NewNICoManagementClient(_ context.Context, cfg *Config) (Client, error) {
	raw, ok := cfg.Options["nico"]
	if !ok {
		return nil, fmt.Errorf("nico options not found in management config")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal nico options: %w", err)
	}
	var opts nicoManagementOptions
	if err := json.Unmarshal(encoded, &opts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal nico options: %w", err)
	}
	if opts.Org == "" {
		return nil, fmt.Errorf("nico org is required")
	}
	api, err := nico.New(nico.Config{
		URL:              opts.URL,
		Org:              opts.Org,
		TokenURL:         opts.Credentials.TokenURL,
		ClientID:         opts.Credentials.ClientID,
		ClientSecret:     opts.Credentials.ClientSecret,
		ClientSecretFile: opts.Credentials.ClientSecretFile,
		CAFile:           opts.Credentials.CAFile,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create nico client: %w", err)
	}
	return &NICoManagementClient{api: api, tenantOrg: opts.Org}, nil
}

func (c *NICoManagementClient) Capabilities() ProviderCapabilities {
	// TODO: NICo has firmware APIs but the current design excludes
	// firmware/BIOS management; revisit when a design task adds it.
	return ProviderCapabilities{SecureBoot: SecureBootSupportUnsupported}
}

// GetPowerState returns the observed power state from the tray hardware and
// whether the provider still has a power change pending for the Machine.
func (c *NICoManagementClient) GetPowerState(ctx context.Context, hostID string) (*PowerStatus, error) {
	machine, err := c.getMachine(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if machine.ControllerMachineID == nil || *machine.ControllerMachineID == "" {
		return nil, fmt.Errorf("%w: machine %s is not linked to controller hardware", ErrPowerUnconfirmed, hostID)
	}
	if machine.ProviderOrg == "" {
		return nil, fmt.Errorf("%w: machine %s has no infrastructure provider org", ErrPowerUnconfirmed, hostID)
	}
	tray, err := c.api.GetTrayPower(ctx, machine.ProviderOrg, *machine.ControllerMachineID, machine.SiteID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPowerUnconfirmed, err)
	}
	var state PowerState
	var transitioning bool
	switch tray.State {
	case nico.TrayPowerStateOn:
		state = PowerOn
	case nico.TrayPowerStateOff:
		state = PowerOff
	case nico.TrayPowerStatePoweringOn:
		state, transitioning = PowerOn, true
	case nico.TrayPowerStatePoweringOff:
		state, transitioning = PowerOff, true
	default:
		return nil, fmt.Errorf("%w: tray reported unknown state %q", ErrPowerUnconfirmed, tray.State)
	}
	pending := policyPending(tray, state)
	return &PowerStatus{State: state, IsTransitioning: transitioning, PendingChange: &pending}, nil
}

// policyPending reports whether NICo still has an accepted power change it
// can apply to the Machine. The machine power endpoint only acknowledges a
// command, and the tray endpoint returns the observation and the stored
// policy as independent sections that can describe different instants, so a
// readable On/Off policy that disagrees with the settled observation is
// still pending. The policy state is set only when the status is Available,
// so it is read first; a policy without a representable state stays pending
// — release waits rather than assuming the change drained — except for
// non-compute resources, which cannot queue changes.
func policyPending(tray *nico.TrayPower, observed PowerState) bool {
	switch tray.DesiredState {
	case nico.TrayPowerStateOn:
		return observed != PowerOn
	case nico.TrayPowerStateOff:
		return observed != PowerOff
	case nico.PowerPolicyStatePowerManagerDisabled:
		return false
	}
	// No representable policy state: non-compute resources cannot queue
	// changes, anything else is unreadable and stays pending.
	return tray.DesiredStatus != nico.PowerPolicyStatusNotApplicable
}

// SetPowerState verifies ownership and requests a Machine power change.
func (c *NICoManagementClient) SetPowerState(ctx context.Context, hostID string, target PowerState) error {
	machine, err := c.getMachine(ctx, hostID)
	if err != nil {
		return err
	}
	if err := c.verifyOwner(ctx, machine, hostID); err != nil {
		return err
	}
	if machine.ProviderOrg == "" {
		return fmt.Errorf("machine %s has no infrastructure provider org", hostID)
	}
	var action string
	switch target {
	case PowerOn:
		action = nico.MachinePowerActionOn
	case PowerOff:
		action = nico.MachinePowerActionForceOff
	default:
		return fmt.Errorf("unsupported nico power target %q", string(target))
	}
	if err := c.api.MachinePowerControl(ctx, machine.ProviderOrg, hostID, action); err != nil {
		if nico.IsConflict(err) {
			return ErrTransitioning
		}
		return fmt.Errorf("failed to set nico machine %s power to %s: %w", hostID, string(target), err)
	}
	return nil
}

// TriggerRestart reboots the Instance attached to the Machine.
func (c *NICoManagementClient) TriggerRestart(ctx context.Context, hostID string) error {
	machine, err := c.getMachine(ctx, hostID)
	if err != nil {
		return err
	}
	if err := c.verifyOwner(ctx, machine, hostID); err != nil {
		return err
	}
	if !machine.Assigned() {
		return fmt.Errorf("nico machine %s has no attached instance to reboot", hostID)
	}
	if err := c.api.TriggerInstanceReboot(ctx, c.tenantOrg, *machine.InstanceID); err != nil {
		if nico.IsConflict(err) {
			return ErrTransitioning
		}
		return fmt.Errorf("failed to reboot nico instance %s: %w", *machine.InstanceID, err)
	}
	return nil
}

// IsRestartComplete reports whether the reboot reached Ready. The reboot
// PATCH atomically reports Rebooting, so a poll after the request never sees
// the pre-reboot Ready.
func (c *NICoManagementClient) IsRestartComplete(ctx context.Context, hostID string) (bool, error) {
	machine, err := c.getMachine(ctx, hostID)
	if err != nil {
		return false, err
	}
	if !machine.Assigned() {
		return false, fmt.Errorf("nico machine %s has no attached instance to observe", hostID)
	}
	instance, err := c.api.GetInstance(ctx, c.tenantOrg, *machine.InstanceID)
	if err != nil {
		return false, fmt.Errorf("failed to read nico instance %s: %w", *machine.InstanceID, err)
	}
	return instance.Status == nico.InstanceStatusReady, nil
}

func (c *NICoManagementClient) getMachine(ctx context.Context, hostID string) (*nico.Machine, error) {
	machine, err := c.api.GetMachine(ctx, hostID, false)
	if err != nil {
		return nil, fmt.Errorf("failed to read nico machine %s: %w", hostID, err)
	}
	return machine, nil
}

// verifyOwner checks the Machine's claim and, when an Instance is attached,
// its UID label against the requesting BMI's UID.
func (c *NICoManagementClient) verifyOwner(ctx context.Context, machine *nico.Machine, hostID string) error {
	owner, ok := OwnerUIDFromContext(ctx)
	if !ok || owner == "" {
		return fmt.Errorf("nico power operations require the requesting bare metal instance UID in the context")
	}
	claim := machine.Labels[inventory.NICoClaimLabel]
	if claim == "" || claim != owner {
		return fmt.Errorf("%w: nico machine %s is claimed by %q", ErrNotOwner, hostID, claim)
	}
	if !machine.Assigned() {
		return nil
	}
	instance, err := c.api.GetInstance(ctx, c.tenantOrg, *machine.InstanceID)
	if err != nil {
		return fmt.Errorf("failed to read nico instance %s: %w", *machine.InstanceID, err)
	}
	instanceUID := instance.Labels[inventory.NICoClaimLabel]
	if instanceUID == "" || instanceUID != owner {
		return fmt.Errorf("%w: nico instance %s carries uid %q", ErrNotOwner, *machine.InstanceID, instanceUID)
	}
	return nil
}
