/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package networkingsettings

import (
	"net/netip"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func validFlags() Flags {
	return Flags{
		DefaultVirtualNetworkIPv4CIDR: "10.200.0.0/16",
		DefaultSubnetIPv4CIDR:         "10.200.0.0/20",
		DefaultSecurityGroupRules: `{"ingressRules":[{"protocol":"PROTOCOL_TCP","ipv4Cidr":"0.0.0.0/0",` +
			`"portFrom":22,"portTo":22}],"egressRules":[{"protocol":"PROTOCOL_ALL","ipv4Cidr":"0.0.0.0/0"}]}`,
		AddressPlan: `{"overlay":0.5,"fabric":0.25,"lbVip":0.25}`,
	}
}

func TestParseValid(t *testing.T) {
	flags := validFlags()
	flags.EastWestEthernet = true
	flags.SecurityGroupICMP = true
	flags.FabricManager = "netris"
	flags.K8sManager = "cudn_evpn"
	settings, err := Parse(flags)
	require.NoError(t, err)
	require.Equal(t, netip.MustParsePrefix("10.200.0.0/16"), settings.Defaults.VirtualNetworkIPv4CIDR)
	require.Equal(t, netip.MustParsePrefix("10.200.0.0/20"), settings.Defaults.SubnetIPv4CIDR)
	require.Len(t, settings.Defaults.IngressRules, 1)
	ingress := settings.Defaults.IngressRules[0]
	require.Equal(t, privatev1.Protocol_PROTOCOL_TCP, ingress.GetProtocol())
	require.Equal(t, int32(22), ingress.GetPortFrom())
	require.Equal(t, int32(22), ingress.GetPortTo())
	require.Equal(t, "0.0.0.0/0", ingress.GetIpv4Cidr())
	require.Len(t, settings.Defaults.EgressRules, 1)
	require.Equal(t, privatev1.Protocol_PROTOCOL_ALL, settings.Defaults.EgressRules[0].GetProtocol())
	require.Equal(t, AddressPlan{Overlay: 0.5, Fabric: 0.25, LBVip: 0.25}, settings.AddressPlan)
	require.True(t, settings.EastWestEthernet)
	require.True(t, settings.SecurityGroupICMP)
	require.Equal(t, "netris", settings.FabricManager)
	require.Equal(t, "cudn_evpn", settings.K8sManager)
}

func TestDefaultMatchesChartDefaults(t *testing.T) {
	settings := Default()
	require.Equal(t, netip.MustParsePrefix("10.200.0.0/16"), settings.Defaults.VirtualNetworkIPv4CIDR)
	require.Equal(t, netip.MustParsePrefix("10.200.0.0/20"), settings.Defaults.SubnetIPv4CIDR)
	require.Empty(t, settings.Defaults.IngressRules)
	require.Len(t, settings.Defaults.EgressRules, 1)
	require.Equal(t, privatev1.Protocol_PROTOCOL_ALL, settings.Defaults.EgressRules[0].GetProtocol())
	require.Equal(t, "0.0.0.0/0", settings.Defaults.EgressRules[0].GetIpv4Cidr())
	require.Equal(t, AddressPlan{Overlay: 1}, settings.AddressPlan)
	require.False(t, settings.EastWestEthernet)
}

func TestFlagDefaultsParse(t *testing.T) {
	var flags Flags
	AddFlags(pflag.NewFlagSet("test", pflag.ContinueOnError), &flags)
	settings, err := Parse(flags)
	require.NoError(t, err)
	require.Equal(t, Default(), settings)
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Flags)
		flag   string
	}{
		{"non-canonical VirtualNetwork CIDR", func(f *Flags) { f.DefaultVirtualNetworkIPv4CIDR = "10.200.0.1/16" },
			"--networking-default-virtual-network-ipv4-cidr"},
		{"IPv6 VirtualNetwork CIDR", func(f *Flags) { f.DefaultVirtualNetworkIPv4CIDR = "fd00::/48" },
			"--networking-default-virtual-network-ipv4-cidr"},
		{"non-canonical Subnet CIDR", func(f *Flags) { f.DefaultSubnetIPv4CIDR = "10.200.0.1/20" },
			"--networking-default-subnet-ipv4-cidr"},
		{"IPv6 Subnet CIDR", func(f *Flags) { f.DefaultSubnetIPv4CIDR = "fd00::/64" },
			"--networking-default-subnet-ipv4-cidr"},
		{"Subnet outside VirtualNetwork", func(f *Flags) { f.DefaultSubnetIPv4CIDR = "10.201.0.0/20" },
			"--networking-default-subnet-ipv4-cidr"},
		{"Subnet larger than VirtualNetwork", func(f *Flags) { f.DefaultSubnetIPv4CIDR = "10.200.0.0/15" },
			"--networking-default-subnet-ipv4-cidr"},
		{"Subnet beyond the prefix limit", func(f *Flags) {
			f.DefaultSubnetIPv4CIDR = "10.200.0.0/28"
			f.AddressPlan = `{"overlay":0.0625,"fabric":0.9375,"lbVip":0}`
		},
			"--networking-default-subnet-ipv4-cidr"},
		{"plan not summing to 1", func(f *Flags) { f.AddressPlan = `{"overlay":0.5,"fabric":0.25,"lbVip":0}` },
			"--networking-address-plan"},
		{"plan share not a multiple of 1/16", func(f *Flags) { f.AddressPlan = `{"overlay":0.51,"fabric":0.49,"lbVip":0}` },
			"--networking-address-plan"},
		{"plan unknown field", func(f *Flags) { f.AddressPlan = `{"overlay":1,"fabric":0,"lbVip":0,"extra":1}` },
			"--networking-address-plan"},
		{"plan not JSON", func(f *Flags) { f.AddressPlan = `overlay=1` }, "--networking-address-plan"},
		{"rules unknown field", func(f *Flags) { f.DefaultSecurityGroupRules = `{"inbound":[]}` },
			"--networking-default-security-group-rules"},
		{"rule unknown field", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"egressRules":[{"protocol":"PROTOCOL_ALL","cidr":"0.0.0.0/0"}]}`
		}, "--networking-default-security-group-rules"},
		{"rule unknown protocol", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"egressRules":[{"protocol":"PROTOCOL_SCTP","ipv4Cidr":"0.0.0.0/0"}]}`
		}, "--networking-default-security-group-rules"},
		{"rule with a non-canonical CIDR", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"egressRules":[{"protocol":"PROTOCOL_ALL","ipv4Cidr":"0.0.0.0/0"},` +
				`{"protocol":"PROTOCOL_ALL","ipv4Cidr":"10.0.0.1/8"}]}`
		}, "--networking-default-security-group-rules: egressRules[1].ipv4_cidr must be a canonical IPv4 CIDR"},
		{"rule with port_from above port_to", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"ingressRules":[{"protocol":"PROTOCOL_TCP","ipv4Cidr":"0.0.0.0/0",` +
				`"portFrom":443,"portTo":80}]}`
		}, "--networking-default-security-group-rules: ingressRules[0]: port_from (443) cannot be greater"},
		{"rule with a port out of range", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"ingressRules":[{"protocol":"PROTOCOL_TCP","ipv4Cidr":"0.0.0.0/0",` +
				`"portFrom":22,"portTo":70000}]}`
		}, "--networking-default-security-group-rules: ingressRules[0]: port_to must be between 1 and 65535"},
		{"tcp rule without ports", func(f *Flags) {
			f.DefaultSecurityGroupRules = `{"ingressRules":[{"protocol":"PROTOCOL_TCP","ipv4Cidr":"0.0.0.0/0"}]}`
		}, "--networking-default-security-group-rules: ingressRules[0]: tcp and udp rules require"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			flags := validFlags()
			c.mutate(&flags)
			_, err := Parse(flags)
			require.Error(t, err)
			require.Contains(t, err.Error(), c.flag)
		})
	}
}

func TestPrefixLimit(t *testing.T) {
	cases := []struct {
		plan  AddressPlan
		limit int
	}{
		{AddressPlan{Overlay: 1}, 28},
		{AddressPlan{Overlay: 0.5, Fabric: 0.5}, 27},
		{AddressPlan{Overlay: 0.5, Fabric: 0.25, LBVip: 0.25}, 26},
		{AddressPlan{Overlay: 0.75, Fabric: 0.25}, 26},
		{AddressPlan{Overlay: 0.0625, Fabric: 0.9375}, 24},
	}
	for _, c := range cases {
		limit, err := c.plan.PrefixLimit()
		require.NoError(t, err)
		require.Equal(t, c.limit, limit, "%+v", c.plan)
	}
}
