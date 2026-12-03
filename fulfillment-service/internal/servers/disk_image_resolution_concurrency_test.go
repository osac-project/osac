/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package servers

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Interleave a committed DiskImage change after count and before list-page retrieval.
type diskImagePageHookTx struct {
	database.Tx
	page       int
	hookPage   int
	hook       func() error
	hookCalled bool
}

func (t *diskImagePageHookTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if strings.Contains(strings.ToLower(strings.Join(strings.Fields(query), " ")), "from disk_images") {
		t.page++
		if t.page == t.hookPage {
			if err := t.hook(); err != nil {
				return nil, err
			}
			t.hookCalled = true
		}
	}
	return t.Tx.Query(ctx, query, args...)
}

var _ = Describe("DiskImage name resolution during concurrent updates", func() {
	DescribeTable("uses items returned by each list query", func(specCtx SpecContext, scenario string) {
		const (
			preferredTenant = "resolution-preferred"
			otherTenant     = "resolution-other"
		)
		images, err := dao.NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())

		var key, preferred string
		var hookPage int
		var mutate func(context.Context) error
		var wantID string
		wantCode := codes.OK
		switch scenario {
		case "single match removed before page query":
			key, preferred, hookPage = "single-race-image", testTenant, 1
			createAvailableDiskImageInTenant("single-race-id", key, auth.SharedTenant)
			mutate = func(ctx context.Context) error { return deleteDiskImageForResolution(ctx, images, "single-race-id") }
			wantCode = codes.NotFound
		case "image added before page query":
			key, preferred, hookPage, wantID = "added-race-image", testTenant, 1, "added-race-id"
			mutate = func(ctx context.Context) error {
				return createDiskImageForResolution(ctx, images, wantID, key, auth.SharedTenant)
			}
		case "preferred match removed before tie-break page query":
			key, preferred, hookPage = "preferred-delete-image", preferredTenant, 2
			createTenant(preferredTenant)
			createAvailableDiskImageInTenant("preferred-delete-id", key, preferredTenant)
			createAvailableDiskImageInTenant("shared-delete-id", key, auth.SharedTenant)
			mutate = func(ctx context.Context) error {
				return deleteDiskImageForResolution(ctx, images, "preferred-delete-id")
			}
			wantCode = codes.NotFound
		case "preferred match added before tie-break page query":
			key, preferred, hookPage, wantID = "preferred-add-image", preferredTenant, 2, "preferred-add-id"
			createTenant(preferredTenant)
			createTenant(otherTenant)
			createAvailableDiskImageInTenant("other-add-id", key, otherTenant)
			createAvailableDiskImageInTenant("shared-add-id", key, auth.SharedTenant)
			mutate = func(ctx context.Context) error {
				return createDiskImageForResolution(ctx, images, wantID, key, preferredTenant)
			}
		default:
			Fail("unknown scenario: " + scenario)
		}
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		raceCtx, cancel := context.WithTimeout(specCtx, 15*time.Second)
		defer cancel()
		var got *privatev1.DiskImage
		var pageTx *diskImagePageHookTx
		err = tm.Run(raceCtx, func(readCtx context.Context) error {
			underlying, err := database.TxFromContext(readCtx)
			if err != nil {
				return err
			}
			pageTx = &diskImagePageHookTx{Tx: underlying, hookPage: hookPage, hook: func() error { return mutate(raceCtx) }}
			got, err = resolveDiskImage(database.TxIntoContext(readCtx, pageTx), images, key, preferred, "")
			return err
		})
		Expect(status.Code(err)).To(Equal(wantCode), "%v", err)
		Expect(pageTx.hookCalled).To(BeTrue())
		Expect(pageTx.page).To(Equal(hookPage))
		if wantID != "" {
			Expect(got).NotTo(BeNil())
			Expect(got.GetId()).To(Equal(wantID))
		} else {
			Expect(got).To(BeNil())
		}
	},
		Entry("single match removal", "single match removed before page query"),
		Entry("new single match", "image added before page query"),
		Entry("preferred match removal", "preferred match removed before tie-break page query"),
		Entry("new preferred match", "preferred match added before tie-break page query"),
	)
})

func createDiskImageForResolution(ctx context.Context, images *dao.GenericDAO[*privatev1.DiskImage], id, name, tenant string) error {
	return tm.Run(ctx, func(writeCtx context.Context) error {
		_, err := images.Create().SetObject(privatev1.DiskImage_builder{
			Id:       id,
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				Lifecycle:    privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
				Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
			}.Build(),
		}.Build()).Do(writeCtx)
		return err
	})
}

func deleteDiskImageForResolution(ctx context.Context, images *dao.GenericDAO[*privatev1.DiskImage], id string) error {
	return tm.Run(ctx, func(writeCtx context.Context) error {
		_, err := images.Delete().SetId(id).Do(writeCtx)
		return err
	})
}
