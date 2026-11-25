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
	"fmt"
	"maps"
	"math/rand"
	"strings"

	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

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
	nicoInstanceTypeKey = "instanceTypeId"
)

func init() {
	newClientFuncs["nico"] = NewNICoClient
}

// NICoAPI is the NICo surface the inventory adapter depends on. Defining it here
// keeps the adapter independent of the concrete HTTP client and lets tests
// substitute a fake without network access.
type NICoAPI interface {
	ListMachines(ctx context.Context, query nicoclient.MachineQuery) ([]nicoclient.Machine, error)
	GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*nicoclient.Machine, error)
	PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*nicoclient.Machine, error)
}

// NICoClient implements the inventory client for NICo Machines.
type NICoClient struct {
	api       NICoAPI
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

	if opts.URL == "" {
		return nil, fmt.Errorf("nico url is required in config")
	}
	if opts.Org == "" {
		return nil, fmt.Errorf("nico org is required in config")
	}
	if opts.Credentials.TokenURL == "" {
		return nil, fmt.Errorf("nico credentials.tokenUrl is required in config")
	}
	if opts.Credentials.ClientID == "" {
		return nil, fmt.Errorf("nico credentials.clientId is required in config")
	}
	if opts.Credentials.ClientSecret == "" && opts.Credentials.ClientSecretFile == "" {
		return nil, fmt.Errorf("nico credentials.clientSecret or clientSecretFile is required in config")
	}
	// An empty pool selector would let BMF claim any machine visible to the
	// tenant. Require an explicit pool so the dedicated-pool assumption holds.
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

	return NewNICoClientForTest(api, cfg.HostClass, opts.MachinePoolSelector, opts.SiteID), nil
}

// NewNICoClientForTest creates a NICoClient with an injected API for testing.
func NewNICoClientForTest(api NICoAPI, hostClass string, pool map[string]string, siteID string) *NICoClient {
	return &NICoClient{
		api:       api,
		hostClass: hostClass,
		pool:      pool,
		siteID:    siteID,
	}
}

// FindFreeHost returns a Ready, unclaimed Machine inside the installation pool
// that matches the requested selectors.
func (c *NICoClient) FindFreeHost(ctx context.Context, matchExpressions map[string]string) (*Host, error) {
	if err := validateMatchExpressions(matchExpressions); err != nil {
		return nil, err
	}

	log := ctrllog.FromContext(ctx)
	log.Info("searching for free nico host", "selectorLabels", matchExpressions)

	matchManagedBy := matchExpressions[ManagedByLabel]
	if matchManagedBy == "" {
		matchManagedBy = shared.OsacDefaultManagedByValue
	}

	instanceTypeID := matchExpressions[nicoInstanceTypeKey]
	labelSelector := make(map[string]string, len(matchExpressions))
	for key, value := range matchExpressions {
		if key == ManagedByLabel || key == "provisionState" || key == nicoInstanceTypeKey {
			continue
		}
		labelSelector[key] = value
	}

	machines, err := c.api.ListMachines(ctx, nicoclient.MachineQuery{
		SiteID:         c.siteID,
		InstanceTypeID: instanceTypeID,
		Status:         []string{nicoclient.MachineStatusReady},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list nico machines: %w", err)
	}

	candidates := make([]nicoclient.Machine, 0, len(machines))
	for _, machine := range machines {
		// The list query already restricts to status=Ready, which by contract also
		// implies no Instance is assigned. Only the things the query cannot express
		// are checked here: the cooperative claim label and label selectors.
		// Free-ness is enforced authoritatively in AssignHost, right before the write.
		if machine.Labels[NICoInstanceIDLabel] != "" {
			continue
		}
		if !labelsMatch(machine.Labels, c.pool) {
			continue
		}
		if !labelsMatch(machine.Labels, labelSelector) {
			continue
		}
		if managedBy(machine.Labels) != matchManagedBy {
			continue
		}
		candidates = append(candidates, machine)
	}

	if len(candidates) == 0 {
		log.V(1).Info("no free nico machine matched", "pool", c.pool, "selector", labelSelector)
		return nil, nil
	}

	rand.Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})

	return nicoToHost(&candidates[0], c.hostClass), nil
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

	// Ownership is decided by the claim label first: a machine that already
	// carries this BareMetalInstance UID is ours, even when an Instance is
	// running on it. That keeps retries and re-allocation idempotent, which the
	// failure-recovery contract requires.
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
	case machine.Status != nicoclient.MachineStatusReady:
		return nil, nil
	}

	desired := maps.Clone(machine.Labels)
	if desired == nil {
		desired = map[string]string{}
	}
	for key, value := range labels {
		desired[nicoLabelPrefix+key] = value
	}
	desired[NICoInstanceIDLabel] = bareMetalInstanceID

	updated, err := c.api.PatchMachineLabels(ctx, inventoryHostID, desired)
	if err != nil {
		return nil, fmt.Errorf("failed to claim nico machine %s: %w", inventoryHostID, err)
	}
	if got := updated.Labels[NICoInstanceIDLabel]; got != bareMetalInstanceID {
		return nil, fmt.Errorf("nico machine %s claim verification failed: want %q, got %q", inventoryHostID, bareMetalInstanceID, got)
	}

	host := nicoToHost(updated, c.hostClass)
	// NICo machines are usable as soon as the claim is recorded; provisioning
	// happens later against the same machine.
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
	if desired == nil {
		desired = map[string]string{}
	}
	delete(desired, NICoInstanceIDLabel)
	for _, label := range labels {
		delete(desired, nicoLabelPrefix+label)
	}

	if _, err := c.api.PatchMachineLabels(ctx, inventoryHostID, desired); err != nil {
		return fmt.Errorf("failed to release nico machine %s: %w", inventoryHostID, err)
	}
	return nil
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
	if len(macs) == 0 && machine.Metadata != nil {
		for _, iface := range machine.Metadata.NetworkInterfaces {
			macs = append(macs, iface.MACAddress)
		}
	}

	return dedupeNICs(macs), nil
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

func labelsMatch(machineLabels, selector map[string]string) bool {
	for key, want := range selector {
		if machineLabels[key] != want {
			return false
		}
	}
	return true
}

func managedBy(machineLabels map[string]string) string {
	if value := machineLabels[ManagedByLabel]; value != "" {
		return value
	}
	return shared.OsacDefaultManagedByValue
}

func dedupeNICs(macs []string) []HostNIC {
	seen := make(map[string]struct{}, len(macs))
	nics := make([]HostNIC, 0, len(macs))
	for _, mac := range macs {
		normalized := strings.ToLower(strings.TrimSpace(mac))
		if normalized == "" {
			continue
		}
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
	if labels == nil {
		labels = map[string]string{}
	}

	name := machine.SerialNumber
	if name == "" {
		name = machine.ID
	}

	poolID := labels[shared.OsacBareMetalPoolIDLabel]
	if poolID == "" {
		// AssignHost stores pool identity under the OSAC label prefix.
		poolID = labels[nicoLabelPrefix+shared.OsacBareMetalPoolIDLabel]
	}

	return &Host{
		BareMetalPoolID:     poolID,
		BareMetalInstanceID: labels[NICoInstanceIDLabel],
		InventoryHostID:     machine.ID,
		Name:                name,
		HostType:            machine.InstanceTypeID,
		HostClass:           hostClass,
		ProvisionState:      machine.Status,
		ManagedBy:           managedBy(labels),
	}
}
