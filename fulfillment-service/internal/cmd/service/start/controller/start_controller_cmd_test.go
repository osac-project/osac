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
	"log/slog"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestController(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Controller command")
}

var _ = Describe("System Project controller credentials", func() {
	It("does not expose a provisioning activation flag", func() {
		Expect(Cmd().Flags().Lookup("system-project-provisioning-enabled")).To(BeNil())
	})

	It("does not expose a dedicated system Project credential flag", func() {
		Expect(Cmd().Flags().Lookup("system-project-provisioner-secret-file")).To(BeNil())
	})
})

var _ = Describe("Cloud provider admin domain initialization", func() {
	It("initializes domains when the built-in tenant has none", func() {
		var update *privatev1.TenantsUpdateRequest
		client := systemTenantClient{
			tenant: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Version: 7}.Build(),
			}.Build(),
			update: func(request *privatev1.TenantsUpdateRequest) {
				update = proto.Clone(request).(*privatev1.TenantsUpdateRequest)
			},
		}

		err := initializeSystemTenantDomains(context.Background(), slog.Default(), &client, []string{"example.com"})

		Expect(err).NotTo(HaveOccurred())
		Expect(update.GetObject().GetSpec().GetDomains()).To(Equal([]string{"example.com"}))
		Expect(update.GetObject().GetMetadata().GetVersion()).To(Equal(int32(7)))
		Expect(update.GetUpdateMask()).To(Equal(&fieldmaskpb.FieldMask{Paths: []string{"spec.domains"}}))
		Expect(update.GetLock()).To(BeTrue())
	})

	It("preserves existing domains and adds configured domains", func() {
		var update *privatev1.TenantsUpdateRequest
		client := systemTenantClient{
			tenant: privatev1.Tenant_builder{
				Spec: privatev1.TenantSpec_builder{Domains: []string{"existing.example.com"}}.Build(),
			}.Build(),
			update: func(request *privatev1.TenantsUpdateRequest) {
				update = proto.Clone(request).(*privatev1.TenantsUpdateRequest)
			},
		}

		err := initializeSystemTenantDomains(context.Background(), slog.Default(), &client, []string{"new.example.com"})

		Expect(err).NotTo(HaveOccurred())
		Expect(update.GetObject().GetSpec().GetDomains()).To(Equal([]string{"existing.example.com", "new.example.com"}))
	})

	It("does not update when all configured domains already exist", func() {
		updated := false
		client := systemTenantClient{
			tenant: privatev1.Tenant_builder{
				Spec: privatev1.TenantSpec_builder{Domains: []string{"existing.example.com"}}.Build(),
			}.Build(),
			update: func(*privatev1.TenantsUpdateRequest) { updated = true },
		}

		err := initializeSystemTenantDomains(context.Background(), slog.Default(), &client, []string{"existing.example.com"})

		Expect(err).NotTo(HaveOccurred())
		Expect(updated).To(BeFalse())
	})

	It("does nothing when no domains are configured", func() {
		client := systemTenantClient{get: func() { GinkgoT().Fatal("unexpected tenant lookup") }}

		err := initializeSystemTenantDomains(context.Background(), slog.Default(), &client, nil)

		Expect(err).NotTo(HaveOccurred())
	})
})

type systemTenantClient struct {
	privatev1.TenantsClient
	tenant *privatev1.Tenant
	get    func()
	update func(*privatev1.TenantsUpdateRequest)
}

func (c *systemTenantClient) Get(context.Context, *privatev1.TenantsGetRequest, ...grpc.CallOption) (*privatev1.TenantsGetResponse, error) {
	if c.get != nil {
		c.get()
	}
	return privatev1.TenantsGetResponse_builder{Object: c.tenant}.Build(), nil
}

func (c *systemTenantClient) Update(_ context.Context, request *privatev1.TenantsUpdateRequest, _ ...grpc.CallOption) (*privatev1.TenantsUpdateResponse, error) {
	if c.update != nil {
		c.update(request)
	}
	return privatev1.TenantsUpdateResponse_builder{Object: request.GetObject()}.Build(), nil
}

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
