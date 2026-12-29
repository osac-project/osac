/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalworker

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func histogramSampleCount(vec *prometheus.HistogramVec, tenant, workerType, instanceType string) uint64 {
	obs, err := vec.GetMetricWithLabelValues(tenant, workerType, instanceType)
	Expect(err).NotTo(HaveOccurred())
	var m dto.Metric
	Expect(obs.(prometheus.Metric).Write(&m)).To(Succeed())
	return m.GetHistogram().GetSampleCount()
}

func coWithWorkers(name, tenant string, workers ...v1alpha1.WorkerStatus) v1alpha1.ClusterOrder {
	return v1alpha1.ClusterOrder{
		Name:        name,
		Annotations: map[string]string{tenantAnnotationKey: tenant},
		Status:      v1alpha1.ClusterOrderStatus{Workers: workers},
	}
}

// coWithIntent builds an order whose requested capacity comes from its bare-metal
// NodeRequests, which is the authoritative source for the desired gauge.
func coWithIntent(name, tenant string, requests []v1alpha1.NodeRequest, workers ...v1alpha1.WorkerStatus) v1alpha1.ClusterOrder {
	co := coWithWorkers(name, tenant, workers...)
	co.Spec.NodeRequests = requests
	return co
}

// backedWorker is a worker record that holds a verified BMI identity, which is
// what makes it eligible for the current/ready gauges.
func backedWorker(nodeSet, instanceType, name, id, phase string) v1alpha1.WorkerStatus {
	return v1alpha1.WorkerStatus{
		NodeSet:      nodeSet,
		InstanceType: instanceType,
		Name:         name,
		Kind:         v1alpha1.WorkerKindBareMetalInstance,
		Instance:     v1alpha1.WorkerInstanceReference{Name: name, ID: id},
		Phase:        phase,
	}
}

var _ = Describe("worker gauges", func() {
	It("keeps BM and VM series separate for the same tenant and instance type", func() {
		bm := backedWorker("standard", "standard", "bm", "bm-id", workerPhaseReady)
		vm := backedWorker("standard", "standard", "vm", "vm-id", workerPhaseReady)
		vm.Kind = v1alpha1.WorkerKindComputeInstance
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("bm", "shared-tenant", []v1alpha1.NodeRequest{nodeRequest("standard", 2)}, bm),
			coWithIntent("vm", "shared-tenant", []v1alpha1.NodeRequest{computeNodeRequest("standard", 3)}, vm),
		})
		Expect(testutil.CollectAndCount(workerDesired)).To(Equal(2))
		Expect(testutil.CollectAndCount(workerReady)).To(Equal(2))
		Expect(testutil.ToFloat64(workerDesired.WithLabelValues("shared-tenant", workerTypeBareMetal, "standard"))).To(Equal(float64(2)))
		Expect(testutil.ToFloat64(workerDesired.WithLabelValues("shared-tenant", workerTypeVirtualMachine, "standard"))).To(Equal(float64(3)))
		for _, kind := range []string{workerTypeBareMetal, workerTypeVirtualMachine} {
			Expect(testutil.ToFloat64(workerReady.WithLabelValues("shared-tenant", kind, "standard"))).To(Equal(float64(1)))
		}
	})

	It("aggregates desired/ready by tenant and instance_type, labeled worker_type=bare_metal", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-a", "tenant-1",
				[]v1alpha1.NodeRequest{nodeRequest("bm.large", 2), nodeRequest("bm.gpu", 1)},
				backedWorker("bm.large", "bm.large", "a-0", "id-a0", workerPhaseReady),
				backedWorker("bm.large", "bm.large", "a-1", "id-a1", workerPhaseWaitingForAgent),
				backedWorker("bm.gpu", "bm.gpu", "a-2", "id-a2", workerPhaseFailed),
			),
			coWithIntent("cluster-b", "tenant-2",
				[]v1alpha1.NodeRequest{nodeRequest("bm.large", 1)},
				backedWorker("bm.large", "bm.large", "b-0", "id-b0", workerPhaseReady),
			),
		})

		expected := `
# HELP osac_caas_worker_desired Desired number of CaaS workers, by tenant, worker type, and instance type.
# TYPE osac_caas_worker_desired gauge
osac_caas_worker_desired{instance_type="bm.large",tenant="tenant-1",worker_type="bare_metal"} 2
osac_caas_worker_desired{instance_type="bm.gpu",tenant="tenant-1",worker_type="bare_metal"} 1
osac_caas_worker_desired{instance_type="bm.large",tenant="tenant-2",worker_type="bare_metal"} 1
# HELP osac_caas_worker_ready Ready CaaS workers, by tenant, worker type, and instance type.
# TYPE osac_caas_worker_ready gauge
osac_caas_worker_ready{instance_type="bm.large",tenant="tenant-1",worker_type="bare_metal"} 1
osac_caas_worker_ready{instance_type="bm.gpu",tenant="tenant-1",worker_type="bare_metal"} 0
osac_caas_worker_ready{instance_type="bm.large",tenant="tenant-2",worker_type="bare_metal"} 1
`
		Expect(testutil.CollectAndCompare(workerDesired, strings.NewReader(expected), "osac_caas_worker_desired")).To(Succeed())
		Expect(testutil.CollectAndCompare(workerReady, strings.NewReader(expected), "osac_caas_worker_ready")).To(Succeed())
	})

	It("clears stale series for clusters that no longer have workers", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-stale", "tenant-gone",
				[]v1alpha1.NodeRequest{nodeRequest("bm.large", 1)},
				backedWorker("bm.large", "bm.large", "s-0", "id-s0", workerPhaseReady),
			),
		})
		Expect(testutil.CollectAndCount(workerDesired)).To(BeNumerically(">", 0))

		updateWorkerGauges(nil)
		Expect(testutil.CollectAndCount(workerDesired)).To(Equal(0))
		Expect(testutil.CollectAndCount(workerReady)).To(Equal(0))
	})

	It("emits nothing when a ClusterOrder has no intent and no workers", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{coWithWorkers("empty", "tenant-1")})
		Expect(testutil.CollectAndCount(workerDesired)).To(Equal(0))
	})
})

