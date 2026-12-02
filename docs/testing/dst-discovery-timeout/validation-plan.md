# Deployment validation plan

Status: prepared, not executed. Owner: target VMaaS deployment operator with AAP and hub audit access.
Use an existing, explicitly authorized disposable test deployment or tenant. No new local AAP is requested.
The deployment owner selects the fault mechanism and exact instrumentation for its versions.
This plan does not authorize faults against shared production traffic or unrelated jobs.

## Collect the target identity first

Record in a restricted evidence bundle, with credentials and confidential endpoints removed from shared copies:

- AAP version and exact automation-controller build/image digest, gateway build, and database topology/version.
- OSAC operator/fulfillment image digests and source revisions.
- Execution-environment image digest, Ansible/runner versions, deployed OSAC collection/playbook revision, and custom workflow hooks.
- Public route through gateway, reverse proxy, ingress, and Controller, with each request timeout, retry policy, and relevant caching/read-routing behavior.
- OSAC client timeout, identity/role, organization, and job-template configuration including `ask_labels_on_launch` and launch/cancel permissions.
- Any provider tombstone, deletion fence, lifecycle admission guard, and when it is enforced relative to actual VM writes.
- Clock synchronization and timestamp resolution for the Controller, route instrumentation, operator, and Kubernetes audit source.

Do not infer the deployed build from a catalog tag, repository main, or the single-node lab skill's default version.

## Common observations

Give every attempt a unique correlation label using OSAC's normal label mechanism.
Correlate attempt label, request correlation ID, Controller job ID, tenant, ComputeInstance API ID, and Kubernetes UID.
Use synthetic resources and pseudonymize identities consistently when sharing.

Capture an ordered UTC timeline. Mark client-observed times separately from authoritative server times.
Use correlated Controller/database instrumentation to establish commit or rollback.
A client timeout, HTTP status alone, gateway forwarding record, or job `created` field is not proof of transaction commit timing.
If authoritative transaction instrumentation is unavailable, mark commit timing unknown and the result inconclusive on that point.

| Observation | Required evidence |
|---|---|
| Launch | Sanitized URL/method, requested label IDs, template ID, start/end time, status, correlation ID, transport outcome |
| Commit/rollback | Authoritative server-side evidence, transaction/request correlation, and whether processing continued after disconnect |
| Discovery as OSAC | Every `labels__name` query, status, result job IDs, pagination and timing, using the actual OSAC principal |
| Admin comparison | Same label queries plus job detail and job-label relations, Controller node/route, and creation/modified/status timestamps |
| Cancellation | Request and acknowledgement time/status, job detail until terminal, explanation, last runner activity, and last backend write |
| OSAC deletion | CR UID/API ID, durable `status.jobs`, deletionTimestamp, finalizer patches/removal and CR disappearance |
| VM resources | Kubernetes audit for VM/VMI, DataVolume, launcher Pod and Secret writes/deletes, ownership, actor and last write |

Capture discovery repeatedly before and after the two-minute decision boundary and until all accepted/delayed operations are accounted for.
Select and record the sampling interval. A one-second interval is a proposed starting point, not proof that shorter events cannot occur.
Disable proxy caching only in the isolated test route if testing whether caching caused an observation difference. Record that change explicitly.

## Case A: response lost after commit

1. Launch through the deployment's normal route with the normal OSAC principal and attempt label.
2. Establish that Controller committed job creation using server-side evidence.
3. Drop the response on the return path after commit. Do not delay submission in this case.
4. Observe OSAC's uncertain state and restart recovery, then request deletion of the test VM.
5. Collect OSAC-principal and admin discovery/detail/label observations concurrently.
6. Follow cancellation through terminal status and last backend write, then compare with finalizer removal.

Question: can a committed job be absent from successful OSAC label discovery, and why?
If it is visible promptly, this run does not reproduce the three-minute visibility model. It does not establish a universal bound.

## Case B: client times out before commit

1. Use a distinct attempt label and record the request deadline.
2. Apply controlled server-side processing/transaction delay, or a separately recorded route delay, before commit.
3. Let the client time out, and establish whether the request was forwarded and whether the Controller continues, commits later, or rolls back.
4. Request deletion and collect the same discovery, cancellation, finalizer, and backend-write timeline as Case A.
5. Continue observations until the delayed request and any dispatched tasks are conclusively accounted for.

A delayed request held only at a proxy tests route queueing. It must not be reported as a Controller transaction that continued after disconnect.
Question: can processing commit after the client deadline and OSAC's empty-discovery wait, and can that work survive deletion?

## Definitive no-launch control

For any proposed fix, separately prevent the test request from being forwarded, or obtain authoritative rollback with no queued processing remaining.
Verify that no job or VM side effect appears and that deletion still completes.
An empty label query alone cannot establish this control's no-launch precondition.
Do not conflate this with deleting a CR before any launch was attempted.

## Interpret separately

| Evidence | Interpretation |
|---|---|
| Admin finds the job but no attempt label exists | Label acceptance/configuration/association issue, not demonstrated read-visibility delay |
| Admin finds job and label but OSAC sees empty success | Investigate principal permissions, filtering, route/read routing or caching |
| Neither principal sees a job until authoritative late commit | Delayed processing/commit, not delayed reads of a committed job |
| Correlated rollback and proof no pending work remains | Definitive no-launch case |
| Live or create-capable work survives finalizer removal without a provider fence | Candidate unsafe deletion confirmed for the captured environment |
| Supported fence rejects late writes | Model must represent that fence and its races before claiming resource leakage |

A cancellation acknowledgement alone is insufficient. Even terminal job status needs comparison with already-dispatched backend tasks and their final writes.
A finite set of successful runs cannot establish a hard upper bound. Request a supported product guarantee if relying on one.

## Completion and cleanup

Return redacted configuration, timeline, exact commands/instrumentation, raw-evidence references, observed result and remaining unknowns.
Do not call the candidate closed solely because one happy-path run succeeds.
For a future fix, preserve the original failing schedule and add a definitive no-launch case showing deletion still completes.
The deployment owner inventories and removes only test-owned residual jobs/resources through its approved cleanup process.
No real-AAP validation or cleanup has been performed as part of preparing this plan.
