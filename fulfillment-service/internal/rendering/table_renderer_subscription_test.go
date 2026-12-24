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

	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Subscription table rendering", func() {
	render := func(ctx context.Context, objects []*publicv1.Subscription) string {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		descriptor := (&publicv1.Subscription{}).ProtoReflect().Descriptor()
		objectHelper := reflection.NewMockObjectHelper(ctrl)
		objectHelper.EXPECT().FullName().Return(descriptor.FullName()).AnyTimes()
		objectHelper.EXPECT().Descriptor().Return(descriptor).AnyTimes()
		objectHelper.EXPECT().String().Return(string(descriptor.FullName())).AnyTimes()
		objectHelper.EXPECT().IsTenantScoped().Return(true).AnyTimes()
		helper := reflection.NewMockHelper(ctrl)
		helper.EXPECT().Lookup(string(descriptor.FullName())).Return(objectHelper).AnyTimes()

		buffer := &bytes.Buffer{}
		renderer, err := NewTableRenderer().
			SetLogger(logger).
			SetHelper(helper).
			SetWriter(buffer).
			Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(renderer.Render(ctx, objects)).To(Succeed())
		return strings.Join(strings.Fields(buffer.String()), " ")
	}

	It("Shows the tenant, priority, phase and referenced models", func(ctx context.Context) {
		output := render(ctx, []*publicv1.Subscription{{
			Id: "tenant-a-access",
			Spec: &publicv1.SubscriptionSpec{
				Organization: &publicv1.SubscriptionOrganization{Id: "tenant-a"},
				Priority:     7,
				ModelRefs: []*publicv1.SubscriptionModelRef{
					{Name: "granite-3b"},
					{Name: "llama-8b"},
				},
			},
			Status: &publicv1.SubscriptionStatus{Phase: "Active"},
		}})
		Expect(output).To(Equal(
			"ID DELETING TENANT PRIORITY STATUS MODELS tenant-a-access - tenant-a 7 Active granite-3b,llama-8b",
		))
	})

	It("Shows '-' for a Subscription without tenant, phase or models", func(ctx context.Context) {
		output := render(ctx, []*publicv1.Subscription{{
			Id:   "empty",
			Spec: &publicv1.SubscriptionSpec{},
		}})
		Expect(output).To(Equal("ID DELETING TENANT PRIORITY STATUS MODELS empty - - 0 - -"))
	})
})
