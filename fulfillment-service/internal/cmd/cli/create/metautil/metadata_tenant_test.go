/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package metautil

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
)

var _ = Describe("ForTenantCreate", func() {
	It("uses the effective tenant and leaves the project empty", func() {
		ctx := config.TenantIntoContext(context.Background(), "tenant-from-context")
		ctx = config.ProjectIntoContext(ctx, "project-from-context")

		metadata := ForTenantCreate(ctx, "resource-name").Build()
		Expect(metadata.GetName()).To(Equal("resource-name"))
		Expect(metadata.GetTenant()).To(Equal("tenant-from-context"))
		Expect(metadata.GetProject()).To(BeEmpty())
	})
})
