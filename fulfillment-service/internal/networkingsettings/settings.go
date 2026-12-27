/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package networkingsettings holds the installation networking settings that the Helm chart renders as command line
// flags: the tenant default CIDRs and SecurityGroup rules, the Subnet address plan and the east-west capability.
package networkingsettings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"net/netip"

	"github.com/spf13/pflag"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Names of the command line flags.
const (
	defaultVirtualNetworkIPv4CIDRFlag = "networking-default-virtual-network-ipv4-cidr"
	defaultSubnetIPv4CIDRFlag         = "networking-default-subnet-ipv4-cidr"
	defaultSecurityGroupRulesFlag     = "networking-default-security-group-rules"
	addressPlanFlag                   = "networking-address-plan"
	eastWestEthernetFlag              = "networking-east-west-ethernet"
	securityGroupICMPFlag             = "networking-security-group-icmp"
	fabricManagerFlag                 = "networking-fabric-manager"
	k8sManagerFlag                    = "networking-k8s-manager"
)

// Values that the flags take when the command line doesn't set them. They match the chart defaults.
const (
	defaultVirtualNetworkIPv4CIDR = "10.200.0.0/16"
	defaultSubnetIPv4CIDR         = "10.200.0.0/20"
	defaultSecurityGroupRules     = `{"egressRules":[{"protocol":"PROTOCOL_ALL","ipv4Cidr":"0.0.0.0/0"}]}`
	defaultAddressPlan            = `{"overlay":1,"fabric":0,"lbVip":0}`
)

// AddressPlan splits the Subnet address space between overlay, fabric and load balancer VIP ranges. Each share is a
// multiple of 1/16 and the shares sum to 1.
type AddressPlan struct {
	Overlay float64
	Fabric  float64
	LBVip   float64
}

// Defaults are the values that a tenant gets when it doesn't choose its own.
type Defaults struct {
	VirtualNetworkIPv4CIDR netip.Prefix
	SubnetIPv4CIDR         netip.Prefix
	IngressRules           []*privatev1.SecurityRule
	EgressRules            []*privatev1.SecurityRule
}

// Settings are the parsed networking settings of the installation.
type Settings struct {
	Defaults         Defaults
	AddressPlan      AddressPlan
	EastWestEthernet bool

	// SecurityGroupICMP tells whether the network managers can apply SecurityGroup rules that use protocol icmp.
	SecurityGroupICMP bool

	// FabricManager and K8sManager are the names of the configured network managers. They are only reported.
	FabricManager string
	K8sManager    string
}

// Flags holds the raw values of the command line flags.
type Flags struct {
	DefaultVirtualNetworkIPv4CIDR string
	DefaultSubnetIPv4CIDR         string
	DefaultSecurityGroupRules     string
	AddressPlan                   string
	EastWestEthernet              bool
	SecurityGroupICMP             bool
	FabricManager                 string
	K8sManager                    string
}

