# NICo Backend Configuration Guide

This guide covers operating the bare-metal-fulfillment-operator (BMF) with the
NICo backend: how a host is released when a BareMetalInstance (BMI) is
deleted, what can hold that release, and how to recover a stuck deletion.
Installation values and prerequisites are covered by the
[NICo BMaaS design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7195-nico-bmaas-integration/design.md).

## Contents

- [Overview](#overview)
- [Release flow](#release-flow)
- [Outstanding power requests](#outstanding-power-requests)
- [Recovering an uncertain create](#recovering-an-uncertain-create)
- [References](#references)

## Overview

NICo deployments run with OSAC networking disabled
(`global.networking.provisioningEnabled=false`). NICo keeps the host on the
administrator-prepared `osac-provisioning` Flat VPC for the life of the
Instance — the existing
[BMaaS behavior when provider networking is disabled](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md#provider-networking-disabled)
— so BMF performs no offboard power-off or network teardown during release.

## Release flow

Deleting a BMI tears the host down in a fixed order. Each step keeps the
deletion finalizers — and the NICo claim on the Machine — until it completes:

1. **Networking handoff wait.** If OSAC networking was provisioned, BMF waits
   for the osac-operator ExternalIP cleanup, powers the host off, and removes
   the NetworkAttachment. Skipped entirely on the networking-disabled install.
2. **Provisioning job cancellation.** If the AAP provisioning job is still
   running, BMF cancels it and waits for it to terminate before triggering the
   deprovisioning job.
3. **AAP deprovisioning job.** BMF runs the AAP deprovisioning job, which
   deletes the NICo Instance and its Operating System and waits for NICo to
   sanitize the Machine (the job template arrives with OSAC-8775, see
   [below](#recovering-an-uncertain-create)).
4. **Outstanding power requests.** BMF waits until a recorded power request
   can no longer act on the Machine (see [below](#outstanding-power-requests)).
5. **Claim release.** BMF clears the Machine's
   `osac.openshift.io/bmi-uid` claim label — only if it still carries this
   BMI's UID — and the BMI is deleted. The Machine is available for reuse once
   NICo reports it Ready.

The saved Machine ID in `spec.externalHostID` drives every step, so release
resumes after a BMF restart, after a failed installation, and after the
Machine pool selector changed.

## Outstanding power requests

Power writes go through the NICo Machine power endpoint, which only
acknowledges a command (HTTP 202): NICo stores the accepted change as a power
policy and converges the hardware afterwards. If BMF's request times out, the
command may therefore have been accepted and still apply later. BMF records
the outstanding target on the BMI as the `osac.openshift.io/pending-power`
annotation; the annotation survives controller restarts and is cleared — by
normal power reconciliation or by the release flow — only once the
observation is settled and the stored policy has converged.

While the annotation is present, deletion holds at step 4 and re-observes the
tray power endpoint on every reconcile. That endpoint reports the observation
and the stored policy as independent sections that can describe different
instants, so release waits for both to agree:

- A **transitional** observation (`PoweringOn`/`PoweringOff`) or an
  **unavailable** one keeps the release waiting.
- A **settled** observation with a stored `On`/`Off` policy that disagrees
  with it keeps the release waiting: the accepted change has not applied yet.
- A **settled** observation with a **converged** policy — the stored `On`/`Off`
  policy matches the observation, or the policy cannot queue changes
  (`PowerManagerDisabled`, `NotApplicable`) — means the request has drained.
  BMF clears the annotation and completes the release.
- A policy the endpoint **cannot read** is treated as pending: release waits
  rather than assuming the command drained.

If deletion is stuck in `Deleting` phase and the BMI carries the annotation,
the `PowerSynced` condition reports `Waiting for the outstanding power
request to settle before release`, and the operator logs carry the same
waiting message with the reason. A reading that stays unavailable points at
the NICo site (tray reachability); once NICo reports a settled, converged
state again, the next reconcile completes the release. An administrator can
also confirm the Machine's state in NICo and, when certain no request is
outstanding, remove the annotation from the BMI to let release proceed. The
same hold and recovery apply to every backend's release flow: a recorded
power request keeps deletion waiting until the provider reports it settled,
and removing the annotation is the escape hatch for each backend.

## Recovering an uncertain create

**Implemented today.** BMF's deprovisioning gate is generic and already
enforced for every backend: while the latest AAP deprovisioning job is
non-terminal, the claim and deletion finalizers stay and BMF keeps polling;
AAP deprovisioning jobs block deletion on failure, so a failed job is
re-launched with exponential backoff instead of releasing the host; recorded
earlier attempts are observed before release. The
`DeprovisionTemplateComplete` condition and the job history in the BMI status
show which attempt is current.

**Pending dependency.** The NICo deprovisioning job template is OSAC-8775
and does not exist yet. Today a provisioned NICo BMI cannot complete step 3:
with a real template ID the job launch fails and deletion retries, and with
the noop template deprovisioning is skipped entirely (validation installs
only). What the job will report when it cannot determine whether the NICo
Instance was created — for example, when the create call timed out and REST
cannot resolve it — is that task's contract; the design expects the job to
keep the outcome unresolved (non-terminal, or failed in a way that blocks
deletion) so that the implemented hold-and-retry above applies unchanged.

Once OSAC-8775 lands, resolving an uncertain outcome is a NICo-side check:

1. Inspect the site workflow for the Machine (via the NICo CLI or API) and
   the tenant's Instance list for an Instance labeled with this BMI's UID.
2. Check the Core allocation records for the Machine.
3. If the Instance exists, delete it (and the BMI's Operating System
   definition) or let the site workflow finish sanitizing the Machine; if it
   does not, confirm the Machine reports Ready.

Once the site workflow and Core allocation establish the outcome, the job's
next run (or its backoff retry) succeeds and the release resumes from step 4
automatically — no BMF-side intervention is required.

## References

- [NICo BMaaS integration design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7195-nico-bmaas-integration/design.md)
- [BMaaS networking design — provider networking disabled](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md#provider-networking-disabled)
