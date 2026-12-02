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
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

func (s *dstSimulation) instance() *v1alpha1.ComputeInstance {
	GinkgoHelper()
	ci, err := s.persistence.current(s.ctx, s.key)
	Expect(err).NotTo(HaveOccurred(), s.traceText())
	return ci
}

func dstJob(ci *v1alpha1.ComputeInstance, task string) *v1alpha1.NetworkJobStatus {
	return networktask.FindJob(ci.Status.Jobs, task, v1alpha1.NetworkJobManagerNone)
}

func replayDSTPersistence(ctx SpecContext, name string, run func(*dstSimulation)) {
	GinkgoHelper()
	replay := func() []string {
		sim := newDSTSimulation(ctx, name, *dstSeed, dstSourceRevision())
		run(sim)
		return sim.trace
	}
	first, second := replay(), replay()
	Expect(second).To(Equal(first), "persistence schedule did not replay")
	GinkgoWriter.Printf("trace:\n%s\n", strings.Join(first, "\n"))
}

func (s *dstSimulation) finishLifecycle(afterEvent func()) {
	GinkgoHelper()
	s.schedule(0, "observe create", s.reconcile)
	sawReady := false
	s.drain(func() {
		afterEvent()
		if s.ready && !sawReady {
			sawReady = true
			ci := s.instance()
			Expect(ci).NotTo(BeNil())
			provision := dstJob(ci, computeInstanceProvisionTask)
			Expect(provision).NotTo(BeNil())
			Expect(s.aap.launches).NotTo(BeEmpty(), s.traceText())
			Expect(provision.JobID).To(Equal(strconv.Itoa(s.aap.launches[0].id)), s.traceText())
			s.schedule(0, "request delete", s.delete)
		}
	})
	Expect(sawReady && s.deleted).To(BeTrue(), s.traceText())
	Expect(s.resources).To(BeEmpty(), s.traceText())
	Expect(s.aap.launches).To(HaveLen(2), s.traceText())
	Expect(s.aap.launches[0].template).To(Equal(dstProvision))
	Expect(s.aap.launches[1].template).To(Equal(dstDeprovision))
}

type dstCleanupReader struct {
	client.Reader
	beforeGet func()
}

