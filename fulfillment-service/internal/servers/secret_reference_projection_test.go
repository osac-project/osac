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
	"io"
	"log/slog"
	"testing"

	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestPublicSecretReferenceProjection(t *testing.T) {
	databaseFailure := errors.New("metadata database unavailable")
	for _, testCase := range []struct {
		name      string
		project   string
		queryErr  error
		lookupErr error
		redacted  bool
	}{
		{name: "deleted target", lookupErr: errSecretReferenceMetadataNotFound, redacted: true},
		{name: "ordinary target outside caller project visibility", project: "private", lookupErr: errSecretReferenceOutsideVisibility},
		{name: "protected target", project: "system", redacted: true},
		{name: "database failure", queryErr: databaseFailure, lookupErr: databaseFailure},
	} {
		for _, mode := range []string{"single", "batch"} {
			t.Run(testCase.name+"/"+mode, func(t *testing.T) {
				g := gomega.NewWithT(t)
				lookupLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
				restrictedTenancy := auth.NewMockTenancyLogic(gomock.NewController(t))
				visibility, err := auth.NewVisibility().AddVisibleTenant("acme").Build()
				g.Expect(err).NotTo(gomega.HaveOccurred())
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
				lookup, err := newSecretReferenceLookup(lookupLogger, restrictedTenancy)
				g.Expect(err).NotTo(gomega.HaveOccurred())
				var rows []secretReferenceMetadataRow
				if testCase.project != "" {
					rows = []secretReferenceMetadataRow{{id: "secret-id", name: "ssh-key", tenant: "acme", project: testCase.project}}
				}
				tx := &secretReferenceLookupTestTx{rows: &secretReferenceMetadataRows{items: rows}, queryErr: testCase.queryErr}
				lookupCtx := database.TxIntoContext(context.Background(), tx)

				// Write validation still receives strict lookup errors. Expected misses
				// must not mark a surrounding resource operation for rollback.
				_, err = lookup(lookupCtx, "acme", "private", "secret-id", "ssh-key")
				g.Expect(errors.Is(err, testCase.lookupErr)).To(gomega.BeTrue(), "lookup error: %v", err)
				g.Expect(errors.Is(tx.reportedErr, testCase.queryErr)).To(gomega.BeTrue(), "transaction error: %v", tx.reportedErr)
				tx.rows = &secretReferenceMetadataRows{items: rows}
				tx.reportedErr = nil

				builder := NewGenericMapper[*privatev1.ComputeInstance, *publicv1.ComputeInstance]().
					SetLogger(lookupLogger).SetSecretReferenceLookup(lookup)
				if mode == "batch" {
					batchLookup, err := newSecretReferenceBatchLookup(restrictedTenancy)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					builder.SetSecretReferenceBatchLookup(batchLookup)
				}
				mapper, err := builder.Build()
				g.Expect(err).NotTo(gomega.HaveOccurred())
				privateObject := privatev1.ComputeInstance_builder{
					Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
					Spec: privatev1.ComputeInstanceSpec_builder{
						SshKey: privatev1.SecretReference_builder{Id: "secret-id", Name: "ssh-key", Tenant: "acme", Project: "private"}.Build(),
					}.Build(),
				}.Build()
				original := proto.Clone(privateObject)
				publicObject := &publicv1.ComputeInstance{}
				err = mapper.Copy(lookupCtx, privateObject, publicObject)
				if testCase.queryErr != nil {
					g.Expect(errors.Is(err, testCase.queryErr)).To(gomega.BeTrue())
					return
				}
				g.Expect(err).NotTo(gomega.HaveOccurred())
				g.Expect(tx.reportedErr).NotTo(gomega.HaveOccurred())
				g.Expect(proto.Equal(privateObject, original)).To(gomega.BeTrue())
				ref := publicObject.GetSpec().GetSshKey()
				if testCase.redacted {
					g.Expect(proto.Equal(ref, &publicv1.SecretReference{})).To(gomega.BeTrue())
				} else {
					g.Expect(ref.GetId()).To(gomega.Equal("secret-id"))
					g.Expect(ref.GetProject()).To(gomega.Equal("private"))
				}
			})
		}
	}
}
