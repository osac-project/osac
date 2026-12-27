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

package networkmanager

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// LabelFabricManager is the label key that identifies a ConfigMap as a Fabric Manager registration.
	LabelFabricManager = "osac.openshift.io/network-fabric-manager"
	// LabelK8sManager is the label key that identifies a ConfigMap as a Kubernetes Manager registration.
	LabelK8sManager = "osac.openshift.io/network-k8s-manager"
	// LabelValue is the value of a registration label.
	LabelValue = "true"

	// DataKeyName is the registration name a NetworkClass selects.
	DataKeyName = "name"
	// DataKeyAnsibleRole is the fully qualified Ansible role of the manager.
	DataKeyAnsibleRole = "ansible_role"
	// DataKeyDescription is optional free text.
	DataKeyDescription = "description"
	// DataKeyCapabilities is the comma-separated capability list.
	DataKeyCapabilities = "capabilities"
	// DataKeyNetworkTypes is the comma-separated network type list (Fabric only).
	DataKeyNetworkTypes = "network_types"
	// DataKeyNetworkType is the network type of a Kubernetes Manager.
	DataKeyNetworkType = "network_type"
	// DataKeyFabricManagerRequired declares whether the Kubernetes Manager needs a Fabric
	// Manager. It defaults to true; a standalone manager sets it to false.
	DataKeyFabricManagerRequired = "fabric_manager_required"
	// DataKeyEgressGuardRequired declares whether the Kubernetes Manager requires the OSAC
	// egress guard. It defaults to false.
	DataKeyEgressGuardRequired = "egress_guard_required"
	// DataKeyInterfaceRoles is the comma-separated list of interface roles a Kubernetes
	// Manager can build. It defaults to primary.
	DataKeyInterfaceRoles = "interface_roles"

	// CapabilityEastWestEthernet means the Fabric Manager implements the FabricDomain tasks.
	CapabilityEastWestEthernet = "eastWestEthernet"
	// CapabilitySecurityGroupICMP means the manager's create_security_group accepts icmp rules.
	CapabilitySecurityGroupICMP = "security_group_icmp"
	// CapabilitySecurityGroupPhysicalNoop means the Fabric Manager documents a
	// no-op for physical SecurityGroup creation or attachment binding, so physical
	// worker traffic is unfiltered.
	CapabilitySecurityGroupPhysicalNoop = "security_group_physical_noop"
	// NetworkTypeEVPN is the only network type of this release.
	NetworkTypeEVPN = "evpn"

	// InterfaceRolePrimary is the role of VirtualNetworks that serve a workload's primary interface.
	InterfaceRolePrimary = "primary"
	// InterfaceRoleSecondary is the role of VirtualNetworks that serve only secondary VM interfaces.
	InterfaceRoleSecondary = "secondary"
)

// ManagerType is the manager type; its value is osac_job_vars.manager.type.
type ManagerType string

const (
	// FabricManager configures the provider fabric.
	FabricManager ManagerType = "fabric"
	// KubernetesManager configures hub networking (OSAC's own managers).
	KubernetesManager ManagerType = "kubernetes"
)

// Label returns the registration label key of the manager type.
func (t ManagerType) Label() string {
	if t == KubernetesManager {
		return LabelK8sManager
	}
	return LabelFabricManager
}

