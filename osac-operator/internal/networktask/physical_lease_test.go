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

package networktask

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const physicalTestNamespace = "osac-networking"

func physicalNA(id string) *v1alpha1.NetworkAttachment {
	na := &v1alpha1.NetworkAttachment{}
	na.Name, na.Namespace, na.UID = "baremetalinstance-"+id, physicalTestNamespace, types.UID("uid-"+id)
	na.Annotations = map[string]string{TenantAnnotation: "tenant-a"}
	na.Spec.Target = v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetBareMetalInstance, ID: id}
	na.Spec.Interface.Type = v1alpha1.NetworkInterfacePhysical
	na.Status.NetworkManagers = &v1alpha1.NetworkManagers{Fabric: fabricRef.DeepCopy()}
	return na
}

func physicalHarness(t *testing.T, ids ...string) *harness {
	t.Helper()
	objs := make([]client.Object, 0, len(ids))
	for _, id := range ids {
		objs = append(objs, physicalNA(id))
	}
	h := newHarness(t, objs...)
	scheme := testScheme(t)
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(&v1alpha1.NetworkAttachment{}).Build()
	h.client, h.engine.client, h.engine.apiReader = c, c, c
	return h
}

func physicalReq(task, id string) Request {
	return Request{Task: task, Manager: v1alpha1.NetworkJobManagerFabric, ManagerRef: fabricRef,
		Kind: "NetworkAttachment", APIID: id, PhysicalSlot: true}
}

func (h *harness) na(id string) *v1alpha1.NetworkAttachment {
	h.t.Helper()
	na := &v1alpha1.NetworkAttachment{}
	if err := h.client.Get(h.ctx, client.ObjectKey{Namespace: physicalTestNamespace, Name: "baremetalinstance-" + id}, na); err != nil {
		h.t.Fatal(err)
	}
	return na
}

func (h *harness) runNA(e *Engine, task, id string) Outcome {
	h.t.Helper()
	out, err := e.Run(h.ctx, h.na(id), physicalReq(task, id))
	if err != nil {
		h.t.Fatalf("Run %s of %s: %v", task, id, err)
	}
	return out
}

func (h *harness) lease() *coordinationv1.Lease {
	h.t.Helper()
	lease := &coordinationv1.Lease{}
	if err := h.client.Get(h.ctx, client.ObjectKey{Namespace: physicalTestNamespace, Name: PhysicalLeaseName(fabricRef.Name)}, lease); err != nil {
		h.t.Fatal(err)
	}
	return lease
}

func expectLaunched(t *testing.T, out Outcome) {
	t.Helper()
	if out.WaitingForSlot || out.Entry.State != v1alpha1.NetworkJobStateRunning || out.Entry.JobID == "" {
		t.Fatalf("job did not launch: %+v", out)
	}
}

func expectWaiting(t *testing.T, out Outcome) {
	t.Helper()
	if !out.WaitingForSlot || out.RequeueAfter != slotWaitInterval {
		t.Fatalf("job does not wait for the slot: %+v", out)
	}
}

func TestPhysicalSlotSerializesApplyAndDelete(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	first := h.runNA(h.engine, ApplyNetworkAttachment, "a")
	expectLaunched(t, first)

	lease := h.lease()
	if lease.Name != "osac-physical-attachment-acme-fabric" ||
		ptr.Deref(lease.Spec.HolderIdentity, "") != "osac-apply_network_attachment-fabric-a-1" {
		t.Fatalf("Lease %s holder = %q", lease.Name, ptr.Deref(lease.Spec.HolderIdentity, ""))
	}
	for key, want := range map[string]string{leaseResourceIDAnnotation: "a", leaseTaskAnnotation: ApplyNetworkAttachment,
		leaseAttemptAnnotation: "1", leaseJobIDAnnotation: first.Entry.JobID} {
		if lease.Annotations[key] != want {
			t.Errorf("Lease annotation %s = %q, want %q", key, lease.Annotations[key], want)
		}
	}

	// A long job keeps the slot after the reservation time; a delete waits too.
	h.clock.Step(2 * physicalReservation)
	expectWaiting(t, h.runNA(h.engine, DeleteNetworkAttachment, "b"))
	if len(h.na("b").Status.Jobs) != 0 {
		t.Fatal("a waiting task recorded an entry")
	}

	h.aap.finish(first.Entry.JobID, "successful", "", "")
	if out := h.runNA(h.engine, ApplyNetworkAttachment, "a"); !out.Succeeded() {
		t.Fatalf("first job: %+v", out)
	}
	if leaseHeld(h.lease()) {
		t.Fatal("the Lease is still held after the job ended")
	}
	expectLaunched(t, h.runNA(h.engine, DeleteNetworkAttachment, "b"))
}

