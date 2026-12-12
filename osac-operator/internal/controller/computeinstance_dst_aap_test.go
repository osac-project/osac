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
	"slices"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/pkg/aap"
)

type dstCheckpoint string

const (
	dstBeforeCreate          dstCheckpoint = "before-first-reconcile"
	dstFinalizedCreate       dstCheckpoint = "creation-finalizer-written"
	dstProvisionReserved     dstCheckpoint = "provision-reserved"
	dstProvisionAccepted     dstCheckpoint = "provision-accepted"
	dstProvisionIdentified   dstCheckpoint = "provision-job-id-written"
	dstProvisionSucceeded    dstCheckpoint = "provision-success-written"
	dstReadyWritten          dstCheckpoint = "readiness-written"
	dstProvisionObserved     dstCheckpoint = "provision-reconcile-returned"
	dstDeprovisionReserved   dstCheckpoint = "deprovision-reserved"
	dstDeprovisionAccepted   dstCheckpoint = "deprovision-accepted"
	dstDeprovisionIdentified dstCheckpoint = "deprovision-job-id-written"
	dstDeprovisionSucceeded  dstCheckpoint = "deprovision-success-written"
	dstFinalizedDelete       dstCheckpoint = "deletion-finalizer-removed"
	dstControllerCrash       dstCheckpoint = "simulated-controller-crash"
)

type dstOperation struct {
	launch    wlLaunch
	owner     dstOwner
	visibleAt time.Time
	canCreate bool
}

type dstAAP struct {
	*wlFakeAAP
	sim *dstSimulation
	// This ledger retains provider work even when job discovery cannot see it.
	operations            map[int]*dstOperation
	loseProvisionResponse bool
	hideProvisionFor      time.Duration
	failDiscovery         int
	failDeprovision       int
	lateProvision         bool
	cancelRequests        []string
	missedDiscoveries     int
	failedDiscoveries     int
}

func (s *dstSimulation) atCheckpoint(checkpoint dstCheckpoint) {
	if s.checkpoint != nil {
		s.checkpoint(checkpoint)
	}
}

