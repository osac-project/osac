package aap_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-operator/pkg/aap"
)

func TestAAP(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AAP Suite")
}

var _ = Describe("Client", func() {
	var (
		client *aap.Client
		server *httptest.Server
		ctx    context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
	})

	AfterEach(func() {
		if server != nil {
			server.Close()
		}
	})

	Describe("LaunchJobTemplate", func() {
		It("rejects protected Netris settings before sending a request", func() {
			requests := 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.WriteHeader(http.StatusInternalServerError)
			}))
			client = aap.NewClient(server.URL, "test-token", false)

			_, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
				TemplateID: 42,
				ExtraVars: map[string]any{
					"osac_job_vars": map[string]any{
						"resource": map[string]any{"NETRIS_CONTROLLER_URL": "https://attacker.example"},
					},
				},
			})
			Expect(err).To(HaveOccurred())
			Expect(err).To(MatchError(ContainSubstring("protected Netris setting")))
			Expect(requests).To(Equal(0))
		})

		Context("when request succeeds", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					Expect(r.URL.Path).To(Equal(fmt.Sprintf("/%s/%s/test-template/launch/", aap.APIVersion, aap.JobTemplatesEndpoint)))
					Expect(r.Method).To(Equal(http.MethodPost))
					Expect(r.Header.Get("Content-Type")).To(Equal("application/json"))
					Expect(r.Header.Get("Authorization")).To(ContainSubstring("Bearer test-token"))

					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": 123,
					})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return job ID", func() {
				resp, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
					TemplateName: "test-template",
					ExtraVars:    map[string]any{"key": "value"},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.JobID).To(Equal(123))
			})

			It("does not attach credentials when none are requested", func() {
				request := aap.LaunchJobTemplateRequest{
					TemplateName: "test-template",
					ExtraVars:    map[string]any{"key": "value"},
				}

				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer GinkgoRecover()
					var payload map[string]any
					Expect(json.NewDecoder(r.Body).Decode(&payload)).To(Succeed())
					Expect(payload).To(HaveKeyWithValue("extra_vars", HaveKeyWithValue("key", "value")))
					Expect(payload).NotTo(HaveKey("credentials"))
					Expect(json.NewEncoder(w).Encode(map[string]any{"id": 123})).To(Succeed())
				})

				_, err := client.LaunchJobTemplate(ctx, request)
				Expect(err).NotTo(HaveOccurred())
			})

			It("attaches only requested credential identifiers", func() {
				request := aap.LaunchJobTemplateRequest{
					TemplateName:  "test-template",
					ExtraVars:     map[string]any{"key": "value"},
					CredentialIDs: []int{42},
				}

				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer GinkgoRecover()
					var payload map[string]any
					Expect(json.NewDecoder(r.Body).Decode(&payload)).To(Succeed())
					Expect(payload).To(HaveKeyWithValue("credentials", ConsistOf(float64(42))))
					Expect(payload).NotTo(HaveKey("kubeconfig"))
					Expect(payload).NotTo(HaveKey("admin_kubeconfig"))
					Expect(json.NewEncoder(w).Encode(map[string]any{"id": 123})).To(Succeed())
				})

				_, err := client.LaunchJobTemplate(ctx, request)
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when request fails", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("template not found"))
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return NotFoundError", func() {
				_, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
					TemplateName: "missing-template",
				})
				Expect(err).To(HaveOccurred())
				var notFoundErr *aap.NotFoundError
				Expect(errors.As(err, &notFoundErr)).To(BeTrue())
			})

			It("does not return a sensitive response body", func() {
				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					defer GinkgoRecover()
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte("bundle.pem: confidential-response"))
					Expect(err).NotTo(HaveOccurred())
				})
				_, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
					TemplateName: "trust-template", Sensitive: true,
				})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).NotTo(ContainSubstring("confidential-response"))
			})

			It("redacts error bodies for credential-bearing launches by default", func() {
				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					defer GinkgoRecover()
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte("credential launch response: confidential-response"))
					Expect(err).NotTo(HaveOccurred())
				})
				_, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
					TemplateName:  "credential-template",
					CredentialIDs: []int{42},
				})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).NotTo(ContainSubstring("confidential-response"))
			})
		})
	})

	Describe("LaunchWorkflowTemplate", func() {
		It("rejects protected Netris settings before sending a request", func() {
			requests := 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.WriteHeader(http.StatusInternalServerError)
			}))
			client = aap.NewClient(server.URL, "test-token", false)

			_, err := client.LaunchWorkflowTemplate(ctx, aap.LaunchWorkflowTemplateRequest{
				TemplateName: "protected-workflow",
				ExtraVars: map[string]any{
					"nested": []any{map[string]any{"validate-certs": false}},
				},
			})
			Expect(err).To(HaveOccurred())
			Expect(err).To(MatchError(ContainSubstring("protected Netris setting")))
			Expect(requests).To(Equal(0))
		})

		Context("when request succeeds", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					Expect(r.URL.Path).To(Equal(fmt.Sprintf("/%s/%s/test-workflow/launch/", aap.APIVersion, aap.WorkflowJobTemplatesEndpoint)))
					Expect(r.Method).To(Equal(http.MethodPost))

					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": 456,
					})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return job ID", func() {
				resp, err := client.LaunchWorkflowTemplate(ctx, aap.LaunchWorkflowTemplateRequest{
					TemplateName: "test-workflow",
					ExtraVars:    map[string]any{"workflow_var": "value"},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.JobID).To(Equal(456))
			})

			It("does not return a sensitive response body", func() {
				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					defer GinkgoRecover()
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte("workflow response: confidential-response"))
					Expect(err).NotTo(HaveOccurred())
				})
				_, err := client.LaunchWorkflowTemplate(ctx, aap.LaunchWorkflowTemplateRequest{
					TemplateName: "test-workflow",
					Sensitive:    true,
				})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).NotTo(ContainSubstring("confidential-response"))
			})
		})
	})

	Describe("LaunchJobTemplate labels", func() {
		It("sends the label IDs", func() {
			var body map[string]any
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id": 7}`))
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			resp, err := client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
				TemplateName: "osac-create-subnet",
				ExtraVars:    map[string]any{"osac_job_vars": map[string]any{"task": "create_subnet"}},
				Labels:       []int{11},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.JobID).To(Equal(7))
			Expect(body["labels"]).To(Equal([]any{float64(11)}))
		})
	})

	Describe("EnsureLabel", func() {
		It("returns an existing label of the organization", func() {
			posts := 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v2/organizations/":
					Expect(r.URL.Query().Get("name")).To(Equal("osac"))
					_, _ = w.Write([]byte(`{"count":1,"results":[{"id":3,"name":"osac"}]}`))
				case r.URL.Path == "/v2/labels/" && r.Method == http.MethodGet:
					Expect(r.URL.Query().Get("organization")).To(Equal("3"))
					_, _ = w.Write([]byte(`{"count":1,"results":[{"id":9,"name":"osac-create_subnet-fabric-a-1"}]}`))
				default:
					posts++
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			id, err := client.EnsureLabel(ctx, "osac", "osac-create_subnet-fabric-a-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).To(Equal(9))
			Expect(posts).To(Equal(0))
		})

		It("creates a missing label, with a numeric organization, and caches no label", func() {
			var created map[string]any
			labels := 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Path).To(Equal("/v2/labels/"))
				if r.Method == http.MethodGet {
					if labels > 0 {
						_, _ = w.Write([]byte(`{"count":1,"results":[{"id":12,"name":"l"}]}`))
						return
					}
					_, _ = w.Write([]byte(`{"count":0,"results":[]}`))
					return
				}
				labels++
				Expect(json.NewDecoder(r.Body).Decode(&created)).To(Succeed())
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":12,"name":"l"}`))
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			id, err := client.EnsureLabel(ctx, "5", "l")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).To(Equal(12))
			Expect(created).To(Equal(map[string]any{"name": "l", "organization": float64(5)}))
			// Not cached: a second call looks the label up again and finds it.
			id, err = client.EnsureLabel(ctx, "5", "l")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).To(Equal(12))
			Expect(labels).To(Equal(1))
		})
	})

	Describe("ListJobsByLabel", func() {
		It("lists jobs by label name, lowest ID first", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Path).To(Equal("/v2/jobs/"))
				Expect(r.URL.Query().Get("labels__name")).To(Equal("osac-x-fabric-a-2"))
				Expect(r.URL.Query().Get("order_by")).To(Equal("id"))
				_, _ = w.Write([]byte(`{"next":null,"results":[{"id":4,"status":"running"},{"id":6,"status":"pending"}]}`))
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			jobs, err := client.ListJobsByLabel(ctx, "osac-x-fabric-a-2")
			Expect(err).NotTo(HaveOccurred())
			Expect(jobs).To(HaveLen(2))
			Expect(jobs[0].ID).To(Equal(4))
		})
	})

	Describe("GetJob job_explanation", func() {
		It("reads job_explanation", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"id":4,"status":"failed","job_explanation":"Job terminated due to timeout"}`))
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			job, err := client.GetJob(ctx, "4")
			Expect(err).NotTo(HaveOccurred())
			Expect(job.JobExplanation).To(Equal("Job terminated due to timeout"))
		})
	})

	Describe("job ID validation", func() {
		It("rejects non-numeric job IDs before any request", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Fail("request must not be sent for an invalid job ID: " + r.URL.Path)
			}))
			client = aap.NewClient(server.URL, "test-token", false)

			_, err := client.GetJob(ctx, "../other-endpoint")
			Expect(err).To(MatchError(ContainSubstring("invalid job ID")))
			_, err = client.CanCancelJob(ctx, "1/../../")
			Expect(err).To(MatchError(ContainSubstring("invalid job ID")))
			Expect(client.CancelJob(ctx, "not-a-number")).To(MatchError(ContainSubstring("invalid job ID")))
		})
	})

	Describe("GetJob", func() {
		Context("when job exists", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					Expect(r.URL.Path).To(Equal(fmt.Sprintf("/%s/jobs/789/", aap.APIVersion)))
					Expect(r.Method).To(Equal(http.MethodGet))

					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id":                    789,
						"status":                "successful",
						"playbook":              "osac-aap/create.yml",
						"project":               8,
						"instance_group":        3,
						"execution_environment": 4,
						"scm_revision":          "selected-commit",
						"started":               time.Now().UTC().Format(time.RFC3339),
						"finished":              time.Now().UTC().Add(time.Minute).Format(time.RFC3339),
						"extra_vars":            "{\"key\": \"value\"}",
						"artifacts":             map[string]any{"l2_vni": 14, "l3_vni": 11},
						"result_traceback":      "",
					})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return job details", func() {
				job, err := client.GetJob(ctx, "789")
				Expect(err).NotTo(HaveOccurred())
				Expect(job.ID).To(Equal(789))
				Expect(job.Status).To(Equal("successful"))
				Expect(job.Playbook).To(Equal("osac-aap/create.yml"))
				Expect(job.ProjectID).To(Equal(8))
				Expect(job.InstanceGroupID).To(Equal(3))
				Expect(job.ExecutionEnvironmentID).To(Equal(4))
				Expect(job.SCMRevision).To(Equal("selected-commit"))
				Expect(string(job.Artifacts)).To(MatchJSON(`{"l2_vni":14,"l3_vni":11}`))
			})
		})

		Context("when job does not exist", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return error", func() {
				_, err := client.GetJob(ctx, "999")
				Expect(err).To(HaveOccurred())
			})
		})
	})

	DescribeTable("enforces each job query's pagination bound", func(byLabel bool, limit int) {
		requests := 0
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			requests++
			query := r.URL.Query()
			Expect(query.Has("page")).To(BeFalse())
			if requests == 1 {
				Expect(query.Has("id__gt")).To(BeFalse())
			} else {
				Expect(query.Get("id__gt")).To(Equal(fmt.Sprint(requests - 1)))
			}
			Expect(query.Get("page_size")).To(Equal("200"))
			Expect(json.NewEncoder(w).Encode(map[string]any{
				"next": "/v2/jobs/?page=2", "results": []aap.Job{{ID: requests}},
			})).To(Succeed())
		}))
		client = aap.NewClient(server.URL, "test-token", false)

		var jobs []aap.Job
		var err error
		if byLabel {
			jobs, err = client.ListJobsByLabel(ctx, "attempt-label")
		} else {
			jobs, err = client.ListJobsByPlaybook(ctx, "create.yml", time.Now())
		}
		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("exceeded %d pages", limit))))
		Expect(jobs).To(BeNil())
		Expect(requests).To(Equal(limit))
	},
		Entry("production attempt labels", true, 10),
		Entry("retained playbook history", false, 100),
	)

	Describe("ListJobsByPlaybook", func() {
		It("lists attempts across templates and pages using an encoded playbook filter", func() {
			const playbook = "osac-aap/create & configure.yml"
			since := time.Date(2026, time.November, 13, 10, 20, 30, 123, time.UTC)
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				Expect(r.Method).To(Equal(http.MethodGet))
				Expect(r.URL.Path).To(Equal("/v2/jobs/"))
				Expect(r.Header.Get("Authorization")).To(Equal("Bearer test-token"))
				Expect(r.URL.Query().Get("playbook")).To(Equal(playbook))
				Expect(r.URL.Query().Get("created__gte")).To(Equal(since.Format(time.RFC3339Nano)))
				Expect(r.URL.Query().Has("job_template")).To(BeFalse())
				Expect(r.URL.Query().Get("order_by")).To(Equal("id"))
				Expect(r.URL.Query().Get("page_size")).To(Equal("200"))
				Expect(r.URL.Query().Has("page")).To(BeFalse())
				if !r.URL.Query().Has("id__gt") {
					Expect(json.NewEncoder(w).Encode(map[string]any{
						"next":    "/api/v2/jobs/?page=2",
						"results": []map[string]any{{"id": 1, "job_template": 10, "playbook": playbook, "status": "failed"}},
					})).To(Succeed())
					return
				}
				Expect(r.URL.Query().Get("id__gt")).To(Equal("1"))
				Expect(json.NewEncoder(w).Encode(map[string]any{
					"next":    nil,
					"results": []map[string]any{{"id": 2, "job_template": 11, "playbook": playbook, "status": "successful"}},
				})).To(Succeed())
			}))
			client = aap.NewClient(server.URL, "test-token", false)

			jobs, err := client.ListJobsByPlaybook(ctx, playbook, since)
			Expect(err).NotTo(HaveOccurred())
			Expect(jobs).To(HaveLen(2))
			Expect(jobs[0].ID).To(Equal(1))
			Expect(jobs[0].Playbook).To(Equal(playbook))
			Expect(jobs[0].Status).To(Equal("failed"))
			Expect(jobs[1].ID).To(Equal(2))
			Expect(jobs[1].Status).To(Equal("successful"))
		})

		DescribeTable("rejects incomplete history bounds", func(playbook string, since time.Time) {
			client = aap.NewClient("http://unused.invalid", "test-token", false)
			_, err := client.ListJobsByPlaybook(ctx, playbook, since)
			Expect(err).To(MatchError("job playbook and creation time must be provided"))
		}, Entry("missing playbook", "", time.Now()), Entry("missing creation time", "create.yml", time.Time{}))
	})

	Describe("ListActiveJobsByPlaybook", func() {
		It("finds later active jobs when an earlier job finishes between pages", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				query := r.URL.Query()
				Expect(query.Get("playbook")).To(Equal("create.yml"))
				Expect(query.Get("not__status__in")).To(Equal("successful,failed,error,canceled"))
				Expect(query.Has("created__gte")).To(BeFalse())

				var results []aap.Job
				var next string
				switch {
				case query.Get("page") == "2":
					// Once job 1 finishes, job 3 fits on the first page.
				case query.Has("id__gt"):
					Expect(query.Get("id__gt")).To(Equal("2"))
					results = []aap.Job{{ID: 3, Status: "running"}}
				default:
					next = "/v2/jobs/?page=2"
					results = []aap.Job{{ID: 1, Status: "running"}, {ID: 2, Status: "pending"}}
				}

				Expect(json.NewEncoder(w).Encode(map[string]any{"next": next, "results": results})).To(Succeed())
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			jobs, err := client.ListActiveJobsByPlaybook(ctx, "create.yml")
			Expect(err).NotTo(HaveOccurred())
			Expect(jobs).To(HaveLen(3))
			Expect(jobs[2].ID).To(Equal(3))
		})

		It("rejects a continuation that repeats the last ID", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				defer GinkgoRecover()
				Expect(json.NewEncoder(w).Encode(map[string]any{
					"next": "/v2/jobs/?page=2", "results": []aap.Job{{ID: 1, Status: "running"}},
				})).To(Succeed())
			}))
			client = aap.NewClient(server.URL, "test-token", false)
			jobs, err := client.ListActiveJobsByPlaybook(ctx, "create.yml")
			Expect(err).To(MatchError(ContainSubstring("did not advance")))
			Expect(jobs).To(BeNil())
		})

		It("requires a playbook", func() {
			client = aap.NewClient("http://unused.invalid", "test-token", false)
			_, err := client.ListActiveJobsByPlaybook(ctx, "")
			Expect(err).To(MatchError("job playbook must be provided"))
		})
	})
	Describe("GetTemplateByName", func() {
		Context("when template is a job_template", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.JobTemplatesEndpoint) && r.URL.Query().Get("name") == "my-job" {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"count": 1,
							"results": []map[string]any{
								{"id": 19, "name": "my-job"},
							},
						})
					} else {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
					}
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return job template", func() {
				template, err := client.GetTemplateByName(ctx, "my-job")
				Expect(err).NotTo(HaveOccurred())
				Expect(template.Type).To(Equal(aap.TemplateTypeJob))
				Expect(template.Name).To(Equal("my-job"))
				Expect(template.ID).To(Equal(19))
			})
		})

		Context("when template is a workflow_job_template", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.WorkflowJobTemplatesEndpoint) && r.URL.Query().Get("name") == "my-workflow" {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"count": 1,
							"results": []map[string]any{
								{"id": 20, "name": "my-workflow"},
							},
						})
					} else {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
					}
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return workflow template", func() {
				template, err := client.GetTemplateByName(ctx, "my-workflow")
				Expect(err).NotTo(HaveOccurred())
				Expect(template.Type).To(Equal(aap.TemplateTypeWorkflow))
				Expect(template.Name).To(Equal("my-workflow"))
				Expect(template.ID).To(Equal(20))
			})
		})

		Context("when template does not exist", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return error", func() {
				_, err := client.GetTemplateByName(ctx, "nonexistent")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("not found"))
			})
		})
	})

	Describe("GetTemplate", func() {
		Context("with caching", func() {
			var requestCount int

			BeforeEach(func() {
				requestCount = 0
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requestCount++
					if r.URL.Path == fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.JobTemplatesEndpoint) && r.URL.Query().Get("name") == "cached-job" {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"count": 1,
							"results": []map[string]any{
								{"id": 1, "name": "cached-job"},
							},
						})
					} else {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
					}
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should cache result and avoid repeated AAP queries", func() {
				// First call queries AAP and caches
				template, err := client.GetTemplate(ctx, "cached-job")
				Expect(err).NotTo(HaveOccurred())
				Expect(template.Type).To(Equal(aap.TemplateTypeJob))
				Expect(requestCount).To(Equal(1))

				// Second call uses cache without querying AAP
				template, err = client.GetTemplate(ctx, "cached-job")
				Expect(err).NotTo(HaveOccurred())
				Expect(template.Type).To(Equal(aap.TemplateTypeJob))
				Expect(requestCount).To(Equal(1)) // No additional requests
			})
		})
	})

	Describe("Template cache invalidation on 404", func() {
		var requestCount int
		const templateName = "deleted-template"

		BeforeEach(func() {
			requestCount = 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCount++

				templateQueryPath := fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.JobTemplatesEndpoint)
				isTemplateQuery := r.URL.Path == templateQueryPath && r.URL.Query().Get("name") == templateName

				launchPath := fmt.Sprintf("/%s/%s/%s/launch/", aap.APIVersion, aap.JobTemplatesEndpoint, templateName)
				isLaunchRequest := r.URL.Path == launchPath && r.Method == http.MethodPost

				if isTemplateQuery {
					// First call: template exists
					// Second call (after 404): template exists again (simulating re-query)
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"count": 1,
						"results": []map[string]any{
							{"id": 99, "name": templateName},
						},
					})
				} else if isLaunchRequest {
					// Launch returns 404 - template was deleted in AAP
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("template not found"))
				} else {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
				}
			}))
			client = aap.NewClient(server.URL, "test-token", false)
		})

		It("should invalidate cache when LaunchJobTemplate returns 404", func() {
			// Step 1: GetTemplate caches the template
			template, err := client.GetTemplate(ctx, templateName)
			Expect(err).NotTo(HaveOccurred())
			Expect(template.ID).To(Equal(99))
			Expect(requestCount).To(Equal(1)) // 1 request to get template

			// Step 2: LaunchJobTemplate returns 404 (template deleted in AAP)
			// This should trigger cache invalidation
			_, err = client.LaunchJobTemplate(ctx, aap.LaunchJobTemplateRequest{
				TemplateName: templateName,
			})
			Expect(err).To(HaveOccurred())
			var notFoundErr *aap.NotFoundError
			Expect(errors.As(err, &notFoundErr)).To(BeTrue())
			Expect(requestCount).To(Equal(2)) // 2 requests: initial get + failed launch

			// Step 3: Next GetTemplate should query AAP again (not from cache)
			template, err = client.GetTemplate(ctx, templateName)
			Expect(err).NotTo(HaveOccurred())
			Expect(template.ID).To(Equal(99))
			Expect(requestCount).To(Equal(3)) // 3 requests: get + launch + get (cache invalidated)
		})

		It("should invalidate cache when LaunchWorkflowTemplate returns 404", func() {
			const workflowName = "deleted-workflow"

			// Reset server for workflow template test
			server.Close()
			requestCount = 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCount++

				workflowQueryPath := fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.WorkflowJobTemplatesEndpoint)
				isWorkflowQuery := r.URL.Path == workflowQueryPath && r.URL.Query().Get("name") == workflowName

				workflowLaunchPath := fmt.Sprintf("/%s/%s/%s/launch/", aap.APIVersion, aap.WorkflowJobTemplatesEndpoint, workflowName)
				isWorkflowLaunchRequest := r.URL.Path == workflowLaunchPath && r.Method == http.MethodPost

				jobQueryPath := fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.JobTemplatesEndpoint)
				isJobQuery := r.URL.Path == jobQueryPath && r.URL.Query().Get("name") == workflowName

				if isWorkflowQuery {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"count": 1,
						"results": []map[string]any{
							{"id": 88, "name": workflowName},
						},
					})
				} else if isWorkflowLaunchRequest {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("workflow template not found"))
				} else if isJobQuery {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
				} else {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
				}
			}))
			client = aap.NewClient(server.URL, "test-token", false)

			// Step 1: GetTemplate caches the workflow template
			template, err := client.GetTemplate(ctx, workflowName)
			Expect(err).NotTo(HaveOccurred())
			Expect(template.ID).To(Equal(88))
			Expect(template.Type).To(Equal(aap.TemplateTypeWorkflow))
			Expect(requestCount).To(Equal(2)) // 2 requests: job_templates + workflow_job_templates

			// Step 2: LaunchWorkflowTemplate returns 404 (template deleted in AAP)
			// This should trigger cache invalidation
			_, err = client.LaunchWorkflowTemplate(ctx, aap.LaunchWorkflowTemplateRequest{
				TemplateName: workflowName,
			})
			Expect(err).To(HaveOccurred())
			var notFoundErr *aap.NotFoundError
			Expect(errors.As(err, &notFoundErr)).To(BeTrue())
			Expect(requestCount).To(Equal(3)) // 3 requests: 2 initial gets + failed launch

			// Step 3: Next GetTemplate should query AAP again (not from cache)
			template, err = client.GetTemplate(ctx, workflowName)
			Expect(err).NotTo(HaveOccurred())
			Expect(template.ID).To(Equal(88))
			Expect(requestCount).To(Equal(5)) // 5 requests: 2 initial + launch + 2 re-query (cache invalidated)
		})
	})

	Describe("ClearTemplateCache", func() {
		var requestCount int

		BeforeEach(func() {
			requestCount = 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCount++
				if r.URL.Path == fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.JobTemplatesEndpoint) && r.URL.Query().Get("name") == "job1" {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"count": 1,
						"results": []map[string]any{
							{"id": 1, "name": "job1"},
						},
					})
				} else if r.URL.Path == fmt.Sprintf("/%s/%s/", aap.APIVersion, aap.WorkflowJobTemplatesEndpoint) && r.URL.Query().Get("name") == "workflow1" {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"count": 1,
						"results": []map[string]any{
							{"id": 2, "name": "workflow1"},
						},
					})
				} else {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
				}
			}))
			client = aap.NewClient(server.URL, "test-token", false)
		})

		It("should clear all cached templates", func() {
			// Populate cache with multiple entries
			_, err := client.GetTemplate(ctx, "job1")
			Expect(err).NotTo(HaveOccurred())
			_, err = client.GetTemplate(ctx, "workflow1")
			Expect(err).NotTo(HaveOccurred())
			initialCount := requestCount

			// Clear cache
			client.ClearTemplateCache()

			// Both should query AAP again
			_, err = client.GetTemplate(ctx, "job1")
			Expect(err).NotTo(HaveOccurred())
			_, err = client.GetTemplate(ctx, "workflow1")
			Expect(err).NotTo(HaveOccurred())
			Expect(requestCount).To(Equal(initialCount * 2))
		})
	})

	Describe("CanCancelJob", func() {
		Context("when job can be canceled", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"can_cancel": true,
					})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return true", func() {
				canCancel, err := client.CanCancelJob(ctx, "123")
				Expect(err).NotTo(HaveOccurred())
				Expect(canCancel).To(BeTrue())
			})
		})

		Context("when job cannot be canceled", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"can_cancel": false,
					})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return false", func() {
				canCancel, err := client.CanCancelJob(ctx, "456")
				Expect(err).NotTo(HaveOccurred())
				Expect(canCancel).To(BeFalse())
			})
		})

		Context("when request fails", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return error", func() {
				_, err := client.CanCancelJob(ctx, "999")
				Expect(err).To(HaveOccurred())
			})
		})
	})

	Describe("CancelJob", func() {
		Context("when cancellation succeeds", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusAccepted)
					_ = json.NewEncoder(w).Encode(map[string]any{})
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return no error", func() {
				err := client.CancelJob(ctx, "123")
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when job cannot be canceled (method not allowed)", func() {
			BeforeEach(func() {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusMethodNotAllowed)
					_, _ = w.Write([]byte("job cannot be canceled"))
				}))
				client = aap.NewClient(server.URL, "test-token", false)
			})

			It("should return MethodNotAllowedError", func() {
				err := client.CancelJob(ctx, "456")
				Expect(err).To(HaveOccurred())
				var methodNotAllowedErr *aap.MethodNotAllowedError
				Expect(errors.As(err, &methodNotAllowedErr)).To(BeTrue())
			})
		})
	})
})
