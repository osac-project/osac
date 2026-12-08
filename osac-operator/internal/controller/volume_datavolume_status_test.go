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
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// Failure and in-progress states are injected as fixture DataVolume status;
// no real CDI import is run or awaited anywhere in this file.

func mappingTestVolume() *osacv1alpha1.Volume {
	return &osacv1alpha1.Volume{
		ObjectMeta: metav1.ObjectMeta{Name: "vol-a", Namespace: "hub"},
		Spec: osacv1alpha1.VolumeSpec{
			ComputeInstance: &osacv1alpha1.ComputeInstanceLocalReference{ID: "vm-1"},
			DiskKey:         "boot",
		},
	}
}

func mappingTestDataVolume(phase cdiv1.DataVolumePhase, conditions ...cdiv1.DataVolumeCondition) *cdiv1.DataVolume {
	return &cdiv1.DataVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "ci-vm-1-boot", Namespace: "vm-ns"},
		Status:     cdiv1.DataVolumeStatus{Phase: phase, Conditions: conditions},
	}
}

func TestDataVolumePhaseToVolumePhase(t *testing.T) {
	for _, tc := range []struct {
		name       string
		phase      cdiv1.DataVolumePhase
		wantPhase  osacv1alpha1.VolumePhaseType
		wantListed bool
	}{
		{name: "pending", phase: cdiv1.Pending, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: true},
		{name: "pvc bound", phase: cdiv1.PVCBound, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: true},
		{name: "import scheduled", phase: cdiv1.ImportScheduled, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: true},
		{name: "import in progress", phase: cdiv1.ImportInProgress, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: true},
		{name: "wait for first consumer", phase: cdiv1.WaitForFirstConsumer, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: true},
		{name: "succeeded", phase: cdiv1.Succeeded, wantPhase: osacv1alpha1.VolumePhaseReady, wantListed: true},
		{name: "failed", phase: cdiv1.Failed, wantPhase: osacv1alpha1.VolumePhaseFailed, wantListed: true},
		{name: "unlisted pending population falls back", phase: cdiv1.PendingPopulation, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: false},
		{name: "unlisted clone in progress falls back", phase: cdiv1.CloneInProgress, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: false},
		{name: "unlisted upload ready falls back", phase: cdiv1.UploadReady, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: false},
		{name: "unset phase falls back", phase: cdiv1.PhaseUnset, wantPhase: osacv1alpha1.VolumePhaseProgressing, wantListed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			phase, listed := dataVolumePhaseToVolumePhase(tc.phase)
			g.Expect(phase).To(Equal(tc.wantPhase))
			g.Expect(listed).To(Equal(tc.wantListed))
		})
	}
}

func TestDataVolumeDetail(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dv       *cdiv1.DataVolume
		expected string
	}{
		{
			name:     "reason and message",
			dv:       mappingTestDataVolume(cdiv1.Failed, cdiv1.DataVolumeCondition{Reason: "Unauthorized", Message: "registry denied"}),
			expected: "Unauthorized: registry denied",
		},
		{
			name:     "reason only",
			dv:       mappingTestDataVolume(cdiv1.ImportInProgress, cdiv1.DataVolumeCondition{Reason: "ImportInProgress"}),
			expected: "ImportInProgress",
		},
		{
			name:     "message only",
			dv:       mappingTestDataVolume(cdiv1.ImportInProgress, cdiv1.DataVolumeCondition{Message: "importing 42%"}),
			expected: "importing 42%",
		},
		{
			name:     "no conditions",
			dv:       mappingTestDataVolume(cdiv1.Succeeded),
			expected: "",
		},
		{
			name: "bound before a false ready condition does not mask the import error",
			dv: func() *cdiv1.DataVolume {
				dv := mappingTestDataVolume(cdiv1.Failed)
				dv.Status.Conditions = []cdiv1.DataVolumeCondition{
					{Type: cdiv1.DataVolumeBound, Status: corev1.ConditionTrue, Reason: "Bound", Message: "PVC ci-vm-1-boot bound"},
					{Type: cdiv1.DataVolumeReady, Status: corev1.ConditionFalse, Reason: "Unauthorized", Message: "registry denied"},
				}
				return dv
			}(),
			expected: "Unauthorized: registry denied",
		},
		{
			name: "running progress preferred over a successful bound message",
			dv: func() *cdiv1.DataVolume {
				dv := mappingTestDataVolume(cdiv1.ImportInProgress)
				dv.Status.Conditions = []cdiv1.DataVolumeCondition{
					{Type: cdiv1.DataVolumeBound, Status: corev1.ConditionTrue, Reason: "Bound", Message: "PVC ci-vm-1-boot bound"},
					{Type: cdiv1.DataVolumeRunning, Status: corev1.ConditionTrue, Reason: "ImportInProgress", Message: "importing 42%"},
				}
				return dv
			}(),
			expected: "ImportInProgress: importing 42%",
		},
		{
			name: "a false bound condition carries the binding failure",
			dv: func() *cdiv1.DataVolume {
				dv := mappingTestDataVolume(cdiv1.Pending)
				dv.Status.Conditions = []cdiv1.DataVolumeCondition{
					{Type: cdiv1.DataVolumeBound, Status: corev1.ConditionFalse, Reason: "NoPersistentVolumes", Message: "no PersistentVolume matches the StorageClass"},
					{Type: cdiv1.DataVolumeRunning, Status: corev1.ConditionTrue, Reason: "ImportScheduled", Message: "waiting for the PVC"},
				}
				return dv
			}(),
			expected: "NoPersistentVolumes: no PersistentVolume matches the StorageClass",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(dataVolumeDetail(tc.dv)).To(Equal(tc.expected))
		})
	}
}

