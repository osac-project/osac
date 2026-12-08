// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package awx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

var _ = DescribeTable("Failed attempts overlap", func(jobs []aap.Job, expected bool) {
	Expect(FailedAttemptsOverlap(jobs)).To(Equal(expected))
},
	Entry("requires a failed attempt", []aap.Job{
		testAWXAttempt(1, "successful", 100, 150),
		testAWXAttempt(2, "successful", 110, 160),
	}, false),
	Entry("rejects empty history", []aap.Job(nil), false),
	Entry("rejects a single failure", []aap.Job{testAWXAttempt(1, "failed", 100, 150)}, false),
	Entry("matches an earlier failed attempt", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 110, 160),
	}, true),
	Entry("matches a later failed attempt", []aap.Job{
		testAWXAttempt(1, "successful", 100, 160),
		testAWXAttempt(2, "failed", 110, 150),
	}, true),
	Entry("matches overlapping failures", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "failed", 110, 160),
	}, true),
	Entry("matches an overlapping running attempt", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "running", 110, 0),
	}, true),
	Entry("matches a running attempt that started first", []aap.Job{
		testAWXAttempt(1, "running", 100, 0),
		testAWXAttempt(2, "failed", 110, 150),
	}, true),
	Entry("accepts a later successful retry after an overlapping failure", []aap.Job{
		testAWXAttempt(1, "successful", 100, 160),
		testAWXAttempt(2, "failed", 110, 150),
		testAWXAttempt(3, "successful", 200, 250),
	}, true),
	Entry("rejects a sequential retry", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 160, 200),
	}, false),
	Entry("rejects attempts touching at their endpoints", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 150, 200),
	}, false),
	Entry("rejects a peer that finished before the failure started", []aap.Job{
		testAWXAttempt(1, "successful", 10, 50),
		testAWXAttempt(2, "failed", 100, 150),
	}, false),
	Entry("rejects an additional independent failure", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 110, 160),
		testAWXAttempt(3, "failed", 200, 250),
	}, false),
	Entry("rejects a missing failure start", []aap.Job{
		testAWXAttempt(1, "failed", 0, 150),
		testAWXAttempt(2, "successful", 110, 160),
	}, false),
	Entry("rejects a missing failure finish", []aap.Job{
		testAWXAttempt(1, "failed", 100, 0),
		testAWXAttempt(2, "successful", 110, 160),
	}, false),
	Entry("rejects a missing peer start", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "running", 0, 0),
	}, false),
	Entry("rejects a missing terminal peer finish", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 110, 0),
	}, false),
	Entry("rejects a waiting peer with an open end", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "waiting", 110, 0),
	}, false),
	Entry("rejects a reversed failure interval", []aap.Job{
		testAWXAttempt(1, "failed", 150, 100),
		testAWXAttempt(2, "successful", 90, 200),
	}, false),
	Entry("rejects a reversed peer interval", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 130, 110),
	}, false),
	Entry("rejects errors alongside an overlapping failure", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 110, 160),
		testAWXAttempt(3, "error", 120, 170),
	}, false),
	Entry("rejects cancellations alongside an overlapping failure", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(2, "successful", 110, 160),
		testAWXAttempt(3, "canceled", 120, 170),
	}, false),
	Entry("requires distinct job identities", []aap.Job{
		testAWXAttempt(1, "failed", 100, 150),
		testAWXAttempt(1, "successful", 110, 160),
	}, false),
)

var _ = DescribeTable("Failed attempts overlap while queued",
	func(earlierCreated, failedCreated int, earlierStatus, additionalStatus string, expected bool) {
		jobs := []aap.Job{
			testAWXAttempt(1, earlierStatus, 110, 200),
			testAWXAttempt(2, "failed", 210, 220),
		}

		for i, created := range []int{earlierCreated, failedCreated} {
			if created != 0 {
				jobs[i].Created = time.Unix(int64(created), 0)
			}
		}

		if additionalStatus != "" {
			jobs = append(jobs, testAWXAttempt(3, additionalStatus, 300, 350))
		}

		Expect(FailedAttemptsOverlap(jobs)).To(Equal(expected))
	},
	Entry("matches a queued duplicate executing after an earlier success", 100, 101, "successful", "", true),
	Entry("matches submission while the earlier job executes", 100, 150, "successful", "", true),
	Entry("rejects submission after the earlier job finishes", 100, 201, "successful", "", false),
	Entry("rejects submission exactly when the earlier job finishes", 100, 200, "successful", "", false),
	Entry("rejects a missing earlier submission time", 0, 101, "successful", "", false),
	Entry("rejects a missing failed submission time", 100, 0, "successful", "", false),
	Entry("rejects an earlier submission after its execution starts", 120, 150, "successful", "", false),
	Entry("rejects a failed submission after its execution starts", 100, 211, "successful", "", false),
	Entry("rejects reversed submission order", 100, 99, "successful", "", false),
	Entry("rejects equal submission times", 100, 100, "successful", "", false),
	Entry("rejects an earlier failed attempt", 100, 101, "failed", "", false),
	Entry("rejects a retry after an earlier failure", 100, 201, "failed", "", false),
	Entry("rejects an additional independent failure", 100, 101, "successful", "failed", false),
	Entry("rejects an additional error", 100, 101, "successful", "error", false),
	Entry("rejects an additional cancellation", 100, 101, "successful", "canceled", false),
)

