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
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Bare metal instance type table rendering", func() {
	DescribeTable(
		"Renders the SECURE BOOT column for each declaration state",
		func(ctx context.Context, declaration *bool, expected string) {
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)

			bmiType := publicv1.BareMetalInstanceType_builder{
				Id:       "type-1",
				Metadata: publicv1.Metadata_builder{Name: "gpu-large"}.Build(),
				Spec: publicv1.BareMetalInstanceTypeSpec_builder{
					Hardware: publicv1.BareMetalHardwareSpec_builder{
						UefiSecureBootSupported: declaration,
					}.Build(),
				}.Build(),
			}.Build()
			descriptor := bmiType.ProtoReflect().Descriptor()
			objectHelper := reflection.NewMockObjectHelper(ctrl)
			objectHelper.EXPECT().FullName().Return(descriptor.FullName()).AnyTimes()
			objectHelper.EXPECT().Descriptor().Return(descriptor).AnyTimes()
			objectHelper.EXPECT().String().Return(string(descriptor.FullName())).AnyTimes()
			objectHelper.EXPECT().IsTenantScoped().Return(true).AnyTimes()
			lookupHelper := reflection.NewMockObjectHelper(ctrl)
			lookupHelper.EXPECT().List(gomock.Any(), gomock.Any()).Return(reflection.ListResult{}, nil).AnyTimes()
			lookupHelper.EXPECT().IsTenantScoped().Return(false).AnyTimes()
			helper := reflection.NewMockHelper(ctrl)
			helper.EXPECT().Lookup(string(descriptor.FullName())).Return(objectHelper).AnyTimes()
			helper.EXPECT().Lookup(gomock.Any()).Return(lookupHelper).AnyTimes()

			buffer := &bytes.Buffer{}
			renderer, err := NewTableRenderer().
				SetLogger(logger).
				SetHelper(helper).
				SetWriter(buffer).
				Build()
			Expect(err).ToNot(HaveOccurred())

			err = renderer.Render(ctx, []proto.Message{bmiType})
			Expect(err).ToNot(HaveOccurred())

			lines := strings.Split(strings.TrimSpace(buffer.String()), "\n")
			Expect(lines).To(HaveLen(2))
			separator := regexp.MustCompile(`\s{2,}`)
			headers := separator.Split(strings.TrimSpace(lines[0]), -1)
			Expect(headers).To(ContainElement("SECURE BOOT"))
			values := separator.Split(strings.TrimSpace(lines[1]), -1)
			index := -1
			for i, header := range headers {
				if header == "SECURE BOOT" {
					index = i
				}
			}
			Expect(index).To(BeNumerically(">=", 0))
			Expect(values[index]).To(Equal(expected))
		},
		Entry("declared true is supported", context.Background(), proto.Bool(true), "supported"),
		Entry("declared false is not supported", context.Background(), proto.Bool(false), "not supported"),
		Entry("absent is undeclared and unsupported", context.Background(), nil, "undeclared (unsupported)"),
	)
})
