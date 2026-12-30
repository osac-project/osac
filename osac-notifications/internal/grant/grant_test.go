/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package grant_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"

	"github.com/google/cel-go/cel"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Grant map", func() {
	DescribeTable("DefaultMap grants",
		func(source, kind string) {
			Expect(grant.DefaultMap.Allows(source, kind)).To(BeTrue())
			Expect(grant.DefaultMap.Check(source, kind)).To(Succeed())
		},
		Entry("fulfillment may publish event", "osac-fulfillment", cevent.KindEvent),
		Entry("fulfillment may publish quota", "osac-fulfillment", cevent.KindQuota),
		Entry("fulfillment may publish announcement", "osac-fulfillment", cevent.KindAnnouncement),
		Entry("billing may publish billing", "osac-billing", cevent.KindBilling),
	)

	DescribeTable("DefaultMap refuses",
		func(source, kind string) {
			Expect(grant.DefaultMap.Allows(source, kind)).To(BeFalse())
			Expect(grant.DefaultMap.Check(source, kind)).To(MatchError(
				ContainSubstring("is not allowed to publish kind")))
		},
		Entry("fulfillment may not publish billing", "osac-fulfillment", cevent.KindBilling),
		Entry("billing may not publish quota", "osac-billing", cevent.KindQuota),
		Entry("billing may not publish announcement", "osac-billing", cevent.KindAnnouncement),
		Entry("metering has no grant", "osac-metering", cevent.KindEvent),
		Entry("unknown sources have no grant", "osac-nobody", cevent.KindEvent),
	)
})

// fakeUsersClient lists a fixed user set, recording the filters it served.
// It serves the CEL filter the way the real Users server does: the filter is
// compiled and evaluated against every user — the visibility predicate the
// real server ANDs in is unrestricted for the pipeline's listing identity,
// so the filter alone decides — and a disabled user or a user of a foreign
// tenant never leaves the listing. pageSize caps how many items one List
// call returns, to exercise paging.
type fakeUsersClient struct {
	users    []*privatev1.User
	filters  []string
	pageSize int
}

func (f *fakeUsersClient) List(_ context.Context, request *privatev1.UsersListRequest,
	_ ...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	f.filters = append(f.filters, request.GetFilter())
	program, err := compileUserFilter(request.GetFilter())
	if err != nil {
		return nil, err
	}
	matched := make([]*privatev1.User, 0, len(f.users))
	for _, user := range f.users {
		out, _, err := program.Eval(map[string]any{"this": user})
		if err != nil {
			return nil, fmt.Errorf("evaluate filter %q against user %s: %w",
				request.GetFilter(), user.GetId(), err)
		}
		passes, ok := out.Value().(bool)
		if !ok {
			return nil, fmt.Errorf("filter %q did not evaluate to bool", request.GetFilter())
		}
		if passes {
			matched = append(matched, user)
		}
	}

	items := matched
	if request.GetOffset() > 0 {
		items = items[min(int(request.GetOffset()), len(items)):]
	}
	limit := int(request.GetLimit())
	if f.pageSize > 0 && (limit <= 0 || f.pageSize < limit) {
		limit = f.pageSize
	}
	if limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	response := &privatev1.UsersListResponse{}
	response.SetSize(int32(len(items)))
	response.SetTotal(int32(len(matched)))
	response.SetItems(items)
	return response, nil
}

// userFilterEnv compiles the filters the resolver sends against the User
// type, the way the FilterTranslator of the real Users server does.
var (
	userEnvOnce sync.Once
	userEnv     *cel.Env
	userEnvErr  error
)

func getUserEnv() (*cel.Env, error) {
	userEnvOnce.Do(func() {
		var model *privatev1.User
		userEnv, userEnvErr = cel.NewEnv(
			cel.Types(model),
			cel.Variable("this", cel.ObjectType(string(model.ProtoReflect().Descriptor().FullName()))),
		)
	})
	return userEnv, userEnvErr
}

// compileUserFilter compiles one listing filter, failing loudly on anything
// the resolver must not send.
func compileUserFilter(filter string) (cel.Program, error) {
	env, err := getUserEnv()
	if err != nil {
		return nil, fmt.Errorf("user filter environment: %w", err)
	}
	ast, issues := env.Compile(filter)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("invalid filter %q: %w", filter, issues.Err())
	}
	if ast.OutputType() != cel.BoolType {
		return nil, fmt.Errorf("filter %q must evaluate to bool", filter)
	}
	return env.Program(ast)
}