// AddFlags registers the networking settings flags.
func AddFlags(flags *pflag.FlagSet, target *Flags) {
	flags.StringVar(
		&target.DefaultVirtualNetworkIPv4CIDR,
		defaultVirtualNetworkIPv4CIDRFlag,
		defaultVirtualNetworkIPv4CIDR,
		"Value of global.networking.networkClass.defaults.virtualNetworkIPv4CIDR: canonical IPv4 CIDR of the "+
			"VirtualNetwork that a tenant gets by default.",
	)
	flags.StringVar(
		&target.DefaultSubnetIPv4CIDR,
		defaultSubnetIPv4CIDRFlag,
		defaultSubnetIPv4CIDR,
		"Value of global.networking.networkClass.defaults.subnetIPv4CIDR: canonical IPv4 CIDR of the Subnet that a "+
			"tenant gets by default. It must be inside the default VirtualNetwork CIDR.",
	)
	flags.StringVar(
		&target.DefaultSecurityGroupRules,
		defaultSecurityGroupRulesFlag,
		defaultSecurityGroupRules,
		`JSON object {"ingressRules":[...],"egressRules":[...]} with the rules of the default SecurityGroup, `+
			"each rule in protojson form.",
	)
	flags.StringVar(
		&target.AddressPlan,
		addressPlanFlag,
		defaultAddressPlan,
		`JSON object {"overlay":..,"fabric":..,"lbVip":..} with the Subnet address plan shares. Each share is a `+
			"multiple of 0.0625 and the shares sum to 1.",
	)
	flags.BoolVar(
		&target.EastWestEthernet,
		eastWestEthernetFlag,
		false,
		"Value of global.networking.networkClass.eastWestCapabilities.supportsEastWestEthernet.",
	)
	flags.BoolVar(
		&target.SecurityGroupICMP,
		securityGroupICMPFlag,
		false,
		"Whether the network managers can apply SecurityGroup rules that use protocol icmp. The chart derives it from "+
			"global.networking.",
	)
	flags.StringVar(
		&target.FabricManager,
		fabricManagerFlag,
		"",
		"Value of global.networking.fabricManager, reported by the private capabilities.",
	)
	flags.StringVar(
		&target.K8sManager,
		k8sManagerFlag,
		"",
		"Value of global.networking.k8sManager, reported by the private capabilities.",
	)
}

// Default returns the settings that the chart defaults produce. Tests and server builders that don't receive
// explicit settings use them.
func Default() Settings {
	settings, err := Parse(Flags{
		DefaultVirtualNetworkIPv4CIDR: defaultVirtualNetworkIPv4CIDR,
		DefaultSubnetIPv4CIDR:         defaultSubnetIPv4CIDR,
		DefaultSecurityGroupRules:     defaultSecurityGroupRules,
		AddressPlan:                   defaultAddressPlan,
	})
	if err != nil {
		// The constants above are fixed, so this is a programming error.
		panic(fmt.Sprintf("default networking settings are invalid: %v", err))
	}
	return settings
}

// Parse validates the flag values and converts them to settings. Errors name the offending flag.
func Parse(f Flags) (result Settings, err error) {
	vnet, err := validation.ParseCanonicalIPv4CIDR(f.DefaultVirtualNetworkIPv4CIDR)
	if err != nil {
		err = fmt.Errorf("invalid --%s: %w", defaultVirtualNetworkIPv4CIDRFlag, err)
		return
	}
	subnet, err := validation.ParseCanonicalIPv4CIDR(f.DefaultSubnetIPv4CIDR)
	if err != nil {
		err = fmt.Errorf("invalid --%s: %w", defaultSubnetIPv4CIDRFlag, err)
		return
	}
	if subnet.Bits() < vnet.Bits() || !vnet.Contains(subnet.Addr()) {
		err = fmt.Errorf(
			"invalid --%s: '%s' is not inside the default VirtualNetwork CIDR '%s' of --%s",
			defaultSubnetIPv4CIDRFlag, subnet, vnet, defaultVirtualNetworkIPv4CIDRFlag,
		)
		return
	}
	ingress, egress, err := parseRules(f.DefaultSecurityGroupRules)
	if err != nil {
		err = fmt.Errorf("invalid --%s: %w", defaultSecurityGroupRulesFlag, err)
		return
	}
	plan, err := parsePlan(f.AddressPlan)
	if err != nil {
		err = fmt.Errorf("invalid --%s: %w", addressPlanFlag, err)
		return
	}
	limit, err := plan.PrefixLimit()
	if err != nil {
		err = fmt.Errorf("invalid --%s: %w", addressPlanFlag, err)
		return
	}
	if subnet.Bits() > limit {
		err = fmt.Errorf(
			"invalid --%s: prefix /%d exceeds the address plan prefix limit /%d",
			defaultSubnetIPv4CIDRFlag, subnet.Bits(), limit,
		)
		return
	}
	result = Settings{
		Defaults: Defaults{
			VirtualNetworkIPv4CIDR: vnet,
			SubnetIPv4CIDR:         subnet,
			IngressRules:           ingress,
			EgressRules:            egress,
		},
		AddressPlan:       plan,
		EastWestEthernet:  f.EastWestEthernet,
		SecurityGroupICMP: f.SecurityGroupICMP,
		FabricManager:     f.FabricManager,
		K8sManager:        f.K8sManager,
	}
	return
}

