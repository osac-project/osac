/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
)

type secretReferenceMetadataRow struct {
	id, name, tenant, project string
}

type secretReferenceMetadataRows struct {
	pgx.Rows
	items   []secretReferenceMetadataRow
	current secretReferenceMetadataRow
	index   int
}

func (r *secretReferenceMetadataRows) Next() bool {
	if r.index >= len(r.items) {
		return false
	}
	r.current = r.items[r.index]
	r.index++
	return true
}

func (r *secretReferenceMetadataRows) Scan(dest ...any) error {
	if len(dest) != 4 {
		return errors.New("metadata query returned unexpected columns")
	}
	*dest[0].(*string) = r.current.id
	*dest[1].(*string) = r.current.name
	*dest[2].(*string) = r.current.tenant
	*dest[3].(*string) = r.current.project
	return nil
}

func (*secretReferenceMetadataRows) Close() {}

func (*secretReferenceMetadataRows) Err() error { return nil }

type secretReferenceLookupTestTx struct {
	database.Tx
	query       string
	queries     int
	args        []any
	rows        pgx.Rows
	queryErr    error
	reportedErr error
}

type secretReferenceLookupTestRow struct{ pgx.Row }

func (*secretReferenceLookupTestRow) Scan(...any) error {
	return errors.New("unexpected row query; expected metadata-only query")
}

func (t *secretReferenceLookupTestTx) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	t.query = query
	t.queries++
	t.args = args
	return t.rows, t.queryErr
}

func (*secretReferenceLookupTestTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return &secretReferenceLookupTestRow{}
}

func (t *secretReferenceLookupTestTx) ReportError(err *error) {
	if err != nil && *err != nil {
		t.reportedErr = *err
	}
}

var _ = Describe("Secret reference metadata lookup", func() {
	It("resolves ID references from one metadata-only batch query", func() {
		ctrl := gomock.NewController(GinkgoT())
		batchTenancy := auth.NewMockTenancyLogic(ctrl)
		visibility, err := auth.NewVisibility().SetTotal(true).Build()
		Expect(err).ToNot(HaveOccurred())
		batchTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil)
		lookup, err := newSecretReferenceBatchLookup(batchTenancy)
		Expect(err).ToNot(HaveOccurred())

		firstRequest := secretReferenceLookupRequest{
			tenant: "acme", id: "secret-a",
		}
		secondRequest := secretReferenceLookupRequest{
			tenant: "acme", project: "apps", id: "secret-b", name: "apps-secret",
		}
		tx := &secretReferenceLookupTestTx{
			rows: &secretReferenceMetadataRows{items: []secretReferenceMetadataRow{
				{id: "secret-a", name: "system-secret", tenant: "acme", project: "system"},
				{id: "secret-b", name: "apps-secret", tenant: "acme", project: "apps"},
			}},
		}
		lookupCtx := database.TxIntoContext(context.Background(), tx)
		results, err := lookup(lookupCtx, []secretReferenceLookupRequest{secondRequest, firstRequest, firstRequest})
		Expect(err).ToNot(HaveOccurred())
		Expect(tx.queries).To(Equal(1))
		Expect(strings.ToLower(tx.query)).To(ContainSubstring("select id, name, tenant, project::text from secrets"))
		Expect(strings.ToLower(tx.query)).To(ContainSubstring("where tenant = $1 and id in ($2, $3)"))
		Expect(strings.ToLower(tx.query)).ToNot(ContainSubstring("data"))
		Expect(tx.args).To(Equal([]any{"acme", "secret-a", "secret-b"}))
		Expect(results[firstRequest]).To(Equal(secretReferenceLookupResult{
			resolved: &references.ResolvedRef{
				ID: "secret-a", Name: "system-secret", Tenant: "acme", Project: "system",
			},
		}))
		Expect(results[secondRequest]).To(Equal(secretReferenceLookupResult{
			resolved: &references.ResolvedRef{
				ID: "secret-b", Name: "apps-secret", Tenant: "acme", Project: "apps",
			},
		}))
	})

	It("queries only metadata and resolves protected scope even when hidden from the caller", func() {
		ctrl := gomock.NewController(GinkgoT())
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		visibility, err := auth.NewVisibility().SetTotal(true).SetSystemProjectsHidden(true).Build()
		Expect(err).ToNot(HaveOccurred())
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil)
		lookup, err := newSecretReferenceLookup(logger, restrictedTenancy)
		Expect(err).ToNot(HaveOccurred())

		tx := &secretReferenceLookupTestTx{
			rows: &secretReferenceMetadataRows{items: []secretReferenceMetadataRow{{
				id: "secret-id", name: "ssh-key", tenant: "acme", project: "system",
			}}},
		}
		lookupCtx := database.TxIntoContext(context.Background(), tx)
		result, err := lookup(lookupCtx, "acme", "", "secret-id", "")
		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(&references.ResolvedRef{
			ID: "secret-id", Name: "ssh-key", Tenant: "acme", Project: "system",
		}))

		query := strings.ToLower(tx.query)
		Expect(query).To(ContainSubstring("select id, name, tenant, project::text from secrets"))
		Expect(query).ToNot(ContainSubstring("data"))
		Expect(tx.args).To(Equal([]any{"secret-id", "acme"}))
	})

	It("fails closed when a metadata-only lookup cannot resolve a Secret", func() {
		lookup, err := newSecretReferenceLookup(logger, tenancy)
		Expect(err).ToNot(HaveOccurred())

		tx := &secretReferenceLookupTestTx{queryErr: errors.New("query failed")}
		lookupCtx := database.TxIntoContext(context.Background(), tx)
		result, err := lookup(lookupCtx, "acme", "", "secret-id", "")
		Expect(err).To(HaveOccurred())
		Expect(result).To(BeNil())
	})

	It("queries the real secrets table by metadata without requiring a Secret row", func() {
		lookup, err := newSecretReferenceLookup(logger, tenancy)
		Expect(err).ToNot(HaveOccurred())

		result, err := lookup(ctx, testTenant, "", "missing-secret-id", "")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("missing-secret-id"))
		Expect(result).To(BeNil())
	})

	It("rejects a resolved ordinary Secret outside caller visibility", func() {
		ctrl := gomock.NewController(GinkgoT())
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		visibility, err := auth.NewVisibility().AddVisibleTenant("acme").AddVisibleProject("acme", "apps").Build()
		Expect(err).ToNot(HaveOccurred())
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil)
		lookup, err := newSecretReferenceLookup(logger, restrictedTenancy)
		Expect(err).ToNot(HaveOccurred())

		tx := &secretReferenceLookupTestTx{
			rows: &secretReferenceMetadataRows{items: []secretReferenceMetadataRow{{
				id: "secret-id", name: "ssh-key", tenant: "acme", project: "private",
			}}},
		}
		lookupCtx := database.TxIntoContext(context.Background(), tx)
		result, err := lookup(lookupCtx, "acme", "", "secret-id", "")
		Expect(err).To(HaveOccurred())
		Expect(result).To(BeNil())
	})
})