func (a *dstAAP) LaunchJobTemplate(ctx context.Context, req aap.LaunchJobTemplateRequest) (*aap.LaunchJobTemplateResponse, error) {
	resp, err := a.wlFakeAAP.LaunchJobTemplate(ctx, req)
	if err != nil {
		return nil, err
	}
	job := a.launches[len(a.launches)-1]
	if job.label == "" {
		a.sim.fail("provider accepted an unlabeled operation")
	}
	network, _ := job.vars["vm_network"].(map[string]any)
	labels, _ := network["labels"].(map[string]any)
	resource, _ := job.vars["resource"].(map[string]any)
	metadata, _ := resource["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	apiID, _ := labels[computeInstanceIDVMLabel].(string)
	uid, _ := metadata["uid"].(string)
	tenant, _ := annotations[osacTenantKey].(string)
	owner := dstOwner{apiID: apiID, uid: types.UID(uid), tenant: tenant}
	if owner != a.sim.owner || network["namespace"] != dstNamespace {
		a.sim.fail("lifecycle invariant: job %d changed resource ownership: owner=%+v namespace=%v", job.id, owner, network["namespace"])
	}
	op := &dstOperation{launch: job, owner: owner, visibleAt: a.sim.clock.Now()}
	a.sim.evidence.accepted = append(a.sim.evidence.accepted, dstAcceptedOperation{
		id: job.id, owner: owner, creates: job.template == dstProvision,
	})
	a.operations[job.id] = op
	a.sim.record("job=%d template=%s label=%s owner=%s accepted", job.id, job.template, job.label, op.owner.apiID)
	switch job.template {
	case dstProvision:
		a.sim.provisionAccepted = true
		op.canCreate = true
		op.visibleAt = op.visibleAt.Add(a.hideProvisionFor)
		a.scheduleProvision(op)
		a.sim.atCheckpoint(dstProvisionAccepted)
		if a.loseProvisionResponse {
			a.loseProvisionResponse = false
			a.sim.record("job=%d accepted response lost", job.id)
			return nil, errors.New("simulated response lost after provider accepts launch")
		}
	case dstDeprovision:
		if a.lateProvision && a.canStillCreate() {
			a.sim.fail("deprovision started while an accepted provision could still create resources")
		}
		a.scheduleDeprovision(op)
		a.sim.atCheckpoint(dstDeprovisionAccepted)
	default:
		a.sim.fail("unexpected job template %q", job.template)
	}
	return resp, nil
}

func (a *dstAAP) ListJobsByLabel(ctx context.Context, label string) ([]aap.Job, error) {
	jobs, err := a.wlFakeAAP.ListJobsByLabel(ctx, label)
	if err != nil {
		return nil, err
	}
	var visible []aap.Job
	for _, job := range jobs {
		op := a.operations[job.ID]
		if op.launch.template == dstProvision && a.failDiscovery > 0 {
			a.failDiscovery--
			a.failedDiscoveries++
			a.sim.record("job discovery fails label=%s", label)
			return nil, errors.New("simulated temporary job discovery failure")
		}
		if a.sim.clock.Now().Before(op.visibleAt) {
			a.missedDiscoveries++
			continue
		}
		visible = append(visible, job)
	}
	a.sim.record("discovery label=%s visible=%d", label, len(visible))
	return visible, nil
}

func (a *dstAAP) CancelJob(ctx context.Context, id string) error {
	job, err := a.GetJob(ctx, id)
	if err != nil {
		return err
	}
	op := a.operations[job.ID]
	if !a.lateProvision || op.launch.template != dstProvision {
		if err := a.wlFakeAAP.CancelJob(ctx, id); err != nil {
			return err
		}
		if op.launch.template == dstProvision {
			op.canCreate = false
			a.sim.evidence.settled[job.ID] = true
		}
		return nil
	}
	a.cancelRequests = append(a.cancelRequests, id)
	a.sim.record("cancel accepted job=%s provider-status=%s can-create=%t", id, job.Status, op.canCreate)
	// Accept the request. The provider can still finish successfully.
	return nil
}

func (a *dstAAP) canStillCreate() bool {
	for _, op := range a.operations {
		if op.canCreate {
			return true
		}
	}
	return false
}

func (a *dstAAP) scheduleProvision(op *dstOperation) {
	s := a.sim
	id := strconv.Itoa(op.launch.id)
	createAfter := 3 * time.Second
	if a.lateProvision {
		createAfter = 35 * time.Second
		s.schedule(0, "provision job starts", func() { a.setJobStatus(id, "running") })
	} else {
		s.schedule(time.Second, "provision job completes", func() {
			if op.canCreate {
				a.setJobStatus(id, "successful")
			}
		})
	}
	s.schedule(createAfter, "provider creates resources", func() {
		if !op.canCreate {
			return
		}
		if len(s.resources) == 0 {
			s.createResources(op.owner)
		}
		s.evidence.settled[op.launch.id] = true
		op.canCreate = false
		a.setJobStatus(id, "successful")
		s.record("provision terminal job=%s owner=%s", id, op.owner.apiID)
		s.schedule(0, "VM ready observation", s.reconcile)
	})
}

func (a *dstAAP) scheduleDeprovision(op *dstOperation) {
	s := a.sim
	id := strconv.Itoa(op.launch.id)
	if a.failDeprovision > 0 {
		a.failDeprovision--
		s.schedule(time.Second, "deprovision job fails", func() {
			a.setJobStatus(id, "failed")
			s.record("deprovision terminal job=%s status=failed", id)
		})
		return
	}
	s.schedule(time.Second, "deprovision job completes", func() {
		a.setJobStatus(id, "successful")
	})
	// Use the identities captured when the request was accepted. A delayed
	// effect does not get to discover new same-named resources as targets.
	targets := slices.Clone(s.resources)
	s.schedule(s.removeResourcesAfter, "provider removes resources", func() {
		a.removeOwnedResources(op, targets)
	})
}

func (a *dstAAP) removeOwnedResources(op *dstOperation, targets []client.Object) {
	s := a.sim
	for _, target := range targets {
		current := target.DeepCopyObject().(client.Object)
		key := client.ObjectKeyFromObject(target)
		err := s.store.Get(s.ctx, key, current)
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			s.fail("provider model: read %T %s: %v", current, key, err)
		case current.GetUID() != target.GetUID():
			s.record("stale effect job=%d ignored %T %s oldUID=%s currentUID=%s", op.launch.id, current, key, target.GetUID(), current.GetUID())
			continue
		case current.GetLabels()[computeInstanceIDVMLabel] != op.owner.apiID ||
			current.GetAnnotations()[osacTenantKey] != op.owner.tenant:
			s.fail("lifecycle invariant: deprovision %d attempted to remove another owner's resource", op.launch.id)
		}
		if err := s.store.Delete(s.ctx, current); err != nil {
			s.fail("provider model: remove %T %s: %v", current, key, err)
		}
		s.evidence.removed[current.GetUID()] = true
		s.resources = slices.DeleteFunc(s.resources, func(obj client.Object) bool { return obj.GetUID() == current.GetUID() })
	}
}
