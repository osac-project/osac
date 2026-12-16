// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package scenarios

import (
	"fmt"
	"slices"
	"strings"
)

// ProfileRunnable marks one of the current CaaS values configurations.
const ProfileRunnable = "runnable"

// Outcome is the expected result of a consumer scenario.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeReject  Outcome = "reject"
)

// ScenarioGate filters scenarios for a package or profile run.
type ScenarioGate struct {
	RequireServices []string
	Outcomes        []Outcome
	Packages        []string
}

// Scenario is one consumer coverage row for OSAC-7924.
type Scenario struct {
	ID              string
	Package         string
	Profiles        []string
	RequireServices []string
	ExpectedOutcome Outcome
	Entrypoints     []string
	Summary         string
}

// Catalog binds current CaaS configurations to consumer scenarios.
type Catalog struct {
	profiles  map[string]profileRecord
	scenarios []Scenario
}

type profileRecord struct {
	Status   string
	Services []string
}

// Load returns the current values configurations and consumer scenario catalog.
func Load() (*Catalog, error) {
	profiles := map[string]profileRecord{
		"networking-disabled": {
			Status:   ProfileRunnable,
			Services: []string{"caas", "bmaas", "vmaas"},
		},
		"netris": {
			Status:   ProfileRunnable,
			Services: []string{"caas", "bmaas", "vmaas"},
		},
		"agentless-net": {
			Status:   ProfileRunnable,
			Services: []string{"caas", "bmaas"},
		},
	}

	catalog := &Catalog{profiles: profiles, scenarios: consumerScenarios()}
	if err := catalog.validate(); err != nil {
		return nil, err
	}

	return catalog, nil
}

// Scenarios returns the full consumer catalog.
func (c *Catalog) Scenarios() []Scenario {
	return slices.Clone(c.scenarios)
}