var _ = Describe("AWX job observation", func() {
	const playbook = "osac-aap/create.yml"

	It("retains native job submission times after resource correlation", func(ctx SpecContext) {
		submitted := time.Unix(1_700_000_000, 0).UTC()
		job := testAWXJob(7, "successful", "uid", "osac", "tenant", playbook)
		installation := &Installation{Client: testAWXClient(func(w http.ResponseWriter, r *http.Request) {
			Expect(r.URL.Path).To(Equal("/api/v2/jobs/"))
			Expect(json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{
					"id": job.ID, "status": job.Status, "playbook": job.Playbook,
					"extra_vars": job.ExtraVars, "created": submitted.Format(time.RFC3339Nano),
				}},
				"next": nil,
			})).To(Succeed())
		})}
		resource := &metav1.ObjectMeta{
			UID: "uid", Namespace: "osac", CreationTimestamp: metav1.NewTime(submitted.Add(-time.Second)),
			Annotations: map[string]string{harness.TenantAnnotation: "tenant"},
		}

		jobs, err := installation.JobsForResource(ctx, resource, playbook)
		Expect(err).NotTo(HaveOccurred())
		Expect(jobs).To(HaveLen(1))
		Expect(jobs[0].Created).To(Equal(submitted))
	})

	It("captures worker Pods through the dedicated watch client and stops its watch on Close", func(ctx SpecContext) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "execution", Namespace: "osac", UID: "execution",
				Labels: map[string]string{"ansible-awx-job-id": "7"},
			},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "worker", ImageID: "retained-image"}}},
		}
		events := watch.NewRaceFreeFake()
		DeferCleanup(events.Stop)

		kube := kubefake.NewClientset()
		kube.PrependWatchReactor("pods", func(action ktesting.Action) (bool, watch.Interface, error) {
			defer GinkgoRecover()

			Expect(action.GetNamespace()).To(Equal(pod.Namespace))
			Expect(action.(ktesting.WatchAction).GetWatchRestrictions().Labels.String()).To(Equal("ansible-awx-job-id"))

			return true, events, nil
		})
		observer, err := ObserveJobPods(ctx, &harness.Environment{Namespace: "osac", WatchKube: kube})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(observer.Close)

		events.Add(pod)
		Eventually(ctx, func() (*corev1.Pod, error) { return observer.podForJob("7") }).
			WithTimeout(2 * time.Second).Should(Equal(pod))
		observer.Close()
		Expect(events.IsStopped()).To(BeTrue())
	})

	DescribeTable("finds all attempts for the original resource",
		func(ctx SpecContext, buildJobs func() []aap.Job, wantIDs []int, wantError string) {
			By("serving retained jobs through the shared AAP client")

			jobs := buildJobs()
			created := metav1.Now()
			installation := &Installation{Client: testAWXClient(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Path).To(Equal("/api/v2/jobs/"))
				Expect(r.URL.Query().Get("playbook")).To(Equal(playbook))
				Expect(r.URL.Query().Get("created__gte")).To(Equal(created.UTC().Format(time.RFC3339Nano)))
				Expect(r.Header.Get("Authorization")).To(Equal("Bearer installed-token"))
				Expect(json.NewEncoder(w).Encode(map[string]any{"results": jobs, "next": nil})).To(Succeed())
			})}

			By("selecting attempts by UID, namespace, tenant and playbook")

			resource := &metav1.ObjectMeta{
				UID:               "uid",
				CreationTimestamp: created,
				Namespace:         "osac",
				Annotations:       map[string]string{harness.TenantAnnotation: "tenant"},
			}

			observed, err := installation.JobsForResource(ctx, resource, playbook)
			if wantError != "" {
				Expect(err).To(MatchError(ContainSubstring(wantError)))
				return
			}

			Expect(err).NotTo(HaveOccurred())

			var ids []int

			for _, job := range observed {
				ids = append(ids, job.ID)
			}

			Expect(ids).To(Equal(wantIDs))
		},
		Entry("retains every attempt in submission order", func() []aap.Job {
			return []aap.Job{
				testAWXJob(5, "pending", "uid", "osac", "tenant", playbook),
				testAWXJob(4, "successful", "uid", "osac", "tenant", playbook),
				testAWXJob(3, "canceled", "uid", "osac", "tenant", playbook),
				testAWXJob(2, "error", "uid", "osac", "tenant", playbook),
				testAWXJob(1, "failed", "uid", "osac", "tenant", playbook),
			}
		}, []int{1, 2, 3, 4, 5}, ""),
		Entry("excludes replacement resources and other playbooks", func() []aap.Job {
			return []aap.Job{
				testAWXJob(1, "successful", "replacement", "osac", "tenant", playbook),
				testAWXJob(2, "successful", "uid", "osac", "tenant", "delete.yml"),
				testAWXJob(3, "successful", "uid", "osac", "tenant", playbook),
			}
		}, []int{3}, ""),
		Entry("rejects another namespace", func() []aap.Job {
			return []aap.Job{testAWXJob(1, "successful", "uid", "other", "tenant", playbook)}
		}, []int(nil), "inconsistent resource scope"),
		Entry("rejects another tenant", func() []aap.Job {
			return []aap.Job{testAWXJob(1, "successful", "uid", "osac", "other", playbook)}
		}, []int(nil), "inconsistent resource scope"),
		Entry("accepts ExternalIPPool snapshots without tenant input", func() []aap.Job {
			return []aap.Job{testAWXJobKind(1, "successful", "uid", "osac", "", playbook, "ExternalIPPool")}
		}, []int{1}, ""),
		Entry("rejects a tenantless tenant-owned snapshot", func() []aap.Job {
			return []aap.Job{testAWXJobKind(1, "successful", "uid", "osac", "", playbook, "VirtualNetwork")}
		}, []int(nil), "inconsistent resource scope"),
		Entry("rejects unreadable resource metadata", func() []aap.Job {
			return []aap.Job{{ID: 1, Playbook: playbook, ExtraVars: "{"}}
		}, []int(nil), "unreadable resource metadata"),
		Entry("returns no attempts when nothing matches", func() []aap.Job { return nil }, []int(nil), ""),
	)

	DescribeTable("rejects missing scope before contacting AWX", func(ctx SpecContext, missing int) {
		inputs := []string{"uid", "osac", "tenant", "create.yml"}
		if missing < len(inputs) {
			inputs[missing] = ""
		}

		installation := &Installation{}

		resource := &metav1.ObjectMeta{
			UID:               types.UID(inputs[0]),
			CreationTimestamp: metav1.Now(),
			Namespace:         inputs[1],
			Annotations:       map[string]string{harness.TenantAnnotation: inputs[2]},
		}
		if missing == len(inputs) {
			resource.CreationTimestamp = metav1.Time{}
		}

		_, err := installation.JobsForResource(ctx, resource, inputs[3])
		Expect(err).To(HaveOccurred())
	},
		Entry("UID", 0),
		Entry("namespace", 1),
		Entry("tenant", 2),
		Entry("playbook", 3),
		Entry("creation time", 4),
	)

	DescribeTable(
		"checks whether automation in a namespace is idle",
		func(ctx SpecContext, status, scope string, blocked bool) {
			installation := &Installation{Client: testAWXClient(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Query().Get("not__status__in")).To(Equal("successful,failed,error,canceled"))
				Expect(
					json.NewEncoder(w).
						Encode(map[string]any{"results": []aap.Job{{ID: 11, Status: status, ExtraVars: scope}}, "next": nil}),
				).To(Succeed())
			})}

			err := installation.CheckIdle(ctx, "hub", "playbook.yml")
			if blocked {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
		},
		Entry(
			"blocks active jobs",
			"running",
			`{"osac_job_vars":{"resource":{"metadata":{"uid":"order-uid","namespace":"hub"}}}}`,
			true,
		),
		Entry("blocks jobs with unreadable scope", "pending", `{}`, true),
		Entry(
			"ignores another namespace",
			"running",
			`{"osac_job_vars":{"resource":{"metadata":{"uid":"order-uid","namespace":"other"}}}}`,
			false,
		),
		Entry("accepts terminal jobs", "failed", `{}`, false),
	)

	DescribeTable("checks only this resource's outstanding attempts", func(ctx SpecContext, state string) {
		own := &metav1.ObjectMeta{
			UID:               "case-a",
			CreationTimestamp: metav1.Now(),
			Namespace:         "osac",
			Annotations:       map[string]string{"osac.openshift.io/tenant": "users"},
		}
		jobs := []aap.Job{
			testAWXJob(1, state, "case-a", "osac", "users", playbook),
			testAWXJob(2, "running", "case-b", "osac", "users", playbook),
		}
		installation := &Installation{Client: testAWXClient(func(w http.ResponseWriter, _ *http.Request) {
			Expect(json.NewEncoder(w).Encode(map[string]any{"results": jobs, "next": nil})).To(Succeed())
		})}

		err := installation.CheckIdleForResource(ctx, own, playbook)
		if state == "pending" || state == "running" {
			Expect(err).To(HaveOccurred())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
	},
		Entry("pending", "pending"),
		Entry("running", "running"),
		Entry("successful", "successful"),
		Entry("failed", "failed"),
		Entry("error", "error"),
		Entry("canceled", "canceled"),
	)

	DescribeTable(
		"requires the installed project, image and all three execution groups",
		func(ctx SpecContext, missing, serviceAccount, worker string) {
			const (
				commit = "0123456789012345678901234567890123456789"
				image  = "localhost/osac-aap:it"
			)

			By("serving the configured AWX identities locally")

			client := testAWXClient(func(w http.ResponseWriter, r *http.Request) {
				var result any

				switch r.URL.Path {
				case "/api/v2/projects/":
					result = aap.Project{
						ID:          8,
						SCMURL:      "https://example.com/osac.git",
						SCMBranch:   commit,
						SCMRevision: commit,
						SCMType:     "git",
						Status:      "successful",
					}
				case "/api/v2/execution_environments/":
					result = aap.ExecutionEnvironment{ID: 4, Image: image, Pull: "never"}
				case "/api/v2/instance_groups/":
					name := r.URL.Query().Get("name")
					if name == missing {
						Expect(json.NewEncoder(w).Encode(map[string]any{"results": []any{}})).To(Succeed())
						return
					}

					result = aap.InstanceGroup{
						ID: map[string]int{
							"osac-bare-metal-fulfillment-ig": 3,
							"osac-cluster-fulfillment-ig":    5,
							"osac-networking-operations-ig":  7,
						}[name],
						IsContainerGroup: true,
						PodSpecOverride: `{"spec":{"serviceAccountName":"` + serviceAccount + `","containers":[` +
							`{"name":"` + worker + `","image":"example.invalid/template-default","envFrom":[` +
							`{"configMapRef":{"name":"network-fulfillment-ig"}},` +
							`{"secretRef":{"name":"network-fulfillment-ig"}}]}]}}`,
					}
				default:
					Fail("unexpected configuration endpoint: " + r.URL.Path)
				}

				Expect(json.NewEncoder(w).Encode(map[string]any{"results": []any{result}})).To(Succeed())
			})
			environment := &harness.Environment{
				Namespace: "osac",
				Kube: kubefake.NewClientset(&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "caas-it-configuration", Namespace: "osac"},
					Data: map[string]string{
						"projectURL":    "https://example.com/osac.git",
						"projectCommit": commit,
						"eeImage":       image,
						"eePullPolicy":  "Never",
					},
				}),
			}

			By("resolving the selected identities from the fake installation")

			selected, err := checkConfiguration(ctx, environment, client, profileSettings{})
			if missing != "" {
				Expect(err).To(MatchError("missing production container group " + missing))
				return
			}

			if serviceAccount != "osac-sa" || worker != "worker" {
				Expect(err).To(MatchError(ContainSubstring("required worker layout or service account")))
				return
			}

			Expect(err).NotTo(HaveOccurred())
			Expect(selected.projectID).To(Equal(8))
			Expect(selected.executionEnvironmentID).To(Equal(4))
			Expect(selected.instanceGroupIDs).To(Equal(map[string]int{
				"osac-bare-metal-fulfillment-ig": 3,
				"osac-cluster-fulfillment-ig":    5,
				"osac-networking-operations-ig":  7,
			}))
		},
		Entry("uses the assigned EE independently of template image defaults", "", "osac-sa", "worker"),
		Entry("rejects a missing bare-metal group", "osac-bare-metal-fulfillment-ig", "osac-sa", "worker"),
		Entry("rejects a missing cluster group", "osac-cluster-fulfillment-ig", "osac-sa", "worker"),
		Entry("rejects a missing networking group", "osac-networking-operations-ig", "osac-sa", "worker"),
		Entry("rejects another service account", "", "other-sa", "worker"),
		Entry("rejects a missing worker container", "", "osac-sa", "other"),
	)

	It("keeps profile expectations separate from AWX deployment values", func(ctx SpecContext) {
		const (
			commit = "0123456789012345678901234567890123456789"
			image  = "localhost/osac-aap:it"
		)

		groupIDs := map[string]int{
			"osac-bare-metal-fulfillment-ig": 3,
			"osac-cluster-fulfillment-ig":    5,
			"osac-networking-operations-ig":  7,
		}
		workerPodSpec := `{"spec":{"serviceAccountName":"osac-sa","containers":[
{"name":"worker","image":"example.invalid/template-default","envFrom":[
{"configMapRef":{"name":"network-fulfillment-ig"}},
{"secretRef":{"name":"network-fulfillment-ig"}}]}]}}`

		client := testAWXClient(func(w http.ResponseWriter, r *http.Request) {
			var result any

			switch r.URL.Path {
			case "/api/v2/projects/":
				result = aap.Project{
					ID: 8, SCMURL: "https://example.com/osac.git", SCMBranch: commit,
					SCMRevision: commit, SCMType: "git", Status: "successful",
				}
			case "/api/v2/execution_environments/":
				result = aap.ExecutionEnvironment{ID: 4, Image: image, Pull: "never"}
			case "/api/v2/instance_groups/":
				name := r.URL.Query().Get("name")
				result = aap.InstanceGroup{
					ID:               groupIDs[name],
					IsContainerGroup: true,
					PodSpecOverride:  workerPodSpec,
				}
			default:
				Fail("unexpected configuration endpoint: " + r.URL.Path)
			}

			Expect(json.NewEncoder(w).Encode(map[string]any{"results": []any{result}})).To(Succeed())
		})
		environment := &harness.Environment{
			Namespace: "osac",
			Kube: kubefake.NewClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "caas-it-configuration", Namespace: "osac"},
				Data: map[string]string{
					"projectURL": "https://example.com/osac.git", "projectCommit": commit,
					"eeImage": image, "eePullPolicy": "Never",
				},
			}),
		}

		expectedNetworkingEnabled := true
		profile := profileSettings{
			name:                      "vmaas-netris-cudn-evpn",
			services:                  "vmaas",
			fabricManager:             "netris",
			k8sManager:                "cudn_evpn",
			expectedNetworkingEnabled: &expectedNetworkingEnabled,
		}
		selected, err := checkConfiguration(ctx, environment, client, profile)
		Expect(err).NotTo(HaveOccurred())
		Expect(*selected.ExpectedNetworkingEnabled).To(BeTrue())
		Expect(selected.ProfileName).To(Equal("vmaas-netris-cudn-evpn"))
		Expect(selected.Services).To(Equal("vmaas"))
		Expect(selected.ExpectedFabric).To(Equal("netris"))
		Expect(selected.ExpectedK8s).To(Equal("cudn_evpn"))
		Expect(selected.instanceGroupIDs["osac-networking-operations-ig"]).To(Equal(7))
	})
})

