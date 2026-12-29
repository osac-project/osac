//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
)

func TestController(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Controller command")
}

var _ = Describe("Test registration hold configuration", func() {
	It("does not construct a Kubernetes client without explicit opt-in", func() {
		hold, err := loadTestRegistrationHold(context.Background(), "", func() (clnt.Client, error) {
			Fail("unexpected Kubernetes client construction")
			return nil, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(hold).To(BeNil())
	})

	DescribeTable("rejects ambiguous or incomplete fixture references", func(reference string) {
		_, err := loadTestRegistrationHold(context.Background(), reference, func() (clnt.Client, error) {
			Fail("invalid reference must be rejected before client construction")
			return nil, nil
		})
		Expect(err).To(HaveOccurred())
	},
		Entry("no namespace", "lease@uid"),
		Entry("no UID", "namespace/lease"),
		Entry("empty UID", "namespace/lease@"),
		Entry("empty namespace", "/lease@uid"),
		Entry("empty name", "namespace/@uid"),
		Entry("extra segment", "namespace/lease/other@uid"),
		Entry("extra UID", "namespace/lease@uid@other"),
		Entry("invalid namespace", "NameSpace/lease@uid"),
	)

	It("loads the exact namespaced ConfigMap and pinned UID", func() {
		data := `{"version":1,"runID":"command-test","tenant":"tenant-a","project":"","vmName":"run-owned","armedAt":"2026-12-01T00:00:00Z","expiresAt":"2026-12-01T00:05:00Z","vmID":"","released":false}`
		name, err := computeinstance.TestRegistrationHoldName(data)
		Expect(err).NotTo(HaveOccurred())
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "fixture", Name: name, UID: "pinned-uid"},
			Data:       map[string]string{"lease.json": data},
		}).Build()
		hold, err := loadTestRegistrationHold(context.Background(), "fixture/"+name+"@pinned-uid", func() (clnt.Client, error) {
			return client, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(hold).NotTo(BeNil())
		hold, err = loadTestRegistrationHold(context.Background(), "other/"+name+"@pinned-uid", func() (clnt.Client, error) {
			return client, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(hold).NotTo(BeNil())
		hold, err = loadTestRegistrationHold(context.Background(), "fixture/"+name+"@replacement", func() (clnt.Client, error) {
			return client, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(hold).NotTo(BeNil())
	})

	It("does not expose client construction details", func() {
		_, err := loadTestRegistrationHold(context.Background(), "fixture/lease@uid", func() (clnt.Client, error) {
			return nil, errors.New("sensitive-control-detail")
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("sensitive-control-detail"))
	})

	It("preserves the fixture reference through CLI parsing", func() {
		command := Cmd()
		command.RunE = func(cmd *cobra.Command, _ []string) error {
			value, err := cmd.Flags().GetString("test-volume-registration-hold")
			Expect(err).NotTo(HaveOccurred())
			Expect(value).To(Equal("fixture/lease@uid"))
			return nil
		}
		command.SetArgs([]string{"--test-volume-registration-hold=fixture/lease@uid"})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		Expect(command.ExecuteContext(ctx)).To(Succeed())
	})
})

var _ = Describe("System Project controller credentials", func() {
	It("does not expose a provisioning activation flag", func() {
		Expect(Cmd().Flags().Lookup("system-project-provisioning-enabled")).To(BeNil())
	})

	It("does not expose a dedicated system Project credential flag", func() {
		Expect(Cmd().Flags().Lookup("system-project-provisioner-secret-file")).To(BeNil())
	})
})

var _ = Describe("Controller event filters", func() {
	It("compiles and evaluates the FabricDomain event filter", func() {
		env, err := cel.NewEnv(
			cel.Types(&privatev1.Event{}),
			cel.Variable("event", cel.ObjectType("osac.private.v1.Event")),
			cel.Constant("EVENT_TYPE_OBJECT_UPDATED", cel.IntType, types.Int(privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED)),
		)
		Expect(err).To(Succeed())
		ast, issues := env.Compile(fabricDomainEventFilter)
		if issues != nil {
			Expect(issues.Err()).To(Succeed())
		}
		program, err := env.Program(ast)
		Expect(err).To(Succeed())

		cases := []struct {
			name  string
			event *privatev1.Event
			want  bool
		}{
			{
				name: "unrelated virtual network update",
				event: privatev1.Event_builder{
					Type:           privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
					VirtualNetwork: privatev1.VirtualNetwork_builder{}.Build(),
				}.Build(),
			},
			{
				name: "virtual network hub assignment",
				want: true,
				event: privatev1.Event_builder{
					Type: privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
					VirtualNetwork: privatev1.VirtualNetwork_builder{
						Status: privatev1.VirtualNetworkStatus_builder{Hub: "hub-a"}.Build(),
					}.Build(),
				}.Build(),
			},
			{
				name: "virtual network deletion request",
				want: true,
				event: privatev1.Event_builder{
					Type: privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
					VirtualNetwork: privatev1.VirtualNetwork_builder{
						Metadata: privatev1.Metadata_builder{DeletionTimestamp: timestamppb.Now()}.Build(),
					}.Build(),
				}.Build(),
			},
			{
				name:  "unrelated hub creation",
				event: privatev1.Event_builder{Hub: privatev1.Hub_builder{}.Build()}.Build(),
			},
			{
				name:  "fabric domain event",
				want:  true,
				event: privatev1.Event_builder{FabricDomain: privatev1.FabricDomain_builder{}.Build()}.Build(),
			},
		}
		for _, tc := range cases {
			By(tc.name)
			value, _, evalErr := program.Eval(map[string]any{"event": tc.event})
			Expect(evalErr).To(Succeed())
			got, ok := value.(types.Bool)
			Expect(ok).To(BeTrue())
			Expect(bool(got)).To(Equal(tc.want))
		}
	})

	It("matches service-account events and ignores other resource events", func() {
		env, err := cel.NewEnv(
			cel.Types(&privatev1.Event{}),
			cel.Variable("event", cel.ObjectType("osac.private.v1.Event")),
		)
		Expect(err).To(Succeed())
		ast, issues := env.Compile(serviceAccountEventFilter)
		if issues != nil {
			Expect(issues.Err()).To(Succeed())
		}
		program, err := env.Program(ast)
		Expect(err).To(Succeed())
		for _, event := range []*privatev1.Event{
			privatev1.Event_builder{ServiceAccount: privatev1.ServiceAccount_builder{}.Build()}.Build(),
			privatev1.Event_builder{Role: privatev1.Role_builder{}.Build()}.Build(),
		} {
			value, _, evalErr := program.Eval(map[string]any{"event": event})
			Expect(evalErr).To(Succeed())
			Expect(value).To(Equal(types.Bool(event.HasServiceAccount())))
		}
	})

	It("matches user events for project membership reconciliation", func() {
		env, err := cel.NewEnv(
			cel.Types(&privatev1.Event{}),
			cel.Variable("event", cel.ObjectType("osac.private.v1.Event")),
		)
		Expect(err).To(Succeed())
		ast, issues := env.Compile("has(event.project_membership) || has(event.user)")
		if issues != nil {
			Expect(issues.Err()).To(Succeed())
		}
		program, err := env.Program(ast)
		Expect(err).To(Succeed())

		for _, tc := range []struct {
			name  string
			event *privatev1.Event
			want  bool
		}{
			{
				name:  "project membership event",
				event: privatev1.Event_builder{ProjectMembership: privatev1.ProjectMembership_builder{}.Build()}.Build(),
				want:  true,
			},
			{
				name:  "user event",
				event: privatev1.Event_builder{User: privatev1.User_builder{}.Build()}.Build(),
				want:  true,
			},
			{
				name:  "unrelated project event",
				event: privatev1.Event_builder{Project: privatev1.Project_builder{}.Build()}.Build(),
			},
		} {
			By(tc.name)
			value, _, evalErr := program.Eval(map[string]any{"event": tc.event})
			Expect(evalErr).To(Succeed())
			got, ok := value.(types.Bool)
			Expect(ok).To(BeTrue())
			Expect(bool(got)).To(Equal(tc.want))
		}
	})
})
