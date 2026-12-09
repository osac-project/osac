//
// Copyright (c) 2026 Red Hat Inc.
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

package bootstrapadmin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const testUsername = "site_admin"

func TestBootstrap(t *testing.T) {
	for _, test := range []struct {
		name               string
		existingUser       bool
		userConflict       bool
		bindingConflict    bool
		bindingError       bool
		mismatchedBinding  bool
		waitForTimeout     bool
		wantBindingCreates int
		wantError          string
	}{
		{name: "creates User and binding", wantBindingCreates: 1},
		{name: "uses User left by an earlier attempt", existingUser: true, wantBindingCreates: 1},
		{name: "finds records after concurrent creates", userConflict: true, bindingConflict: true, wantBindingCreates: 1},
		{name: "preserves User when binding create fails", bindingError: true, wantBindingCreates: 1, wantError: "create the bootstrap RoleBinding"},
		{name: "rejects a binding to another User", mismatchedBinding: true, wantError: "does not match"},
		{name: "requires a Keycloak ID before creating the binding", waitForTimeout: true, wantError: "wait for the system User's Keycloak ID"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			users := &testUsers{t: t, conflict: test.userConflict, ready: !test.waitForTimeout}
			if test.existingUser {
				users.user = privatev1.User_builder{
					Id:       "existing-user-id",
					Metadata: privatev1.Metadata_builder{Name: "preexisting-name", Tenant: "system"}.Build(),
					Spec:     privatev1.UserSpec_builder{Username: testUsername, Enabled: true}.Build(),
				}.Build()
			}
			bindings := &testBindings{t: t, users: users, conflict: test.bindingConflict, fail: test.bindingError}
			if test.mismatchedBinding {
				bindings.binding = privatev1.RoleBinding_builder{
					Metadata: privatev1.Metadata_builder{Name: bindingName, Tenant: "system"}.Build(),
					Spec: privatev1.RoleBindingSpec_builder{
						Role:  privatev1.RoleReference_builder{Name: "cloud-provider-admin", Tenant: "shared"}.Build(),
						Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: "another-user"}.Build()},
					}.Build(),
				}.Build()
			}
			if test.waitForTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}

			err := bootstrap(ctx, users, bindings, testUsername, time.Millisecond)
			if test.wantError == "" && err != nil {
				t.Fatal(err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("expected %q, got %v", test.wantError, err)
			}
			if test.waitForTimeout && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected deadline exceeded, got %v", err)
			}
			if users.user == nil || test.existingUser != (users.creates == 0) {
				t.Fatalf("unexpected User create count %d", users.creates)
			}
			if bindings.creates != test.wantBindingCreates {
				t.Fatalf("expected %d binding creates, got %d", test.wantBindingCreates, bindings.creates)
			}
			if test.wantError == "" || test.bindingError {
				userID := users.user.GetId()
				bindings.fail = false
				if err := bootstrap(ctx, users, bindings, testUsername, time.Millisecond); err != nil {
					t.Fatalf("retry bootstrap: %v", err)
				}
				wantBindingCreates := test.wantBindingCreates
				if test.bindingError {
					wantBindingCreates++
				}
				if users.user.GetId() != userID || bindings.creates != wantBindingCreates {
					t.Fatal("retry did not preserve existing objects")
				}
			}
		})
	}
}

type testUsers struct {
	privatev1.UsersClient
	t        *testing.T
	user     *privatev1.User
	creates  int
	conflict bool
	ready    bool
}

func (u *testUsers) List(_ context.Context, req *privatev1.UsersListRequest, _ ...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	if filter := req.GetFilter(); !strings.Contains(filter, `this.metadata.tenant == "system"`) ||
		!strings.Contains(filter, `this.spec.username == "site_admin"`) ||
		!strings.Contains(filter, "this.metadata.deletion_timestamp == null") {
		u.t.Fatalf("unexpected User filter %q", filter)
	}
	if u.user == nil {
		return &privatev1.UsersListResponse{}, nil
	}
	return privatev1.UsersListResponse_builder{Items: []*privatev1.User{u.user}}.Build(), nil
}

func (u *testUsers) Create(_ context.Context, req *privatev1.UsersCreateRequest, _ ...grpc.CallOption) (*privatev1.UsersCreateResponse, error) {
	u.creates++
	u.user = req.GetObject()
	if u.user.GetMetadata().GetTenant() != "system" || u.user.GetMetadata().GetName() != "site-admin" ||
		u.user.GetSpec().GetUsername() != testUsername || !u.user.GetSpec().GetEnabled() ||
		u.user.GetSpec().HasCredentials() {
		u.t.Fatal("unexpected bootstrap User")
	}
	u.user.SetId("new-user-id")
	if u.conflict {
		return nil, status.Error(codes.AlreadyExists, "concurrent User creation")
	}
	return privatev1.UsersCreateResponse_builder{Object: u.user}.Build(), nil
}

func (u *testUsers) Get(_ context.Context, req *privatev1.UsersGetRequest, _ ...grpc.CallOption) (*privatev1.UsersGetResponse, error) {
	if u.user.GetId() != req.GetId() {
		u.t.Fatal("polled the wrong User")
	}
	if u.ready {
		u.user.SetStatus(privatev1.UserStatus_builder{KeycloakUserId: "keycloak-id"}.Build())
	}
	return privatev1.UsersGetResponse_builder{Object: u.user}.Build(), nil
}

type testBindings struct {
	privatev1.RoleBindingsClient
	t        *testing.T
	users    *testUsers
	binding  *privatev1.RoleBinding
	creates  int
	conflict bool
	fail     bool
}

func (b *testBindings) List(_ context.Context, req *privatev1.RoleBindingsListRequest, _ ...grpc.CallOption) (*privatev1.RoleBindingsListResponse, error) {
	if req.GetFilter() != `this.metadata.name == "bootstrap-cloud-provider-admin"` {
		b.t.Fatalf("unexpected RoleBinding filter %q", req.GetFilter())
	}
	if b.binding == nil {
		return &privatev1.RoleBindingsListResponse{}, nil
	}
	return privatev1.RoleBindingsListResponse_builder{Items: []*privatev1.RoleBinding{b.binding}}.Build(), nil
}

func (b *testBindings) Create(_ context.Context, req *privatev1.RoleBindingsCreateRequest, _ ...grpc.CallOption) (*privatev1.RoleBindingsCreateResponse, error) {
	b.creates++
	binding := req.GetObject()
	role := binding.GetSpec().GetRole()
	users := binding.GetSpec().GetUsers()
	if binding.GetMetadata().GetTenant() != "system" || binding.GetMetadata().GetName() != bindingName ||
		role.GetName() != "cloud-provider-admin" || role.GetTenant() != "shared" ||
		len(users) != 1 || users[0].GetId() != b.users.user.GetId() || b.users.user.GetStatus().GetKeycloakUserId() == "" {
		b.t.Fatal("unexpected bootstrap RoleBinding")
	}
	if b.fail {
		return nil, status.Error(codes.Unavailable, "temporary binding create failure")
	}
	b.binding = binding
	if b.conflict {
		return nil, status.Error(codes.AlreadyExists, "concurrent binding creation")
	}
	return privatev1.RoleBindingsCreateResponse_builder{Object: binding}.Build(), nil
}
