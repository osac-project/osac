# Disposable registration-pause fixture

This opt-in fixture pauses **initial Volume registration for one run-owned VM**.
The deployed Fulfillment controller publishes its real
`PROVISIONED=False` / `VolumeRegistrationPending` condition before dispatching
registration. Release or absolute expiry resumes the existing registration path.
It does not simulate API responses, change tenant permissions, or manufacture IDs.

## Prerequisites and boundaries

- Obtain approval for the exact disposable controller Deployment and cluster.
  A separate checkout or namespace does not establish isolation; follow
  [multi-branch isolation](../../../../docs/MULTI-BRANCH-ISOLATION.md).
- Build/deploy the controller containing this fixture through the component's
  documented image target. The helper never changes images or installs OSAC.
  Do not redeploy a shared cluster or stop reconciliation globally.
- Supply an explicit kubeconfig **and context**, namespace, Deployment,
  container and ServiceAccount on every command. The controller itself uses
  in-cluster credentials: the fixture lives in the controller's cluster, not
  an arbitrary workload hub.
- The setup identity needs namespaced Deployment `get,patch`, Pod `list`,
  ServiceAccount `get`, ConfigMap `get,create,update,delete` and Role/RoleBinding
  `get,create,delete`, plus authority to grant the proposed Role. Self-access
  reviews must be available. Permission denial is a setup failure; never
  automatically broaden access or change tenant RBAC.
- Use fresh label-safe run IDs and unique VM names. Before installation, check
  through the non-admin tenant public API that no VM exists with the selected
  tenant/project/name. The helper does not have public API credentials and
  cannot make this check for you.
- Verify the normal controller, hub and storage-tier prerequisites. A held VM
  never reaches a workload CR; after release, ordinary provisioning may run.

## Command contract

Run from `fulfillment-service/` with Go and cluster credentials available.
The following variables are placeholders for the explicitly approved target,
not ambient defaults. `PRIVATE_RUN_DIRECTORY` must already exist with mode
`0700`; retain its `0600` journal until cleanup has been verified.

```bash
fixture=(go run ./it/fixtures/registration-pause/cmd
  --kubeconfig="$FIXTURE_KUBECONFIG" --context="$FIXTURE_CONTEXT"
  --namespace="$FIXTURE_NAMESPACE" --deployment="$FIXTURE_DEPLOYMENT"
  --container="$FIXTURE_CONTAINER" --service-account="$FIXTURE_SERVICE_ACCOUNT"
  --journal="$PRIVATE_RUN_DIRECTORY/registration-hold.json")

"${fixture[@]}" --action=install --run-id="$RUN_ID" \
  --tenant="$TENANT_ID" --project="$PROJECT_ID" --vm-name="$VM_NAME" \
  --lifetime=5m

"${fixture[@]}" --action=ready
```

`install` creates the lease and narrowly scoped RBAC, durably journals their
UIDs, then adds one controller argument using UID/resourceVersion preconditions.
The controller Role permits only `get,update` on that exact ConfigMap. It has
no ConfigMap list/watch/create/delete access. Existing fixture arguments or
conflicting Deployment changes fail setup rather than being overwritten.

`ready` is a single bounded check, not a wait loop. Retry it with a bounded
deadline in your test harness; **do not create the VM until it succeeds**.
It checks an active, unchanged lease, Deployment rollout status and absence of
old live controller Pods. Expiry during rollout fails setup: clean up and use
a new reservation, never extend or backdate this one.

After readiness, create the VM using the intended non-admin tenant public API,
save its returned ID in the VM ownership journal, then retry `bind` until the
controller's durable binding is observed:

```bash
"${fixture[@]}" --action=bind --vm-id="$VM_ID"
```

`bind` only verifies/journals the controller's existing binding. It never writes
a VM ID to the ConfigMap or backend. Observe public Get/List with the same
non-admin identity intended for Playwright. Across multiple scheduled retries,
require pending status and empty `status.volumes`; check an unrelated run-owned
control VM can register normally.

```bash
"${fixture[@]}" --action=release
```

Release is idempotent and resourceVersion-protected. An independent expiry test
omits this command until the original deadline has passed. Both scenarios must
observe one boot Volume ID, exactly one matching tenant-visible Volume record,
and removal of the registration-pending reason. Unit tests or browser response
interception alone do not establish this deployed API result.

Successful commands print only `{"action":"<action>","result":"ok"}` on
stdout. Any error exits nonzero; a not-ready rollout is **not** success. The
default operation timeout is 30 seconds (`--timeout` overrides it); Kubernetes
requests also have a five-second timeout. No command prints credentials or raw
Kubernetes responses. Do not share the private journal as test evidence.