func (r *dstCleanupReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, vm := obj.(*kubevirtv1.VirtualMachine); vm && r.beforeGet != nil {
		beforeGet := r.beforeGet
		r.beforeGet = nil
		beforeGet()
		return errors.New("simulated temporary authoritative cleanup read failure")
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

var _ = Describe("ComputeInstance DST persistence", Label(computeInstanceDSTLabel), func() {
	DescribeTable("recovers from a failed provisioning job ID write",
		func(ctx SpecContext, mode dstWriteMode) {
			replayDSTPersistence(ctx, "provision-job-id-"+string(mode), func(s *dstSimulation) {
				s.persistence.fault = &dstWriteFault{
					name: "provision-job-id", mode: mode, status: true,
					matches: func(ci *v1alpha1.ComputeInstance) bool {
						job := dstJob(ci, computeInstanceProvisionTask)
						return job != nil && job.JobID != ""
					},
					check: func(before, after *v1alpha1.ComputeInstance, err error) {
						Expect(after).NotTo(BeNil())
						Expect(dstJob(before, computeInstanceProvisionTask).JobID).To(BeEmpty())
						jobID := dstJob(after, computeInstanceProvisionTask).JobID
						switch mode {
						case dstReject:
							Expect(err).To(MatchError(errDSTWriteRejected))
							Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
							Expect(jobID).To(BeEmpty())
						case dstConflict:
							Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected conflict, got %v", err)
							Expect(after.ResourceVersion).NotTo(Equal(before.ResourceVersion))
							Expect(after.Annotations).To(HaveKeyWithValue("dst.test/concurrent-write", "provision-job-id"))
							Expect(jobID).To(BeEmpty())
						case dstLoseResponse:
							Expect(err).To(MatchError(errDSTResponseLost))
							Expect(after.ResourceVersion).NotTo(Equal(before.ResourceVersion))
							Expect(jobID).To(Equal(strconv.Itoa(s.aap.launches[0].id)))
						}
					},
				}
				s.finishLifecycle(func() {})
				Expect(s.persistence.fault).To(BeNil(), "write fault never fired")
			})
		},
		Entry("reject before commit", dstReject),
		Entry("reject a stale resource version", dstConflict),
		Entry("lose the response after commit", dstLoseResponse),
	)

	It("retries recording successful cleanup after a conflict", func(ctx SpecContext) {
		replayDSTPersistence(ctx, "cleanup-status-conflict", func(s *dstSimulation) {
			s.persistence.fault = &dstWriteFault{
				name: "deprovision-succeeded", mode: dstConflict, status: true,
				matches: func(ci *v1alpha1.ComputeInstance) bool {
					job := dstJob(ci, computeInstanceDeprovisionTask)
					return job != nil && job.State == v1alpha1.NetworkJobStateSucceeded
				},
				check: func(before, after *v1alpha1.ComputeInstance, err error) {
					Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected conflict, got %v", err)
					Expect(after).NotTo(BeNil())
					Expect(controllerutil.ContainsFinalizer(after, osacComputeInstanceFinalizer)).To(BeTrue())
					Expect(dstJob(after, computeInstanceDeprovisionTask)).To(Equal(dstJob(before, computeInstanceDeprovisionTask)))
					Expect(dstJob(after, computeInstanceDeprovisionTask).State).To(Equal(v1alpha1.NetworkJobStateRunning))
				},
			}
			s.finishLifecycle(func() {})
			Expect(s.persistence.fault).To(BeNil(), "cleanup status conflict never fired")
		})
	})

	It("observes deletion after losing the finalizer update response", func(ctx SpecContext) {
		replayDSTPersistence(ctx, "finalizer-response-lost", func(s *dstSimulation) {
			s.persistence.fault = &dstWriteFault{
				name: "remove-finalizer", mode: dstLoseResponse,
				matches: func(ci *v1alpha1.ComputeInstance) bool {
					return !ci.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(ci, osacComputeInstanceFinalizer)
				},
				check: func(before, after *v1alpha1.ComputeInstance, err error) {
					Expect(err).To(MatchError(errDSTResponseLost))
					Expect(controllerutil.ContainsFinalizer(before, osacComputeInstanceFinalizer)).To(BeTrue())
					Expect(after).To(BeNil())
					Expect(s.resources).To(BeEmpty())
				},
			}
			s.finishLifecycle(func() {})
			Expect(s.persistence.fault).To(BeNil(), "finalizer write fault never fired")
		})
	})

	It("uses authoritative cleanup reads despite a lagging cache and an API error", func(ctx SpecContext) {
		replayDSTPersistence(ctx, "lagged-cleanup-observations", func(s *dstSimulation) {
			s.removeResourcesAfter = 5 * time.Second
			var frozenResources []client.Object
			sawAbsentWhileLive, sawPresentAfterRemoval, readFailed := false, false, false
			s.target.authoritative = &dstCleanupReader{Reader: s.store, beforeGet: func() {
				readFailed = true
				s.record("authoritative VM read failed")
				Expect(controllerutil.ContainsFinalizer(s.instance(), osacComputeInstanceFinalizer)).To(BeTrue())
			}}
			s.finishLifecycle(func() {
				if s.ready && frozenResources == nil {
					for _, obj := range s.resources {
						frozenResources = append(frozenResources, obj.DeepCopyObject().(client.Object))
					}
					s.target.cached = fake.NewClientBuilder().WithScheme(s.store.Scheme()).Build()
					s.record("target cache still reports VM absent")
				}
				ci := s.instance()
				if ci != nil && !ci.DeletionTimestamp.IsZero() {
					if job := dstJob(ci, computeInstanceDeprovisionTask); job != nil &&
						job.State == v1alpha1.NetworkJobStateSucceeded && len(s.resources) > 0 {
						sawAbsentWhileLive = true
						Expect(apierrors.IsNotFound(s.target.cached.Get(s.ctx,
							client.ObjectKey{Namespace: dstNamespace, Name: dstVMName}, &kubevirtv1.VirtualMachine{}))).To(BeTrue())
						Expect(controllerutil.ContainsFinalizer(ci, osacComputeInstanceFinalizer)).To(BeTrue())
					}
				}
				if frozenResources != nil && len(s.resources) == 0 && !sawPresentAfterRemoval {
					s.target.cached = fake.NewClientBuilder().WithScheme(s.store.Scheme()).WithObjects(frozenResources...).Build()
					Expect(s.target.cached.Get(s.ctx, client.ObjectKey{Namespace: dstNamespace, Name: dstVMName},
						&kubevirtv1.VirtualMachine{})).To(Succeed())
					sawPresentAfterRemoval = true
					s.record("target cache still reports removed VM present")
				}
			})
			Expect(readFailed && sawAbsentWhileLive && sawPresentAfterRemoval).To(BeTrue(), s.traceText())
		})
	})
})
