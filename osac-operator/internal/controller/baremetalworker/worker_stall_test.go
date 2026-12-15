// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("FormatWorkersStalled", func() {
	var stalledAt metav1.Time

	BeforeEach(func() {
		stalledAt = metav1.NewTime(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	})

	It("returns an empty string without stalled workers", func() {
		workers := []v1alpha1.WorkerStatus{
			{Name: "w-0", Phase: workerPhaseWaitingForAgent},
			{Name: "w-1", Phase: workerPhaseFailed, StallReason: "PrerequisitesNotObservable"},
		}
		Expect(FormatWorkersStalled(workers)).To(BeEmpty())
	})

	It("formats a stalled worker without exposing its name", func() {
		workers := []v1alpha1.WorkerStatus{{
			Name: "bm-w-0", Phase: workerPhaseWaitingForAgent,
			StallReason:  registrationReasonBindingPrerequisitePrefix + "RegistryProbePending",
			StalledSince: &stalledAt,
		}}
		Expect(FormatWorkersStalled(workers)).To(Equal(
			"stalled worker 1: BindingPrerequisiteUnmet:RegistryProbePending since " +
				stalledAt.UTC().Format(time.RFC3339),
		))
	})

	It("reports a missing stall start as pending", func() {
		workers := []v1alpha1.WorkerStatus{{
			Name: "bm-w-0", Phase: workerPhaseWaitingForAgent,
			StallReason: registrationReasonPrerequisitesNotObservable,
		}}
		Expect(FormatWorkersStalled(workers)).To(Equal(
			"stalled worker 1: PrerequisitesNotObservable since pending",
		))
	})
})

var _ = Describe("WorkersStalled condition", func() {
	var stalledAt metav1.Time

	BeforeEach(func() {
		stalledAt = metav1.NewTime(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	})

	It("reports stalled workers without claiming a failure", func() {
		co := &v1alpha1.ClusterOrder{}
		co.Status.Workers = []v1alpha1.WorkerStatus{{
			Name: "bm-w-0", Phase: workerPhaseWaitingForAgent,
			StallReason:  registrationReasonPrerequisitesNotObservable,
			StalledSince: &stalledAt,
		}}
		setWorkersStalledCondition(co)
		cond := apimeta.FindStatusCondition(co.Status.Conditions, v1alpha1.ConditionWorkersStalled)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal(reasonWorkersStalled))
		Expect(cond.Message).To(ContainSubstring(registrationReasonPrerequisitesNotObservable))
		Expect(apimeta.FindStatusCondition(co.Status.Conditions, v1alpha1.ConditionWorkersFailed)).To(BeNil())
	})

	It("clears the condition once no worker is stalled", func() {
		co := &v1alpha1.ClusterOrder{}
		co.SetStatusCondition(v1alpha1.ConditionWorkersStalled, metav1.ConditionTrue,
			"stalled worker 1: PrerequisitesNotObservable since pending", reasonWorkersStalled)
		setWorkersStalledCondition(co)
		cond := apimeta.FindStatusCondition(co.Status.Conditions, v1alpha1.ConditionWorkersStalled)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonWorkersStalledCleared))
	})

	It("does not add a condition when no worker is stalled", func() {
		co := &v1alpha1.ClusterOrder{}
		setWorkersStalledCondition(co)
		Expect(co.Status.Conditions).To(BeEmpty())
	})
})