## Lease and restart contract

The startup argument is:

```text
--test-volume-registration-hold=<namespace>/<content-addressed-name>@<original-uid>
```

Without it, no fixture client is constructed and normal behavior is unchanged.
The ConfigMap's `data["lease.json"]` contains this schema:

```json
{
  "version": 1,
  "runID": "fresh-run-identifier",
  "tenant": "exact-tenant-id",
  "project": "",
  "vmName": "fresh-run-owned-vm-name",
  "armedAt": "2026-12-22T12:00:00Z",
  "expiresAt": "2026-12-22T12:05:00Z",
  "vmID": "",
  "released": false
}
```

The timestamps above illustrate the format, not a usable reservation. The
helper generates current UTC timestamps. Lifetime defaults to five minutes and
cannot exceed ten. `TestRegistrationHoldName` derives the name from the canonical
immutable reservation. Do not choose a name by hand or edit selectors/deadlines.

Only `vmID` (once, by controller CAS) and `released` (false → true) may change.
The selector includes exact tenant/project/name and the VM creation window;
the first bound VM ID is permanent. A second VM cannot inherit the hold by
reusing a deleted VM's name. Controller restarts retain the original deadline
and binding. ConfigMap replacement is rejected, including across restarts,
because the startup configuration pins the original UID. A ConfigMap that is
missing at startup yields a permanently inactive hold instead of failing
controller startup; a lease deleted or replaced at runtime terminates the
hold the same way. A lease that cannot be read or parsed at startup (for
example a removed RoleBinding or a corrupted document) leaves the hold in a
degraded state: it gates nothing, retries the lease on every reconciliation,
adopts it once it becomes readable, and expires at most ten minutes after
controller startup so a restart can never block unrelated reconciliation.
Keep the runner host's clock in sync with the cluster: the lease timestamps
and the VM creation window are compared against the controller's clock, so
skew can make the hold silently decline the selected VM or delay adoption
of a reservation that appears armed in the future.

Deletion, existing workloads, recorded Volume IDs and already-attempted
registrations bypass this initial-registration gate. Transient control errors
are retryable only until the original deadline; expiry then bypasses the gate
without a Kubernetes read. This does not authorize modifying an attempted
registration marker or deleting/recreating backend state.

## Failure teardown and abort recovery

Register teardown **before** VM creation:

1. Release first, including on assertion failure. Preserve retained fixtures.
2. Delete only VMs and Volumes whose returned IDs and tenant/project/name match
   the separate VM ownership journal, using normal APIs and existing lifecycle
   rules. Confirm their absence. Never clear status, force finalizers or modify
   a shared storage tier to make cleanup pass.
3. Remove the fixture only after the owned resource cleanup is verified:

   ```bash
   "${fixture[@]}" --action=cleanup
   ```

Cleanup releases again, removes only the exact journaled argument and verifies
the unconfigured controller rollout before deleting fixture objects. It is a
single attempt; if the rollout check fails, retry with a bounded harness deadline.
Object deletion requires matching run labels, original UIDs and fresh
resourceVersions. Concurrent unrelated Deployment argument changes are
preserved. Replaced/changed objects are retained with an error, never adopted.
Cleanup never deletes VMs, Volumes, PVCs, tenants or storage tiers itself.

For process abort, reuse the **same journal and explicit target** for release
and cleanup. A `.lock` prevents concurrent commands. After a hard kill, verify
that no process is using the journal before manually removing only its stale
`.lock`; never remove a lock to bypass a running owner. Do not start a new
installation over an existing journal. Absolute expiry still permits backend
progress if the runner is gone.

A crash or uncertain Create response between Kubernetes object creation and
UID journaling can leave an object without a recorded UID. The helper refuses
to adopt/delete it. Preserve the journal, report incomplete cleanup and request
an ownership-verified operator decision; never report this as successful cleanup.
If an install checkpoint fails, the helper attempts a UID- and resourceVersion-
protected deletion and confirms absence before reporting that object removed.
Earlier journaled objects can still remain. If removal is unconfirmed, it retries
the ownership checkpoint; use the same journal for cleanup if that retry succeeds.
If the checkpoint remains unavailable, preserve the journal and request an
ownership-verified operator decision instead of adopting the object by name.
If no initial checkpoint was saved, no fixture objects were knowingly created.
Keep such failures distinct from the live hold/release evidence.

## Local validation

```bash
go test ./it/fixtures/registration-pause/... -count=1
```

These are local fake-client and filesystem checks. They do not contact a cluster
or prove real API-server concurrency, rollout behavior or tenant-visible status.
