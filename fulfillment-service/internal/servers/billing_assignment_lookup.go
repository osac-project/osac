/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// activeBillingAssignmentFilter is the one definition of a tenant's active billing assignment: an interval with no
// end timestamp. The assignments server and the spend-status read share it so they cannot drift on what "active"
// means.
func activeBillingAssignmentFilter(tenant string) string {
	return fmt.Sprintf("this.metadata.tenant == %q && !has(this.status.effective_to_timestamp)", tenant)
}

// listActiveBillingAssignments reads the tenant's zero or one active billing assignment. The page's count and its
// items come from separate statements, so the returned consistent flag reports whether they agree; a replacement
// that commits between the two statements makes them disagree. Callers keep their own error contracts and decide
// how to fail on inconsistency.
func listActiveBillingAssignments(ctx context.Context, bindings *dao.GenericDAO[*privatev1.TenantBillingAssignment],
	tenant string) (items []*privatev1.TenantBillingAssignment, consistent bool, err error) {
	page, err := bindings.List().SetLimit(1).SetFilter(activeBillingAssignmentFilter(tenant)).Do(ctx)
	if err != nil {
		return nil, false, err
	}
	items = page.GetItems()
	return items, int(page.GetTotal()) == len(items), nil
}
