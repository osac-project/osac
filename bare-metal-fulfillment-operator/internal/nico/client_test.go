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

package nico

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
)

func testConfig(serverURL string) Config {
	return Config{
		URL:          serverURL,
		Org:          "test-org",
		TokenURL:     serverURL + "/token",
		ClientID:     "osac-nico",
		ClientSecret: "secret",
	}
}

func respondJSON(w http.ResponseWriter, statusCode int, payload string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write([]byte(payload + "\n"))
}

func writeToken(w http.ResponseWriter) {
	respondJSON(w, http.StatusOK, `{"access_token":"test-token","expires_in":300}`)
}

var _ = Describe("NICo client", func() {
	Describe("configuration validation", func() {
		It("accepts HTTP and HTTPS URLs", func() {
			for _, endpoint := range []string{"http://nico.example.com", "https://nico.example.com"} {
				_, err := New(testConfig(endpoint))
				Expect(err).NotTo(HaveOccurred(), endpoint)
			}
		})

		It("rejects unsupported URL schemes", func() {
			_, err := New(testConfig("ftp://nico.example.com"))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must use http or https"))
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

			_, err = client.FindReadyMachine(GinkgoT().Context(), "", "type-1", func(*Machine) bool { return true })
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

	Describe("GetMachine", func() {
		It("decodes machine interfaces and metadata", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					Expect(r.URL.Query().Get("includeMetadata")).To(Equal("true"))
					Expect(r.URL.Query().Get("includeRelation")).To(Equal("InfrastructureProvider"))
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{
						"id":"m1",
						"siteId":"site-1",
						"instanceTypeId":"type-1",
						"serialNumber":"SN1",
						"status":"Ready",
						"machineInterfaces":[{"macAddress":"AA:BB:CC:DD:EE:01","hostname":"eth0","isPrimary":true}],
						"metadata":{"networkInterfaces":[{"macAddress":"AA:BB:CC:DD:EE:02"}]}
					}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			machine, err := client.GetMachine(GinkgoT().Context(), "m1", true)
			Expect(err).ToNot(HaveOccurred())
			Expect(machine.SiteID).To(Equal("site-1"))
			Expect(machine.InstanceTypeID).To(Equal("type-1"))
			Expect(machine.SerialNumber).To(Equal("SN1"))
			Expect(machine.Status).To(Equal(MachineStatusReady))
			Expect(machine.MachineInterfaces).To(ConsistOf(MachineInterface{
				MACAddress: "AA:BB:CC:DD:EE:01",
				Hostname:   "eth0",
				IsPrimary:  true,
			}))
			Expect(machine.Metadata).NotTo(BeNil())
			Expect(machine.Metadata.NetworkInterfaces).To(ConsistOf(NetworkInterface{
				MACAddress: "AA:BB:CC:DD:EE:02",
			}))
		})

		It("reads the provider org from the infrastructure-provider relation", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"m1","status":"Ready","infrastructureProvider":{"org":"infra"}}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			machine, err := client.GetMachine(GinkgoT().Context(), "m1", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(machine.ProviderOrg).To(Equal("infra"))
		})
	})

	Describe("FindReadyMachine", func() {
		DescribeTable("fetches only the pages needed to find an eligible Machine", func(matchIndex, total, wantPages int, siteID string) {
			var pages []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				if r.URL.Path == "/token" {
					writeToken(w)
					return
				}
				Expect(r.URL.Path).To(Equal("/v2/org/test-org/nico/machine"))
				query := r.URL.Query()
				Expect(query.Get("instanceTypeId")).To(Equal("type-1"))
				Expect(query.Get("status")).To(Equal(MachineStatusReady))
				Expect(query.Get("isMissingOnSite")).To(Equal("false"))
				Expect(query.Get("orderBy")).To(Equal("ID_ASC"))
				Expect(query.Get("siteId")).To(Equal(siteID))
				if siteID == "" {
					Expect(query).NotTo(HaveKey("hasInstance"))
				} else {
					Expect(query.Get("hasInstance")).To(Equal("false"))
				}
				Expect(query.Get("pageSize")).To(Equal(fmt.Sprint(DefaultPageSize)))
				pages = append(pages, query.Get("pageNumber"))
				offset := (len(pages) - 1) * DefaultPageSize
				batch := make([]Machine, min(DefaultPageSize, total-offset))
				for i := range batch {
					batch[i] = Machine{ID: fmt.Sprint(offset + i), Status: MachineStatusReady}
				}
				// A concurrent allocation can change the status NICo returns.
				if offset == 0 && len(batch) > 0 {
					batch[0].Status = "InUse"
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Pagination", fmt.Sprintf(`{"total":%d}`, total))
				_ = json.NewEncoder(w).Encode(batch)
			}))
			defer server.Close()
			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())
			id := fmt.Sprint(matchIndex)
			machine, err := client.FindReadyMachine(GinkgoT().Context(), siteID, "type-1", func(m *Machine) bool {
				return m.ID == id || m.ID == "0"
			})
			Expect(err).NotTo(HaveOccurred())
			if matchIndex < 0 {
				Expect(machine).To(BeNil())
			} else {
				Expect(machine).NotTo(BeNil())
				Expect(machine.ID).To(Equal(id))
			}
			Expect(pages).To(HaveLen(wantPages))
			for i, page := range pages {
				Expect(page).To(Equal(fmt.Sprint(i + 1)))
			}
		},
			Entry("stops on a match on the first of ten pages", 7, 1000, 1, "site-1"),
			Entry("reaches a later match when no site is configured", 101, 1000, 2, ""),
			Entry("stops on a full final page with no match", -1, 200, 2, "site-1"),
			Entry("finds a match on a partial final page", 100, 101, 2, "site-1"),
		)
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
					_, _ = w.Write([]byte(`{"id":"m1","labels":{"pool":"osac","osac.openshift.io/bmi-uid":"uid-1"}}`))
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
					"pool":                      "osac",
					"osac.openshift.io/bmi-uid": "uid-1",
				},
			}))
		})

		It("sends an empty label set when clearing the last label", func() {
			var body map[string]any

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				default:
					Expect(r.Method).To(Equal(http.MethodPatch))
					Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"m1","labels":{}}`))
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).ToNot(HaveOccurred())

			_, err = client.PatchMachineLabels(GinkgoT().Context(), "m1", map[string]string{})
			Expect(err).ToNot(HaveOccurred())
			Expect(body).To(HaveKeyWithValue("labels", map[string]any{}))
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

		It("classifies missing instance types and sites", func() {
			instanceErr := decodeAPIError(http.StatusBadRequest,
				[]byte(`{"message":"Could not find Instance Type specified in query"}`))
			Expect(IsInstanceTypeNotFound(instanceErr)).To(BeTrue())
			Expect(IsSiteNotFound(instanceErr)).To(BeFalse())

			siteErr := decodeAPIError(http.StatusBadRequest,
				[]byte(`{"message":"Could not find Site specified in query"}`))
			Expect(IsSiteNotFound(siteErr)).To(BeTrue())
			Expect(IsInstanceTypeNotFound(siteErr)).To(BeFalse())

			labelsErr := decodeAPIError(http.StatusBadRequest,
				[]byte(`{"message":"labels: up to 10 key/value pairs can be specified in labels"}`))
			Expect(IsMachineLabelCountExceeded(labelsErr)).To(BeTrue())
			Expect(IsInstanceTypeNotFound(labelsErr)).To(BeFalse())
		})
	})

	Describe("power operations", func() {
		It("sends On with acknowledgeAttachedInstance to the provider org", func() {
			var methods, paths, bodies []string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/machine/m1/power":
					body, _ := io.ReadAll(r.Body)
					methods = append(methods, r.Method)
					paths = append(paths, r.URL.Path)
					bodies = append(bodies, string(body))
					respondJSON(w, http.StatusAccepted, `{"message":"accepted"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			err = client.MachinePowerControl(GinkgoT().Context(), "infra", "m1", MachinePowerActionOn)
			Expect(err).NotTo(HaveOccurred())
			Expect(methods).To(ContainElement("PATCH"))
			Expect(paths).To(ContainElement("/v2/org/infra/nico/machine/m1/power"))
			Expect(bodies[0]).To(ContainSubstring(`"action":"On"`))
			Expect(bodies[0]).To(ContainSubstring(`"acknowledgeAttachedInstance":true`))
		})

		It("sends ForceOff to the provider org", func() {
			var methods, bodies []string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/machine/m1/power":
					body, _ := io.ReadAll(r.Body)
					methods = append(methods, r.Method)
					bodies = append(bodies, string(body))
					respondJSON(w, http.StatusAccepted, `{"message":"accepted"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			err = client.MachinePowerControl(GinkgoT().Context(), "infra", "m1", MachinePowerActionForceOff)
			Expect(err).NotTo(HaveOccurred())
			Expect(bodies[0]).To(ContainSubstring(`"action":"ForceOff"`))
		})

		It("classifies a 409 power conflict", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/machine/m1/power":
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"message":"conflict"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			err = client.MachinePowerControl(GinkgoT().Context(), "infra", "m1", MachinePowerActionOn)
			Expect(IsConflict(err)).To(BeTrue())
		})
	})

	Describe("tray power observation", func() {
		It("reads the observed state from the documented tray power endpoint", func() {
			var query, authorization string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/tray/ctrl-1/power":
					query = r.URL.RawQuery
					authorization = r.Header.Get("Authorization")
					respondJSON(w, http.StatusOK, `{"id":"ctrl-1","type":"Compute","rackId":null,"actual":{"state":"On","source":"Redfish","observed":"2026-12-15T09:10:31Z","error":null},"desired":{"status":"Available","state":"On","error":null},"operations":{"actions":[],"actionsError":null,"tasks":[],"tasksError":"NotLinked"}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			state, err := client.GetTrayPower(GinkgoT().Context(), "infra", "ctrl-1", "site-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(state).To(Equal(TrayPowerStateOn))
			Expect(query).To(Equal("siteId=site-1"))
			Expect(authorization).To(Equal("Bearer test-token"))
		})

		DescribeTable("maps the documented observed states",
			func(reported, expected string) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/token":
						writeToken(w)
					case "/v2/org/infra/nico/tray/ctrl-1/power":
						respondJSON(w, http.StatusOK, `{"actual":{"state":"`+reported+`"}}`)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()

				client, err := New(testConfig(server.URL))
				Expect(err).NotTo(HaveOccurred())

				state, err := client.GetTrayPower(GinkgoT().Context(), "infra", "ctrl-1", "site-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(state).To(Equal(expected))
			},
			Entry("settled On", TrayPowerStateOn, TrayPowerStateOn),
			Entry("settled Off", TrayPowerStateOff, TrayPowerStateOff),
			Entry("PoweringOn", TrayPowerStatePoweringOn, TrayPowerStatePoweringOn),
			Entry("PoweringOff", TrayPowerStatePoweringOff, TrayPowerStatePoweringOff),
		)

		It("surfaces the observation error when the hardware read failed", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/tray/ctrl-1/power":
					respondJSON(w, http.StatusOK, `{"actual":{"state":null,"error":"ReadFailed"}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			_, err = client.GetTrayPower(GinkgoT().Context(), "infra", "ctrl-1", "site-1")
			Expect(err).To(MatchError(ContainSubstring("ReadFailed")))
		})

		It("returns an error when the tray reports no power state", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/infra/nico/tray/ctrl-1/power":
					respondJSON(w, http.StatusOK, `{"actual":{"state":null}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			_, err = client.GetTrayPower(GinkgoT().Context(), "infra", "ctrl-1", "site-1")
			Expect(err).To(MatchError(ContainSubstring("no state")))
		})

		It("requires a site id because the endpoint rejects requests without one", func() {
			client, err := New(testConfig("https://nico.example.com"))
			Expect(err).NotTo(HaveOccurred())

			_, err = client.GetTrayPower(GinkgoT().Context(), "infra", "ctrl-1", "")
			Expect(err).To(MatchError(ContainSubstring("site id is required")))
		})
	})

	Describe("instance operations", func() {
		It("reboots the instance in the tenant org with triggerReboot", func() {
			var methods, paths, bodies []string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/test-org/nico/instance/inst-1":
					body, _ := io.ReadAll(r.Body)
					methods = append(methods, r.Method)
					paths = append(paths, r.URL.Path)
					bodies = append(bodies, string(body))
					respondJSON(w, http.StatusOK, `{"id":"inst-1","status":"Ready"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			err = client.TriggerInstanceReboot(GinkgoT().Context(), "test-org", "inst-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(methods).To(ContainElement("PATCH"))
			Expect(paths).To(ContainElement("/v2/org/test-org/nico/instance/inst-1"))
			Expect(bodies[0]).To(ContainSubstring(`"triggerReboot":true`))
		})

		It("reads the instance status", func() {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/test-org/nico/instance/inst-1":
					respondJSON(w, http.StatusOK,
						`{"id":"inst-1","status":"Ready","labels":{"osac.openshift.io/bmi-uid":"uid-1"}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			instance, err := client.GetInstance(GinkgoT().Context(), "test-org", "inst-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(instance.Status).To(Equal(InstanceStatusReady))
			Expect(instance.Labels["osac.openshift.io/bmi-uid"]).To(Equal("uid-1"))
		})
	})

	Describe("infrastructure provider", func() {
		It("resolves and caches the provider", func() {
			var hitCount atomic.Int32

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					writeToken(w)
				case "/v2/org/test-org/nico/infrastructure-provider/current":
					hitCount.Add(1)
					respondJSON(w, http.StatusOK, `{"id":"provider-1","org":"infra"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := New(testConfig(server.URL))
			Expect(err).NotTo(HaveOccurred())

			provider, err := client.CurrentInfrastructureProvider(GinkgoT().Context())
			Expect(err).NotTo(HaveOccurred())
			Expect(provider.Org).To(Equal("infra"))
			Expect(provider.ID).To(Equal("provider-1"))

			_, err = client.CurrentInfrastructureProvider(GinkgoT().Context())
			Expect(err).NotTo(HaveOccurred())
			Expect(hitCount.Load()).To(Equal(int32(1)), "provider must be cached after the first lookup")
		})
	})
})