func TestPhysicalSlotIsFreeDuringRetryBackoff(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	first := h.runNA(h.engine, ApplyNetworkAttachment, "a")
	h.aap.finish(first.Entry.JobID, "failed", `{"osac_error":{"message":"busy","retryable":true}}`, "")
	if out := h.runNA(h.engine, ApplyNetworkAttachment, "a"); !out.Retrying() {
		t.Fatalf("first job: %+v", out)
	}
	expectLaunched(t, h.runNA(h.engine, ApplyNetworkAttachment, "b"))
	h.clock.Step(3 * time.Minute)
	expectWaiting(t, h.runNA(h.engine, ApplyNetworkAttachment, "a"))
	if job := FindJob(h.na("a").Status.Jobs, ApplyNetworkAttachment, v1alpha1.NetworkJobManagerFabric); job.State != v1alpha1.NetworkJobStateRetrying {
		t.Fatalf("a waiting retry changed its entry: %+v", job)
	}
}

func TestPhysicalSlotIsPerFabricManager(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	expectLaunched(t, h.runNA(h.engine, ApplyNetworkAttachment, "a"))
	req := physicalReq(ApplyNetworkAttachment, "b")
	req.ManagerRef = &v1alpha1.NetworkManagerRef{Name: "other", AnsibleRole: "other.role"}
	out, err := h.engine.Run(h.ctx, h.na("b"), req)
	if err != nil {
		t.Fatal(err)
	}
	expectLaunched(t, out)
}

// A new leader has no memory of the old one: the running job keeps the slot,
// with the Lease and also without it (a job of an older operator version).
func TestPhysicalSlotSurvivesRestart(t *testing.T) {
	for _, leaseLost := range []bool{false, true} {
		h := physicalHarness(t, "a", "b")
		first := h.runNA(h.engine, ApplyNetworkAttachment, "a")
		if leaseLost {
			if err := h.client.Delete(h.ctx, h.lease()); err != nil {
				t.Fatal(err)
			}
		}
		h.clock.Step(2 * physicalReservation)
		restarted := New(h.client, h.client, h.aap, h.engine.cfg).WithClock(h.clock)
		expectWaiting(t, h.runNA(restarted, ApplyNetworkAttachment, "b"))
		h.runNA(restarted, ApplyNetworkAttachment, "a") // resumes tracking
		if got := h.lease().Annotations[leaseJobIDAnnotation]; got != first.Entry.JobID {
			t.Fatalf("lease lost %t: Lease job ID = %q, want %q", leaseLost, got, first.Entry.JobID)
		}
		h.aap.finish(first.Entry.JobID, "successful", "", "")
		h.runNA(restarted, ApplyNetworkAttachment, "a")
		expectLaunched(t, h.runNA(restarted, ApplyNetworkAttachment, "b"))
	}
}

// A Lease whose holder crashed before its Running entry blocks others only
// for the reservation time, and not at all once the holder is gone.
func TestPhysicalSlotTakesOverAnAbandonedLease(t *testing.T) {
	for _, holderGone := range []bool{false, true} {
		h := physicalHarness(t, "a", "b")
		if taken, err := h.engine.takePhysicalSlot(h.ctx, h.na("a"), physicalReq(ApplyNetworkAttachment, "a"), 1); err != nil || !taken {
			t.Fatalf("take = %t, %v", taken, err)
		}
		if holderGone {
			if err := h.client.Delete(h.ctx, h.na("a")); err != nil {
				t.Fatal(err)
			}
		} else {
			expectWaiting(t, h.runNA(h.engine, ApplyNetworkAttachment, "b"))
			h.clock.Step(physicalReservation)
		}
		expectLaunched(t, h.runNA(h.engine, ApplyNetworkAttachment, "b"))
	}
}