// R10-U4: desired comes from spec intent, not the worker journal, and ready keeps
// the provisioned instance-type provenance when spec hardware changes.
var _ = Describe("worker gauges from intent", func() {
	It("publishes desired before any reservation and drops removed type requests", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-intent", "tenant-i",
				[]v1alpha1.NodeRequest{nodeRequest("bm.large", 2), nodeRequest("bm.gpu", 1)}),
		})
		// Assert the collected series, not WithLabelValues: that accessor could
		// create a missing zero-valued ready series and hide a regression.
		expected := `
# HELP osac_caas_worker_desired Desired number of CaaS workers, by tenant, worker type, and instance type.
# TYPE osac_caas_worker_desired gauge
osac_caas_worker_desired{instance_type="bm.large",tenant="tenant-i",worker_type="bare_metal"} 2
osac_caas_worker_desired{instance_type="bm.gpu",tenant="tenant-i",worker_type="bare_metal"} 1
# HELP osac_caas_worker_ready Ready CaaS workers, by tenant, worker type, and instance type.
# TYPE osac_caas_worker_ready gauge
osac_caas_worker_ready{instance_type="bm.large",tenant="tenant-i",worker_type="bare_metal"} 0
osac_caas_worker_ready{instance_type="bm.gpu",tenant="tenant-i",worker_type="bare_metal"} 0
`
		Expect(testutil.CollectAndCompare(workerDesired, strings.NewReader(expected), "osac_caas_worker_desired")).To(Succeed())
		Expect(testutil.CollectAndCompare(workerReady, strings.NewReader(expected), "osac_caas_worker_ready")).To(Succeed())

		// Removing a type request drops its stale desired series.
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-intent", "tenant-i", nil),
		})
		Expect(testutil.CollectAndCount(workerDesired)).To(Equal(0))
	})

	It("labels ready with the provisioned instance type, not the requested one", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-provenance", "tenant-p",
				[]v1alpha1.NodeRequest{{NodeSet: "standard", NumberOfNodes: 1, BareMetal: &v1alpha1.BareMetalNodeSpec{InstanceType: "bm.new"}}},
				backedWorker("standard", "bm.old", "p-0", "id-p0", workerPhaseReady),
			),
		})
		Expect(testutil.ToFloat64(workerDesired.WithLabelValues("tenant-p", workerTypeBareMetal, "bm.new"))).To(Equal(float64(1)))
		Expect(testutil.ToFloat64(workerReady.WithLabelValues("tenant-p", workerTypeBareMetal, "bm.old"))).To(Equal(float64(1)))
		Expect(testutil.ToFloat64(workerReady.WithLabelValues("tenant-p", workerTypeBareMetal, "bm.new"))).To(Equal(float64(0)))
	})

	It("excludes retiring and identity-less workers from ready", func() {
		updateWorkerGauges([]v1alpha1.ClusterOrder{
			coWithIntent("cluster-cleanup", "tenant-c",
				[]v1alpha1.NodeRequest{nodeRequest("bm.large", 1)},
				backedWorker("bm.large", "bm.large", "ready-0", "id-r0", workerPhaseReady),
				backedWorker("bm.large", "bm.large", "retiring-0", "id-x0", workerPhaseUnbinding),
				v1alpha1.WorkerStatus{NodeSet: "bm.large", InstanceType: "bm.large", Name: "pending-0", Kind: v1alpha1.WorkerKindBareMetalInstance, Phase: workerPhaseProvisioning},
			),
		})
		Expect(testutil.ToFloat64(workerReady.WithLabelValues("tenant-c", workerTypeBareMetal, "bm.large"))).To(Equal(float64(1)))
	})
})

