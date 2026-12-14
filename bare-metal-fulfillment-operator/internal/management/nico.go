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
	CurrentInfrastructureProvider(ctx context.Context) (*nico.InfrastructureProvider, error)
	MachinePowerControl(ctx context.Context, providerOrg, machineID, action string) error
	GetTrayPower(ctx context.Context, providerOrg, controllerMachineID, siteID string) (string, error)
	GetInstance(ctx context.Context, tenantOrg, instanceID string) (*nico.Instance, error)
	TriggerInstanceReboot(ctx context.Context, tenantOrg, instanceID string) error
}

// NICoManagementClient implements management.Client for NICo.
// Machine and tray power run in the provider org; Instance reboots
// run in the configured tenant org.
type NICoManagementClient struct {
	api       nicoPowerAPI
	tenantOrg string
}

type nicoManagementOptions struct {
	URL         string                    `json:"url"`
	Org         string                    `json:"org"`
	ProviderOrg string                    `json:"providerOrg"`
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
	// org is the tenant org (instance reads and reboots); providerOrg is the
	// provider org (machine, tray, and infrastructure-provider calls). They
	// default to the same value in single-org environments.
	providerOrg := opts.ProviderOrg
	if providerOrg == "" {
		providerOrg = opts.Org
	}
	api, err := nico.New(nico.Config{
		URL:              opts.URL,
		Org:              providerOrg,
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

// GetPowerState returns the observed power state from the tray hardware.
func (c *NICoManagementClient) GetPowerState(ctx context.Context, hostID string) (*PowerStatus, error) {
	machine, err := c.getMachine(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if machine.ControllerMachineID == nil || *machine.ControllerMachineID == "" {
		return nil, fmt.Errorf("%w: machine %s is not linked to controller hardware", ErrPowerUnconfirmed, hostID)
	}
	providerOrg, err := c.providerOrgFor(ctx, machine)
	if err != nil {
		return nil, err
	}
	state, err := c.api.GetTrayPower(ctx, providerOrg, *machine.ControllerMachineID, machine.SiteID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPowerUnconfirmed, err)
	}
	switch state {
	case nico.TrayPowerStateOn:
		return &PowerStatus{State: PowerOn}, nil
	case nico.TrayPowerStateOff:
		return &PowerStatus{State: PowerOff}, nil
	case nico.TrayPowerStatePoweringOn:
		return &PowerStatus{State: PowerOn, IsTransitioning: true}, nil
	case nico.TrayPowerStatePoweringOff:
		return &PowerStatus{State: PowerOff, IsTransitioning: true}, nil
	default:
		return nil, fmt.Errorf("%w: tray reported unknown state %q", ErrPowerUnconfirmed, state)
	}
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
	providerOrg, err := c.providerOrgFor(ctx, machine)
	if err != nil {
		return err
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
	if err := c.api.MachinePowerControl(ctx, providerOrg, hostID, action); err != nil {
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

// providerOrgFor resolves the provider org. The provider is cached after
// the first lookup; machines from a different provider are rejected.
func (c *NICoManagementClient) providerOrgFor(ctx context.Context, machine *nico.Machine) (string, error) {
	provider, err := c.api.CurrentInfrastructureProvider(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to resolve nico infrastructure provider: %w", err)
	}
	if id := machine.InfrastructureProviderID; id != nil && *id != "" && provider.ID != "" && *id != provider.ID {
		return "", fmt.Errorf("nico machine belongs to infrastructure provider %q, not the installation provider %q", *id, provider.ID)
	}
	return provider.Org, nil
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
