/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/collections"
)

type fixedTenancyLogic struct {
	visibility *Visibility
	err        error
}

func (f fixedTenancyLogic) DetermineAssignableTenants(context.Context) (collections.Set[string], error) {
	return AllTenants, nil
}

func (f fixedTenancyLogic) DetermineDefaultTenant(context.Context) (string, error) {
	return "tenant-a", nil
}

func (f fixedTenancyLogic) DetermineVisibility(context.Context) (*Visibility, error) {
	return f.visibility, f.err
}

var _ = Describe("ValidateProjectAssignment", func() {
	It("allows the default project without checking visibility", func() {
		logic := fixedTenancyLogic{err: errors.New("visibility should not be checked")}

		Expect(ValidateProjectAssignment(context.Background(), logic, "tenant-a", "")).To(Succeed())
	})

	It("allows a visible named project", func() {
		visibility, err := NewVisibility().AddVisibleProject("tenant-a", "project-a").Build()
		Expect(err).ToNot(HaveOccurred())

		Expect(ValidateProjectAssignment(
			context.Background(), fixedTenancyLogic{visibility: visibility}, "tenant-a", "project-a",
		)).To(Succeed())
	})

	It("rejects a named project without project visibility", func() {
		visibility, err := NewVisibility().AddVisibleTenant("tenant-a").Build()
		Expect(err).ToNot(HaveOccurred())

		err = ValidateProjectAssignment(
			context.Background(), fixedTenancyLogic{visibility: visibility}, "tenant-a", "project-a",
		)
		var invisibleErr *ProjectInvisibleError
		Expect(errors.As(err, &invisibleErr)).To(BeTrue())
	})

	It("propagates visibility lookup errors", func() {
		lookupErr := errors.New("database unavailable")

		Expect(ValidateProjectAssignment(
			context.Background(), fixedTenancyLogic{err: lookupErr}, "tenant-a", "project-a",
		)).To(MatchError(lookupErr))
	})
})
