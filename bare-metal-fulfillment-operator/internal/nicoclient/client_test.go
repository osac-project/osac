/*
Copyright 2026.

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

package nicoclient

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
)

func testConfig(serverURL string) Config {
	return Config{
		URL:               serverURL,
		Org:               "test-org",
		TokenURL:          serverURL + "/token",
		ClientID:          "osac-nico",
		ClientSecret:      "secret",
		AllowInsecureHTTP: true,
	}
}

func writeToken(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "test-token",
		"expires_in":   300,
	})
}

var _ = Describe("NICo client", func() {
	Describe("configuration validation", func() {
		It("rejects a plain http URL unless explicitly allowed", func() {
			cfg := testConfig("http://nico.example.com")
			cfg.AllowInsecureHTTP = false
			_, err := New(cfg)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must use https"))
		})

		It("requires an organization", func() {
			cfg := testConfig("https://nico.example.com")
			cfg.Org = ""
			_, err := New(cfg)
			Expect(err).To(MatchError(ContainSubstring("org is required")))
		})

		It("requires a client secret or secret file", func() {
			cfg := testConfig("https://nico.example.com")
			cfg.ClientSecret = ""
			_, err := New(cfg)
			Expect(err).To(MatchError(ContainSubstring("clientSecret")))
		})
	})

	Describe("authentication", func() {
		It("exchanges client credentials for a bearer token", func() {
			var tokenCalls atomic.Int32
			var grantType, clientID string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					tokenCalls.Add(1)
					id, _, ok := r.BasicAuth()
					Expect(ok).To(BeTrue())
					clientID = id
					Expect(r.ParseForm()).To(Succeed())
					grantType = r.PostForm.Get("grant_type")
					writeToken(w)
				case "/v2/org/test-org/nico/machine":
					Expect(r.Header.Get("Authorization")).To(Equal("Bearer test-token"))
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[]`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			_, err = client.ListMachines(GinkgoT().Context(), MachineQuery{})
			Expect(err).ToNot(HaveOccurred())
			Expect(tokenCalls.Load()).To(Equal(int32(1)))
			Expect(grantType).To(Equal("client_credentials"))
			Expect(clientID).To(Equal("osac-nico"))
		})

		It("refreshes the token once on a 401 response", func() {
			var tokenCalls, machineCalls atomic.Int32

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					tokenCalls.Add(1)
					writeToken(w)
				case "/v2/org/test-org/nico/machine/m1":
					machineCalls.Add(1)
					if machineCalls.Load() == 1 {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"m1"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			machine, err := client.GetMachine(GinkgoT().Context(), "m1", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(machine.ID).To(Equal("m1"))
			Expect(tokenCalls.Load()).To(Equal(int32(2)))
		})
	})

	Describe("ListMachines", func() {
		It("stops on a full final page when NICo reports the total", func() {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					writeToken(w)
					return
				}
				calls++
				if calls > 1 {
					http.Error(w, "unexpected page", http.StatusBadRequest)
					return
				}
				w.Header().Set("X-Pagination", fmt.Sprintf("{\"total\":%d}", DefaultPageSize))
				_ = json.NewEncoder(w).Encode(make([]Machine, DefaultPageSize))
			}))
			defer server.Close()
			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())
			machines, err := client.ListMachines(GinkgoT().Context(), MachineQuery{})
			Expect(err).NotTo(HaveOccurred())
			Expect(machines).To(HaveLen(DefaultPageSize))
			Expect(calls).To(Equal(1))
		})

		It("follows pagination and forwards machine filters", func() {
			var pages []string
			var query map[string][]string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/test-org/nico/machine":
					query = r.URL.Query()
					page := r.URL.Query().Get("pageNumber")
					pages = append(pages, page)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Pagination", fmt.Sprintf(`{"pageNumber":%s,"pageSize":100,"total":102}`, page))
					if page == "1" {
						batch := make([]Machine, DefaultPageSize)
						for i := range batch {
							batch[i] = Machine{ID: fmt.Sprintf("m%d", i), Status: MachineStatusReady}
						}
						_ = json.NewEncoder(w).Encode(batch)
						return
					}
					_ = json.NewEncoder(w).Encode([]Machine{
						{ID: "last-1", Status: MachineStatusReady},
						{ID: "last-2", Status: MachineStatusReady},
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			machines, err := client.ListMachines(GinkgoT().Context(), MachineQuery{
				SiteID:         "site-1",
				InstanceTypeID: "type-1",
				Status:         []string{MachineStatusReady},
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(machines).To(HaveLen(DefaultPageSize + 2))
			Expect(pages).To(Equal([]string{"1", "2"}))
			Expect(query["siteId"]).To(Equal([]string{"site-1"}))
			Expect(query["instanceTypeId"]).To(Equal([]string{"type-1"}))
			Expect(query["status"]).To(Equal([]string{MachineStatusReady}))
		})
	})

	Describe("PatchMachineLabels", func() {
		It("sends a PATCH with the complete label set", func() {
			var method, path string
			var body map[string]any

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					method = r.Method
					path = r.URL.Path
					Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"m1","labels":{"pool":"osac","osac.openshift.io/bare-metal-instance-id":"uid-1"}}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			machine, err := client.PatchMachineLabels(GinkgoT().Context(), "m1", map[string]string{
				"pool": "osac",
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(method).To(Equal(http.MethodPatch))
			Expect(path).To(Equal("/v2/org/test-org/nico/machine/m1"))
			Expect(body).To(HaveKeyWithValue("labels", map[string]any{"pool": "osac"}))
			Expect(*machine).To(Equal(Machine{
				ID: "m1",
				Labels: map[string]string{
					"pool": "osac",
					"osac.openshift.io/bare-metal-instance-id": "uid-1",
				},
			}))
		})
	})

	Describe("error handling", func() {
		It("maps an API error body onto APIError", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"source":"nico","message":"not allowed","retryable":false}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			_, err = client.GetMachine(GinkgoT().Context(), "m1", false)
			var apiErr *APIError
			Expect(err).To(BeAssignableToTypeOf(apiErr))
			Expect(err.(*APIError).StatusCode).To(Equal(http.StatusForbidden))
			Expect(err.(*APIError).Message).To(Equal("not allowed"))
			Expect(err.(*APIError).Retryable).ToNot(BeNil())
			Expect(*err.(*APIError).Retryable).To(BeFalse())
			Expect(IsNotFound(err)).To(BeFalse())
		})

		It("recognises a 404 as not found", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"machine not found"}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			_, err = client.GetMachine(GinkgoT().Context(), "missing", false)
			Expect(IsNotFound(err)).To(BeTrue())
		})
	})
})