// Two replicas read a free Lease at once: the resourceVersion lets one win.
func TestPhysicalSlotConcurrentTakeHasOneWinner(t *testing.T) {
	for _, exists := range []bool{false, true} {
		h := physicalHarness(t, "a", "b")
		if exists {
			first := h.runNA(h.engine, ApplyNetworkAttachment, "a")
			h.aap.finish(first.Entry.JobID, "failed", `{"osac_error":{"message":"busy","retryable":true}}`, "")
			h.runNA(h.engine, ApplyNetworkAttachment, "a")
		}
		raced := false
		slow := New(h.client, interceptor.NewClient(h.client.(client.WithWatch), interceptor.Funcs{
			// The other replica takes the slot after this one listed the attachments.
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				err := c.List(ctx, list, opts...)
				if !raced {
					raced = true
					if taken, takeErr := h.engine.takePhysicalSlot(ctx, h.na("b"), physicalReq(ApplyNetworkAttachment, "b"), 1); takeErr != nil || !taken {
						t.Fatalf("other replica: take = %t, %v", taken, takeErr)
					}
				}
				return err
			},
		}), h.aap, h.engine.cfg).WithClock(h.clock)
		taken, err := slow.takePhysicalSlot(h.ctx, h.na("a"), physicalReq(ApplyNetworkAttachment, "a"), 2)
		if err != nil || taken {
			t.Fatalf("Lease exists %t: slow replica take = %t, %v", exists, taken, err)
		}
	}
}

func TestPhysicalSlotIsReleasedWhenTheLaunchIsNotRecorded(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	failure := errors.New("API unavailable")
	req := physicalReq(ApplyNetworkAttachment, "a")
	req.BeforeLaunch = func() error { return failure }
	if _, err := h.engine.Run(h.ctx, h.na("a"), req); !errors.Is(err, failure) {
		t.Fatalf("got %v", err)
	}
	if leaseHeld(h.lease()) {
		t.Fatal("the Lease is still held")
	}
	expectLaunched(t, h.runNA(h.engine, ApplyNetworkAttachment, "b"))
}

// A holder that stalls past its reservation launches nothing once another task
// took over the slot, and is retried.
func TestPhysicalSlotStalledHolderDoesNotLaunch(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	other := New(h.client, h.client, h.aap, h.engine.cfg).WithClock(h.clock)
	var second Outcome
	req := physicalReq(ApplyNetworkAttachment, "a")
	req.BeforeLaunch = func() error { // after the Lease, before the Running entry
		h.clock.Step(physicalReservation)
		second = h.runNA(other, ApplyNetworkAttachment, "b")
		return nil
	}
	out, err := h.engine.Run(h.ctx, h.na("a"), req)
	if err != nil {
		t.Fatal(err)
	}
	expectLaunched(t, second)
	if !out.Retrying() || out.Entry.JobID != "" || !strings.Contains(out.Entry.Message, messageSlotLost) {
		t.Fatalf("stalled holder: %+v", out)
	}
	if !leaseHeldBy(h.lease(), "uid-b") {
		t.Fatal("the stalled holder changed the Lease of the running job")
	}

	h.aap.finish(second.Entry.JobID, "successful", "", "")
	h.runNA(other, ApplyNetworkAttachment, "b")
	h.clock.Step(3 * time.Minute)
	expectLaunched(t, h.runNA(h.engine, ApplyNetworkAttachment, "a"))
}

// The stalled holder records its Running entry while another task takes over
// the Lease: the other task sees the entry and gives the slot back.
func TestPhysicalSlotTakeoverYieldsToARecordedHolder(t *testing.T) {
	h := physicalHarness(t, "a", "b")
	if taken, err := h.engine.takePhysicalSlot(h.ctx, h.na("a"), physicalReq(ApplyNetworkAttachment, "a"), 1); err != nil || !taken {
		t.Fatalf("take = %t, %v", taken, err)
	}
	h.clock.Step(physicalReservation)
	recorded := false
	other := New(interceptor.NewClient(h.client.(client.WithWatch), interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, ok := obj.(*coordinationv1.Lease); ok && !recorded {
				recorded = true
				na := h.na("a")
				setJob(na, v1alpha1.NetworkJobStatus{Task: ApplyNetworkAttachment, Manager: v1alpha1.NetworkJobManagerFabric,
					Attempt: 1, State: v1alpha1.NetworkJobStateRunning})
				if err := h.client.Status().Update(ctx, na); err != nil {
					t.Fatal(err)
				}
			}
			return c.Update(ctx, obj, opts...)
		},
	}), h.client, h.aap, h.engine.cfg).WithClock(h.clock)
	expectWaiting(t, h.runNA(other, ApplyNetworkAttachment, "b"))
	if !recorded || leaseHeld(h.lease()) {
		t.Fatalf("holder recorded %t, Lease held %t", recorded, leaseHeld(h.lease()))
	}
}