// testAWXClient serves one spec's HTTP fixtures through the production AAP client.
func testAWXClient(handler http.HandlerFunc) *aap.Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()

		handler(w, r)
	}))
	DeferCleanup(server.Close)

	return aap.NewClient(server.URL+"/api", "installed-token", false)
}

// testAWXJob creates a submitted resource snapshot with a fixed name and explicit scope.
func testAWXJob(id int, status, uid, namespace, tenant, playbook string) aap.Job {
	return testAWXJobKind(id, status, uid, namespace, tenant, playbook, "VirtualNetwork")
}

func testAWXJobKind(id int, status, uid, namespace, tenant, playbook, kind string) aap.Job {
	GinkgoHelper()

	vars := map[string]any{
		"resource": map[string]any{
			"apiVersion": "osac.openshift.io/v1alpha1",
			"kind":       kind,
			"metadata": metav1.ObjectMeta{
				Name: "instance", Namespace: namespace, UID: types.UID(uid), Generation: 1,
			},
			"spec": map[string]any{},
		},
	}
	if tenant != "" {
		vars["tenant"] = tenant
	}

	data, err := json.Marshal(map[string]any{"osac_job_vars": vars})
	Expect(err).NotTo(HaveOccurred())

	return aap.Job{ID: id, Status: status, Playbook: playbook, ExtraVars: string(data)}
}

// testAWXAttempt builds an execution interval from Unix seconds; zero leaves a timestamp unset.
func testAWXAttempt(id int, status string, started, finished int64) aap.Job {
	job := aap.Job{ID: id, Status: status}
	if started != 0 {
		job.Started = time.Unix(started, 0)
	}

	if finished != 0 {
		job.Finished = time.Unix(finished, 0)
	}

	return job
}
