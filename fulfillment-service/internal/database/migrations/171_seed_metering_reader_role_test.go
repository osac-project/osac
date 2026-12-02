/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Seed metering billing reader role", func() {
	It("grants the metering client only the active billing assignment read", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 171)).To(Succeed())

		var data []byte
		Expect(conn.QueryRow(ctx, `select data from roles where name = 'metering-billing-reader' and tenant = 'system'
			and deletion_timestamp = 'epoch'`).Scan(&data)).To(Succeed())
		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())

		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).NotTo(HaveOccurred())
		methods, err := authz.ExpandPermissionRules(permissionCatalog, role.GetSpec().GetPermissions())
		Expect(err).NotTo(HaveOccurred())
		Expect(methods).To(ConsistOf("osac.private.v1.TenantBillingAssignments/GetActiveBillingAssignment"))
	})
})
