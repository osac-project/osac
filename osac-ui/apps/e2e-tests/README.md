# Persisted OSAC UI E2E tests

This package contains committed Playwright tests for the OSAC UI against a
real, already-deployed environment. The browser harness and Playwright
projects live in [`apps/playwright`](../playwright); shared page helpers,
locators, and CLI helpers live in `libs/`.

The tests under `src/` are UI journeys, not unit tests. Use the app's Vitest
tests for isolated components. Use this package when the test must prove a real
browser flow through the deployed UI, authentication, proxy, and fulfillment
service. The separate `helper-tests/` directory checks the shared helpers in an
isolated browser with simulated responses.

## AI grid routing with production bundles

The AI grid browser suite loads the built OSAC shell, the AI grid federated
remote, and the standalone console through Playwright request interception.
Run from `osac-ui/` to build and test all three artifacts from the same revision:

```sh
git rev-parse HEAD
pnpm install --frozen-lockfile
pnpm --filter @osac/app-frontend build
(
  cd plugins/ai-grid/frontend
  pnpm install --frozen-lockfile
  pnpm exec vite build --config vite.plugin.config.ts --outDir node_modules/.osac-shell-test/plugin
  pnpm exec vite build --outDir node_modules/.osac-shell-test/standalone
)
pnpm --filter @osac/e2e-tests exec playwright install chromium
pnpm --filter @osac/e2e-tests test:ai-grid
```

The suite intercepts session, provider, and Perses API responses, keeps writes
in test memory, and serves remote assets from a separate browser origin. It
does not require a local server or deployment credentials. Use the deployed
E2E harness to verify live proxy authorization, authentication, and CSP headers.
Failed browser tests preserve traces in `apps/playwright/test-results/ai-grid/`.

## Directory structure

```text
apps/e2e-tests/
├── src/
│   ├── generic/                tenant, infrastructure, and catalog administration tests
│   ├── networking/             External IP, Security group and Subnet flows with their test data
│   ├── secrets/                Windows user-data Secret console journey with its test data
│   ├── shared/                 resource configuration and run state used by both suites
│   └── vmaas/                  VM creation, deletion, resize, and power actions
├── helper-tests/               isolated helper regression tests
├── container/
│   └── unit_tests/             container script tests
├── run_scripts/
│   ├── unit_tests/             runner script and report tests
│   ├── prepare-setup-for-ui-run.sh  install and validate prerequisites
│   └── run-ui-e2e.sh                run the configured VMaaS flow tags
├── extravars.yaml               VMaaS flow configuration
├── package.json                 package-local test and typecheck commands
├── playwright.helpers.config.ts isolated helper test configuration
└── tsconfig.json                TypeScript configuration

apps/playwright/
└── playwright.config.ts        browser projects and test discovery

libs/
├── locators/                   stable page locators
├── test-utils/                 login, page actions, waits, assertions, progress
└── osac-cli/                   OSAC CLI helpers used by UI flows
```

Add platform-wide UI tests under `src/generic/`, networking flows under
`src/networking/` with their own test data, and VM-specific journeys under
`src/vmaas/`. The VMaaS full flow runs the generic setup and cleanup specs
through Playwright project dependencies and teardowns. Committed tests belong
here. The gitignored `apps/playwright/scratch/` directory is for throwaway
manual verification.

Use one `.spec.ts` file per focused journey. Keep reusable flow code beside
the feature when it is feature-specific; move genuinely shared behavior to
`libs/test-utils`. Use locators from `libs/locators` rather than duplicating
CSS or DOM selectors in a test.

## Adding a non-VMaaS test

Register a project with a focused spec pattern in `apps/playwright/playwright.config.ts`:

```ts
{
  name: 'projects',
  testDir: genericDir,
  testMatch: /projects\.spec\.ts$/,
  use: { ...devices['Desktop Chrome'], storageState: AUTH_FILE },
  dependencies: ['setup'],
}
```

Use the existing `setup` project and `AUTH_FILE` when all tests can use the
admin session. If a journey changes identity, logs out, or needs a tenant
user, log in explicitly with `openAndLogin` and disable tracing/video for the
project if credentials are entered. For a multi-step flow with dependencies,
make ordering explicit with Playwright `dependencies`, `teardown`, and, when
needed, `fullyParallel: false` or `workers: 1`.

