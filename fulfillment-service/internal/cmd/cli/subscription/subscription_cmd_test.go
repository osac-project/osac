/*
Copyright (c) 2026 Red Hat Inc.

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

package subscription

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/subscriptions"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"github.com/spf13/cobra"
)

var _ = Describe("Subscription CLI", func() {
	It("registers all subscription operations", func() {
		commands := []struct {
			command *cobra.Command
			want    string
		}{
			{ListCmd(), "subscriptions"},
			{GetCmd(), "subscription"},
			{CreateCmd(), "subscription"},
			{EditCmd(), "subscription"},
			{DeleteCmd(), "subscription"},
		}
		for _, tt := range commands {
			Expect(tt.command.Name()).To(Equal(tt.want))
		}
	})

	It("renders subscriptions in the list output", func() {
		item := &publicv1.Subscription{
			Id: "tenant-a-access",
			Spec: &publicv1.SubscriptionSpec{
				Organization: &publicv1.SubscriptionOrganization{Id: "tenant-a"},
				Priority:     7,
				ModelRefs:    []*publicv1.SubscriptionModelRef{{Name: "granite-3b"}, {Name: "llama-8b"}},
			},
			Status: &publicv1.SubscriptionStatus{Phase: subscriptions.PhaseActive},
		}
		var output strings.Builder
		Expect(renderList(&output, []*publicv1.Subscription{item})).To(Succeed())
		normalized := strings.Join(strings.Fields(output.String()), " ")
		for _, want := range []string{"ID TENANT PRIORITY STATUS MODELS", "tenant-a-access tenant-a 7 Active granite-3b,llama-8b"} {
			Expect(normalized).To(ContainSubstring(want))
		}
	})

	It("reads back the response that get prints", func() {
		response := publicv1.SubscriptionsGetResponse_builder{
			Object: &publicv1.Subscription{
				Id:       "tenant-a-access",
				Metadata: &publicv1.Metadata{Name: "tenant-a-access", Version: 3},
				Spec:     &publicv1.SubscriptionSpec{Priority: 7},
			},
			AuthPolicies: []*publicv1.AuthPolicy{{Id: "tenant-a-access-policy"}},
		}.Build()
		var output strings.Builder
		Expect(writeJSON(&output, response)).To(Succeed())
		filename := filepath.Join(GinkgoT().TempDir(), "subscription.json")
		Expect(os.WriteFile(filename, []byte(output.String()), 0o600)).To(Succeed())

		object := &publicv1.Subscription{}
		Expect(readSubscription(filename, object)).To(Succeed())
		Expect(object.GetId()).To(Equal("tenant-a-access"))
		Expect(object.GetMetadata().GetVersion()).To(BeEquivalentTo(3))
		Expect(object.GetSpec().GetPriority()).To(BeEquivalentTo(7))
	})

	It("reads a bare subscription object", func() {
		filename := filepath.Join(GinkgoT().TempDir(), "subscription.json")
		Expect(os.WriteFile(filename, []byte(`{"id": "tenant-a-access", "spec": {"priority": 7}}`), 0o600)).To(Succeed())

		object := &publicv1.Subscription{}
		Expect(readSubscription(filename, object)).To(Succeed())
		Expect(object.GetId()).To(Equal("tenant-a-access"))
		Expect(object.GetSpec().GetPriority()).To(BeEquivalentTo(7))
	})

	DescribeTable("scopes the list filter to the selected tenant",
		func(tenant, filter, want string) {
			Expect(tenantFilter(tenant, filter)).To(Equal(want))
		},
		Entry("without a tenant", "", "this.spec.priority > 1", "this.spec.priority > 1"),
		Entry("with only a tenant", "tenant-a", "", `this.spec.organization.id == "tenant-a"`),
		Entry("with a tenant and a filter", "tenant-a", "this.spec.priority > 1",
			`this.spec.organization.id == "tenant-a" && (this.spec.priority > 1)`),
	)
})
