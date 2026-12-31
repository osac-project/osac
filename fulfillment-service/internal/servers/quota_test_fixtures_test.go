/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is
distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
implied. See the License for the specific language governing permissions and limitations under the
License.
*/

package servers

import (
	"encoding/json"
	"fmt"

	. "github.com/onsi/gomega"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// insertRow inserts one row of an object table with the standard columns.
func insertRow(table, id, tenant, project, data string) {
	tx, err := database.TxFromContext(ctx)
	Expect(err).ToNot(HaveOccurred())
	_, err = tx.Exec(ctx,
		`insert into `+table+` (id, name, tenant, project, creator, data)
		values ($1, $1, $2, $3::ltree, 'system', $4::jsonb)`,
		id, tenant, project, data,
	)
	Expect(err).ToNot(HaveOccurred())
}

// insertNamedRow inserts one row of an object table like insertRow, with an explicit name:
// a row a server-side update later touches must carry the name the servers derive, or the
// update rejects it as a name change.
func insertNamedRow(table, id, name, tenant, project, data string) {
	tx, err := database.TxFromContext(ctx)
	Expect(err).ToNot(HaveOccurred())
	_, err = tx.Exec(ctx,
		`insert into `+table+` (id, name, tenant, project, creator, data)
		values ($1, $2, $3, $4::ltree, 'system', $5::jsonb)`,
		id, name, tenant, project, data,
	)
	Expect(err).ToNot(HaveOccurred())
}

// insertQuotaLimit inserts one quota limit row: a project limit when project names a
// project, a tenant override when it is empty. The row's id encodes the dimension, the
// project and, for a tenant other than the suite's, the tenant, so a test can delete the
// row by the id it derived. The name is the one the servers derive from the dimension, so
// a later server-side update of the row accepts it instead of rejecting a name change.
func insertQuotaLimit(tenant, project, dimension string, value int64) {
	id := "limit-" + dimension + "-" + project
	if tenant != testTenant {
		id += "-" + tenant
	}
	insertNamedRow("quota_limits", id, quotaNameFromDimension(dimension), tenant, project,
		`{"spec":{"dimension":"`+dimension+`","value":`+fmt.Sprint(value)+`}}`)
}

// insertTenantAdmin seeds one live, enabled user of tenant and a tenant-admin
// Role binding referencing the user by id, the way the API stores bindings. The
// name is the sanitized metadata.name, which may differ from the login username
// the notification recipients must carry. Enabled mirrors the provisioned spec
// the authorization path requires, since only enabled users are recipients.
func insertTenantAdmin(tenant, bindingID, userID, name, login string) {
	tx, err := database.TxFromContext(ctx)
	Expect(err).ToNot(HaveOccurred())
	_, err = tx.Exec(ctx,
		`insert into users (id, name, tenant, data)
		values ($1, $2, $3, jsonb_build_object('spec',
		jsonb_build_object('username', $4::text, 'enabled', true)))`, userID, name, tenant, login)
	Expect(err).ToNot(HaveOccurred())
	refs, err := json.Marshal([]map[string]string{{"id": userID, "name": name}})
	Expect(err).ToNot(HaveOccurred())
	_, err = tx.Exec(ctx,
		`insert into role_bindings (id, name, tenant, data)
		values ($1, $1, $2, jsonb_build_object('spec', jsonb_build_object(
		'role', jsonb_build_object('id', $3::text), 'users', $4::jsonb)))`,
		bindingID, tenant, auth.TenantAdminRoleID, refs)
	Expect(err).ToNot(HaveOccurred())
}

// quotaFailure extracts the ErrorInfo reason and the QuotaFailure detail of a refusal.
func quotaFailure(err error) (reason string, failure *publicv1.QuotaFailure) {
	status := grpcstatus.Convert(err)
	ExpectWithOffset(1, status.Code()).To(Equal(grpccodes.FailedPrecondition))
	for _, detail := range status.Details() {
		switch detail := detail.(type) {
		case *errdetails.ErrorInfo:
			reason = detail.GetReason()
		case *publicv1.QuotaFailure:
			failure = detail
		}
	}
	return reason, failure
}
