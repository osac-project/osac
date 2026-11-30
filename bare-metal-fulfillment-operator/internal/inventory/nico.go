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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"net"
	"strings"

	"github.com/google/uuid"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/nicoclient"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/shared"
)

var (
	_ Client        = (*NICoClient)(nil)
	_ NewClientFunc = NewClientFunc(NewNICoClient)
)

const (
	nicoLabelPrefix = shared.OsacPrefix + "/"

	// NICoInstanceIDLabel records the owning BareMetalInstance UID on a Machine.
	// It is cooperative bookkeeping: NICo does not enforce it against unrelated
	// consumers, so the installation machine pool must be dedicated to BMF.
	NICoInstanceIDLabel = nicoLabelPrefix + "bare-metal-instance-id"

	// NICoInterfaceMACsLabel optionally stores an administrator-supplied JSON map
	// of OSAC logical port names to physical MAC addresses.
	NICoInterfaceMACsLabel = nicoLabelPrefix + "interface-macs"

	// nicoInstanceTypeKey is the selector key mapped to the provider-side filter.
	nicoInstanceTypeKey  = "instanceTypeId"
	nicoMaxMachineLabels = 10
)

// ErrInvalidSelector identifies host requests that cannot succeed on retry.
var ErrInvalidSelector = errors.New("invalid host selector")

// FindFreeHostForClaim accounts for NICo's limit on Machine labels.
func FindFreeHostForClaim(ctx context.Context, client Client, selector, labels map[string]string) (*Host, error) {
	if nico, ok := client.(*NICoClient); ok {
		return nico.findFreeHost(ctx, selector, labels)
	}
	return client.FindFreeHost(ctx, selector)
}

func init() {
	newClientFuncs["nico"] = NewNICoClient
}

type nicoAPI interface {
	ListMachines(ctx context.Context, query nicoclient.MachineQuery) ([]nicoclient.Machine, error)
	GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*nicoclient.Machine, error)
	PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error)
}

// NICoClient implements the inventory client for NICo Machines.
type NICoClient struct {
	api       nicoAPI
	hostClass string
	pool      map[string]string
	siteID    string
}

type nicoCredentials struct {
	TokenURL         string `json:"tokenUrl"`
	ClientID         string `json:"clientId"`
	ClientSecret     string `json:"clientSecret"`
	ClientSecretFile string `json:"clientSecretFile"`
	CAFile           string `json:"caFile"`
}

type nicoOptions struct {
	URL                 string            `json:"url"`
	Org                 string            `json:"org"`
	Credentials         nicoCredentials   `json:"credentials"`
	MachinePoolSelector map[string]string `json:"machinePoolSelector"`
	SiteID              string            `json:"siteId"`
	AllowInsecureHTTP   bool              `json:"allowInsecureHTTP"`
}

// ParseNICoOptions extracts and validates the nico options from the inventory config.
func ParseNICoOptions(cfg *Config) (*nicoOptions, error) {
	raw, ok := cfg.Options["nico"]
	if !ok {
		return nil, fmt.Errorf("nico options not found in config")
	}

	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal nico options: %w", err)
	}

	var opts nicoOptions
	if err := json.Unmarshal(encoded, &opts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal nico options: %w", err)
	}

	if len(opts.MachinePoolSelector) == 0 {
		return nil, fmt.Errorf("nico machinePoolSelector is required in config")
	}

	return &opts, nil
}