func TestDataVolumeNameForVolume(t *testing.T) {
	g := NewWithT(t)
	vol := mappingTestVolume()
	g.Expect(dataVolumeNameForVolume(vol)).To(Equal("ci-vm-1-boot"))

	vol.Spec.DiskKey = "disk-1"
	g.Expect(dataVolumeNameForVolume(vol)).To(Equal("ci-vm-1-disk-1"))
}

func TestVolumeOwnsDataVolume(t *testing.T) {
	event := mappingTestDataVolume(cdiv1.Succeeded) // ci-vm-1-boot in vm-ns
	for _, tc := range []struct {
		name  string
		setup func(vol *osacv1alpha1.Volume)
		owns  bool
	}{
		{name: "recorded disk", setup: func(vol *osacv1alpha1.Volume) { vol.Status.VMNamespace = "vm-ns" }, owns: true},
		{name: "ownerless volume", setup: func(vol *osacv1alpha1.Volume) {
			vol.Spec.ComputeInstance = nil
			vol.Status.VMNamespace = "vm-ns"
		}, owns: false},
		{name: "different VM namespace", setup: func(vol *osacv1alpha1.Volume) { vol.Status.VMNamespace = "other-ns" }, owns: false},
		{name: "different disk key", setup: func(vol *osacv1alpha1.Volume) {
			vol.Status.VMNamespace = "vm-ns"
			vol.Spec.DiskKey = "disk-1"
		}, owns: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			vol := mappingTestVolume()
			tc.setup(vol)
			g.Expect(volumeOwnsDataVolume(vol, event)).To(Equal(tc.owns))
		})
	}
}

func TestApplyDataVolumeStatus(t *testing.T) {
	t.Run("maps succeeded to ready with first-observation condition", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		dv := mappingTestDataVolume(cdiv1.Succeeded)

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
		g.Expect(vol.Status.StateTransitionTime).NotTo(BeNil())
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal("Created"))
		g.Expect(condition.Message).To(BeEmpty())
	})

	t.Run("maps failed with the DataVolume condition reason and message", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		dv := mappingTestDataVolume(cdiv1.Failed,
			cdiv1.DataVolumeCondition{Reason: "Unauthorized", Message: "registry denied"})

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal("Created"))
		g.Expect(condition.Message).To(ContainSubstring("Unauthorized"))
		g.Expect(condition.Message).To(ContainSubstring("registry denied"))
	})

	t.Run("carries the DataVolume detail while progressing", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		dv := mappingTestDataVolume(cdiv1.ImportScheduled,
			cdiv1.DataVolumeCondition{Reason: "ImportScheduled", Message: "no PersistentVolume matches the StorageClass"})

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Message).To(ContainSubstring("no PersistentVolume matches the StorageClass"))
	})

	t.Run("surfaces the raw phase name for an unlisted phase", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		dv := mappingTestDataVolume(cdiv1.PendingPopulation)

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Message).To(ContainSubstring("PendingPopulation"))
	})

	t.Run("preserves an existing true condition reason", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		setDataVolumeProvisionedCondition(&vol.Status.Conditions, metav1.ConditionTrue, "Adopted", "stale")
		dv := mappingTestDataVolume(cdiv1.ImportInProgress,
			cdiv1.DataVolumeCondition{Reason: "ImportInProgress", Message: "importing 42%"})

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Reason).To(Equal("Adopted"))
		g.Expect(condition.Message).To(ContainSubstring("importing 42%"))
	})

	t.Run("overwrites a false condition when the DataVolume is observed", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		setDataVolumeProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "CreateFailed", "create failed")
		dv := mappingTestDataVolume(cdiv1.ImportInProgress)

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		condition := findDataVolumeProvisioned(g, vol)
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal("Created"))
	})

	t.Run("reports no change on a steady state", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()
		dv := mappingTestDataVolume(cdiv1.Succeeded)

		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeTrue())
		stamped := vol.Status.StateTransitionTime
		g.Expect(applyDataVolumeStatus(vol, dv)).To(BeFalse())
		g.Expect(vol.Status.StateTransitionTime).To(Equal(stamped))
	})

	t.Run("refreshes the message without restamping the phase", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()

		g.Expect(applyDataVolumeStatus(vol, mappingTestDataVolume(cdiv1.ImportInProgress,
			cdiv1.DataVolumeCondition{Message: "importing 42%"}))).To(BeTrue())
		stamped := vol.Status.StateTransitionTime

		g.Expect(applyDataVolumeStatus(vol, mappingTestDataVolume(cdiv1.ImportInProgress,
			cdiv1.DataVolumeCondition{Message: "importing 84%"}))).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseProgressing))
		g.Expect(vol.Status.StateTransitionTime).To(Equal(stamped))
		g.Expect(findDataVolumeProvisioned(g, vol).Message).To(ContainSubstring("84%"))
	})

	t.Run("recovers when the DataVolume phase improves", func(t *testing.T) {
		g := NewWithT(t)
		vol := mappingTestVolume()

		g.Expect(applyDataVolumeStatus(vol, mappingTestDataVolume(cdiv1.Failed))).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseFailed))

		g.Expect(applyDataVolumeStatus(vol, mappingTestDataVolume(cdiv1.Succeeded))).To(BeTrue())
		g.Expect(vol.Status.Phase).To(Equal(osacv1alpha1.VolumePhaseReady))
	})
}

func findDataVolumeProvisioned(g *WithT, vol *osacv1alpha1.Volume) *metav1.Condition {
	condition := apimeta.FindStatusCondition(vol.Status.Conditions, string(osacv1alpha1.VolumeConditionDataVolumeProvisioned))
	g.ExpectWithOffset(1, condition).NotTo(BeNil())
	return condition
}
