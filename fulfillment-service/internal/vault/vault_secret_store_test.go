/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"

	vaultapi "github.com/hashicorp/vault/api"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/trust"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

var _ = Describe("VaultSecretStore", func() {
	var (
		ctx context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
	})

	newMockTokenSource := func(token string) *MockTenantTokenSource {
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		mock := NewMockTenantTokenSource(ctrl)
		mock.EXPECT().VaultToken(gomock.Any(), gomock.Any()).Return(token, nil).AnyTimes()
		return mock
	}

	newTestStore := func(handler http.HandlerFunc, opts ...func(*VaultSecretStoreBuilder)) (*VaultSecretStore, *httptest.Server) {
		server := httptest.NewServer(handler)
		DeferCleanup(server.Close)
		builder := NewVaultSecretStore().
			SetLogger(logger).
			SetAddress(server.URL).
			SetTokenSource(newMockTokenSource("test-token")).
			SetParentNamespace("osac")
		for _, opt := range opts {
			opt(builder)
		}
		store, err := builder.Build()
		Expect(err).ToNot(HaveOccurred())
		return store, server
	}

	Describe("Builder", func() {
		It("fails without logger", func() {
			_, err := NewVaultSecretStore().
				SetAddress("http://localhost:8200").
				SetTokenSource(newMockTokenSource("token")).
				SetParentNamespace("osac").
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("logger"))
		})

		It("fails without address", func() {
			_, err := NewVaultSecretStore().
				SetLogger(logger).
				SetTokenSource(newMockTokenSource("token")).
				SetParentNamespace("osac").
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("address"))
		})

		It("fails without token source", func() {
			_, err := NewVaultSecretStore().
				SetLogger(logger).
				SetAddress("http://localhost:8200").
				SetParentNamespace("osac").
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("token source"))
		})

		It("fails without parent namespace", func() {
			_, err := NewVaultSecretStore().
				SetLogger(logger).
				SetAddress("http://localhost:8200").
				SetTokenSource(newMockTokenSource("token")).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("parent namespace"))
		})
	})

	Describe("TLS server name", func() {
		newTLSTestStore := func(server *httptest.Server, serverName string) *VaultSecretStore {
			caPool, err := trust.NewCertPool().
				SetLogger(logger).
				AddCertificate(server.Certificate()).
				Build()
			Expect(err).ToNot(HaveOccurred())

			builder := NewVaultSecretStore().
				SetLogger(logger).
				SetAddress(server.URL).
				SetTokenSource(newMockTokenSource("test-token")).
				SetParentNamespace("osac").
				SetCaPool(caPool)
			if serverName != "" {
				builder.SetTLSServerName(serverName)
			}
			store, err := builder.Build()
			Expect(err).ToNot(HaveOccurred())
			return store
		}

		newTLSServer := func() *httptest.Server {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"created_time":"2026-01-01T00:00:00Z","version":1}}`))
			}))
			DeferCleanup(server.Close)
			return server
		}

		It("uses the configured server name for certificate verification", func() {
			server := newTLSServer()
			store := newTLSTestStore(server, "wrong.invalid")

			err := store.Store(ctx, "tenant-a", "system", "secret", map[string][]byte{"key": []byte("value")})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("wrong.invalid"))
		})

		It("uses the endpoint host when no server name is configured", func() {
			server := newTLSServer()
			store := newTLSTestStore(server, "")

			err := store.Store(ctx, "tenant-a", "system", "secret", map[string][]byte{"key": []byte("value")})
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Input validation", func() {
		var store *VaultSecretStore

		BeforeEach(func() {
			store, _ = newTestStore(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"data":{"created_time":"2026-01-01T00:00:00Z","version":1}}`))
			})
		})

		It("rejects path traversal in tenant", func() {
			err := store.Store(ctx, "../other-tenant", "", "s", map[string][]byte{"k": []byte("v")})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("tenant"))
			Expect(err.Error()).To(ContainSubstring("invalid characters"))
		})

		It("rejects slash in tenant", func() {
			err := store.Store(ctx, "a/b", "", "s", map[string][]byte{"k": []byte("v")})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("tenant"))
		})

		It("rejects path traversal in name", func() {
			_, err := store.Fetch(ctx, "tenant-a", "", "../other-secret")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("name"))
			Expect(err.Error()).To(ContainSubstring("invalid characters"))
		})

		It("rejects path traversal in project", func() {
			err := store.Delete(ctx, "tenant-a", "../other-project", "s")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("project"))
			Expect(err.Error()).To(ContainSubstring("invalid characters"))
		})
	})

	Describe("Store", func() {
		It("writes data to the correct path and namespace", func() {
			var capturedPath string
			var capturedNamespace string
			var capturedToken string
			var capturedBody map[string]any

			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				capturedNamespace = r.Header.Get("X-Vault-Namespace")
				capturedToken = r.Header.Get("X-Vault-Token")
				body, _ := io.ReadAll(r.Body)
				json.Unmarshal(body, &capturedBody)
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"data":{"created_time":"2026-01-01T00:00:00Z","version":1}}`))
			})

			data := map[string][]byte{
				"password": []byte("secret-value"),
			}
			err := store.Store(ctx, "tenant-a", "my-project", "my-secret", data)
			Expect(err).ToNot(HaveOccurred())

			Expect(capturedPath).To(Equal("/v1/secret/data/my-project/my-secret"))
			Expect(capturedNamespace).To(Equal("osac/tenant-a"))
			Expect(capturedToken).To(Equal("test-token"))
			Expect(capturedBody).To(HaveKey("data"))
			innerData := capturedBody["data"].(map[string]any)
			Expect(innerData["password"]).To(Equal(base64.StdEncoding.EncodeToString([]byte("secret-value"))))
		})

		It("uses name only when project is empty", func() {
			var capturedPath string

			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"data":{"created_time":"2026-01-01T00:00:00Z","version":1}}`))
			})

			err := store.Store(ctx, "tenant-a", "", "my-secret", map[string][]byte{"key": []byte("val")})
			Expect(err).ToNot(HaveOccurred())

			Expect(capturedPath).To(Equal("/v1/secret/data/my-secret"))
		})

		It("uses custom KV mount path", func() {
			var capturedPath string

			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"data":{"created_time":"2026-01-01T00:00:00Z","version":1}}`))
			}, func(b *VaultSecretStoreBuilder) {
				b.SetKVMountPath("kv")
			})

			err := store.Store(ctx, "tenant-a", "", "my-secret", map[string][]byte{"key": []byte("val")})
			Expect(err).ToNot(HaveOccurred())

			Expect(capturedPath).To(Equal("/v1/kv/data/my-secret"))
		})
	})

	Describe("StoreCAS", func() {
		DescribeTable("sends the expected version with the encoded data", func(version int) {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				Expect(r.Method).To(Equal(http.MethodPut))
				Expect(r.URL.Path).To(Equal("/v1/secret/data/project/secret"))
				Expect(r.Header.Get("X-Vault-Namespace")).To(Equal("osac/tenant-a"))
				var body map[string]any
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				Expect(body).To(Equal(map[string]any{
					"data":    map[string]any{"key": "dmFsdWU="},
					"options": map[string]any{"cas": float64(version)},
				}))
				fmt.Fprintf(w, `{"data":{"created_time":"2026-01-01T00:00:00Z","version":%d}}`, version+1)
			})
			err := store.StoreCAS(ctx, "tenant-a", "project", "secret", map[string][]byte{"key": []byte("value")}, version)
			Expect(err).ToNot(HaveOccurred())
		},
			Entry("existing path", 7),
			Entry("create only", 0),
		)

		It("keeps the expected version when retrying with a fresh token", func() {
			tokenSource := NewMockTenantTokenSource(gomock.NewController(GinkgoT()))
			gomock.InOrder(
				tokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("old-token", nil),
				tokenSource.EXPECT().InvalidateTenantToken("tenant-a"),
				tokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("new-token", nil),
			)
			attempts := 0
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				attempts++
				var body map[string]any
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				Expect(body).To(Equal(map[string]any{
					"data":    map[string]any{"key": "dmFsdWU="},
					"options": map[string]any{"cas": float64(7)},
				}))
				if r.Header.Get("X-Vault-Token") == "old-token" {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"errors":["permission denied"]}`)
					return
				}
				Expect(r.Header.Get("X-Vault-Token")).To(Equal("new-token"))
				fmt.Fprint(w, `{"data":{"created_time":"2026-01-01T00:00:00Z","version":8}}`)
			}, func(b *VaultSecretStoreBuilder) {
				b.SetTokenSource(tokenSource)
			})
			err := store.StoreCAS(ctx, "tenant-a", "project", "secret", map[string][]byte{"key": []byte("value")}, 7)
			Expect(err).ToNot(HaveOccurred())
			Expect(attempts).To(Equal(2))
		})
	})

	Describe("Fetch", func() {
		It("reads data from the correct path and decodes base64 values", func() {
			encoded := base64.StdEncoding.EncodeToString([]byte("secret-value"))
			var capturedPath, capturedNamespace string

			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				capturedNamespace = r.Header.Get("X-Vault-Namespace")
				w.WriteHeader(http.StatusOK)
				resp := map[string]any{
					"data": map[string]any{
						"data": map[string]any{
							"password": encoded,
						},
						"metadata": map[string]any{
							"version": 1,
						},
					},
				}
				json.NewEncoder(w).Encode(resp)
			})

			result, err := store.Fetch(ctx, "tenant-a", "my-project", "my-secret")
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedPath).To(Equal("/v1/secret/data/my-project/my-secret"))
			Expect(capturedNamespace).To(Equal("osac/tenant-a"))
			Expect(result).To(HaveKey("password"))
			Expect(result["password"]).To(Equal([]byte("secret-value")))
		})

		It("returns error for non-string values in secret data", func() {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				resp := map[string]any{
					"data": map[string]any{
						"data": map[string]any{
							"numeric_key": 42,
						},
						"metadata": map[string]any{
							"version": 1,
						},
					},
				}
				json.NewEncoder(w).Encode(resp)
			})

			_, err := store.Fetch(ctx, "tenant-a", "my-project", "my-secret")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unexpected type"))
			Expect(err.Error()).To(ContainSubstring("numeric_key"))
		})
	})

	Describe("Version-aware reads", func() {
		DescribeTable("returns data and its version from one read", func(body string, want map[string][]byte) {
			reads := 0
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				reads++
				Expect(r.URL.Path).To(Equal("/v1/secret/data/project/secret"))
				Expect(r.Header.Get("X-Vault-Namespace")).To(Equal("osac/tenant-a"))
				fmt.Fprint(w, body)
			})

			data, version, err := store.FetchWithVersion(ctx, "tenant-a", "project", "secret")
			Expect(err).ToNot(HaveOccurred())
			Expect(data).To(Equal(want))
			Expect(version).To(Equal(7))
			Expect(reads).To(Equal(1))
		},
			Entry("active data", `{"data":{"data":{"key":"dmFsdWU="},"metadata":{"version":7}}}`,
				map[string][]byte{"key": []byte("value")}),
			Entry("soft-deleted data", `{"data":{"data":null,"metadata":{"version":7,"deletion_time":"2026-01-01T00:00:00Z"}}}`,
				map[string][]byte{}),
		)

		It("reads the current version without reading or decoding data", func() {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				Expect(r.URL.Path).To(Equal("/v1/secret/metadata/project/secret"))
				Expect(r.Header.Get("X-Vault-Namespace")).To(Equal("osac/tenant-a"))
				fmt.Fprint(w, `{"data":{"current_version":7,"versions":{"7":{"destroyed":true}}}}`)
			})

			version, err := store.FetchVersion(ctx, "tenant-a", "project", "secret")
			Expect(err).ToNot(HaveOccurred())
			Expect(version).To(Equal(7))
		})

		DescribeTable("preserves missing and authorization errors", func(code int, wantMissing bool) {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				fmt.Fprint(w, `{"errors":[]}`)
			})

			_, version, err := store.FetchWithVersion(ctx, "tenant-a", "project", "secret")
			Expect(err).To(HaveOccurred())
			Expect(IsSecretNotFound(err)).To(Equal(wantMissing))
			Expect(version).To(BeZero())
			version, err = store.FetchVersion(ctx, "tenant-a", "project", "secret")
			Expect(err).To(HaveOccurred())
			Expect(IsSecretNotFound(err)).To(Equal(wantMissing))
			Expect(version).To(BeZero())
		},
			Entry("missing path", http.StatusNotFound, true),
			Entry("unauthorized request", http.StatusUnauthorized, false),
		)

		It("rejects data without a usable version", func() {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"data":{"data":{"key":"dmFsdWU="},"metadata":{}}}`)
			})

			_, _, err := store.FetchWithVersion(ctx, "tenant-a", "project", "secret")
			Expect(err).To(HaveOccurred())
		})

		DescribeTable("refreshes a stale token when reading versions", func(metadataOnly bool) {
			tokenSource := NewMockTenantTokenSource(gomock.NewController(GinkgoT()))
			gomock.InOrder(
				tokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("old-token", nil),
				tokenSource.EXPECT().InvalidateTenantToken("tenant-a"),
				tokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("new-token", nil),
			)
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Vault-Token") == "old-token" {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"errors":["permission denied"]}`)
					return
				}
				fmt.Fprint(w, `{"data":{"data":{},"metadata":{"version":7},"current_version":7}}`)
			}, func(b *VaultSecretStoreBuilder) {
				b.SetTokenSource(tokenSource)
			})

			var version int
			var err error
			if metadataOnly {
				version, err = store.FetchVersion(ctx, "tenant-a", "project", "secret")
			} else {
				_, version, err = store.FetchWithVersion(ctx, "tenant-a", "project", "secret")
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(version).To(Equal(7))
		},
			Entry("data and version", false),
			Entry("metadata only", true),
		)
	})

	Describe("Delete", func() {
		It("sends delete to the metadata path", func() {
			var capturedPath string
			var capturedMethod string

			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				capturedPath = r.URL.Path
				capturedMethod = r.Method
				w.WriteHeader(http.StatusNoContent)
			})

			err := store.Delete(ctx, "tenant-a", "my-project", "my-secret")
			Expect(err).ToNot(HaveOccurred())

			Expect(capturedMethod).To(Equal("DELETE"))
			Expect(capturedPath).To(Equal("/v1/secret/metadata/my-project/my-secret"))
		})
	})

	Describe("Error mapping", func() {
		DescribeTable("distinguishes CAS conflicts from other Vault errors",
			func(httpCode int, messages []string, want grpccodes.Code) {
				err := fmt.Errorf("failed to store secret in vault: %w", &vaultapi.ResponseError{
					StatusCode: httpCode,
					Errors:     messages,
				})
				Expect(grpcstatus.Code(ToGrpcError(err))).To(Equal(want))
			},
			Entry("CAS mismatch", http.StatusBadRequest,
				[]string{"check-and-set parameter did not match the current version"}, grpccodes.Aborted),
			Entry("unrelated bad request", http.StatusBadRequest,
				[]string{"missing data"}, grpccodes.InvalidArgument),
			Entry("similar text is not a CAS mismatch", http.StatusBadRequest,
				[]string{"invalid input: check-and-set parameter did not match the current version"}, grpccodes.InvalidArgument),
			Entry("permission denied retains its status", http.StatusForbidden,
				[]string{"check-and-set parameter did not match the current version"}, grpccodes.PermissionDenied),
		)

		It("maps 403 to PermissionDenied", func() {
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			mockTokenSource := NewMockTenantTokenSource(ctrl)

			// Expect the first call to VaultToken, then InvalidateTenantToken, then a retry VaultToken
			gomock.InOrder(
				mockTokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("token1", nil),
				mockTokenSource.EXPECT().InvalidateTenantToken("tenant-a"),
				mockTokenSource.EXPECT().VaultToken(gomock.Any(), "tenant-a").Return("token2", nil),
			)

			var logs bytes.Buffer
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				w.WriteHeader(http.StatusForbidden)
				_, err := w.Write([]byte(`{"errors":["vault-write-body-marker"]}`))
				Expect(err).To(Succeed())
			}, func(b *VaultSecretStoreBuilder) {
				b.SetTokenSource(mockTokenSource).
					SetLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			})

			err := store.Store(ctx, "tenant-a", "private-project", "private-secret", map[string][]byte{"k": []byte("v")})
			Expect(err).To(HaveOccurred())
			grpcErr := ToGrpcError(err)
			st, ok := grpcstatus.FromError(grpcErr)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(st.Message()).To(Equal("vault access denied"))
			Expect(logs.String()).To(ContainSubstring("msg=\"Failed to store secret in vault\" tenant=tenant-a error_code=PermissionDenied\n"))
			Expect(logs.String()).NotTo(ContainSubstring("vault-write-body-marker"))
			Expect(logs.String()).NotTo(ContainSubstring("private-project/private-secret"))
		})

		It("maps 404 to NotFound", func() {
			store, _ := newTestStore(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"errors":[]}`))
			})

			_, err := store.Fetch(ctx, "tenant-a", "", "nonexistent")
			Expect(err).To(HaveOccurred())
			grpcErr := ToGrpcError(err)
			st, ok := grpcstatus.FromError(grpcErr)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(grpccodes.NotFound))
			Expect(st.Message()).To(Equal("secret not found in vault"))
		})

		It("maps connection errors to Unavailable", func() {
			store, err := NewVaultSecretStore().
				SetLogger(logger).
				SetAddress("http://localhost:1").
				SetTokenSource(newMockTokenSource("test-token")).
				SetParentNamespace("osac").
				Build()
			Expect(err).ToNot(HaveOccurred())

			err = store.Store(ctx, "tenant-a", "", "s", map[string][]byte{"k": []byte("v")})
			Expect(err).To(HaveOccurred())
			grpcErr := ToGrpcError(err)
			st, ok := grpcstatus.FromError(grpcErr)
			Expect(ok).To(BeTrue())
			Expect(st.Code()).To(Equal(grpccodes.Unavailable))
			Expect(st.Message()).To(Equal("vault operation failed"))
		})
	})

	Describe("Tenant parameter threading", func() {
		It("passes the tenant to the token source as a parameter", func() {
			var capturedTenant string
			ctrl := gomock.NewController(GinkgoT())
			DeferCleanup(ctrl.Finish)
			tokenSource := NewMockTenantTokenSource(ctrl)
			tokenSource.EXPECT().VaultToken(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, tenant string) (string, error) {
					capturedTenant = tenant
					return "test-token", nil
				},
			).AnyTimes()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"data": map[string]any{
							"key": base64.StdEncoding.EncodeToString([]byte("value")),
						},
						"metadata": map[string]any{"version": 1},
					},
				})
			}))
			DeferCleanup(server.Close)

			store, err := NewVaultSecretStore().
				SetLogger(logger).
				SetAddress(server.URL).
				SetTokenSource(tokenSource).
				SetParentNamespace("osac").
				Build()
			Expect(err).ToNot(HaveOccurred())

			_, err = store.Fetch(ctx, "my-tenant", "", "my-secret")
			Expect(err).ToNot(HaveOccurred())
			Expect(capturedTenant).To(Equal("my-tenant"))
		})
	})
})

var _ = Describe("IsSecretNotFound", func() {
	It("recognizes wrapped Vault missing-secret errors", func() {
		err := fmt.Errorf("fetch failed: %w", vaultapi.ErrSecretNotFound)
		Expect(IsSecretNotFound(err)).To(BeTrue())
	})

	It("recognizes Vault and gRPC not-found responses", func() {
		Expect(IsSecretNotFound(fmt.Errorf("fetch failed: %w", &vaultapi.ResponseError{
			StatusCode: http.StatusNotFound,
		}))).To(BeTrue())
		Expect(IsSecretNotFound(grpcstatus.Error(grpccodes.NotFound, "secret missing"))).To(BeTrue())
	})

	It("does not classify unrelated errors as a missing secret", func() {
		Expect(IsSecretNotFound(errors.New("vault unavailable"))).To(BeFalse())
	})
})
