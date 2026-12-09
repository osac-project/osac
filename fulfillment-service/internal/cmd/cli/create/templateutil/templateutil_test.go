/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package templateutil

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/exit"
)

var _ = Describe("FindScopedOrShared", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = config.TenantIntoContext(context.Background(), "tenant-a")
	})

	It("returns the only selected-tenant or shared match", func() {
		var gotFilter string
		var gotLimit int32
		item := "template-id"
		result, err := FindScopedOrShared(ctx, "standard", func(filter string, limit int32) ([]string, int32, error) {
			gotFilter = filter
			gotLimit = limit
			return []string{item}, 1, nil
		}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(item))
		Expect(gotFilter).To(Equal(
			`(this.id == "standard" || this.metadata.name == "standard") && this.metadata.tenant in ["tenant-a", "shared"]`,
		))
		Expect(gotLimit).To(Equal(int32(10)))
	})

	It("renders all ambiguous matches and exits", func() {
		var gotMatches []string
		var gotTotal int32
		_, err := FindScopedOrShared(ctx, "standard", func(string, int32) ([]string, int32, error) {
			return []string{"tenant-id", "shared-id"}, 2, nil
		}, func(_ context.Context, matches []string, total int32) {
			gotMatches = matches
			gotTotal = total
		}, nil)
		Expect(err).To(BeAssignableToTypeOf(exit.Error(0)))
		Expect(gotMatches).To(Equal([]string{"tenant-id", "shared-id"}))
		Expect(gotTotal).To(Equal(int32(2)))
	})

	It("renders suggestions from the selected tenant or shared tenant", func() {
		var filters []string
		var gotExamples []string
		_, err := FindScopedOrShared(ctx, "missing", func(filter string, _ int32) ([]string, int32, error) {
			filters = append(filters, filter)
			if len(filters) == 1 {
				return nil, 0, nil
			}
			return []string{"shared-template"}, 1, nil
		}, nil, func(_ context.Context, examples []string) {
			gotExamples = examples
		})
		Expect(err).To(BeAssignableToTypeOf(exit.Error(0)))
		Expect(filters).To(Equal([]string{
			`(this.id == "missing" || this.metadata.name == "missing") && this.metadata.tenant in ["tenant-a", "shared"]`,
			`this.metadata.tenant in ["tenant-a", "shared"]`,
		}))
		Expect(gotExamples).To(Equal([]string{"shared-template"}))
	})

	It("wraps list errors", func() {
		_, err := FindScopedOrShared(ctx, "standard", func(string, int32) ([]string, int32, error) {
			return nil, 0, errors.New("list failed")
		}, nil, nil)
		Expect(err).To(MatchError("failed to list templates: list failed"))
	})
})