var _ = Describe("worker provisioning failures counter", func() {
	It("increments per failure, keyed by tenant and instance_type", func() {
		w := v1alpha1.WorkerStatus{NodeSet: "bm.fail", InstanceType: "bm.fail", Name: "f-0", Phase: workerPhaseFailed}
		before := testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("tenant-f", workerTypeBareMetal, "bm.fail"))

		observeProvisioningFailure("tenant-f", w)
		observeProvisioningFailure("tenant-f", w)

		after := testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("tenant-f", workerTypeBareMetal, "bm.fail"))
		Expect(after - before).To(Equal(float64(2)))
	})
})

var _ = Describe("worker duration histograms", func() {
	It("labels VM failures and durations independently of BM events", func() {
		w := newWorkerStatus("standard", "shared", "vm", "id", workerPhaseFailed)
		w.Kind = v1alpha1.WorkerKindComputeInstance
		before := testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("vm-events", workerTypeVirtualMachine, w.InstanceType))
		bmBefore := testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("vm-events", workerTypeBareMetal, w.InstanceType))
		observeProvisioningFailure("vm-events", w)
		Expect(testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("vm-events", workerTypeVirtualMachine, w.InstanceType))).To(Equal(before + 1))
		Expect(testutil.ToFloat64(workerProvisioningFailures.WithLabelValues("vm-events", workerTypeBareMetal, w.InstanceType))).To(Equal(bmBefore))
		for _, histogram := range []*prometheus.HistogramVec{workerProvisioningDuration, workerCorrelationDuration} {
			vmBefore := histogramSampleCount(histogram, "vm-events", workerTypeVirtualMachine, w.InstanceType)
			bmBefore := histogramSampleCount(histogram, "vm-events", workerTypeBareMetal, w.InstanceType)
			if histogram == workerProvisioningDuration {
				observeProvisioningDuration("vm-events", w)
			} else {
				observeCorrelationDuration("vm-events", w)
			}
			Expect(histogramSampleCount(histogram, "vm-events", workerTypeVirtualMachine, w.InstanceType)).To(Equal(vmBefore + 1))
			Expect(histogramSampleCount(histogram, "vm-events", workerTypeBareMetal, w.InstanceType)).To(Equal(bmBefore))
		}
	})

	It("observes provisioning duration keyed by tenant and instance_type", func() {
		w := v1alpha1.WorkerStatus{
			InstanceType:      "hist-prov",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Minute)),
		}
		before := histogramSampleCount(workerProvisioningDuration, "tenant-h", workerTypeBareMetal, "hist-prov")
		observeProvisioningDuration("tenant-h", w)
		Expect(histogramSampleCount(workerProvisioningDuration, "tenant-h", workerTypeBareMetal, "hist-prov")).To(Equal(before + 1))
	})

	It("observes correlation duration keyed by tenant and instance_type", func() {
		w := v1alpha1.WorkerStatus{
			InstanceType:      "hist-corr",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-90 * time.Second)),
		}
		before := histogramSampleCount(workerCorrelationDuration, "tenant-h", workerTypeBareMetal, "hist-corr")
		observeCorrelationDuration("tenant-h", w)
		Expect(histogramSampleCount(workerCorrelationDuration, "tenant-h", workerTypeBareMetal, "hist-corr")).To(Equal(before + 1))
	})
})
