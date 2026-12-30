/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package grant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"google.golang.org/grpc"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// announcementListLimit bounds each Users List page the resolver fetches.
const announcementListLimit = 200

// announcementListTimeout bounds each Users List call.
const announcementListTimeout = 30 * time.Second

// The built-in tenants that hold no announcement recipients: a copy stored
// there can be listed but never dismissed or updated by its recipient.
// osac-notifications is its own module, so the tenancy constants of the
// fulfillment auth package cannot be imported here.
const (
	sharedTenant = "shared"
	systemTenant = "system"
)

// DefaultMap is the producer source → allowed CloudEvent kind grant map. The
// v1 producers are fulfillment (event, quota, announcement) and billing
// (billing). Fulfillment's announcement grant rides the master announcements
// its API creates: the recipient resolver expands their scope.
var DefaultMap = Map{
	"osac-fulfillment": {cevent.KindEvent: {}, cevent.KindQuota: {}, cevent.KindAnnouncement: {}},
	"osac-billing":     {cevent.KindBilling: {}},
}

// Map authorizes producer sources to publish specific notification kinds.
type Map map[string]map[string]struct{}

// Allows reports whether source may publish kind.
func (m Map) Allows(source, kind string) bool {
	kinds, ok := m[source]
	if !ok {
		return false
	}
	_, ok = kinds[kind]
	return ok
}

// Check returns an error when the source/kind pair is not granted.
func (m Map) Check(source, kind string) error {
	if m.Allows(source, kind) {
		return nil
	}
	return fmt.Errorf("source %q is not allowed to publish kind %q", source, kind)
}

// UsersListClient lists users through the private API.
type UsersListClient interface {
	List(ctx context.Context, request *privatev1.UsersListRequest,
		opts ...grpc.CallOption) (*privatev1.UsersListResponse, error)
}

// Recipient is one resolved announcement audience member: the login username
// the inbox matches, and the tenant whose visibility owns the copy.
type Recipient struct {
	Username string
	Tenant   string
}

// AnnouncementResolver expands an announcement scope into its recipients:
// tenant scope reaches every user of the tenant, platform scope reaches every
// user of every tenant. A disabled account gets no copy: it can never read
// one, and the quota path gives a disabled tenant-admin nothing either. The
// copy of a username that exists in several tenants lands in one
// deterministic tenant, so the inbox cannot offer the same login several
// copies it cannot tell apart; users of the shared or system tenants get no
// copy, because a copy stored there can be listed but never dismissed or
// updated by its recipient.
type AnnouncementResolver struct {
	users UsersListClient
}

// NewAnnouncementResolver builds a resolver backed by the private Users API.
func NewAnnouncementResolver(users UsersListClient) *AnnouncementResolver {
	return &AnnouncementResolver{users: users}
}

// Recipients returns the enabled users the announcement of the given scope
// reaches. The tenant argument is the CloudEvent's tenant: the tenant of a
// tenant announcement, or the shared tenant a platform announcement rides.
// The scope and the enabled rule are enforced on the users the listing
// returns on top of the CEL filter of the listing, so a listing that ignores
// the filter cannot leak a copy into a tenant the scope does not reach, nor
// hand a disabled account a copy it can never read.
func (r *AnnouncementResolver) Recipients(ctx context.Context,
	scope privatev1.NotificationScope, tenant string) ([]Recipient, error) {
	if r == nil || r.users == nil {
		return nil, fmt.Errorf("announcement recipient resolver is not configured")
	}
	filter := "!has(this.metadata.deletion_timestamp) && this.spec.enabled == true"
	if scope == privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT {
		filter += fmt.Sprintf(" && this.metadata.tenant == %s", strconv.Quote(tenant))
	}
	users, err := r.listUsers(ctx, filter)
	if err != nil {
		return nil, err
	}

	byUsername := map[string]Recipient{}
	for _, user := range users {
		if !user.GetSpec().GetEnabled() {
			continue
		}
		username := user.GetSpec().GetUsername()
		if username == "" {
			continue
		}
		userTenant := user.GetMetadata().GetTenant()
		if scope == privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT && userTenant != tenant {
			continue
		}
		if scope == privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM &&
			(userTenant == sharedTenant || userTenant == systemTenant) {
			continue
		}
		// One copy per username: a login in several tenants keeps the first
		// tenant in sort order, so retries resolve the same recipient.
		current, ok := byUsername[username]
		if ok && cmp.Compare(current.Tenant, userTenant) <= 0 {
			continue
		}
		byUsername[username] = Recipient{Username: username, Tenant: userTenant}
	}
	recipients := make([]Recipient, 0, len(byUsername))
	for _, recipient := range byUsername {
		recipients = append(recipients, recipient)
	}
	slices.SortFunc(recipients, func(a, b Recipient) int {
		if order := cmp.Compare(a.Username, b.Username); order != 0 {
			return order
		}
		return cmp.Compare(a.Tenant, b.Tenant)
	})
	return recipients, nil
}

// listUsers pages through every user matching the CEL filter.
func (r *AnnouncementResolver) listUsers(ctx context.Context, filter string) ([]*privatev1.User, error) {
	var users []*privatev1.User
	offset := int32(0)
	for {
		request := &privatev1.UsersListRequest{}
		request.SetOffset(offset)
		request.SetLimit(announcementListLimit)
		request.SetFilter(filter)
		listCtx, cancel := context.WithTimeout(ctx, announcementListTimeout)
		response, err := r.users.List(listCtx, request)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("list users: %w", err)
		}
		users = append(users, response.GetItems()...)
		offset += response.GetSize()
		if offset >= response.GetTotal() || response.GetSize() == 0 {
			return users, nil
		}
	}
}
