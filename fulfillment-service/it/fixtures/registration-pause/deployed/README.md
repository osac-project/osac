# Deployed registration-hold consumer

This opt-in suite exercises the real public API and deployed controller. It does
not invoke the parent integration suite's identity, tenant or quota setup.

## Prerequisites

- An explicitly authorized controller running a build with the test-hold flag.
  The suite changes its arguments, not its image.
- Existing ready VM prerequisites and a non-admin observer with public VM
  Create/Get/List/Delete and Volume Get/List permissions, but not Roles/Create.
- Enough existing quota for two boot-only VMs concurrently. The suite never
  changes quotas or shared defaults.
- A private existing-observer token file, or a private JSON credentials file
  containing only `{"password":"<existing password>"}`. The latter uses the
  established OAuth password flow and refreshes tokens without editing identities.
- A private journal directory. Preserve it after interruption or failed cleanup.

## Run

From `fulfillment-service/`, prepare a settings JSON file using explicit values:

```json
{
  "kubeconfig": "/absolute/path/to/kubeconfig",
  "context": "authorized-context",
  "namespace": "authorized-namespace",
  "deployment": "fulfillment-controller",
  "container": "controller",
  "serviceAccount": "controller-service-account",
  "apiAddress": "public-api.example.com:443",
  "caCert": "/absolute/path/to/ca.pem",
  "credentialsFile": "/private/path/to/observer-credentials.json",
  "issuerURL": "https://identity.example.com/realms/osac",
  "observer": "existing-observer",
  "tenant": "existing-tenant",
  "project": "",
  "specFile": "/private/path/to/boot-only-spec.json",
  "storageTier": "existing-tier",
  "bootSizeGiB": 20,
  "journalDirectory": "/private/path/to/run-journals"
}
```

Alternatively, replace `credentialsFile` and `issuerURL` with `tokenFile` pointing
to a private, renewable bearer-token file. The configured identity must match
the presented token. TLS verification is enabled by default; `insecureTLS: true`
is reserved for an explicitly authorized lab exception.

The spec file is a public `ComputeInstanceSpec` JSON object referencing existing
resources. It must resolve an existing instance type — `spec.instance_type` is
always required, including when the template provides no default — and a boot
disk on the configured storage tier. It must have no additional disks or
automatic external IP allocation. Do not copy another VM's resolved IP/MAC
allocation data.

First run the read-only preflight:

```bash
OSAC_REGISTRATION_HOLD_TEST=true \
OSAC_REGISTRATION_HOLD_PREFLIGHT=true \
OSAC_REGISTRATION_HOLD_CONFIG=/private/path/to/settings.json \
go test ./it/fixtures/registration-pause/deployed \
  -run TestDeployedRegistrationHold -count=1 \
  -ginkgo.focus='existing observer preflight' -timeout=3m
```

Then optionally gate provisioning health before the hold scenarios with the
baseline entry (one plain, never-held VM through the same observer, spec and
ownership-verified teardown; installs no fixture):

```bash
OSAC_REGISTRATION_HOLD_TEST=true \
OSAC_REGISTRATION_HOLD_BASELINE=true \
OSAC_REGISTRATION_HOLD_CONFIG=/private/path/to/settings.json \
go test ./it/fixtures/registration-pause/deployed \
  -run TestDeployedRegistrationHold -count=1 \
  -ginkgo.focus='baseline provisioning health' \
  -ginkgo.json-report=/private/path/to/baseline-report.json -timeout=35m
```

Then run the live lifecycle scenarios:

```bash
OSAC_REGISTRATION_HOLD_TEST=true \
OSAC_REGISTRATION_HOLD_CONFIG=/private/path/to/settings.json \
go test ./it/fixtures/registration-pause/deployed \
  -run TestDeployedRegistrationHold -count=1 \
  -ginkgo.focus='real public registration hold' \
  -ginkgo.json-report=/private/path/to/report.json -timeout=90m
```

Without the explicit opt-in, the deployed suite reports **Not run**. Local
configuration and ownership tests still run normally.

## Cleanup and limitations

Cleanup releases first, deletes only ownership-verified run VMs through the
public API, waits for normal VM/Volume garbage collection, then removes only
the journaled fixture. Separate cleanup callbacks allow another VM's teardown
to run even if one fails. Failed VM cleanup retains the released fixture and
journals for recovery; it is not a successful test result.

For an abrupt process termination, use `lease.json` with the [fixture controls](../README.md)
to release the bounded lease. Verify the exact IDs, tenant/project, names, run
labels and creation window from `vms.json` before deleting run VMs through the
public API. Do not remove fixture objects until all attempted VMs and their
Volumes are absent. Never force finalizers, status, disk IDs or shared storage.

The scenarios prove registration pending, explicit release, independent absolute
expiry, unaffected control registration, stable single-Volume recovery, the
released VM continuing to its Running state, and normal teardown. The optional
baseline entry proves the same spec reaches Running with no hold installed.
They do not assert full guest readiness (console or SSH) or browser rendering.
The `-timeout` value must exceed Ginkgo's own budgets: the per-spec deadline
covers the body plus cleanup-node starts, and cleanup nodes then run on their
own `NodeTimeout`s even once that deadline has passed.
