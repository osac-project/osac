# Code and contract audit

Audited implementation: `e8715a802`, based on upstream commit `f06c126d9`.
This is a source audit and simulation result, not a deployed incident report.

## What the code establishes

| Source | Behavior |
|---|---|
| `osac-operator/internal/networktask/engine.go`, `launch` / `launchJob` | Persists Running with an empty job ID before launch. A launch error retains uncertainty and triggers label discovery. |
| Same file, `LostLaunchTimeout` | Discovery wait is two minutes. This constant does not establish a server-side commit or visibility guarantee. |
| Same file, `cancelEntryForDelete` | Empty successful discovery eventually marks the entry Cancelled and reports completion. Later calls can discover a late job while reconciliation continues. Discovery errors instead keep deletion waiting. |
| Same file, `resolveByLabel` | Chooses the lowest matching job ID and requests cancellation of duplicate matches. |
| `osac-operator/internal/controller/computeinstance_controller.go`, `removeVM` | After cancellation completes, runs deprovisioning and checks current VM-resource absence. |
| Same file, `handleDelete` | Removes the finalizer after required cleanup and status persistence, then forgets volatile engine tracking. |
| `osac-operator/pkg/aap/client.go`, `NewClient` | HTTP client timeout is 30 seconds. That is a client deadline, not a server rollback guarantee. |
| Same file, `LaunchJobTemplate` | Includes attempt label IDs in the launch payload. The template must allow labels on launch. |
| Same file, `ListJobsByLabel` / `listJobs` | Queries `labels__name`, ordered by ID, with bounded pagination. HTTP, parse, non-advancing pagination, and page-limit failures return errors instead of empty success. |
| Same file, `CancelJob` | Sends cancellation. Its source comment explicitly warns that already-dispatched tasks can continue. This needs confirmation for the deployed Controller/runner version. |

There is no AAP job-creation commit timestamp or durable proof of rollback in this cancellation path.
Empty successful discovery alone supplies no such proof in the inspected client code.

## Existing tests and intended tradeoff

`TestCancelForDeleteCancelsLateJob` in `internal/networktask/engine_test.go` already tests this sequence:

1. A launch fails and no job ID is recorded.
2. Two minutes of empty discovery allows cancellation to report done.
3. A late job appears and a later cancellation call discovers and cancels it.

That unit test keeps the resource available for another call. It does not test finalizer removal ending discovery first.
The new extended DST schedule explores that composition with the ComputeInstance deletion loop.

`internal/networktask/doc.go` explicitly states that jobs created after finalizer removal rely on managers' tombstones for deletion safety.
The inspected Network Manager Integration Contract, section 4.7 and its restart/job-tracking edge cases, also permits late jobs and relies on provider idempotency.
Reference: [network manager contract](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-network-manager-integration-contract-networking/design.md).
This is a stated recovery policy, not an established two-minute AAP upper bound.
The inspected local design copy mentions a 60-second launch timeout, while this source client uses 30 seconds. Verify deployed values.
The local design copy's revision and approval status were not established by this audit.

## VM provider protection needs validation

The default VM create workflow uses the submitted ComputeInstance snapshot and calls `osac.service.finalizer` before the template.
That helper logs and skips finalizer changes if its target is absent. The helper does not itself abort its caller on absence.
Relevant sources:

- `osac-aap/playbook_osac_create_compute_instance.yml`
- `osac-aap/collections/ansible_collections/osac/workflows/playbooks/compute_instance/create.yml`
- `osac-aap/collections/ansible_collections/osac/service/roles/finalizer/tasks/main.yaml`
- `osac-aap/collections/ansible_collections/osac/templates/roles/ocp_virt_vm/tasks/create.yaml`
- `osac-aap/collections/ansible_collections/osac/templates/roles/ocp_virt_vm/tasks/create_resources.yaml`

The inspected default VM resource-create path has no explicit tombstone check.
This does not prove absence of a deployment-specific hook, provider fence, webhook, or another protecting mechanism.
Even a start-time CR check needs evaluation against work already dispatched before deletion.
Collect the exact deployed playbook/collection revisions, overrides, and enforced fences before deciding whether the model omits a real protection.

## Conclusion and next evidence

The simulation demonstrates that the operator can release its finalizer under the modeled discovery delay while an accepted job remains create-capable.
Real-world impact depends on AAP visibility/commit semantics and deployed provider fencing.
No supported launch commit/rollback or read-visibility guarantee has been established here.
No upstream AWX code review is claimed by this audit. An upstream source interpretation alone cannot establish the target product build's guarantee.
The two live cases in [validation-plan.md](validation-plan.md) distinguish those possibilities.
Also retain a definitive no-launch case when evaluating any future fix, so deletion liveness is measured alongside safety.
Shared-engine changes would affect other callers, including networking and ClusterOrder controllers. Review those consumers before any functional fix.
