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
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func (s *dstSimulation) expectViolation(kind dstViolationKind, message string) {
	GinkgoHelper()
	err := s.checkOwnership(s.instance())
	var violation *dstViolation
	Expect(errors.As(err, &violation)).To(BeTrue(), "expected an oracle violation, got %v\n%s", err, s.traceText())
	Expect(violation.kind).To(Equal(kind))
	Expect(violation.message).To(ContainSubstring(message))
	s.record("expected violation: %s", err)
}

func (s *dstSimulation) replaceInstance() *v1alpha1.ComputeInstance {
	GinkgoHelper()
	s.owner = dstOwner{apiID: "dst-replacement-api-id", uid: "dst-replacement-uid", tenant: dstTenant}
	replacement := &v1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{
		Namespace: s.key.Namespace, Name: s.key.Name, UID: s.owner.uid,
		Labels:      map[string]string{osacComputeInstanceIDLabel: s.owner.apiID},
		Annotations: map[string]string{osacTenantKey: s.owner.tenant},
	}}
	Expect(s.store.Create(s.ctx, replacement)).To(Succeed())
	s.record("replacement created instance=%s uid=%s apiID=%s", s.key, s.owner.uid, s.owner.apiID)
	s.schedule(0, "observe replacement create", s.reconcile)
	s.drain(func() {})
	Expect(s.ready).To(BeTrue(), s.traceText())
	return s.instance()
}

func (s *dstSimulation) replayOldWork() {
	GinkgoHelper()
	var oldTargets []client.Object
	var oldTerminating *v1alpha1.ComputeInstance
	s.finishLifecycle(func() {
		if oldTargets == nil && s.ready {
			oldTargets = slices.Clone(s.resources)
		}
		if ci := s.instance(); ci != nil && !ci.DeletionTimestamp.IsZero() {
			oldTerminating = ci
		}
	})
	Expect(oldTargets).To(HaveLen(5), s.traceText())
	Expect(oldTerminating).NotTo(BeNil(), s.traceText())
	oldDeprovision := s.aap.operations[s.aap.launches[1].id]
	replacement := s.replaceInstance()
	Expect(replacement.UID).NotTo(Equal(oldTerminating.UID))
	Expect(replacement.Labels[osacComputeInstanceIDLabel]).NotTo(Equal(oldTerminating.Labels[osacComputeInstanceIDLabel]))
	replacementResources := slices.Clone(s.resources)
	accepted := len(s.aap.launches)
	done := s.trackFault("delayed old-incarnation deliveries")
	delivered := 0
	s.schedule(0, "deliver stale terminating ComputeInstance snapshot", func() {
		s.persistence.cachedInstance = oldTerminating
		s.reconcile()
		Expect(s.persistence.cachedInstance).To(BeNil(), s.traceText())
	})
	s.schedule(0, "deliver delayed old provider cleanup effect", func() {
		auditStart := len(s.trace)
		s.aap.removeOwnedResources(oldDeprovision, oldTargets)
		audit := s.trace[auditStart:]
		Expect(audit).To(HaveLen(len(oldTargets)), s.traceText())
		Expect(audit).To(HaveEach(ContainSubstring("stale effect")))
	})
	s.schedule(0, "deliver delayed old reconcile key", s.reconcile)
	s.drain(func() {
		delivered++
		if delivered == 3 {
			done()
		}
		current := s.instance()
		Expect(current).NotTo(BeNil(), s.traceText())
		Expect(current.UID).To(Equal(replacement.UID))
		Expect(equality.Semantic.DeepEqual(current, replacement)).To(BeTrue(), s.traceText())
		for _, saved := range replacementResources {
			live := saved.DeepCopyObject().(client.Object)
			Expect(s.store.Get(s.ctx, client.ObjectKeyFromObject(saved), live)).To(Succeed())
			Expect(equality.Semantic.DeepEqual(live, saved)).To(BeTrue(), "replacement resource changed: %T %s", saved, client.ObjectKeyFromObject(saved))
		}
		Expect(s.aap.launches).To(HaveLen(accepted), "late old work started an extra operation")
	})
	Expect(s.resources).To(HaveLen(5), s.traceText())
}

