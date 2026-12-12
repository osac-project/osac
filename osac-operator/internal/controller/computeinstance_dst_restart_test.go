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
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func (s *dstSimulation) enableDurableCheckpoints() {
	s.persistence.afterCommit = func(before, after *v1alpha1.ComputeInstance) {
		beforeFinalizer := controllerutil.ContainsFinalizer(before, osacComputeInstanceFinalizer)
		afterFinalizer := controllerutil.ContainsFinalizer(after, osacComputeInstanceFinalizer)
		switch {
		case !beforeFinalizer && afterFinalizer:
			s.atCheckpoint(dstFinalizedCreate)
		case beforeFinalizer && !afterFinalizer:
			s.atCheckpoint(dstFinalizedDelete)
		}
		reportJobCheckpoint := func(task string, reserved, identified, succeeded dstCheckpoint) {
			oldJob, newJob := dstJob(before, task), dstJob(after, task)
			switch {
			case newJob == nil:
			case oldJob == nil && newJob.State == v1alpha1.NetworkJobStateRunning && newJob.JobID == "":
				s.atCheckpoint(reserved)
			case oldJob != nil && oldJob.JobID == "" && newJob.JobID != "":
				s.atCheckpoint(identified)
			case oldJob != nil && oldJob.State != v1alpha1.NetworkJobStateSucceeded && newJob.State == v1alpha1.NetworkJobStateSucceeded:
				s.atCheckpoint(succeeded)
			}
		}
		reportJobCheckpoint(computeInstanceProvisionTask, dstProvisionReserved, dstProvisionIdentified, dstProvisionSucceeded)
		reportJobCheckpoint(computeInstanceDeprovisionTask, dstDeprovisionReserved, dstDeprovisionIdentified, dstDeprovisionSucceeded)
		if !before.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady) &&
			after.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady) {
			s.atCheckpoint(dstReadyWritten)
		}
	}
}

func (s *dstSimulation) expectCleanProvider() {
	GinkgoHelper()
	Expect(s.deleted).To(BeTrue(), s.traceText())
	Expect(s.aap.canStillCreate()).To(BeFalse(), s.traceText())
	Expect(s.resources).To(BeEmpty(), s.traceText())
}

