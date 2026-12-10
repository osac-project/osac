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

// Package management provides a backend-agnostic interface to the bare metal
// host-management plane. This file implements the NICo backend: BMF reads the
// observed power state through the provider org's tray API, changes Machine
// power in the provider org after verifying allocation ownership, and reboots
// the Instance attached to the Machine in the configured tenant org.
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

// ErrPowerUnconfirmed means the power state could not be observed as settled:
// the reading was transitional, unavailable or unknown. The caller must
// observe again before acting; a prior power write may still be running.
var ErrPowerUnconfirmed = errors.New("nico power state is not confirmed")

// ErrNotOwner means the Machine or its attached Instance belongs to a
// different BareMetalInstance, so no power operation may be issued.
var ErrNotOwner = errors.New("nico allocation is not owned by the requesting bare metal instance")

// ownerKey types the context key carrying the BareMetalInstance UID on whose
// behalf BMF performs an operation. The NICo backend reads it before writing
// power; Metal3 and OpenStack backends do not use it.
type ownerKey struct{}

// WithOwnerUID returns a context carrying the UID of the BareMetalInstance on
// whose behalf BMF performs an operation.
func WithOwnerUID(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, ownerKey{}, uid)
}

// OwnerUIDFromContext returns the UID of the BareMetalInstance on whose behalf
// BMF performs an operation.
func OwnerUIDFromContext(ctx context.Context) (string, bool) {
	uid, ok := ctx.Value(ownerKey{}).(string)
	return uid, ok
}

func init() {
	newClientFuncs["nico"] = NewNICoManagementClient
}

// nicoPowerAPI is the subset of the NICo REST client the management adapter
// needs. It is an interface so tests can exercise the adapter without HTTP.
type nicoPowerAPI interface {
	GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*nico.Machine, error)
	CurrentInfrastructureProvider(ctx context.Context) (*nico.InfrastructureProvider, error)
	MachinePowerControl(ctx context.Context, providerOrg, machineID, action string) error
	GetTrayPower(ctx context.Context, providerOrg, controllerMachineID, siteID string) (string, error)
	GetInstance(ctx context.Context, tenantOrg, instanceID string) (*nico.Instance, error)
	TriggerInstanceReboot(ctx context.Context, tenantOrg, instanceID string) error
}

// NICoManagementClient implements the management Client interface for NICo
// Machines. Machine power and observed power run in the provider org that
// hosts each Machine; Instance reboots run in the configured tenant org.
type NICoManagementClient struct {
	api       nicoPowerAPI
	tenantOrg string
}

// nicoManagementOptions are the settings under the nico key of the management
// config. They mirror the inventory settings because BMF and AAP share one
// OAuth client identity for both roles (design §4.7).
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

// NewNICoManagementClient builds the NICo management client from the
// management config.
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

// Capabilities reports the provider's capabilities. NICo Secure Boot support
// is out of scope for this integration.
func (c *NICoManagementClient) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{SecureBoot: SecureBootSupportUnsupported}
}

// GetPowerState returns the observed power state of the Machine's tray
// hardware in the provider org. Transitional or unavailable observations
// leave the power state unconfirmed.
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

// SetPowerState requests a Machine power change in the provider org. Both the
// Machine claim and the attached Instance must carry the requesting
// BareMetalInstance's UID before a change is issued.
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

// TriggerRestart reboots the Instance attached to the Machine in the
// configured tenant org. A Machine without an attached Instance has nothing
// to restart.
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

// IsRestartComplete reports whether the Instance attached to the Machine has
// returned to Ready after a reboot.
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

// getMachine reads the Machine backing the BMF host.
func (c *NICoManagementClient) getMachine(ctx context.Context, hostID string) (*nico.Machine, error) {
	if hostID == "" {
		return nil, fmt.Errorf("invalid input: hostID is empty")
	}
	machine, err := c.api.GetMachine(ctx, hostID, false)
	if err != nil {
		return nil, fmt.Errorf("failed to read nico machine %s: %w", hostID, err)
	}
	if machine == nil {
		return nil, fmt.Errorf("nico machine %s response was empty", hostID)
	}
	return machine, nil
}

// providerOrgFor resolves the provider org that owns the Machine. The first
// call resolves the infrastructure provider serving the configured tenant and
// caches it; a Machine from a different provider is rejected because this
// integration manages one provider per installation.
func (c *NICoManagementClient) providerOrgFor(ctx context.Context, machine *nico.Machine) (string, error) {
	provider, err := c.api.CurrentInfrastructureProvider(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to resolve nico infrastructure provider: %w", err)
	}
	if provider.Org == "" {
		return "", fmt.Errorf("nico infrastructure provider has no organization")
	}
	if machine.InfrastructureProviderID != nil && *machine.InfrastructureProviderID != "" &&
		provider.ID != "" && *machine.InfrastructureProviderID != provider.ID {
		return "", fmt.Errorf("nico machine belongs to infrastructure provider %q, not the installation provider %q",
			*machine.InfrastructureProviderID, provider.ID)
	}
	return provider.Org, nil
}

// verifyOwner checks that the requesting BareMetalInstance still owns the
// Machine claim and, when an Instance is attached, that the Instance carries
// the same BareMetalInstance UID. Power must never reach another BMI's
// allocation.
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