// NewNICoClient builds the inventory client from configuration.
func NewNICoClient(_ context.Context, cfg *Config) (Client, error) {
	opts, err := ParseNICoOptions(cfg)
	if err != nil {
		return nil, err
	}

	api, err := nicoclient.New(nicoclient.Config{
		URL:               opts.URL,
		Org:               opts.Org,
		TokenURL:          opts.Credentials.TokenURL,
		ClientID:          opts.Credentials.ClientID,
		ClientSecret:      opts.Credentials.ClientSecret,
		ClientSecretFile:  opts.Credentials.ClientSecretFile,
		CAFile:            opts.Credentials.CAFile,
		AllowInsecureHTTP: opts.AllowInsecureHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create nico client: %w", err)
	}

	return &NICoClient{api: api, hostClass: cfg.HostClass, pool: opts.MachinePoolSelector, siteID: opts.SiteID}, nil
}

// FindFreeHost returns a Ready, unclaimed Machine inside the installation pool
// that matches the requested selectors.
func (c *NICoClient) FindFreeHost(ctx context.Context, selector map[string]string) (*Host, error) {
	return c.findFreeHost(ctx, selector, nil)
}

func (c *NICoClient) findFreeHost(ctx context.Context, selector, claimLabels map[string]string) (*Host, error) {
	if err := validateMatchExpressions(selector); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSelector, err)
	}
	typeID, err := uuid.Parse(selector[nicoInstanceTypeKey])
	if err != nil || typeID == uuid.Nil {
		return nil, fmt.Errorf("%w: %s must be a NICo Instance Type UUID", ErrInvalidSelector, nicoInstanceTypeKey)
	}
	desired, err := c.claimLabels("", claimLabels)
	if err != nil {
		return nil, err
	}
	machines, err := c.api.ListMachines(ctx, nicoclient.MachineQuery{
		SiteID: c.siteID, InstanceTypeID: typeID.String(), Status: []string{nicoclient.MachineStatusReady},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list nico machines: %w", err)
	}
	var candidates []*nicoclient.Machine
	for i := range machines {
		machine := &machines[i]
		if machine.Labels[NICoInstanceIDLabel] == "" && c.matchesPoolLabels(machine.Labels) &&
			matchesNICoSelector(machine.Labels, selector) && fitsNICoLabels(machine.Labels, desired) {
			candidates = append(candidates, machine)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	return nicoToHost(candidates[rand.Intn(len(candidates))], c.hostClass), nil
}

func (c *NICoClient) matchesPoolLabels(labels map[string]string) bool {
	for key, want := range c.pool {
		if got, present := labels[key]; !present || got != want {
			return false
		}
	}
	return true
}

func matchesNICoSelector(labels, selector map[string]string) bool {
	wantManager := selector[ManagedByLabel]
	if wantManager == "" {
		wantManager = shared.OsacDefaultManagedByValue
	}
	if nicoProfileValue(labels, ManagedByLabel, shared.OsacDefaultManagedByValue) != wantManager {
		return false
	}
	for key, want := range selector {
		switch key {
		case nicoInstanceTypeKey, ManagedByLabel:
			continue
		case provisionStateKey:
			if nicoProfileValue(labels, key, shared.OsacDefaultProvisionStateValue) != want {
				return false
			}
		default:
			if nicoProfileValue(labels, key, "") != want {
				return false
			}
		}
	}
	return true
}

func nicoProfileValue(labels map[string]string, key, fallback string) string {
	if value, ok := labels[nicoLabelPrefix+key]; ok {
		return value
	}
	if value, ok := labels[key]; ok {
		return value
	}
	return fallback
}

func (c *NICoClient) claimLabels(uid string, profile map[string]string) (map[string]string, error) {
	desired := make(map[string]string, len(profile)+1)
	for key, value := range profile {
		label := nicoLabelPrefix + key
		if _, poolKey := c.pool[label]; poolKey || label == NICoInstanceIDLabel || label == NICoInterfaceMACsLabel {
			return nil, fmt.Errorf("%w: inventory label %q is reserved", ErrInvalidSelector, key)
		}
		if len(label) > 255 || len(value) > 255 || strings.ContainsRune(label+value, 0) {
			return nil, fmt.Errorf("%w: inventory label %q exceeds NICo label limits", ErrInvalidSelector, key)
		}
		desired[label] = value
	}
	desired[NICoInstanceIDLabel] = uid
	return desired, nil
}

func fitsNICoLabels(existing, additions map[string]string) bool {
	count := len(existing)
	for key := range additions {
		if _, ok := existing[key]; !ok {
			count++
		}
	}
	return count <= nicoMaxMachineLabels
}

// AssignHost records the BareMetalInstance UID as the machine claim label and
// preserves every existing label, because NICo replaces the whole label set.
func (c *NICoClient) AssignHost(ctx context.Context, inventoryHostID string, bareMetalInstanceID string, labels map[string]string) (*Host, error) {
	if inventoryHostID == "" {
		return nil, fmt.Errorf("invalid input: inventoryHostID is empty")
	}
	if bareMetalInstanceID == "" {
		return nil, fmt.Errorf("invalid input: bareMetalInstanceID is empty")
	}

	machine, err := c.api.GetMachine(ctx, inventoryHostID, false)
	if err != nil {
		if nicoclient.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get nico machine %s: %w", inventoryHostID, err)
	}

	claim := machine.Labels[NICoInstanceIDLabel]
	switch {
	case claim == bareMetalInstanceID:
		host := nicoToHost(machine, c.hostClass)
		// Report availability from status so a machine that degraded after the
		// claim requeues instead of being abandoned.
		host.Available = machine.Status == nicoclient.MachineStatusReady
		return host, nil
	case claim != "":
		return nil, nil
	case machine.Assigned():
		return nil, nil
	case machine.Status != nicoclient.MachineStatusReady || (c.siteID != "" && c.siteID != machine.SiteID) || !c.matchesPoolLabels(machine.Labels):
		return nil, nil
	}

	additions, err := c.claimLabels(bareMetalInstanceID, labels)
	if err != nil {
		return nil, err
	}
	if !fitsNICoLabels(machine.Labels, additions) {
		return nil, nil
	}
	desired := maps.Clone(machine.Labels)
	maps.Copy(desired, additions)

	updated, err := c.patchClaim(ctx, inventoryHostID, desired)
	if err != nil {
		return nil, err
	}

	host := nicoToHost(updated, c.hostClass)
	host.Available = true
	return host, nil
}

// UnassignHost clears the claim only when this BareMetalInstance owns it.
func (c *NICoClient) UnassignHost(ctx context.Context, inventoryHostID, bareMetalInstanceID string, labels []string) error {
	if inventoryHostID == "" {
		return fmt.Errorf("invalid input: inventoryHostID is empty")
	}
	if bareMetalInstanceID == "" {
		return fmt.Errorf("invalid input: bareMetalInstanceID is empty")
	}

	machine, err := c.api.GetMachine(ctx, inventoryHostID, false)
	if err != nil {
		if nicoclient.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get nico machine %s: %w", inventoryHostID, err)
	}

	if machine.Labels[NICoInstanceIDLabel] != bareMetalInstanceID {
		return nil
	}

	desired := maps.Clone(machine.Labels)
	delete(desired, NICoInstanceIDLabel)
	for _, label := range labels {
		delete(desired, nicoLabelPrefix+label)
	}

	_, err = c.patchClaim(ctx, inventoryHostID, desired)
	return err
}

func (c *NICoClient) patchClaim(ctx context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error) {
	updated, err := c.api.PatchMachineLabels(ctx, machineID, labels)
	if err != nil {
		return nil, fmt.Errorf("updating claim on nico machine %s: %w", machineID, err)
	}
	if got, want := updated.Labels[NICoInstanceIDLabel], labels[NICoInstanceIDLabel]; got != want {
		return nil, fmt.Errorf("nico machine %s claim verification failed: want %q, got %q", machineID, want, got)
	}
	return updated, nil
}

// GetHostNICs returns the machine interface MACs reported by NICo.
func (c *NICoClient) GetHostNICs(ctx context.Context, inventoryHostID string) ([]HostNIC, error) {
	if inventoryHostID == "" {
		return nil, fmt.Errorf("invalid input: inventoryHostID is empty")
	}

	machine, err := c.api.GetMachine(ctx, inventoryHostID, true)
	if err != nil {
		return nil, fmt.Errorf("failed to get nico machine %s: %w", inventoryHostID, err)
	}

	var macs []string
	for _, iface := range machine.MachineInterfaces {
		macs = append(macs, iface.MACAddress)
	}
	if machine.Metadata != nil {
		for _, iface := range machine.Metadata.NetworkInterfaces {
			macs = append(macs, iface.MACAddress)
		}
	}

	nics := dedupeNICs(macs)
	if len(nics) == 0 {
		return nil, fmt.Errorf("nico machine %s has no discovered Ethernet MAC addresses", inventoryHostID)
	}
	return nics, nil
}

// GetHostLogicalPortMACs returns the administrator-supplied logical port to MAC
// mapping stored on the machine.
func (c *NICoClient) GetHostLogicalPortMACs(ctx context.Context, inventoryHostID string) (map[string]string, error) {
	if inventoryHostID == "" {
		return nil, fmt.Errorf("invalid input: inventoryHostID is empty")
	}

	machine, err := c.api.GetMachine(ctx, inventoryHostID, false)
	if err != nil {
		return nil, fmt.Errorf("failed to get nico machine %s: %w", inventoryHostID, err)
	}

	raw := machine.Labels[NICoInterfaceMACsLabel]
	if raw == "" {
		return map[string]string{}, nil
	}

	var mapping map[string]string
	if err := json.Unmarshal([]byte(raw), &mapping); err != nil {
		return nil, fmt.Errorf("nico machine %s has a malformed %s label: %w", inventoryHostID, NICoInterfaceMACsLabel, err)
	}
	return mapping, nil
}

func dedupeNICs(macs []string) []HostNIC {
	seen := make(map[string]struct{}, len(macs))
	nics := make([]HostNIC, 0, len(macs))
	for _, mac := range macs {
		address, err := net.ParseMAC(strings.TrimSpace(mac))
		if err != nil || len(address) != 6 {
			continue
		}
		normalized := address.String()
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		nics = append(nics, HostNIC{MAC: normalized})
	}
	return nics
}

func nicoToHost(machine *nicoclient.Machine, hostClass string) *Host {
	labels := machine.Labels

	name := machine.SerialNumber
	if name == "" {
		name = machine.ID
	}

	return &Host{
		BareMetalPoolID:     nicoProfileValue(labels, shared.OsacBareMetalPoolIDLabel, ""),
		BareMetalInstanceID: labels[NICoInstanceIDLabel],
		InventoryHostID:     machine.ID,
		Name:                name,
		HostType:            machine.InstanceTypeID,
		HostClass:           hostClass,
		ProvisionState:      machine.Status,
		ManagedBy:           nicoProfileValue(labels, ManagedByLabel, shared.OsacDefaultManagedByValue),
	}
}