// ProfileNames returns every current CaaS values configuration name.
func (c *Catalog) ProfileNames() []string {
	names := make([]string, 0, len(c.profiles))

	for name := range c.profiles {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// ProfileStatus returns the matrix status for a profile.
func (c *Catalog) ProfileStatus(name string) string {
	return c.profiles[name].Status
}

// ProfileServices returns services enabled by a profile.
func (c *Catalog) ProfileServices(name string) []string {
	return slices.Clone(c.profiles[name].Services)
}

// ForPackage returns scenarios owned by a consumer suite package.
func (c *Catalog) ForPackage(name string) []Scenario {
	selected := make([]Scenario, 0)

	for _, scenario := range c.scenarios {
		if scenario.Package == name {
			selected = append(selected, scenario)
		}
	}

	return selected
}

// ForProfile returns scenarios that list the profile.
func (c *Catalog) ForProfile(name string) []Scenario {
	selected := make([]Scenario, 0)

	for _, scenario := range c.scenarios {
		if slices.Contains(scenario.Profiles, name) {
			selected = append(selected, scenario)
		}
	}

	return selected
}

// Matching returns scenarios that satisfy the gate.
func (c *Catalog) Matching(gate ScenarioGate) []Scenario {
	selected := make([]Scenario, 0)

	for _, scenario := range c.scenarios {
		if len(gate.Packages) > 0 && !slices.Contains(gate.Packages, scenario.Package) {
			continue
		}

		if len(gate.Outcomes) > 0 && !slices.Contains(gate.Outcomes, scenario.ExpectedOutcome) {
			continue
		}

		if len(gate.RequireServices) > 0 && !containsAll(scenario.RequireServices, gate.RequireServices) {
			continue
		}

		selected = append(selected, scenario)
	}

	return selected
}

func (c *Catalog) validate() error {
	for _, scenario := range c.scenarios {
		if err := c.validateScenario(scenario); err != nil {
			return err
		}
	}

	return nil
}

func (c *Catalog) validateScenario(scenario Scenario) error {
	if scenario.ID == "" || scenario.Package == "" {
		return fmt.Errorf("scenario is missing id or package")
	}

	if len(scenario.Profiles) == 0 {
		return fmt.Errorf("%s has no profiles", scenario.ID)
	}

	for _, profile := range scenario.Profiles {
		if err := c.validateScenarioProfile(scenario, profile); err != nil {
			return err
		}
	}

	if scenario.ExpectedOutcome == OutcomeSuccess && len(scenario.Entrypoints) == 0 {
		return fmt.Errorf("%s success scenario has no entrypoints", scenario.ID)
	}

	return nil
}

func (c *Catalog) validateScenarioProfile(scenario Scenario, profile string) error {
	record, ok := c.profiles[profile]
	if !ok {
		return fmt.Errorf("%s references unknown profile %s", scenario.ID, profile)
	}

	if record.Status != ProfileRunnable {
		return fmt.Errorf("%s targets non-runnable profile %s with status %s", scenario.ID, profile, record.Status)
	}

	for _, service := range scenario.RequireServices {
		if !slices.Contains(record.Services, service) {
			return fmt.Errorf("%s requires %s but profile %s does not enable it", scenario.ID, service, profile)
		}
	}

	return nil
}

func containsAll(have, need []string) bool {
	for _, required := range need {
		if !slices.Contains(have, required) {
			return false
		}
	}

	return true
}

func consumerScenarios() []Scenario {
	return []Scenario{
		{
			ID:              "shared-resource-lifecycle",
			Package:         "shared",
			Profiles:        []string{"netris", "agentless-net", "networking-disabled"},
			RequireServices: []string{"bmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints: []string{
				"create_virtual_network", "delete_virtual_network",
				"create_subnet", "delete_subnet",
				"create_security_group", "delete_security_group",
			},
			Summary: "Shared networking resource create/ready/delete through real AWX",
		},
		{
			ID:              "shared-capability-rejection",
			Package:         "shared",
			Profiles:        []string{"agentless-net"},
			RequireServices: []string{"bmaas"},
			ExpectedOutcome: OutcomeReject,
			Entrypoints:     []string{"create_fabric_domain"},
			Summary:         "Reject unsupported east-west FabricDomain on AgentlessNet",
		},
		{
			ID:              "bmaas-standalone-lifecycle",
			Package:         "bmaas",
			Profiles:        []string{"netris"},
			RequireServices: []string{"bmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints: []string{
				"apply_network_attachment", "delete_network_attachment", "query_dhcp_lease",
			},
			Summary: "Standalone BareMetalInstance attachment and DHCP lifecycle",
		},
		{
			ID:              "bmaas-agentless-lifecycle",
			Package:         "bmaas",
			Profiles:        []string{"agentless-net"},
			RequireServices: []string{"bmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints: []string{
				"apply_network_attachment", "delete_network_attachment", "query_dhcp_lease",
			},
			Summary: "Standalone BMaaS through AgentlessNet with fixture switch evidence",
		},
		{
			ID:              "bmaas-networking-disabled",
			Package:         "bmaas",
			Profiles:        []string{"networking-disabled"},
			RequireServices: []string{"bmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints:     []string{"apply_network_attachment"},
			Summary:         "BMI path with provisioning disabled records no manager jobs",
		},
		{
			ID:              "vmaas-lifecycle",
			Package:         "vmaas",
			Profiles:        []string{"netris"},
			RequireServices: []string{"vmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints: []string{
				"apply_network_attachment", "delete_network_attachment",
				"create_virtual_network", "create_subnet", "create_security_group",
			},
			Summary: "ComputeInstance networking with thin virt stub and real manager jobs",
		},
		{
			ID:              "cross-service-isolation",
			Package:         "shared",
			Profiles:        []string{"netris"},
			RequireServices: []string{"bmaas", "vmaas"},
			ExpectedOutcome: OutcomeSuccess,
			Entrypoints: []string{
				"apply_network_attachment", "delete_network_attachment",
				"create_security_group", "create_subnet",
			},
			Summary: "Concurrent BMI and ComputeInstance networking isolation",
		},
	}
}

// ParseSuiteList splits a comma-separated NETWORKING_CONSUMER_SUITES value.
func ParseSuiteList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}

	parts := strings.Split(value, ",")
	suites := make([]string, 0, len(parts))

	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}

		suites = append(suites, name)
	}

	return suites
}
