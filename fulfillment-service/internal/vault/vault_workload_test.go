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
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

var _ = Describe("Projected workload logins", func() {
	var base BaseConfig
	var ctx context.Context
	var ca *trust.CertPool
	var handler http.HandlerFunc
	var lifecycle LifecycleConfig
	BeforeEach(func() {
		ctx = context.Background()
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer GinkgoRecover(); handler(w, r) }))
		DeferCleanup(server.Close)
		dir := GinkgoT().TempDir()
		caFile := filepath.Join(dir, "ca.pem")
		Expect(os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600)).To(Succeed())
		var err error
		ca, err = trust.NewCertPool().SetLogger(logger).AddFile(caFile).Build()
		Expect(err).NotTo(HaveOccurred())
		base = BaseConfig{Endpoint: server.URL, Namespace: "osac", KVMountPath: "secret", AuthMode: workloadMode, WorkloadTokenFile: filepath.Join(dir, "jwt")}
		lifecycle = LifecycleConfig{MountPath: workloadMount, Role: "lifecycle", TransitMountPath: "transit", Workload: WorkloadTrust{Issuer: "https://issuer.test", Namespace: "release", CAFile: caFile}}
	})
	It("reopens rotated projections at login, isolates cached leases, and rejects invalid leases", func() {
		jwt := "first"
		lease := 600
		calls := 0
		handler = func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body map[string]string
			Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
			Expect(body).To(Equal(map[string]string{"role": ServiceAuthRole, "jwt": jwt}))
			Expect(r.URL.Path).To(Equal("/v1/auth/osac-workload/login"))
			ns := r.Header.Get(vaultNamespaceHeader)
			fmt.Fprintf(w, `{"auth":{"client_token":%q,"lease_duration":%d}}`, ns, lease)
		}
		src, err := NewServiceTenantTokenSourceFromConfig(logger, base, ca)
		Expect(err).NotTo(HaveOccurred())
		_, err = src.VaultToken(ctx, "one")
		Expect(err).To(HaveOccurred())
		Expect(calls).To(BeZero())
		setToken := func(name string) {
			f := filepath.Join(filepath.Dir(base.WorkloadTokenFile), name)
			Expect(os.WriteFile(f, []byte(name), 0600)).To(Succeed())
			Expect(os.Symlink(f, base.WorkloadTokenFile+".next")).To(Succeed())
			Expect(os.Rename(base.WorkloadTokenFile+".next", base.WorkloadTokenFile)).To(Succeed())
		}
		setToken(jwt)
		Expect(src.VaultToken(ctx, "one")).To(Equal("osac/one"))
		jwt = "second"
		setToken(jwt)
		Expect(src.VaultToken(ctx, "one")).To(Equal("osac/one"))
		Expect(calls).To(Equal(1))
		Expect(src.VaultToken(ctx, "two")).To(Equal("osac/two"))
		src.InvalidateTenantToken("one")
		for _, ttl := range []int{0, 601, 600} {
			lease = ttl
			_, err = src.VaultToken(ctx, "one")
			if ttl == 600 {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
		}
	})
	It("uses only the parent workload login and installs a subject-bound child role", func() {
		Expect(os.WriteFile(base.WorkloadTokenFile, []byte("projected"), 0600)).To(Succeed())
		var config, role map[string]any
		logins := 0
		handler = func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/auth/osac-workload/login":
				logins++
				Expect(r.Header.Get(vaultNamespaceHeader)).To(Equal("osac"))
				var body map[string]string
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				Expect(body).To(Equal(map[string]string{"jwt": "projected", "role": "lifecycle"}))
				fmt.Fprint(w, `{"auth":{"client_token":"lease","lease_duration":600}}`)
				return
			case "/v1/auth/osac-workload/config":
				Expect(json.NewDecoder(r.Body).Decode(&config)).To(Succeed())
			case "/v1/auth/osac-workload/role/service-access":
				Expect(r.Header.Get(vaultNamespaceHeader)).To(Equal("osac/one"))
				Expect(json.NewDecoder(r.Body).Decode(&role)).To(Succeed())
			default:
				Expect(r.URL.Path).NotTo(ContainSubstring("/auth/jwt"))
			}
			fmt.Fprint(w, `{}`)
		}
		client, err := NewLifecycleClientFromConfig(logger, base, lifecycle, ca)
		Expect(err).NotTo(HaveOccurred())
		Expect(client.EnsureTenantNamespace(ctx, "one")).To(Succeed())
		Expect(logins).To(Equal(1))
		Expect(config).To(HaveKeyWithValue("bound_issuer", "https://issuer.test"))
		Expect(config).To(HaveKey("oidc_discovery_ca_pem"))
		Expect(role).To(HaveKeyWithValue("bound_subject", "system:serviceaccount:release:fulfillment-vault-grpc"))
		Expect(role["bound_audiences"]).To(ConsistOf("osac-vault"))
		Expect(role["token_policies"]).To(ConsistOf("tenant-kv-access"))
		Expect(role["token_explicit_max_ttl"]).To(BeNumerically("==", 600))
	})
	It("fails closed without exposing backend response text or retrying a legacy mount", func() {
		calls := 0
		handler = func(w http.ResponseWriter, r *http.Request) {
			calls++
			Expect(r.URL.Path).To(Equal("/v1/auth/osac-workload/login"))
			http.Error(w, "private-echo", http.StatusForbidden)
		}
		Expect(os.WriteFile(base.WorkloadTokenFile, []byte("private-echo"), 0600)).To(Succeed())
		src, err := NewServiceTenantTokenSourceFromConfig(logger, base, ca)
		Expect(err).NotTo(HaveOccurred())
		_, err = src.VaultToken(ctx, "one")
		Expect(err).To(MatchError(ContainSubstring("403")))
		Expect(err.Error()).NotTo(ContainSubstring("private-echo"))
		Expect(calls).To(Equal(1))
	})
	It("rejects mixed credentials and insecure endpoints", func() {
		base.KeycloakClientSecretFile = "unused"
		Expect(ValidateBaseConfig(base)).To(HaveOccurred())
		base.KeycloakClientSecretFile = ""
		base.Endpoint = "http://vault.example"
		Expect(ValidateBaseConfig(base)).To(HaveOccurred())
		lifecycle.Workload.Issuer = "http://issuer.example"
		Expect(lifecycle.Workload.validate()).To(HaveOccurred())
	})
})