A typical test has this shape:

```ts
import { expect, test } from '@playwright/test';

import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { openMainPageOption } from '../../../../libs/test-utils/src/main.page';

test('creates and displays a project', async ({ page }) => {
  await openAndLogin(
    page,
    '/',
    process.env.OSAC_ADMIN_USERNAME ?? '',
    process.env.OSAC_ADMIN_PASSWORD ?? '',
    'admin',
  );

  await openMainPageOption(page, 'virtualNetworks');
  // Use accessible roles/names and shared locators for the actual flow.
  await expect(page.getByRole('heading', { name: 'Virtual networks' })).toBeVisible();
});
```

The page and action names in the example are illustrative. Follow the
nearest existing page helper and locator for the feature being tested.

## Rules for reliable flows

- Use accessible roles, labels, and shared locators. Avoid brittle CSS and
  `data-testid` unless the project explicitly requires it.
- Let Playwright assertions and helper wait functions observe state. Do not
  add fixed sleeps for page loads, reconciliation, or provisioning.
- Give created resources unique, run-specific names. Never depend on an
  object left by another test or on a pre-existing shared resource.
- Clean up in the same flow, using `try/finally`, `afterEach`, `afterAll`, or
  a Playwright teardown project. Delete in reverse dependency order and wait
  for deletion to complete.
- Keep tenant operations in the correct tenant identity and preserve tenant
  isolation. Do not use admin credentials to prove a tenant-only behavior.
- Keep passwords, tokens, cookies, and generated credentials out of source,
  logs, screenshots, traces, and videos. The setup project already disables
  trace/video while entering the real password.
- Keep feature-specific data with the tests that use it. `extravars.yaml`
  supplies the existing generic resource projects and the VMaaS flows.

## External IP (networking) suite

`src/networking/` covers the tenant External IP management UI: list columns,
create page validation, create and delete, tenant scoping, cross-tenant denial
(when a second tenant admin is configured), and the list error state. Its inputs
are environment variables, not `extravars.yaml`, so it can never pick up a VMaaS
value by accident.

| Variable                                                              | Required          | Description                                                                       |
| --------------------------------------------------------------------- | ----------------- | --------------------------------------------------------------------------------- |
| `OSAC_UI_BASE_URL`                                                    | yes               | URL of the deployed `osac-ui` instance                                            |
| `OSAC_ADMIN_USERNAME` / `OSAC_ADMIN_PASSWORD`                         | yes               | Provider admin used for the External IP pool                                      |
| `OSAC_E2E_TENANT_NAME`                                                | yes\*             | Tenant created by the VMaaS tenant flow, used to read its break-glass credentials |
| `OSAC_TENANT_ADMIN_USERNAME` / `OSAC_TENANT_ADMIN_PASSWORD`           | alternative to \* | Tenant-admin credentials supplied directly                                        |
| `OSAC_EXT_IP_CIDR`                                                    | one of            | CIDR the suite uses to create and later delete its own `/24` or larger pool       |
| `OSAC_EXT_IP_POOL`                                                    | one of            | Name of an existing pool the suite reuses instead of creating one                 |
| `OSAC_EXT_IP_PROJECT`                                                 | no                | Project for the created External IP; empty uses the tenant default project        |
| `OSAC_E2E_SECOND_TENANT_USERNAME` / `OSAC_E2E_SECOND_TENANT_PASSWORD` | no                | Second tenant's admin; enables the cross-tenant denial assertion                  |
| `OSAC_E2E_INSTANCE`                                                   | no                | Run index appended to resource names; defaults to `1`                             |

Pick the pool CIDR from an address range the target cluster can actually
allocate from — the pytest networking suite allocates `172.27.<n>.0/24`
subnets for the same purpose. If allocation cannot succeed, the flow fails with
the observed row text instead of a bare timeout.