var _ = Describe("ComputeInstance DST uncertain jobs and restarts", Label(computeInstanceDSTLabel), func() {
	for _, point := range []dstCheckpoint{
		dstBeforeCreate, dstFinalizedCreate, dstProvisionReserved, dstProvisionAccepted,
		dstProvisionIdentified, dstProvisionSucceeded, dstReadyWritten, dstProvisionObserved,
	} {
		It("deletes at "+string(point), func(ctx SpecContext) {
			replayDSTScenario(ctx, "delete-at-"+string(point), func(s *dstSimulation) {
				// Delay terminal completion so a cancellation can race with the
				// provider's independent creation of resources.
				s.aap.lateProvision = true
				s.enableDurableCheckpoints()
				triggered := false
				s.checkpoint = func(current dstCheckpoint) {
					if current == point && !triggered {
						triggered = true
						s.record("delete checkpoint=%s", point)
						s.delete()
					}
				}
				s.schedule(0, "observe create", func() {
					s.atCheckpoint(dstBeforeCreate)
					s.reconcile()
					s.atCheckpoint(dstProvisionObserved)
				})
				s.drain(func() {})
				Expect(triggered).To(BeTrue(), "delete checkpoint never fired\n%s", s.traceText())
				s.expectCleanProvider()
				if point == dstBeforeCreate {
					Expect(s.aap.operations).To(BeEmpty(), s.traceText())
				}
			})
		})
	}

	for _, point := range []dstCheckpoint{
		dstFinalizedCreate, dstProvisionReserved, dstProvisionAccepted, dstProvisionIdentified, dstProvisionSucceeded, dstReadyWritten,
		dstDeprovisionReserved, dstDeprovisionAccepted, dstDeprovisionIdentified, dstDeprovisionSucceeded, dstFinalizedDelete,
	} {
		It("restarts at "+string(point), func(ctx SpecContext) {
			replayDSTScenario(ctx, "restart-at-"+string(point), func(s *dstSimulation) {
				s.enableDurableCheckpoints()
				startingEngine := s.reconciler.Engine
				restarted := s.trackFault("controller restart at " + string(point))
				s.checkpoint = func(current dstCheckpoint) {
					if current == point && s.controllerEpoch == 1 {
						s.record("restart checkpoint=%s", point)
						restarted()
						panic(dstControllerCrash)
					}
				}
				s.schedule(0, "observe create", s.reconcile)
				sawReady := false
				s.drain(func() {
					if s.ready && !sawReady {
						sawReady = true
						s.schedule(0, "request delete", s.delete)
					}
				})
				Expect(s.controllerEpoch).To(Equal(2), "restart checkpoint never fired\n%s", s.traceText())
				Expect(s.reconciler.Engine).NotTo(BeIdenticalTo(startingEngine))
				Expect(sawReady).To(BeTrue(), s.traceText())
				s.expectCleanProvider()
			})
		})
	}

	It("recovers a hidden accepted job after a lost response and restart", func(ctx SpecContext) {
		replayDSTScenario(ctx, "lost-launch-restart-and-late-completion", func(s *dstSimulation) {
			s.aap.lateProvision = true
			s.aap.loseProvisionResponse = true
			s.aap.hideProvisionFor = 15 * time.Second
			s.aap.failDiscovery = 1
			faultsEnded := s.trackFault("lost launch response, restart and delayed discovery")
			acceptedID := 0
			s.checkpoint = func(point dstCheckpoint) {
				if point != dstProvisionAccepted || acceptedID != 0 {
					return
				}
				acceptedID = s.aap.launches[len(s.aap.launches)-1].id
				s.schedule(0, "restart after lost launch response", func() {
					Expect(s.aap.canStillCreate()).To(BeTrue(), s.traceText())
					Expect(dstJob(s.instance(), computeInstanceProvisionTask).JobID).To(BeEmpty(), s.traceText())
					s.startController()
					s.record("controller restarted epoch=%d", s.controllerEpoch)
					s.delete()
					// Simulate repeated watch and retry deliveries while the
					// accepted job is still hidden or running.
					for _, after := range []time.Duration{time.Second, 2 * time.Second, 18 * time.Second, 22 * time.Second} {
						s.schedule(after, "repeated reconcile delivery", s.reconcile)
					}
				})
			}
			s.schedule(0, "observe create", s.reconcile)
			s.drain(func() {
				if len(s.aap.cancelRequests) != 0 && s.aap.canStillCreate() {
					Expect(controllerutil.ContainsFinalizer(s.instance(), osacComputeInstanceFinalizer)).To(BeTrue(), s.traceText())
					Expect(s.aap.operations[acceptedID].canCreate).To(BeTrue(), s.traceText())
				}
				if acceptedID != 0 && s.evidence.settled[acceptedID] {
					faultsEnded()
				}
			})
			Expect(s.controllerEpoch).To(Equal(2), s.traceText())
			Expect(s.aap.failedDiscoveries).To(Equal(1), s.traceText())
			Expect(s.aap.missedDiscoveries).To(BeNumerically(">", 0), s.traceText())
			Expect(s.aap.cancelRequests).To(ContainElement(strconv.Itoa(acceptedID)), s.traceText())
			Expect(len(s.aap.cancelRequests)).To(BeNumerically(">=", 2), s.traceText())
			s.expectCleanProvider()
		})
	})

	It("retries a failed deprovision operation with the same resource owner", func(ctx SpecContext) {
		replayDSTScenario(ctx, "deprovision-transient-failure", func(s *dstSimulation) {
			s.aap.failDeprovision = 1
			cleanupRecovered := s.trackFault("one failed deprovision")
			s.schedule(0, "observe create", s.reconcile)
			sawReady, sawRetry := false, false
			s.drain(func() {
				if s.ready && !sawReady {
					sawReady = true
					s.schedule(0, "request delete", s.delete)
				}
				ci := s.instance()
				if ci == nil {
					return
				}
				job := dstJob(ci, computeInstanceDeprovisionTask)
				if job != nil && job.State == v1alpha1.NetworkJobStateRetrying {
					sawRetry = true
					cleanupRecovered()
					Expect(controllerutil.ContainsFinalizer(ci, osacComputeInstanceFinalizer)).To(BeTrue(), s.traceText())
					Expect(s.resources).NotTo(BeEmpty(), s.traceText())
				}
			})
			Expect(sawRetry).To(BeTrue(), s.traceText())
			Expect(s.aap.failDeprovision).To(BeZero())
			s.expectCleanProvider()
		})
	})
})
