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

package controller

import (
	"errors"
	"flag"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const computeInstanceDSTLabel = "computeinstance-dst"

var (
	dstSeed     = flag.Uint64("dst-seed", 1, "seed for VM lifecycle simulation")
	dstRevision = flag.String("dst-revision", "", "source revision label for VM lifecycle simulation")
)

func dstSourceRevision() string {
	revision := "working-tree"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				revision = setting.Value
			}
		}
	}
	if *dstRevision != "" {
		revision = *dstRevision
	}
	return revision
}

var _ = Describe("ComputeInstance DST", Label(computeInstanceDSTLabel), func() {
	for _, scenario := range []string{"create-delete", "delete-before-launch"} {
		It(scenario, func(ctx SpecContext) {
			replayDSTScenario(ctx, scenario, func(sim *dstSimulation) {
				var sawReady bool
				if scenario == "delete-before-launch" {
					sim.schedule(0, "request delete", sim.delete)
					sim.schedule(time.Second, "stale create observation", sim.reconcile)
				} else {
					sim.schedule(0, "observe create", sim.reconcile)
				}
				sim.drain(func() {
					if sim.ready && !sawReady {
						Expect(sim.provisionAccepted && !sim.aap.canStillCreate() && len(sim.resources) > 0).
							To(BeTrue(), "ready without completed provisioning and modeled resources\n%s", sim.traceText())
						sawReady = true
						sim.schedule(0, "request delete", sim.delete)
					}
				})
				Expect(sim.deleted).To(BeTrue(), "deletion did not converge\n%s", sim.traceText())
				Expect(sim.resources).To(BeEmpty(), "resources remained after deletion\n%s", sim.traceText())
				if scenario == "create-delete" {
					Expect(sawReady).To(BeTrue(), "creation did not reach readiness\n%s", sim.traceText())
					Expect(sim.aap.launches).To(HaveLen(2), "expected provisioning and deprovisioning\n%s", sim.traceText())
				} else {
					Expect(sim.aap.launches).To(BeEmpty(), "provider job accepted after early delete\n%s", sim.traceText())
				}
			})
		})
	}
})

var _ = Describe("ComputeInstance DST scheduler", Label(computeInstanceDSTLabel), func() {
	It("honors retry and requeue timing", func(ctx SpecContext) {
		replayDSTScenario(ctx, "scheduler-retry-timing", func(sim *dstSimulation) {
			var times []time.Duration
			var run func()
			run = func() {
				times = append(times, sim.clock.Since(sim.start))
				switch len(times) {
				case 1, 2, 4:
					sim.scheduleRequeue(reconcile.Result{RequeueAfter: time.Hour}, errors.New("test error"), run)
				case 3:
					sim.scheduleRequeue(reconcile.Result{RequeueAfter: 4 * time.Second}, nil, run)
				}
			}
			sim.schedule(0, "initial", run)
			sim.drain(func() {})
			want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 8 * time.Second}
			Expect(times).To(Equal(want))
		})
	})

	It("runs same-time events and descendants in replayable order", func(ctx SpecContext) {
		replayDSTScenario(ctx, "scheduler-tied-events", func(sim *dstSimulation) {
			var ran []string
			sim.schedule(0, "parent", func() {
				ran = append(ran, "parent")
				sim.schedule(0, "child", func() { ran = append(ran, "child") })
			})
			sim.schedule(0, "peer", func() { ran = append(ran, "peer") })
			sim.drain(func() {})
			Expect(ran).To(ConsistOf("parent", "child", "peer"))
			Expect(slices.Index(ran, "parent")).To(BeNumerically("<", slices.Index(ran, "child")))
		})
	})
})

var _ = Describe("ComputeInstance DST provider cancellation", Label(computeInstanceDSTLabel), func() {
	DescribeTable("keeps immediate cancellation terminal",
		func(ctx SpecContext, cancelAfter time.Duration) {
			replayDSTScenario(ctx, "immediate-provider-cancellation-"+cancelAfter.String(), func(sim *dstSimulation) {
				// Launch through the real reconciler without scheduling its poll.
				// Only provider callbacks advance in this provider-contract check.
				_, err := sim.reconciler.Reconcile(ctx, mcreconcile.Request{
					Request: reconcile.Request{NamespacedName: sim.key}, ClusterName: mcmanager.LocalCluster,
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(sim.aap.launches).To(HaveLen(1))
				id := strconv.Itoa(sim.aap.launches[0].id)
				sim.schedule(cancelAfter, "cancel provider job", func() {
					Expect(sim.aap.CancelJob(ctx, id)).To(Succeed())
					job, err := sim.aap.GetJob(ctx, id)
					Expect(err).NotTo(HaveOccurred())
					Expect(job.Status).To(Equal("canceled"))
					sim.record("immediate cancellation job=%s", id)
				})
				sim.drain(func() {})
				job, err := sim.aap.GetJob(ctx, id)
				Expect(err).NotTo(HaveOccurred())
				Expect(job.Status).To(Equal("canceled"))
				Expect(sim.aap.canStillCreate()).To(BeFalse())
				Expect(sim.resources).To(BeEmpty())
				Expect(sim.evidence.created).To(BeEmpty())
				Expect(sim.evidence.settled[job.ID]).To(BeTrue())
			})
		},
		Entry("before the completion callback", time.Duration(0)),
		Entry("after completion but before resource creation", 2*time.Second),
	)
})