var (
	namePattern        = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	ansibleRolePattern = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+\.[a-z0-9_]+$`)

	validCapabilities = map[ManagerType]map[string]bool{
		FabricManager: {
			CapabilityEastWestEthernet:          true,
			CapabilitySecurityGroupICMP:         true,
			CapabilitySecurityGroupPhysicalNoop: true,
		},
		KubernetesManager: {CapabilitySecurityGroupICMP: true},
	}
	validNetworkTypes   = map[string]bool{NetworkTypeEVPN: true}
	validInterfaceRoles = map[string]bool{InterfaceRolePrimary: true, InterfaceRoleSecondary: true}

	allowedKeys = map[ManagerType]map[string]bool{
		FabricManager: {
			DataKeyName: true, DataKeyAnsibleRole: true, DataKeyDescription: true,
			DataKeyCapabilities: true, DataKeyNetworkTypes: true,
		},
		KubernetesManager: {
			DataKeyName: true, DataKeyAnsibleRole: true, DataKeyDescription: true,
			DataKeyCapabilities: true, DataKeyNetworkType: true,
			DataKeyFabricManagerRequired: true, DataKeyEgressGuardRequired: true,
			DataKeyInterfaceRoles: true,
		},
	}
)

// Manager is a parsed and validated manager registration (contract §4.2).
type Manager struct {
	Name         string
	AnsibleRole  string
	Description  string
	Capabilities []string
	NetworkTypes []string
	NetworkType  string
	Type         ManagerType
	ConfigMapRef types.NamespacedName
	// FabricManagerRequired reports whether the manager needs a Fabric Manager. It is
	// true unless the Kubernetes Manager registration sets fabric_manager_required: false.
	FabricManagerRequired bool
	// EgressGuardRequired reports whether the manager requires the OSAC egress guard. It is
	// false unless the Kubernetes Manager registration sets egress_guard_required: true.
	EgressGuardRequired bool
	// InterfaceRoles are the interface roles a Kubernetes Manager can build: primary alone
	// unless its registration sets interface_roles. Empty for a Fabric Manager.
	InterfaceRoles []string
}

// HasInterfaceRole reports whether a Kubernetes Manager can build the interface role.
func (m *Manager) HasInterfaceRole(role string) bool {
	return slices.Contains(m.InterfaceRoles, role)
}

// HasCapability reports whether the manager declares the capability.
func (m *Manager) HasCapability(capability string) bool {
	return slices.Contains(m.Capabilities, capability)
}

// HasNetworkType reports whether a Fabric Manager declares the network type.
func (m *Manager) HasNetworkType(networkType string) bool {
	return slices.Contains(m.NetworkTypes, networkType)
}

// ParseConfigMap validates a registration ConfigMap as a manager of the given
// type. It does not check the labels; Find does.
func ParseConfigMap(cm *corev1.ConfigMap, managerType ManagerType) (*Manager, error) {
	ref := fmt.Sprintf("ConfigMap %s/%s", cm.Namespace, cm.Name)
	if cm.Immutable == nil || !*cm.Immutable {
		return nil, fmt.Errorf("%s must set immutable: true", ref)
	}
	keys := make([]string, 0, len(cm.Data))
	for key := range cm.Data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !allowedKeys[managerType][key] {
			return nil, fmt.Errorf("%s: unknown data key %q for a %s manager registration", ref, key, managerType)
		}
	}
	name := cm.Data[DataKeyName]
	if !namePattern.MatchString(name) {
		return nil, fmt.Errorf("%s: name %q must start with a lowercase letter and use only lowercase letters, digits, and underscores", ref, name)
	}
	role := cm.Data[DataKeyAnsibleRole]
	if !ansibleRolePattern.MatchString(role) {
		return nil, fmt.Errorf("%s: ansible_role %q is not a fully qualified role name <namespace>.<collection>.<role>", ref, role)
	}
	m := &Manager{
		Name:         name,
		AnsibleRole:  role,
		Description:  cm.Data[DataKeyDescription],
		Type:         managerType,
		ConfigMapRef: types.NamespacedName{Namespace: cm.Namespace, Name: cm.Name},
		// Every manager needs a Fabric Manager unless a Kubernetes Manager
		// registration says otherwise, and no manager requires the OSAC egress
		// guard unless its registration asks for it.
		FabricManagerRequired: true,
	}
	var err error
	if m.Capabilities, err = parseList(ref, DataKeyCapabilities, cm.Data[DataKeyCapabilities], validCapabilities[managerType], "capability"); err != nil {
		return nil, err
	}
	if m.NetworkTypes, err = parseList(ref, DataKeyNetworkTypes, cm.Data[DataKeyNetworkTypes], validNetworkTypes, "network type"); err != nil {
		return nil, err
	}
	if managerType == KubernetesManager {
		if m.FabricManagerRequired, err = parseBool(ref, DataKeyFabricManagerRequired, cm.Data[DataKeyFabricManagerRequired], true); err != nil {
			return nil, err
		}
		if m.EgressGuardRequired, err = parseBool(ref, DataKeyEgressGuardRequired, cm.Data[DataKeyEgressGuardRequired], false); err != nil {
			return nil, err
		}
		if m.InterfaceRoles, err = parseList(ref, DataKeyInterfaceRoles, cm.Data[DataKeyInterfaceRoles], validInterfaceRoles, "interface role"); err != nil {
			return nil, err
		}
		if len(m.InterfaceRoles) == 0 {
			m.InterfaceRoles = []string{InterfaceRolePrimary}
		}
		m.NetworkType = cm.Data[DataKeyNetworkType]
		// The network type is optional: a standalone manager pairs with no fabric
		// network type. Resolve requires it when the class does select a Fabric.
		if m.NetworkType != "" && !validNetworkTypes[m.NetworkType] {
			return nil, fmt.Errorf("%s: unknown network type %q", ref, m.NetworkType)
		}
		if !strings.HasPrefix(role, "osac.") {
			return nil, fmt.Errorf("Kubernetes Manager %q: ansible_role %q must be in an osac.* collection", name, role) //nolint:staticcheck // user-facing NetworkClass message
		}
	}
	return m, nil
}

// parseBool parses an optional boolean registration property. An absent value returns the default; anything other
// than a Go boolean literal is an error, so a misspelled value never silently selects the default.
func parseBool(ref, key, raw string, defaultValue bool) (bool, error) {
	if raw == "" {
		return defaultValue, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s: %s %q is not true or false", ref, key, raw)
	}
	return value, nil
}

// parseList parses a comma-separated list without spaces. An empty value is absent.
func parseList(ref, key, raw string, valid map[string]bool, what string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		if part == "" || seen[part] {
			return nil, fmt.Errorf("%s: %s has an empty or repeated value %q", ref, key, part)
		}
		seen[part] = true
		if !valid[part] {
			return nil, fmt.Errorf("%s: unknown %s %q", ref, what, part)
		}
	}
	return parts, nil
}

// Discovery finds manager registrations in the operator namespace.
type Discovery struct {
	reader    client.Reader
	namespace string
}

// NewDiscovery creates a Discovery that reads registrations in namespace.
func NewDiscovery(reader client.Reader, namespace string) (*Discovery, error) {
	if namespace == "" {
		return nil, fmt.Errorf("networkmanager: namespace must not be empty")
	}
	return &Discovery{reader: reader, namespace: namespace}, nil
}

// Find returns the registration of the given type whose data.name is name.
// Only the matching registration is validated, so a bad unrelated
// registration never fails the lookup.
func (d *Discovery) Find(ctx context.Context, name string, managerType ManagerType) (*Manager, error) {
	list := &corev1.ConfigMapList{}
	if err := d.reader.List(ctx, list,
		client.InNamespace(d.namespace),
		client.MatchingLabels{managerType.Label(): LabelValue},
	); err != nil {
		return nil, fmt.Errorf("listing %s manager registrations: %w", managerType, err)
	}
	var matches []*corev1.ConfigMap
	for i := range list.Items {
		if list.Items[i].Data[DataKeyName] == name {
			matches = append(matches, &list.Items[i])
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("%s manager %q matches no ConfigMap labelled %s", managerType, name, managerType.Label())
	case 1:
	default:
		names := make([]string, 0, len(matches))
		for _, cm := range matches {
			names = append(names, cm.Name)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("%s manager %q matches more than one ConfigMap: %s", managerType, name, strings.Join(names, ", "))
	}
	cm := matches[0]
	if cm.Labels[LabelFabricManager] == LabelValue && cm.Labels[LabelK8sManager] == LabelValue {
		return nil, fmt.Errorf("ConfigMap %s/%s carries both manager-type labels", cm.Namespace, cm.Name)
	}
	return ParseConfigMap(cm, managerType)
}

// Selection is the manager selection of a NetworkClass.
type Selection struct {
	// FabricManager is the Fabric Manager name. It may be empty when the selected
	// Kubernetes Manager permits standalone operation.
	FabricManager string
	// K8sManager is the name of the Kubernetes Manager of primary-role VirtualNetworks; may be empty.
	K8sManager string
	// SecondaryK8sManager is the name of the Kubernetes Manager of secondary-role VirtualNetworks; may be empty.
	SecondaryK8sManager string
	// EastWestEthernet is the NetworkClass supports_east_west_ethernet setting.
	EastWestEthernet bool
}

// Resolution is the result of resolving a NetworkClass.
type Resolution struct {
	Fabric              *Manager
	Kubernetes          *Manager // nil without a Kubernetes Manager
	SecondaryKubernetes *Manager // nil without a secondary Kubernetes Manager
	NetworkType         string   // empty without a Kubernetes Manager
}

// SecurityGroupICMP reports whether every resolved manager declares security_group_icmp.
func (r *Resolution) SecurityGroupICMP() bool {
	for _, manager := range []*Manager{r.Fabric, r.Kubernetes, r.SecondaryKubernetes} {
		if manager != nil && !manager.HasCapability(CapabilitySecurityGroupICMP) {
			return false
		}
	}
	return true
}

// SecurityGroupPhysicalNoop reports whether the Fabric Manager declares that
// physical SecurityGroup creation or attachment binding is a no-op.
func (r *Resolution) SecurityGroupPhysicalNoop() bool {
	return r.Fabric != nil && r.Fabric.HasCapability(CapabilitySecurityGroupPhysicalNoop)
}

// Resolve resolves the managers a NetworkClass selects (contract §4.2).
func (d *Discovery) Resolve(ctx context.Context, sel Selection) (*Resolution, error) {
	if sel.FabricManager == "" && sel.K8sManager == "" {
		return nil, fmt.Errorf("a NetworkClass needs a Fabric Manager or a Kubernetes Manager")
	}
	if sel.SecondaryK8sManager != "" && sel.K8sManager == "" {
		return nil, fmt.Errorf("secondary_k8s_manager %q needs a k8s_manager, and the NetworkClass selects none", sel.SecondaryK8sManager)
	}
	if sel.SecondaryK8sManager != "" && sel.FabricManager == "" {
		return nil, fmt.Errorf("secondary_k8s_manager %q needs a fabric_manager, and the NetworkClass selects none", sel.SecondaryK8sManager)
	}
	res := &Resolution{}
	var fabric *Manager
	if sel.FabricManager != "" {
		var err error
		if fabric, err = d.Find(ctx, sel.FabricManager, FabricManager); err != nil {
			return nil, err
		}
		res.Fabric = fabric
	}
	if sel.K8sManager != "" {
		k8s, err := d.resolveKubernetes(ctx, fabric, sel.K8sManager, InterfaceRolePrimary)
		if err != nil {
			return nil, err
		}
		res.Kubernetes = k8s
		// The network type is the pairing with a Fabric Manager's network_types:
		// a standalone class selects no Fabric Manager, so it publishes none
		// even if its registration declares one for the paired case.
		if fabric != nil {
			res.NetworkType = k8s.NetworkType
		}
	}
	if sel.SecondaryK8sManager != "" {
		secondary, err := d.resolveKubernetes(ctx, fabric, sel.SecondaryK8sManager, InterfaceRoleSecondary)
		if err != nil {
			return nil, err
		}
		// A secondary manager always runs beside a Fabric Manager, so a registration
		// written for standalone operation cannot serve the role.
		if !secondary.FabricManagerRequired {
			return nil, fmt.Errorf("Kubernetes Manager %q sets %s: false, which a secondary_k8s_manager must not set", //nolint:staticcheck // user-facing NetworkClass message
				secondary.Name, DataKeyFabricManagerRequired)
		}
		if secondary.EgressGuardRequired {
			return nil, fmt.Errorf("Kubernetes Manager %q sets %s: true, which a secondary_k8s_manager must not set", //nolint:staticcheck // user-facing NetworkClass message
				secondary.Name, DataKeyEgressGuardRequired)
		}
		res.SecondaryKubernetes = secondary
	}
	if sel.EastWestEthernet && fabric == nil {
		return nil, fmt.Errorf("east-west Ethernet needs a Fabric Manager, and the NetworkClass selects none")
	}
	if sel.EastWestEthernet && !fabric.HasCapability(CapabilityEastWestEthernet) {
		return nil, fmt.Errorf("east-west Ethernet is enabled but Fabric Manager %q does not declare eastWestEthernet", fabric.Name)
	}
	return res, nil
}

// resolveKubernetes finds the Kubernetes Manager of an interface role and checks
// that it can build that role and pair with fabric, which is nil in a standalone class.
func (d *Discovery) resolveKubernetes(ctx context.Context, fabric *Manager, name, role string) (*Manager, error) {
	k8s, err := d.Find(ctx, name, KubernetesManager)
	if err != nil {
		return nil, err
	}
	if !k8s.HasInterfaceRole(role) {
		return nil, fmt.Errorf("Kubernetes Manager %q does not list %s in %s", k8s.Name, role, DataKeyInterfaceRoles) //nolint:staticcheck // user-facing NetworkClass message
	}
	if fabric == nil {
		if k8s.FabricManagerRequired {
			return nil, fmt.Errorf("Kubernetes Manager %q requires a Fabric Manager but the NetworkClass has none; "+ //nolint:staticcheck // user-facing NetworkClass message
				"its registration must set %s: false to run without one",
				k8s.Name, DataKeyFabricManagerRequired)
		}
		return k8s, nil
	}
	if k8s.NetworkType == "" {
		return nil, fmt.Errorf("Kubernetes Manager %q has no network_type to pair with Fabric Manager %q", //nolint:staticcheck // user-facing NetworkClass message
			k8s.Name, fabric.Name)
	}
	if !fabric.HasNetworkType(k8s.NetworkType) {
		return nil, fmt.Errorf("Kubernetes Manager %q network type %q is not in the network_types of Fabric Manager %q", //nolint:staticcheck // user-facing NetworkClass message
			k8s.Name, k8s.NetworkType, fabric.Name)
	}
	return k8s, nil
}
