/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package rendering

import (
	"bytes"
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Network table rendering", func() {
	render := func(ctx context.Context, object proto.Message, objects any) string {
		GinkgoHelper()
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		descriptor := object.ProtoReflect().Descriptor()
		objectHelper := reflection.NewMockObjectHelper(ctrl)
		objectHelper.EXPECT().FullName().Return(descriptor.FullName()).AnyTimes()
		objectHelper.EXPECT().Descriptor().Return(descriptor).AnyTimes()
		objectHelper.EXPECT().String().Return(string(descriptor.FullName())).AnyTimes()
		objectHelper.EXPECT().IsTenantScoped().Return(true).AnyTimes()
		helper := reflection.NewMockHelper(ctrl)
		helper.EXPECT().Lookup(string(descriptor.FullName())).Return(objectHelper).AnyTimes()
		helper.EXPECT().Lookup(gomock.Any()).Return(nil).AnyTimes()

		buffer := &bytes.Buffer{}
		renderer, err := NewTableRenderer().SetLogger(logger).SetHelper(helper).SetWriter(buffer).Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(renderer.Render(ctx, objects)).To(Succeed())
		return strings.Join(strings.Fields(buffer.String()), " ")
	}

	It("shows the interface role of a VirtualNetwork", func(ctx context.Context) {
		output := render(ctx, &publicv1.VirtualNetwork{}, []*publicv1.VirtualNetwork{
			publicv1.VirtualNetwork_builder{
				Id: "vn-1",
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr:      new("10.200.5.0/24"),
					InterfaceRole: publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY,
				}.Build(),
			}.Build(),
		})
		Expect(output).To(ContainSubstring("IPV4-CIDR INTERFACE-ROLE STATE"))
		Expect(output).To(ContainSubstring("10.200.5.0/24 SECONDARY"))
	})

	It("shows the address assignment of a Subnet", func(ctx context.Context) {
		output := render(ctx, &publicv1.Subnet{}, []*publicv1.Subnet{
			publicv1.Subnet_builder{
				Id: "subnet-1",
				Spec: publicv1.SubnetSpec_builder{
					Ipv4Cidr:              new("10.200.5.0/25"),
					Ipv4AddressAssignment: publicv1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC,
				}.Build(),
			}.Build(),
		})
		Expect(output).To(ContainSubstring("IPV4-CIDR ADDRESS-ASSIGNMENT STATE"))
		Expect(output).To(ContainSubstring("10.200.5.0/25 STATIC"))
	})
})