func userOf(id, username, tenant string) *privatev1.User {
	user := privatev1.User_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:   id,
			Tenant: tenant,
		}.Build(),
		Spec: privatev1.UserSpec_builder{
			Username: username,
			Enabled:  true,
		}.Build(),
	}.Build()
	return user
}

// disabledUserOf builds a user whose account is disabled.
func disabledUserOf(id, username, tenant string) *privatev1.User {
	user := userOf(id, username, tenant)
	user.GetSpec().SetEnabled(false)
	return user
}

var _ = Describe("Announcement recipient resolver", func() {
	DescribeTable("expands the scope into recipients",
		func(scope privatev1.NotificationScope, tenant string, users []*privatev1.User,
			filterSubstring string, expected []grant.Recipient) {
			client := &fakeUsersClient{users: users}
			resolver := grant.NewAnnouncementResolver(client)
			recipients, err := resolver.Recipients(context.Background(), scope, tenant)
			Expect(err).ToNot(HaveOccurred())
			Expect(recipients).To(Equal(expected))
			Expect(client.filters).To(HaveLen(1))
			Expect(client.filters[0]).To(ContainSubstring(filterSubstring))
		},
		Entry("tenant scope lists only the tenant's users",
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme",
			[]*privatev1.User{
				userOf("u-1", "alice", "acme"),
				userOf("u-2", "bob", "acme"),
				userOf("u-3", "carol", "other"),
			},
			fmt.Sprintf("this.metadata.tenant == %s", strconv.Quote("acme")),
			[]grant.Recipient{
				{Username: "alice", Tenant: "acme"},
				{Username: "bob", Tenant: "acme"},
			}),
		Entry("tenant scope gives a disabled user no copy",
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme",
			[]*privatev1.User{
				userOf("u-1", "alice", "acme"),
				disabledUserOf("u-2", "bob", "acme"),
			},
			"this.spec.enabled == true",
			[]grant.Recipient{
				{Username: "alice", Tenant: "acme"},
			}),
		Entry("platform scope lists every tenant's users except shared and system",
			privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "shared",
			[]*privatev1.User{
				userOf("u-1", "alice", "acme"),
				userOf("u-2", "bob", "other"),
				userOf("u-3", "sysuser", "system"),
				userOf("u-4", "shareduser", "shared"),
			},
			"!has(this.metadata.deletion_timestamp)",
			[]grant.Recipient{
				{Username: "alice", Tenant: "acme"},
				{Username: "bob", Tenant: "other"},
			}),
		Entry("one copy per username keeps the first tenant in sort order",
			privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "shared",
			[]*privatev1.User{
				userOf("u-1", "alice", "zeta"),
				userOf("u-2", "alice", "acme"),
			},
			"!has(this.metadata.deletion_timestamp)",
			[]grant.Recipient{{Username: "alice", Tenant: "acme"}}),
		Entry("users without a username get no copy",
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme",
			[]*privatev1.User{
				userOf("u-1", "", "acme"),
				userOf("u-2", "bob", "acme"),
			},
			fmt.Sprintf("this.metadata.tenant == %s", strconv.Quote("acme")),
			[]grant.Recipient{{Username: "bob", Tenant: "acme"}}),
	)

	It("fails loudly when no users client is configured", func() {
		resolver := grant.NewAnnouncementResolver(nil)
		_, err := resolver.Recipients(context.Background(),
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme")
		Expect(err).To(MatchError(ContainSubstring("announcement recipient resolver is not configured")))
	})

	It("fails loudly when the users list fails", func() {
		resolver := grant.NewAnnouncementResolver(&failingUsersClient{})
		_, err := resolver.Recipients(context.Background(),
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme")
		Expect(err).To(MatchError(ContainSubstring("list users")))
	})

	It("pages through every user of the scope", func() {
		client := &fakeUsersClient{pageSize: 2}
		var users []*privatev1.User
		for i := range 5 {
			users = append(users, userOf(fmt.Sprintf("u-%d", i), fmt.Sprintf("user-%d", i), "acme"))
		}
		client.users = users
		resolver := grant.NewAnnouncementResolver(client)

		recipients, err := resolver.Recipients(context.Background(),
			privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "acme")
		Expect(err).ToNot(HaveOccurred())
		Expect(recipients).To(HaveLen(5))
		Expect(recipients[0].Username).To(Equal("user-0"))
		Expect(recipients[4].Username).To(Equal("user-4"))
	})
})

// failingUsersClient fails every List call.
type failingUsersClient struct{}

func (f *failingUsersClient) List(context.Context, *privatev1.UsersListRequest,
	...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	return nil, fmt.Errorf("users unavailable")
}