var _ = Describe("ComputeInstance DST ownership checks", Label(computeInstanceDSTLabel), func() {
	It("preserves a same-name replacement during late work from the old incarnation", func(ctx SpecContext) {
		replayDSTScenario(ctx, "same-name-replacement", func(s *dstSimulation) {
			s.replayOldWork()
			s.delete()
			s.drain(func() {})
			s.expectCleanProvider()
		})
	})

	It("detects a delayed old provider effect that deletes a replacement resource", func(ctx SpecContext) {
		replayDSTScenario(ctx, "unsafe-stale-provider-effect", func(s *dstSimulation) {
			s.replayOldWork()
			// Bypass the simulated provider's UID check. Use a saved
			// old reference so the fake store deletes by name.
			oldReference := s.evidence.created[0].object.DeepCopyObject().(client.Object)
			Expect(s.store.Delete(s.ctx, oldReference)).To(Succeed())
			s.expectViolation(dstLifecycleViolation, "provider resource changed outside its owner's effects")
		})
	})

	DescribeTable("detects premature finalizer removal",
		func(ctx SpecContext, completeProvision bool) {
			name := "unsafe-finalizer-with-create-capable-job"
			if completeProvision {
				name = "unsafe-finalizer-with-live-resources"
			}
			replayDSTScenario(ctx, name, func(s *dstSimulation) {
				s.aap.loseProvisionResponse = !completeProvision
				s.aap.hideProvisionFor = 15 * time.Second
				s.reconcile()
				if completeProvision {
					s.drain(func() {})
					Expect(s.aap.canStillCreate()).To(BeFalse(), s.traceText())
					Expect(s.resources).NotTo(BeEmpty(), s.traceText())
				} else {
					Expect(s.aap.canStillCreate()).To(BeTrue(), s.traceText())
					Expect(s.resources).To(BeEmpty(), s.traceText())
					Expect(dstJob(s.instance(), computeInstanceProvisionTask).JobID).To(BeEmpty(), s.traceText())
				}
				s.delete()
				terminating := s.instance()
				Expect(controllerutil.RemoveFinalizer(terminating, osacComputeInstanceFinalizer)).To(BeTrue())
				Expect(s.store.Update(s.ctx, terminating)).To(Succeed())
				Expect(s.instance()).To(BeNil(), s.traceText())
				s.expectViolation(dstLifecycleViolation, "cleanup finalizer removed")
			})
		},
		Entry("with a hidden create-capable job", false),
		Entry("with live provider resources", true),
	)

	It("detects suppression of an accepted late-create operation", func(ctx SpecContext) {
		replayDSTScenario(ctx, "suppressed-late-create-accounting", func(s *dstSimulation) {
			s.aap.loseProvisionResponse = true
			s.aap.hideProvisionFor = 15 * time.Second
			s.reconcile()
			Expect(s.evidence.accepted).To(HaveLen(1), s.traceText())
			Expect(s.aap.canStillCreate()).To(BeTrue(), s.traceText())
			delete(s.aap.operations, s.evidence.accepted[0].id)
			Expect(s.aap.canStillCreate()).To(BeFalse(), s.traceText())
			s.expectViolation(dstModelViolation, "accepted create-capable job missing from provider accounting")
		})
	})

	It("detects suppression of created resources from cleanup accounting", func(ctx SpecContext) {
		replayDSTScenario(ctx, "suppressed-resource-accounting", func(s *dstSimulation) {
			s.reconcile()
			s.drain(func() {})
			Expect(s.evidence.created).To(HaveLen(5), s.traceText())
			Expect(s.resources).To(HaveLen(5), s.traceText())
			s.resources = nil
			s.expectViolation(dstModelViolation, "live provider resource missing from cleanup accounting")
		})
	})

	It("detects a sentinel mutation that preserves the other tenant's UID", func(ctx SpecContext) {
		replayDSTScenario(ctx, "mutated-other-tenant-sentinel", func(s *dstSimulation) {
			sentinel := s.evidence.sentinels[0].DeepCopyObject().(client.Object)
			sentinel.SetAnnotations(map[string]string{osacTenantKey: "changed-tenant"})
			Expect(s.store.Update(s.ctx, sentinel)).To(Succeed())
			s.expectViolation(dstLifecycleViolation, "unrelated tenant sentinel changed")
		})
	})
})
