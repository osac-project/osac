package subscription

import (
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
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
			Status: &publicv1.SubscriptionStatus{State: publicv1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE},
		}
		var output strings.Builder
		Expect(renderList(&output, []*publicv1.Subscription{item})).To(Succeed())
		normalized := strings.Join(strings.Fields(output.String()), " ")
		for _, want := range []string{"ID TENANT PRIORITY STATUS MODELS", "tenant-a-access tenant-a 7 Active granite-3b,llama-8b"} {
			Expect(normalized).To(ContainSubstring(want))
		}
	})
})