**The deployment must enable provider networking.** With
`global.networking.provisioningEnabled: false` the fulfillment service rejects
every External IP create with `FailedPrecondition: provider networking is
disabled` (`private_external_ips_server.go`), so only the list and error-state
checks can pass. The stock `osac-installer/values/dev/kind-instance.yaml` dev
profile sets `false`, so a default kind instance is **not** enough for this
suite; point it at an installation with provider networking enabled. See
[Installing with provider networking](../../../docs/guides/installation/customer-install-guide.md#44-installing-with-provider-networking).

**On a fresh install, run the phases separately.** Tenant onboarding waits for a
`READY` pool (its `default-nat` address comes from one), so the pool must exist
first; and the pool project refuses to recreate a pool that already exists, so
the flows must reuse it afterwards.

1. Create the pool once, before the first tenant. It needs a CIDR the cluster
   can allocate from, and this project has no teardown, so the pool stays:

   ```bash
   export OSAC_EXT_IP_CIDR=172.27.9.0/24
   pnpm --filter @osac/playwright exec playwright test --project=external-ip-pool
   ```

2. Onboard the tenant in create mode (`run-ui-e2e.sh --tag=create_tenant`, or
   `OSAC_VM_FLOW_MODE=create pnpm ... --project=tenant`): the `tenant` project
   defaults to `full`, whose teardown deletes the tenant and the RoleBinding that
   hold the credentials this suite reads. A tenant onboarded without a pool
   reports `DefaultNetworkingReady=False`.

3. Reuse the pool for the flows and leave the CIDR unset, so the pool project
   skips itself instead of failing its "must not exist" check:

   ```bash
   unset OSAC_EXT_IP_CIDR
   export OSAC_EXT_IP_POOL=<pool-name>
   pnpm --filter @osac/playwright exec playwright test --project=external-ip --reporter=line
   ```

Run the whole suite. `external-ip` depends on `external-ip-pool`, and its
teardown (`external-ip-delete`) removes the External IP and, when the suite
created it, the pool:

```bash
cd osac-ui
export OSAC_UI_BASE_URL=https://osac-ui-<namespace>.<cluster-domain>
export OSAC_ADMIN_USERNAME=<keycloak-admin>
export OSAC_E2E_TENANT_NAME=<tenant-name>
export OSAC_EXT_IP_POOL=<pool-name>
read -rs OSAC_ADMIN_PASSWORD && export OSAC_ADMIN_PASSWORD

pnpm --filter @osac/playwright exec playwright test \
  --project=external-ip --reporter=line
```

To let a suite-owned pool be created instead, export `OSAC_EXT_IP_CIDR` and leave
`OSAC_EXT_IP_POOL` unset; see the phase-1 command above.

Playwright runs `external-ip-pool`, then `external-ip` (`create`, `isolation`,
`list` in that order), then `external-ip-delete`, which deletes the External IP
as the tenant and, when the suite owns the pool, the pool as the provider admin.
Pool cleanup happens only when the suite owns it: `OSAC_EXT_IP_CIDR` is set and
`OSAC_EXT_IP_POOL` is not. Otherwise the teardown logs why it leaves the pool
alone.

Cleanup never deletes by name alone. The create specs record the ids of the
resources they created in `/tmp/osac-external-ip-state-<OSAC_E2E_INSTANCE>.json`,
and `external-ip-delete` deletes only records whose id still matches. Without a
record it refuses to act; a resource that happens to use the configured name is
left in place.

Run one suite run per instance index. A create drops the instance's previous
record, so clean up an interrupted run first (`external-ip-delete --no-deps`)
before starting another run with the same `OSAC_E2E_INSTANCE`.

Only delete a leftover through the UI when you can prove the run created it, for
example because the live id matches the recorded id or you watched that run
create it. If ownership cannot be verified, leave the resource in place.

If the suite created the pool and a tenant was onboarded afterwards, that
tenant's `default-nat` address comes from the same pool. The provider refuses to
delete a pool that still has allocated addresses, so the teardown reports the
pool as **retained** with the reason instead of failing the run. Release the
allocated addresses first (delete the External IPs that reference the pool; a
tenant's `default-nat` goes away with its tenant), then delete the pool — the
provider rejects a pool deletion while any allocation remains.

Run the pool alone, or keep the resources for inspection:

```bash
# Provision the pool only; no teardown runs, so it stays for a later run.
pnpm --filter @osac/playwright exec playwright test --project=external-ip-pool

# Delete only, against resources a previous run created. Re-export the same
# OSAC_E2E_INSTANCE the original run used, or these target another run's names.
export OSAC_E2E_INSTANCE=1
pnpm --filter @osac/playwright exec playwright test --project=external-ip-delete

# Cleanup after an interrupted run: external-ip-delete removes the External IP
# and, when the suite owns it, the pool. --no-deps keeps it from pulling in the
# create flows; it works with an empty list too.
pnpm --filter @osac/playwright exec playwright test \
  --project=external-ip-delete --no-deps

# Discovery without a browser run.
pnpm --filter @osac/playwright exec playwright test \
  --project=external-ip --list
```

Iterating on one spec: `--project=external-ip` pulls in the pool project as a
dependency and the delete project as a teardown, so a single-file run still
touches three projects. Add `--no-deps` to run only that file. The list and
error specs stand alone; the create, isolation and delete specs need the
resource they act on:

```bash
# Read-only checks, no dependency or teardown projects. The column test needs
# at least one visible External IP row; on an empty deployment run the two
# tests that need no row instead:
pnpm --filter @osac/playwright exec playwright test list.external_ip.spec.ts \
  --project=external-ip --no-deps --grep "reports a service error" --headed --reporter=line
pnpm --filter @osac/playwright exec playwright test list.external_ip.spec.ts \
  --project=external-ip --no-deps --grep "refuses to report an External IP as absent" \
  --reporter=line
```

Reusing an existing pool instead of provisioning one:

```bash
export OSAC_EXT_IP_POOL=<existing-pool-name>
pnpm --filter @osac/playwright exec playwright test --project=external-ip
```

Both pool projects then skip, and the teardown leaves the pool in place.

## Security group (networking) suite

`src/networking/` also covers the tenant Security group create and edit-rules
flows. The create spec opens the page from the list and from a virtual network,
creates a group with one inbound and one outbound rule, and checks the list
counts. The edit spec verifies the Rules tab is read-only, adds an inbound rule
and removes the outbound rule in one save, and checks that Cancel discards
changes. The teardown deletes only the ids this run recorded.

The suite never provisions a virtual network: a user-created network only
reaches READY through operator feedback. It uses a READY network the deployment
already has (`OSAC_SECURITY_GROUP_VIRTUAL_NETWORK`, otherwise the first one the
API lists).

| Variable                              | Required | Description                                                    |
| ------------------------------------- | -------- | -------------------------------------------------------------- |
| `OSAC_SECURITY_GROUP_VIRTUAL_NETWORK` | no       | READY virtual network the flows use; first READY one otherwise |

The rest of the inputs are shared with the External IP suite:
`OSAC_UI_BASE_URL`, the tenant-admin credentials, and `OSAC_E2E_INSTANCE`.

## Subnet (networking) suite

`src/networking/` also covers the tenant Subnets UI: list columns and filters,
the create page, the READY-network picker, the CIDR example, the tenant default
network gate, and the row delete guard. It never provisions a virtual network:
a user-created network only reaches READY through operator feedback, so the
suite uses a READY network the deployment already has.

It picks the first READY network whose create page offers a free block. A
network can be fully occupied — a tenant default network whose default subnet
fills the whole range is — so the picker's options are tried in order and the
suite fails with that reason when none has room. Set
`OSAC_SUBNET_VIRTUAL_NETWORK` to pin a network, and `OSAC_SUBNET_CIDR` to submit
a specific free block instead of the create page's example.

| Variable                                                    | Required | Meaning                                                                                                      |
| ----------------------------------------------------------- | -------- | ------------------------------------------------------------------------------------------------------------ |
| `OSAC_UI_BASE_URL`                                          | yes      | URL of the deployed console                                                                                  |
| `OSAC_E2E_TENANT_NAME`                                      | yes      | Tenant onboarded with at least one READY virtual network                                                     |
| `OSAC_TENANT_ADMIN_USERNAME` / `OSAC_TENANT_ADMIN_PASSWORD` | no       | Explicit tenant admin; otherwise the break-glass credentials of `OSAC_E2E_TENANT_NAME`                       |
| `IGNORE_HTTPS_ERRORS`                                       | no       | `true` when the Keycloak login uses a self-signed or cluster-internal certificate                            |
| `OSAC_SUBNET_VIRTUAL_NETWORK`                               | no       | Name of the READY network to use; unset tries the options in order, and `default` is used for the gate check |
| `OSAC_SUBNET_CIDR`                                          | no       | CIDR to submit; unset uses the create page's own first-free-block example                                    |
| `OSAC_SUBNET_PROJECT`                                       | no       | Project to expect on the created row; empty uses the tenant default project                                  |
| `OSAC_E2E_INSTANCE`                                         | no       | Run index that makes resource names unique (default `1`)                                                     |

```bash
cd osac-ui
export OSAC_UI_BASE_URL=https://osac-ui-<namespace>.<cluster-domain>
export OSAC_TENANT_ADMIN_USERNAME=<tenant-admin>
export OSAC_TENANT_ADMIN_PASSWORD=<password>

# Create, edit and cancel flows; the teardown removes this run's groups.
pnpm --filter @osac/playwright exec playwright test --project=security-group

# Discovery without a browser run.
pnpm --filter @osac/playwright exec playwright test --project=security-group --list
```

Cleanup never deletes by name alone. The create and edit specs record the ids
they created in `/tmp/osac-security-group-state-<OSAC_E2E_INSTANCE>.json`, and
`security-group-delete` deletes only records whose id still matches. Without a
record it leaves a same-named group in place. UI E2E is not executed in CI
(OSAC-4847): treat an unexecuted suite as planning evidence, not coverage, until
the run log is attached to the owning task or pull request.

The deployed ICMP-rejection path is not exercised: new rules never offer ICMP,
and the UI cannot create a stored ICMP rule to trigger the API rejection. The
component tests cover only the unit-tier option list and rejection-message
helpers. This is a known gap; no follow-up ticket exists yet.

Subnet suite, on a tenant with a READY network:

```bash
export OSAC_E2E_TENANT_NAME=<tenant-name>
# When the login redirects to a Keycloak with a self-signed certificate:
export IGNORE_HTTPS_ERRORS=true
# Optional: pin the network and block when the deployment has several.
export OSAC_SUBNET_VIRTUAL_NETWORK=<ready-network-name>
export OSAC_SUBNET_CIDR=<free-block>

pnpm --filter @osac/playwright exec playwright test --project=subnet --reporter=line
```

Playwright runs `subnet` (`create.subnet.spec.ts`, then `list.subnet.spec.ts`,
in that order), then the `subnet-delete` teardown. The create spec records the
subnet id and the network it used in
`/tmp/osac-subnet-state-<OSAC_E2E_INSTANCE>.json`; the teardown deletes only a
row whose id matches the record and reports a retained subnet instead of
deleting by name. Provider networking may be disabled: subnets do not allocate
addresses, so the suite only needs the network to be READY.

The default-network gate check runs against `OSAC_SUBNET_VIRTUAL_NETWORK` or the
network named `default`, and skips with a logged reason when the tenant has
neither. It asserts the pair — the inline reason appears exactly when Create is
disabled — so it is valid whether the default subnet is Ready or not.

UI E2E is not executed in CI (OSAC-4847); attach the run log to the pull request.

## Secret (console) suite

`src/secrets/` covers the Create Secret flow for the Windows user data type
(TC-UI1-01 of the OSAC-6781 test plan): paste the answer file, inspect the
Secret, reveal and hide the value, find it in the list with its type label, and
delete it through the console. No VM, Windows image or provider is involved; a
Secret is a plain API object, so the journey needs only a tenant login.

| Variable                                                    | Required | Meaning                                                                                                                                                                          |
| ----------------------------------------------------------- | -------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `OSAC_UI_BASE_URL`                                          | yes      | URL of the deployed console                                                                                                                                                      |
| `OSAC_TENANT_ADMIN_USERNAME` / `OSAC_TENANT_ADMIN_PASSWORD` | yes      | Tenant login; the Secrets screens are open to every tenant persona                                                                                                               |
| `OSAC_TENANT_USER_TYPE`                                     | no       | `tenant_admin` (default) or `tenant_user`: the role label the account menu must show. A Keycloak user shows "Tenant admin" only after the OSAC `tenant-admin` RoleBinding exists |
| `IGNORE_HTTPS_ERRORS`                                       | no       | `true` when the Keycloak login uses a self-signed or cluster-internal certificate                                                                                                |
| `OSAC_E2E_INSTANCE`                                         | no       | Run index that makes resource names unique (default `1`)                                                                                                                         |

```bash
cd osac-ui
pnpm --filter @osac/playwright exec playwright test --project=secret
```

The `secret` project runs the journey, then its teardown project `secret-delete`.
The journey records the Secret id in `/tmp/osac-secret-state-<OSAC_E2E_INSTANCE>.json`;
the teardown deletes only a recorded id, and does nothing when none is recorded.
Tracing and video are off; a failed value comparison can still echo the answer
file through test-step output, so treat run logs as sensitive. The type
option and the delete dialog heading carry extra accessible text (a description,
a "Warning alert:" prefix), so the helpers match them by prefix or substring.

UI E2E is not executed in CI (OSAC-4847); attach the run log to the pull request.

## VM storage suite

The `vmaas-storage` project checks registered disk details, read-only help,
pagination, tenant isolation, and the delete-confirmation disk-count warning
(TC-UI-06) against a deployed UI and public API. The registration-pending
state (TC-UI-03) and the zero-registered-volume delete-confirmation check
(TC-UI-06) are covered by the opt-in `vmaas-storage-registration-hold`
project below under OSAC-9419.

Run only on an authorized deployment with a ready LVMS tier, the `ocp-virt-vm`
template, VM provisioning, quota and capacity. Automatic setup creates uniquely
named catalog, instance type and disk image prerequisites, tenants, Keycloak
users, SSH public-key Secrets and VMs.
It requires a provider administrator and a Keycloak administrator for setup;
Storage and isolation assertions use non-admin tenant users.

| Variable                                                                      | Meaning                                                                                  |
| ----------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| `OSAC_UI_BASE_URL`                                                            | Deployed UI URL                                                                          |
| `OSAC_ADMIN_USERNAME` / `OSAC_ADMIN_PASSWORD`                                 | Provider administrator for tenant setup                                                  |
| `OSAC_STORAGE_E2E_IDP_URL`                                                    | HTTPS origin of the Keycloak identity provider                                           |
| `OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME` / `OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD` | Keycloak administrator authenticating in `master` with access to administer `osac` users |
| `OSAC_STORAGE_E2E_TIER`                                                       | Ready LVMS storage tier name; defaults to the extravars `storage_e2e.tier`               |
| `OSAC_STORAGE_E2E_RUN_DIR_BASE`                                               | Base directory for per-run journals; defaults to the container credentials mount         |
| `IGNORE_HTTPS_ERRORS`                                                         | Set to `true` only for an authorized deployment with an untrusted certificate            |

The full `--tag=vmaas_all` flow includes the happy, resize, and storage
journeys and behaves like all other vmaas full flows: it uses the same
provider-admin provisioning as the generic `create.*` specs. The storage
prerequisites (catalog, disk image, instance type), tenants, and per-run
identifiers are created automatically in their Playwright dependency projects
and cleaned up in reverse order. On a deployment whose provider administrator
can write the private API (the bootstrap-admin rolebinding works, OSAC-9396),
the storage cases run end to end. A 403 while listing private storage tiers or
backends before creating resources reports the storage cases as Not run / Blocked;
other permission errors remain failures and use the recovery journal. Recovery
journals live in a fresh per-run subdirectory under `OSAC_STORAGE_E2E_RUN_DIR_BASE`, which defaults to
the container credentials mount (`OSAC_E2E_CREDENTIALS_DIR`) so journals
survive container removal, and falls back to a temporary directory outside
containers.

`--tag=vmaas_storage` runs the same storage specs with their prerequisite
dependency chain, using the same provider and Keycloak administrators and the
same automatic provisioning as `vmaas_all`. Recovery journals and per-run
identifiers are generated identically.

Automatic prerequisite setup uses an existing active LVMS tier and the
`ocp-virt-vm` template. It creates uniquely named shared catalog, disk image and
instance type resources in a Playwright dependency project and removes them in
reverse order in its teardown. It records acknowledged IDs and refuses cleanup
when any resource creation or workload cleanup is uncertain. The recovery
record path is printed without credentials.

From `osac-ui/`:

```bash
pnpm --filter @osac/playwright exec playwright test --project=vmaas-storage --list
pnpm --filter @osac/playwright exec playwright test --project=vmaas-storage --reporter=line
```

Direct Playwright invocations bypass `run-ui-e2e.sh` and therefore do not
read the extravars tier default. Set `OSAC_STORAGE_E2E_TIER` explicitly
(or use the runner) when invoking Playwright directly.

Cleanup verifies recorded identities before deleting resources. If creation or
ownership is uncertain, the suite retains resources and prints an ownership
record path for manual recovery; it does not delete by name alone. Traces and
video are disabled for this project. A skipped case or unavailable fixture is
Not run, not a successful assertion.

### Registration-pending storage and its delete warning (TC-UI-03, TC-UI-06)

The opt-in `vmaas-storage-registration-hold` project covers the
`VolumeRegistrationPending` scenario of TC-UI-03 (OSAC-9419). It arms a
test-owned registration barrier from merged PR #3341 that holds the run-owned
VM before workload creation (not just before recording its first Volume ID),
verifies through the tenant public API that
the VM reports an empty `status.volumes` and a PROVISIONED=False condition
with reason `VolumeRegistrationPending`, and checks that the Storage section
shows `Storage (0)`, the `Volume registration pending` message, no volumes
table and the matching Conditions row. The same held VM drives the
zero-registered-volume variant of TC-UI-06: its delete confirmation carries
no disk-count sentence, only the compute-instance warning, and cancelling
keeps the pending Storage section. Releasing the barrier lets the real
controller provision the VM and register the boot Volume, which the API and
the `Storage (1)` table must then both show. The post-release API poll allows
the normal five-minute startup plus three-minute registration budgets. The
zero-disk warning uses the merged PR #3496 UI behavior; this flow does not
depend on the separate fixture-consumer draft PR #3532.

Arming the barrier restarts the fulfillment controller on the target cluster,
so the flow only runs against an authorized, fully isolated disposable
deployment with the same prerequisites as `vmaas-storage` (VM provisioning, a
ready LVMS tier, the `ocp-virt-vm` template). It reuses the
`vmaas-storage-prerequisites` dependency chain and provisions its own tenant,
Keycloak user, SSH key and VM.

Its inputs are the storage-suite variables above plus the registration-hold
fixture settings, which [`container/README.md`](container/README.md)
documents in full:

| Variable                                           | Meaning                                                |
| -------------------------------------------------- | ------------------------------------------------------ |
| `OSAC_REGISTRATION_HOLD_BIN`                       | Path to the registration-hold fixture binary           |
| `OSAC_REGISTRATION_HOLD_KUBECONFIG` / `KUBECONFIG` | Kubeconfig allowed to patch the fulfillment controller |
| `OSAC_REGISTRATION_HOLD_CONTEXT`                   | Kubeconfig context for the target cluster              |
| `OSAC_REGISTRATION_HOLD_NAMESPACE`                 | Namespace of the fulfillment deployment                |
| `OSAC_REGISTRATION_HOLD_DEPLOYMENT`                | Fulfillment controller deployment name                 |
| `OSAC_REGISTRATION_HOLD_CONTAINER`                 | Controller container the fixture patches               |
| `OSAC_REGISTRATION_HOLD_SERVICE_ACCOUNT`           | Service account the fixture uses                       |
| `OSAC_REGISTRATION_HOLD_JOURNAL_DIR`               | Directory for hold recovery journals                   |
| `OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES`          | Hold lease lifetime before it self-releases            |

Select it explicitly with the `full_vm_registration_hold` runner tag. It is
deliberately **not** part of `vmaas_all`: an umbrella must never silently
skip a flow (OSAC-9681), and this one mutates control-plane state on the
target cluster.

```bash
pnpm --filter @osac/playwright exec playwright test \
  --config=playwright.registration-hold.config.ts \
  --project=vmaas-storage-registration-hold --list
```

Safety rules the flow enforces:

- The tenant, user and SSH key are provisioned **before** the hold is armed,
  because the lease lifetime counts from arming. The remaining lease is
  re-checked before the VM is admitted (create and bind must fit) and again
  before the pending state is observed (the whole observation window must
  fit), so the run refuses to race the hold's expiry instead of promising a
  state it cannot hold long enough; use the 10-minute maximum lifetime when
  controller rollouts are slow.
- The hold is always released in teardown, including after an assertion
  failure or a skip past arming. The fixture is removed only after the
  run-owned VM is confirmed absent and the run-owned tenant's whole Volume
  inventory — a tenant/project-scoped public List with a validated payload —
  is empty, with every Volume ID the run observed individually confirmed
  not_found.
- Cleanup deletes only recorded IDs after re-verifying their identity. An
  arm whose rollback did not complete leaves the fixture for an operator and
  retains the tenant; anything uncertain prints the recovery journals
  instead of guessing.

**Not run** is the honest result whenever the fixture is missing or the
pending state is not observed while the hold is armed: the test skips with
the reason instead of passing. The remaining TC-UI-03 states stay Not run:

| State                                 | Why it is Not run                                                                                                                          |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `PROVISIONED=True` with an empty list | Needs a verified run-owned legacy VM created before Volume registration; no isolated legacy fixture exists (QE follow-up under OSAC-9313). |
| `VolumeRegistrationFailed`            | Needs a controlled registration-failure injection through an authorized test-only fixture; not available (QE follow-up under OSAC-9313).   |
| Other or absent condition             | Not reproducibly capturable today, for example during early creation (QE follow-up under OSAC-9313).                                       |

## Prepare and run

To run the isolated helper tests without a cluster, install Playwright's
Chromium browser and run from `osac-ui/`:

```bash
pnpm --filter @osac/e2e-tests exec playwright install chromium
pnpm --filter @osac/e2e-tests run test:helpers
```

These helper tests are not run in CI and do not replace the deployed UI journeys below.

Run the container and runner support tests from `osac-ui/` without a cluster:

```bash
python3 -m unittest discover -s apps/e2e-tests/container/unit_tests -p 'test_*.py'
python3 -m unittest discover -s apps/e2e-tests/run_scripts/unit_tests -p 'test_*.py'
```

The report tests also need the workspace dependencies and Playwright Chromium.

Run from the `osac-ui/` workspace root:

```bash
pnpm install
pnpm --filter @osac/playwright exec playwright install chromium

export OSAC_UI_BASE_URL=https://osac-ui.example.test
export OSAC_ADMIN_USERNAME=<keycloak-test-user>
read -rs OSAC_ADMIN_PASSWORD && export OSAC_ADMIN_PASSWORD

# Discover the full VMaaS suite and its generic prerequisite and cleanup tests.
pnpm --filter @osac/playwright exec playwright test \
  --project=vmaas-all-full-flows --list

# Discover all generic resource tests through their existing projects.
pnpm --filter @osac/playwright exec playwright test \
  --project=tenant --project=disk-image-lifecycle \
  --project=instance-type-lifecycle --project=storage-tier --project=catalog --list

# Typecheck the persisted E2E package.
pnpm --filter @osac/e2e-tests run typecheck
```

Use `run-ui-e2e.sh --tag=vmaas_all` for the full VMaaS suite or select the
generic resource flows with `full_tenant`, `full_disk_image`,
`full_instance_type`, and `full_storage-tier`. See the
[browser harness setup](../playwright/README.md#setup) for live credentials and
CLI setup. To exercise disk image or instance type state transitions, select
`--project=disk-image-lifecycle` or `--project=instance-type-lifecycle`.

Before submitting UI changes, also run the workspace checks required by
[`osac-ui/AGENTS.md`](../../AGENTS.md):

```bash
pnpm run typecheck
pnpm lint
pnpm test
```

The full flow verifies that the default tenants are `Synced`, creates a tenant,
and reads its break-glass credentials from the tenant details page. Test code
generates an ephemeral Ed25519 pair and registers its public key through
**Secrets → Create secret → SSH public key → Enter value**. File upload is not
covered. Both local key files are removed in `finally`, even if
browser setup fails. Guest SSH connectivity is not tested.

VM creation selects the key in the default project. The wizard sends a name-only
reference; the test verifies the persisted VM reference and details-page link to
its Secret ID. Teardown verifies
recorded VM identities before deletion. Before deleting the SSH-key Secret and
tenant, it checks that no tenant VM remains, including resize consumers. If any
VM is still present or terminating, cleanup retains the Secret and tenant for
recovery rather than waiting for those VMs.

Keep the original run state for split create/delete invocations: alongside the
tenant identity, per-run `.ssh-key` and `.vm-<name>` files under the system
temporary directory contain identities only, never key material. Missing or
mismatched ownership, failed lookups, incomplete VM cleanup, or an attempted key
creation without a recorded key retain resources for verified manual recovery.
When run state proves key creation never started, tenant cleanup can proceed
after verifying that no tenant VMs exist. Legacy state without this marker is
treated as unknown and retains the tenant.
