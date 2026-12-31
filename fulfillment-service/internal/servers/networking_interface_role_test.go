/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	rolePrimary      = privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY
	roleSecondary    = privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY
	assignmentDHCP   = privatev1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP
	assignmentStatic = privatev1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC

	secondaryUnavailableMessage = "this deployment does not support VirtualNetworks with interface role secondary"
)

// seedSecondaryVirtualNetwork creates a VirtualNetwork with interface role secondary.
func seedSecondaryVirtualNetwork(tenant, cidr string,
	state privatev1.VirtualNetworkState) *privatev1.VirtualNetwork {
	vn := seedVirtualNetwork(tenant, cidr, state, nil)
	vn.GetSpec().SetInterfaceRole(roleSecondary)
	response, err := fixtureDAO[*privatev1.VirtualNetwork]().Update().SetObject(vn).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return response.GetObject()
}

func expectStatus(err error, code grpccodes.Code, message string) {
	ExpectWithOffset(1, grpcstatus.Code(err)).To(Equal(code), "error: %v", err)
	ExpectWithOffset(1, grpcstatus.Convert(err).Message()).To(Equal(message))
}

var _ = Describe("Network interface roles", func() {
	const (
		tenant   = "tenant-a"
		ready    = privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY
		pending  = privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING
		ncReady  = privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY
		ncFailed = privatev1.NetworkClassState_NETWORK_CLASS_STATE_FAILED
	)

	BeforeEach(func() {
		createTenant(tenant)
	})

	seedClass := func(state privatev1.NetworkClassState, secondaryManager string) {
		networkClass := seedNetworkClass(state)
		if secondaryManager == "" {
			return
		}
		networkClass.SetK8SManager("cudn_evpn")
		networkClass.SetSecondaryK8SManager(secondaryManager)
		_, err := fixtureDAO[*privatev1.NetworkClass]().Update().SetObject(networkClass).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	}

	Describe("VirtualNetwork", func() {
		newServer := func(provisioningEnabled bool) *PrivateVirtualNetworksServer {
			settings := DefaultNetworkingSettings()
			settings.ProvisioningEnabled = provisioningEnabled
			server, err := NewPrivateVirtualNetworksServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetNetworkingSettings(settings).
				Build()
			Expect(err).ToNot(HaveOccurred())
			return server
		}
		create := func(server *PrivateVirtualNetworksServer,
			role privatev1.VirtualNetworkInterfaceRole) (*privatev1.VirtualNetwork, error) {
			response, err := server.Create(ctx, privatev1.VirtualNetworksCreateRequest_builder{
				Object: privatev1.VirtualNetwork_builder{
					Metadata: privatev1.Metadata_builder{Name: "vn", Tenant: tenant}.Build(),
					Spec: privatev1.VirtualNetworkSpec_builder{
						Ipv4Cidr:      new("10.1.0.0/16"),
						InterfaceRole: role,
					}.Build(),
				}.Build(),
			}.Build())
			return response.GetObject(), err
		}

		DescribeTable("stores the role",
			func(requested, stored privatev1.VirtualNetworkInterfaceRole) {
				seedClass(ncReady, "openperouter_evpn")
				server := newServer(true)
				object, err := create(server, requested)
				Expect(err).ToNot(HaveOccurred())
				response, err := server.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetInterfaceRole()).To(Equal(stored))
			},
			Entry("unset as primary",
				privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_UNSPECIFIED, rolePrimary),
			Entry("primary", rolePrimary, rolePrimary),
			Entry("secondary", roleSecondary, roleSecondary),
		)

		DescribeTable("rejects secondary when the deployment does not offer it, whatever the NetworkClass state",
			func(state privatev1.NetworkClassState, manager string, provisioningEnabled bool) {
				seedClass(state, manager)
				_, err := create(newServer(provisioningEnabled), roleSecondary)
				expectStatus(err, grpccodes.InvalidArgument, secondaryUnavailableMessage)
			},
			Entry("no secondary manager", ncReady, "", true),
			Entry("no secondary manager, NetworkClass not READY", ncFailed, "", true),
			Entry("provider networking disabled", ncReady, "openperouter_evpn", false),
		)

		It("applies the NetworkClass READY gate to secondary once it is offered", func() {
			seedClass(ncFailed, "openperouter_evpn")
			_, err := create(newServer(true), roleSecondary)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err).To(MatchError(ContainSubstring("the NetworkClass is not READY")))
		})

		It("still creates primary with provider networking disabled", func() {
			seedClass(ncReady, "")
			_, err := create(newServer(false), rolePrimary)
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects a role change", func() {
			vn := seedSecondaryVirtualNetwork(tenant, "10.1.0.0/16", ready)
			vn.GetSpec().SetInterfaceRole(rolePrimary)
			_, err := newServer(true).Update(ctx, privatev1.VirtualNetworksUpdateRequest_builder{
				Object:     vn,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.interface_role"}},
			}.Build())
			expectStatus(err, grpccodes.InvalidArgument, "spec is immutable; delete and recreate the VirtualNetwork")
		})

		It("carries the role through the public API", func() {
			seedClass(ncReady, "openperouter_evpn")
			server, err := NewVirtualNetworksServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			secondary := publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY
			created, err := server.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{
				Object: publicv1.VirtualNetwork_builder{
					Metadata: publicv1.Metadata_builder{Name: "oob", Tenant: tenant}.Build(),
					Spec: publicv1.VirtualNetworkSpec_builder{
						Ipv4Cidr:      new("10.200.0.0/16"),
						InterfaceRole: secondary,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			got, err := server.Get(ctx, publicv1.VirtualNetworksGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetInterfaceRole()).To(Equal(secondary))
		})
	})

	Describe("Attachment on a Subnet", func() {
		check := func(checkCtx context.Context, virtualNetworkID string) error {
			subnet := privatev1.Subnet_builder{
				Id: "subnet-1",
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: virtualNetworkID}.Build(),
				}.Build(),
			}.Build()
			return requirePrimaryRoleSubnet(checkCtx, logger, fixtureDAO[*privatev1.VirtualNetwork](), subnet)
		}

		It("accepts a primary VirtualNetwork", func() {
			Expect(check(ctx, seedVirtualNetwork(tenant, "10.1.0.0/16", ready, nil).GetId())).To(Succeed())
		})

		It("fails when the VirtualNetwork does not exist", func() {
			expectStatus(check(ctx, "missing"), grpccodes.Internal, "failed to find the VirtualNetwork of the Subnet")
		})

		It("fails when the lookup fails", func() {
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			expectStatus(check(canceled, "any"), grpccodes.Internal, "failed to find the VirtualNetwork of the Subnet")
		})
	})

	Describe("Subnet", func() {
		var server *PrivateSubnetsServer

		BeforeEach(func() {
			seedClass(ncReady, "openperouter_evpn")
			var err error
			server, err = NewPrivateSubnetsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		create := func(parent *privatev1.VirtualNetwork, name, cidr string,
			assignment privatev1.SubnetIpv4AddressAssignment) (*privatev1.Subnet, error) {
			response, err := server.Create(ctx, privatev1.SubnetsCreateRequest_builder{
				Object: privatev1.Subnet_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork:        privatev1.VirtualNetworkLocalReference_builder{Id: parent.GetId()}.Build(),
						Ipv4Cidr:              new(cidr),
						Ipv4AddressAssignment: assignment,
					}.Build(),
				}.Build(),
			}.Build())
			return response.GetObject(), err
		}

		It("stores several Subnets of a secondary VirtualNetwork, an unset assignment as DHCP", func() {
			vn := seedSecondaryVirtualNetwork(tenant, "10.1.0.0/16", ready)
			dhcp, err := create(vn, "dhcp", "10.1.1.0/24",
				privatev1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_UNSPECIFIED)
			Expect(err).ToNot(HaveOccurred())
			Expect(dhcp.GetSpec().GetIpv4AddressAssignment()).To(Equal(assignmentDHCP))
			static, err := create(vn, "static", "10.1.2.0/24", assignmentStatic)
			Expect(err).ToNot(HaveOccurred())
			Expect(static.GetSpec().GetIpv4AddressAssignment()).To(Equal(assignmentStatic))
		})

		It("rejects static on a primary VirtualNetwork, also one stored before the role existed", func() {
			vn := seedVirtualNetwork(tenant, "10.1.0.0/16", ready, nil)
			_, err := create(vn, "static", "10.1.1.0/24", assignmentStatic)
			expectStatus(err, grpccodes.InvalidArgument,
				"static addressing is only for Subnets of a VirtualNetwork with interface role secondary")
		})

		It("rejects an assignment change", func() {
			vn := seedSecondaryVirtualNetwork(tenant, "10.1.0.0/16", ready)
			subnet, err := create(vn, "static", "10.1.1.0/24", assignmentStatic)
			Expect(err).ToNot(HaveOccurred())
			subnet.GetSpec().SetIpv4AddressAssignment(assignmentDHCP)
			_, err = server.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
				Object:     subnet,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.ipv4_address_assignment"}},
			}.Build())
			expectStatus(err, grpccodes.InvalidArgument, "spec is immutable; delete and recreate the Subnet")
		})
	})

	DescribeTable("rejects a NATGateway and a FabricDomain on a secondary VirtualNetwork in any state",
		func(state privatev1.VirtualNetworkState) {
			seedClass(ncReady, "openperouter_evpn")
			vn := seedSecondaryVirtualNetwork(tenant, "10.1.0.0/16", state)

			natGateways, err := NewPrivateNATGatewaysServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = natGateways.Create(ctx, privatev1.NATGatewaysCreateRequest_builder{
				Object: privatev1.NATGateway_builder{
					Metadata: privatev1.Metadata_builder{Name: "nat", Tenant: tenant}.Build(),
					Spec: privatev1.NATGatewaySpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vn.GetId()}.Build(),
						ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: "eip"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			expectStatus(err, grpccodes.InvalidArgument,
				"a NATGateway needs a VirtualNetwork with interface role primary")

			fabricDomains, err := NewPrivateFabricDomainsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = fabricDomains.Create(ctx, privatev1.FabricDomainsCreateRequest_builder{
				Object: privatev1.FabricDomain_builder{
					Metadata: privatev1.Metadata_builder{Name: "domain", Tenant: tenant}.Build(),
					Spec: privatev1.FabricDomainSpec_builder{
						Type:           privatev1.FabricDomainType_FABRIC_DOMAIN_TYPE_ETHERNET_EW,
						VirtualNetwork: vn.GetId(),
						Servers:        []string{"server-a"},
					}.Build(),
				}.Build(),
			}.Build())
			expectStatus(err, grpccodes.InvalidArgument,
				"a FabricDomain needs a VirtualNetwork with interface role primary")
		},
		Entry("READY", ready),
		Entry("PENDING", pending),
	)
})