func parseRules(text string) (ingress, egress []*privatev1.SecurityRule, err error) {
	var raw struct {
		IngressRules []json.RawMessage `json:"ingressRules"`
		EgressRules  []json.RawMessage `json:"egressRules"`
	}
	if err = decodeStrict(text, &raw); err != nil {
		return
	}
	convert := func(name string, items []json.RawMessage) ([]*privatev1.SecurityRule, error) {
		var rules []*privatev1.SecurityRule
		for i, item := range items {
			rule := &privatev1.SecurityRule{}
			if err := protojson.Unmarshal(item, rule); err != nil {
				return nil, fmt.Errorf("%s[%d]: %w", name, i, err)
			}
			// The same rule checks as the SecurityGroup API, so the default SecurityGroup can be created.
			err := validation.ValidateSecurityRule(validation.SecurityRule{
				Protocol:    validation.SecurityRuleProtocol(rule.GetProtocol()),
				PortFrom:    rule.GetPortFrom(),
				PortTo:      rule.GetPortTo(),
				HasPortFrom: rule.HasPortFrom(),
				HasPortTo:   rule.HasPortTo(),
				IPv4CIDR:    rule.GetIpv4Cidr(),
			}, name, i)
			if err != nil {
				return nil, err
			}
			rules = append(rules, rule)
		}
		return rules, nil
	}
	if ingress, err = convert("ingressRules", raw.IngressRules); err != nil {
		return
	}
	egress, err = convert("egressRules", raw.EgressRules)
	return
}

func parsePlan(text string) (plan AddressPlan, err error) {
	var raw struct {
		Overlay float64 `json:"overlay"`
		Fabric  float64 `json:"fabric"`
		LBVip   float64 `json:"lbVip"`
	}
	if err = decodeStrict(text, &raw); err != nil {
		return
	}
	plan = AddressPlan{Overlay: raw.Overlay, Fabric: raw.Fabric, LBVip: raw.LBVip}
	return
}

// decodeStrict decodes a single JSON value and rejects unknown fields and trailing data.
func decodeStrict(text string, target any) error {
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return fmt.Errorf("unexpected data after the JSON value")
	}
	return nil
}

// PrefixLimit returns the longest prefix allowed for a VirtualNetwork or Subnet with this plan: every range of the
// layout holds at least 16 addresses. With g the largest power of two, at most 1, that divides every non-zero share,
// the limit is 28 - log2(1/g). It fails when a share isn't a multiple of 1/16 from 0 to 1 or the shares don't sum to 1.
func (p AddressPlan) PrefixLimit() (int, error) {
	convert := func(name string, value float64) (int, error) {
		scaled := value * 16
		if math.IsNaN(scaled) || scaled < 0 || scaled > 16 || scaled != math.Trunc(scaled) {
			return 0, fmt.Errorf("address plan share '%s' must be a multiple of 0.0625 from 0 to 1", name)
		}
		return int(scaled), nil
	}
	overlay, err := convert("overlay", p.Overlay)
	if err != nil {
		return 0, err
	}
	fabric, err := convert("fabric", p.Fabric)
	if err != nil {
		return 0, err
	}
	lbVip, err := convert("lbVip", p.LBVip)
	if err != nil {
		return 0, err
	}
	if overlay+fabric+lbVip != 16 {
		return 0, fmt.Errorf("address plan shares 'overlay', 'fabric' and 'lbVip' must sum to exactly 1")
	}
	// granule is g in sixteenths: 16, 8, 4, 2 or 1.
	granule := 16
	for _, share := range []int{overlay, fabric, lbVip} {
		for share != 0 && share%granule != 0 {
			granule /= 2
		}
	}
	return 28 - bits.Len(uint(16/granule)) + 1, nil
}
