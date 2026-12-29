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
	"net/netip"

	"buf.build/go/protovalidate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Network classes server", func() {
	var server *PrivateNetworkClassesServer

	newServer := func(settings NetworkingSettings) *PrivateNetworkClassesServer {
		result, err := NewPrivateNetworkClassesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetNetworkingSettings(settings).
			Build()
		Expect(err).ToNot(HaveOccurred())
		return result
	}

	// installerObject is the object the installer sends.
	defaultProtocolPorts := func() []*privatev1.ExternalIPProtocolPort {
		return []*privatev1.ExternalIPProtocolPort{
			privatev1.ExternalIPProtocolPort_builder{
				Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
				Port:     22,
			}.Build(),
		}
	}

	installerObject := func() *privatev1.NetworkClass {
		return privatev1.NetworkClass_builder{
			Title:         "OSAC NetworkClass",
			Description:   "Deployment networking",
			FabricManager: "netris",
			K8SManager:    new("cudn"),
			Spec: privatev1.NetworkClassSpec_builder{
				Defaults: privatev1.NetworkDefaults_builder{
					VirtualNetworkIpv4Cidr: "10.0.0.0/16",
					SubnetIpv4Cidr:         "10.0.0.0/24",
				}.Build(),
				EastWestCapabilities: privatev1.NetworkClassEastWestCapabilities_builder{
					SupportsEastWestEthernet: true,
				}.Build(),
				AddressPlan:             fixtureAddressPlan(),
				ExternalIpProtocolPorts: defaultProtocolPorts(),
			}.Build(),
		}.Build()
	}

	create := func(object *privatev1.NetworkClass) (*privatev1.NetworkClass, error) {
		response, err := server.Create(ctx, privatev1.NetworkClassesCreateRequest_builder{Object: object}.Build())
		return response.GetObject(), err
	}

	BeforeEach(func() {
		server = newServer(DefaultNetworkingSettings())
	})

	Describe("Create", func() {
		It("creates the installer NetworkClass in PENDING state, named after the fabric manager", func() {
			object, err := create(installerObject())
			Expect(err).ToNot(HaveOccurred())
			Expect(object.GetStatus().GetState()).To(Equal(privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING))
			Expect(object.GetMetadata().GetName()).To(Equal("netris"))
			Expect(object.GetSpec().GetAddressPlan().GetOverlay()).To(BeNumerically("==", 0.75))
			Expect(object.HasSecondaryK8SManager()).To(BeFalse())
		})

		It("allows only one NetworkClass", func() {
			_, err := create(installerObject())
			Expect(err).ToNot(HaveOccurred())
			_, err = create(installerObject())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("only one NetworkClass per deployment is allowed"))
		})

		It("preserves the ExternalIP protocol and port pairs", func() {
			object := installerObject()
			object.GetSpec().SetExternalIpProtocolPorts([]*privatev1.ExternalIPProtocolPort{
				privatev1.ExternalIPProtocolPort_builder{
					Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
					Port:     22,
				}.Build(),
				privatev1.ExternalIPProtocolPort_builder{
					Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_UDP,
					Port:     53,
				}.Build(),
			})
			created, err := create(object)
			Expect(err).ToNot(HaveOccurred())
			ports := created.GetSpec().GetExternalIpProtocolPorts()
			Expect(ports).To(HaveLen(2))
			Expect(ports[0].GetProtocol()).
				To(Equal(privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP))
			Expect(ports[0].GetPort()).To(BeNumerically("==", 22))
			Expect(ports[1].GetProtocol()).
				To(Equal(privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_UDP))
			Expect(ports[1].GetPort()).To(BeNumerically("==", 53))
		})

		It("rejects status on create", func() {
			object := installerObject()
			object.SetStatus(privatev1.NetworkClassStatus_builder{
				State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
			}.Build())
			_, err := create(object)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		})

		DescribeTable("rejects invalid objects",
			func(mutate func(*privatev1.NetworkClass), message string) {
				object := installerObject()
				mutate(object)
				_, err := create(object)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring(message))
			},
			Entry("missing title", func(o *privatev1.NetworkClass) { o.SetTitle("") }, "title"),
			Entry("missing both managers", func(o *privatev1.NetworkClass) {
				o.SetFabricManager("")
				o.ClearK8SManager()
			}, "fabric_manager"),
			Entry("empty Kubernetes manager", func(o *privatev1.NetworkClass) { o.SetK8SManager("") },
				"k8s_manager"),
			Entry("empty secondary Kubernetes manager", func(o *privatev1.NetworkClass) { o.SetSecondaryK8SManager("") },
				"field 'secondary_k8s_manager' must not be empty when set"),
			Entry("missing defaults", func(o *privatev1.NetworkClass) { o.GetSpec().ClearDefaults() },
				"spec.defaults"),
			Entry("missing address plan", func(o *privatev1.NetworkClass) { o.GetSpec().ClearAddressPlan() },
				"address_plan"),
			Entry("Subnet outside the VirtualNetwork", func(o *privatev1.NetworkClass) {
				o.GetSpec().GetDefaults().SetSubnetIpv4Cidr("10.9.0.0/24")
			}, "subnet_ipv4_cidr"),
			Entry("share not a multiple of 1/16", func(o *privatev1.NetworkClass) {
				o.GetSpec().SetAddressPlan(privatev1.AddressPlan_builder{
					Overlay: 0.7, Fabric: 0.15, LbVip: 0.15,
				}.Build())
			}, "address"),
			Entry("default Subnet beyond the prefix limit", func(o *privatev1.NetworkClass) {
				o.GetSpec().GetDefaults().SetSubnetIpv4Cidr("10.0.0.0/27")
			}, "prefix limit"),
			Entry("duplicate ExternalIP protocol and port pair", func(o *privatev1.NetworkClass) {
				o.GetSpec().SetExternalIpProtocolPorts([]*privatev1.ExternalIPProtocolPort{
					privatev1.ExternalIPProtocolPort_builder{
						Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
						Port:     22,
					}.Build(),
					privatev1.ExternalIPProtocolPort_builder{
						Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
						Port:     22,
					}.Build(),
				})
			}, "unique"),
			Entry("unsupported ExternalIP protocol", func(o *privatev1.NetworkClass) {
				o.GetSpec().SetExternalIpProtocolPorts([]*privatev1.ExternalIPProtocolPort{
					privatev1.ExternalIPProtocolPort_builder{Port: 22}.Build(),
				})
			}, "protocol"),
			Entry("ExternalIP port zero", func(o *privatev1.NetworkClass) {
				o.GetSpec().SetExternalIpProtocolPorts([]*privatev1.ExternalIPProtocolPort{
					privatev1.ExternalIPProtocolPort_builder{
						Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
						Port:     0,
					}.Build(),
				})
			}, "port"),
			Entry("ExternalIP port above the valid range", func(o *privatev1.NetworkClass) {
				o.GetSpec().SetExternalIpProtocolPorts([]*privatev1.ExternalIPProtocolPort{
					privatev1.ExternalIPProtocolPort_builder{
						Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
						Port:     65536,
					}.Build(),
				})
			}, "port"),
			Entry("more ExternalIP protocol and port pairs than the CRD allows", func(o *privatev1.NetworkClass) {
				ports := make([]*privatev1.ExternalIPProtocolPort, 65)
				for i := range ports {
					ports[i] = privatev1.ExternalIPProtocolPort_builder{
						Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
						Port:     uint32(i + 1),
					}.Build()
				}
				o.GetSpec().SetExternalIpProtocolPorts(ports)
			}, "at most 64 pairs"),
		)

		It("keeps a NetworkClass that predates spec.external_ip_protocol_ports writable", func() {
			// A record written before the field existed carries no list, and the
			// controller clears its finalizer through a private Update. A field
			// rule that required pairs would leave the record undeletable, so the
			// spec keeps the list optional.
			legacy := installerObject()
			legacy.SetId("legacy")
			legacy.GetSpec().SetExternalIpProtocolPorts(nil)
			validator, err := protovalidate.New()
			Expect(err).ToNot(HaveOccurred())
			request := privatev1.NetworkClassesUpdateRequest_builder{
				Object:     legacy,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
			}.Build()
			Expect(validator.Validate(request)).To(Succeed())
		})

		It("stores the selected secondary Kubernetes Manager", func() {
			object := installerObject()
			object.SetSecondaryK8SManager("openperouter_evpn")
			created, err := create(object)
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: created.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetK8SManager()).To(Equal(object.GetK8SManager()))
			Expect(response.GetObject().GetSecondaryK8SManager()).To(Equal("openperouter_evpn"))
		})

		Describe("Kubernetes-only deployment", func() {
			// standaloneObject is what the installer sends when global.networking.fabricManager
			// is empty and global.networking.k8sManager selects the standalone manager.
			standaloneObject := func() *privatev1.NetworkClass {
				object := installerObject()
				object.SetFabricManager("")
				object.SetK8SManager("k8s_only")
				object.GetSpec().SetEastWestCapabilities(nil)
				return object
			}

			It("accepts an empty fabric_manager when a Kubernetes Manager is selected", func() {
				object, err := create(standaloneObject())
				Expect(err).ToNot(HaveOccurred())
				Expect(object.GetFabricManager()).To(BeEmpty())
				Expect(object.GetK8SManager()).To(Equal("k8s_only"))
				Expect(object.GetMetadata().GetName()).To(Equal("k8s-only"))
				Expect(object.GetSpec().GetExternalIpProtocolPorts()).To(HaveLen(1))
			})

			It("rejects an empty fabric_manager without a Kubernetes Manager", func() {
				object := standaloneObject()
				object.ClearK8SManager()
				_, err := create(object)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("fabric_manager"))
			})

			It("rejects an empty fabric_manager without an ExternalIP pair", func() {
				object := standaloneObject()
				object.GetSpec().SetExternalIpProtocolPorts(nil)
				_, err := create(object)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("at least one pair"))
			})
		})

		It("rejects a default range that overlaps an excluded range", func() {
			server = newServer(NetworkingSettings{
				ProvisioningEnabled: true,
				ExcludedIPv4CIDRs:   []netip.Prefix{netip.MustParsePrefix("10.0.128.0/17")},
			})
			_, err := create(installerObject())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("10.0.128.0/17"))
		})
	})

	Describe("Update", func() {
		var object *privatev1.NetworkClass

		patchPlan := func(plan *privatev1.AddressPlan) error {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id:   object.GetId(),
					Spec: privatev1.NetworkClassSpec_builder{AddressPlan: plan}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.address_plan"}},
			}.Build())
			return err
		}

		BeforeEach(func() {
			var err error
			object, err = create(installerObject())
			Expect(err).ToNot(HaveOccurred())
		})

		It("accepts writing the stored address plan again", func() {
			Expect(patchPlan(object.GetSpec().GetAddressPlan())).To(Succeed())
		})

		It("rejects an address plan change even when no VirtualNetwork exists", func() {
			err := patchPlan(privatev1.AddressPlan_builder{Overlay: 0.5, Fabric: 0.25, LbVip: 0.25}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
			response, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(response.GetObject().GetSpec().GetAddressPlan(),
				object.GetSpec().GetAddressPlan())).To(BeTrue())
		})

		It("rejects an address plan change while a VirtualNetwork exists", func() {
			createTenant("tenant-a")
			seedVirtualNetwork("tenant-a", "10.1.0.0/16", privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY, nil)
			err := patchPlan(privatev1.AddressPlan_builder{Overlay: 0.5, Fabric: 0.25, LbVip: 0.25}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
		})

		It("rejects other spec changes", func() {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id:            object.GetId(),
					FabricManager: "other",
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"fabric_manager"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
		})

		It("rejects an ExternalIP protocol and port pair change", func() {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id: object.GetId(),
					Spec: privatev1.NetworkClassSpec_builder{
						ExternalIpProtocolPorts: []*privatev1.ExternalIPProtocolPort{
							privatev1.ExternalIPProtocolPort_builder{
								Protocol: privatev1.ExternalIPServiceProtocol_EXTERNAL_IP_SERVICE_PROTOCOL_TCP,
								Port:     2222,
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.external_ip_protocol_ports"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
		})

		It("accepts the operator status fields", func() {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id: object.GetId(),
					Status: privatev1.NetworkClassStatus_builder{
						State:       privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
						Message:     new("ready"),
						NetworkType: "evpn",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.state", "status.message", "status.network_managers", "status.network_type",
				}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("stores the secondary Kubernetes Manager the operator reports", func() {
			managers := privatev1.NetworkManagers_builder{
				Fabric:     privatev1.NetworkManager_builder{Name: "netris", AnsibleRole: "osac.templates.netris"}.Build(),
				Kubernetes: privatev1.NetworkManager_builder{Name: "cudn_evpn", AnsibleRole: "osac.templates.cudn_evpn"}.Build(),
				SecondaryKubernetes: privatev1.NetworkManager_builder{
					Name: "openperouter_evpn", AnsibleRole: "osac.templates.openperouter_evpn",
				}.Build(),
			}.Build()
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id:     object.GetId(),
					Status: privatev1.NetworkClassStatus_builder{NetworkManagers: managers}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.network_managers"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(response.GetObject().GetStatus().GetNetworkManagers(), managers)).To(BeTrue(),
				"stored managers: %v", response.GetObject().GetStatus().GetNetworkManagers())
			list, err := server.List(ctx, privatev1.NetworkClassesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(list.GetItems()).To(HaveLen(1))
			Expect(proto.Equal(list.GetItems()[0].GetStatus().GetNetworkManagers(), managers)).To(BeTrue(),
				"listed managers: %v", list.GetItems()[0].GetStatus().GetNetworkManagers())
		})

		It("rejects a secondary_k8s_manager change", func() {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id:                  object.GetId(),
					SecondaryK8SManager: new("openperouter_evpn"),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"secondary_k8s_manager"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
		})
	})

	Describe("Update of a NetworkClass with a secondary Kubernetes Manager", func() {
		var object *privatev1.NetworkClass

		BeforeEach(func() {
			installer := installerObject()
			installer.SetSecondaryK8SManager("openperouter_evpn")
			var err error
			object, err = create(installer)
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("keeps secondary_k8s_manager immutable", func(value *string) {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id:                  object.GetId(),
					SecondaryK8SManager: value,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"secondary_k8s_manager"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec is immutable"))
			response, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSecondaryK8SManager()).To(Equal("openperouter_evpn"))
		},
			Entry("another name", new("other_manager")),
			Entry("an empty name", new("")),
			Entry("unset", nil),
		)

		It("keeps the selection through a status update", func() {
			_, err := server.Update(ctx, privatev1.NetworkClassesUpdateRequest_builder{
				Object: privatev1.NetworkClass_builder{
					Id: object.GetId(),
					Status: privatev1.NetworkClassStatus_builder{
						State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			list, err := server.List(ctx, privatev1.NetworkClassesListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(list.GetItems()).To(HaveLen(1))
			Expect(list.GetItems()[0].GetSecondaryK8SManager()).To(Equal("openperouter_evpn"))
		})
	})

	Describe("Delete", func() {
		var object *privatev1.NetworkClass

		BeforeEach(func() {
			var err error
			object, err = create(installerObject())
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects the delete while a VirtualNetwork exists", func() {
			createTenant("tenant-a")
			vn := seedVirtualNetwork("tenant-a", "10.1.0.0/16",
				privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY, nil)
			_, err := server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring(vn.GetId()))
		})

		It("rejects the delete while an ExternalIPPool exists", func() {
			pool := seedExternalIPPool("192.0.2.0/24", 256)
			_, err := server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring(pool.GetId()))
		})

		It("keeps a deleting NetworkClass unchanged on a repeated delete", func() {
			networkClassDAO := fixtureDAO[*privatev1.NetworkClass]()
			held, err := networkClassDAO.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			heldObject := held.GetObject()
			heldObject.GetMetadata().SetFinalizers([]string{"test/hold"})
			_, err = networkClassDAO.Update().SetObject(heldObject).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			first, err := server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetId()).To(Equal(object.GetId()))
			Expect(first.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			before, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())

			second, err := server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(second.GetObject().GetId()).To(Equal(object.GetId()))
			Expect(second.GetObject().GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(proto.Equal(first.GetObject(), second.GetObject())).To(BeTrue())

			after, err := server.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(before.GetObject(), after.GetObject())).To(BeTrue())
		})

		It("deletes the NetworkClass and accepts a second delete", func() {
			deleteResponse, err := server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			_, err = server.Delete(ctx, privatev1.NetworkClassesDeleteRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
		})
	})
})
