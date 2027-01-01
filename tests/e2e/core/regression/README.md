# Core regression journeys

This directory contains deployed platform identity journeys. Reusable Python
helpers remain in `tests/e2e/core/`; tests in this directory are selected
explicitly rather than through a VMaaS, CaaS or BMaaS service suite.

From the repository root, collect the onboarding journey and the other identity
regression tests with:

```bash
uv run pytest -n 0 --collect-only tests/e2e/core/regression tests/e2e/regression
```

Run the existing onboarding journey against a compatible deployed environment:

```bash
uv run pytest -n 0 tests/e2e/core/regression/test_tenant_onboarding.py
```

It requires private API and hub access, the OSAC CLI, and Keycloak administrator
credentials. It retains its existing placeholder IdP/local password-user flow;
that flow does not establish external broker authentication or generated
breakglass password-change coverage. The root E2E fixtures can modify shared
baseline tenants, identities and quota defaults: collection is passive, execution
is not. Use an explicitly authorized release-test environment.

The CLI/API-only generated-breakglass improvements are tracked in
[OSAC-8923](https://redhat.atlassian.net/browse/OSAC-8923). Browser coverage and
its supporting infrastructure belong to the independent
[OSAC-9494](https://redhat.atlassian.net/browse/OSAC-9494) task. The complete
CLI/API-only generated-breakglass lifecycle is still pending implementation
and deployed validation; the preserved legacy journey does not prove it.

## Generated breakglass credentials through CLI/API

Run the independent non-IdP scenarios using standard pytest options:

```bash
uv run pytest -n 0 --confcutdir=tests/e2e/core/regression \
  tests/e2e/core/regression/test_tenant_onboarding.py -k generated_breakglass
```

`--confcutdir` excludes the parent E2E setup that seeds baseline tenants/users
and quota defaults. Without it these scenarios are explicitly skipped, while
the preserved legacy journey keeps its original fixtures. The new scenarios
create their own tenants using the CLI, observe real APIs and clean up owned
resources even after failure. No browser, Playwright or external IdP is used.

The host uses the existing Python test environment, `kubectl`, `grpcurl` and a
compatible OSAC CLI (`OSAC_CLI_PATH`). Use the current kubeconfig/context for the
intended lab and configure these runtime inputs outside Git:

| Variable | Purpose |
|---|---|
| `OSAC_NAMESPACE` | OSAC release namespace (default `osac`) |
| `OSAC_KEYCLOAK_ADMIN_PASSWORD` | Read-only Keycloak observer authentication; never put its value in source or reports |
| `OSAC_KEYCLOAK_ADMIN_USERNAME` | Master-realm observer login (default `admin`) |
| `OSAC_ONBOARDING_VAULT_URL` | Reachable HTTPS Vault/OpenBao API endpoint |
| `OSAC_ONBOARDING_VAULT_TOKEN_FILE` | Owner-private token file granting only the necessary namespace/mount observation access |
| `OSAC_E2E_CA_FILE` | Optional CA bundle for verified CLI, API and Keycloak/Vault TLS |

Endpoints default to the standard OpenShift Routes. Nonstandard installations
can set `OSAC_FULFILLMENT_PRIVATE_ADDRESS`, `OSAC_FULFILLMENT_ADDRESS` (both
`host:port`), `OSAC_KEYCLOAK_URL` and `OSAC_KEYCLOAK_NAMESPACE`. Vault parent
namespace and mount paths are read from installed Fulfillment deployment flags;
`OSAC_ONBOARDING_VAULT_PARENT_NAMESPACE`, `OSAC_ONBOARDING_VAULT_KV_MOUNT` and
`OSAC_ONBOARDING_VAULT_TRANSIT_MOUNT` override them. Observer calls are read-only;
no Vault policy, cluster trust or global quota changes are applied. Missing
required inputs fail without prompting, before any test resources are created.

The backend scenario verifies the namespace and storage engines. It checks
ownership of the generated Secret and decodes its fields without exposing them.
The generated Keycloak account must match the tenant's account reference and
organization. Existing OSAC User records are correlated when present; releases
that defer them until first authenticated API use report that check as deferred.
The checks also cover membership, the default IdP-manager grant, and the required
`UPDATE_PASSWORD` action. A configured grant is not proof of effective access.

The authentication scenario proves that the token endpoint and a fresh CLI
password login reject the pending required action. **The full lifecycle then
reports SKIPPED with the OSAC-9495 reason:** the current OSAC CLI/API and
configured Keycloak 26.6.4 provide no supported non-UI first-login password-change
flow. Changing the password, successful fresh login, authenticated tenant identity
and effective permitted reads remain unverified. No administrator reset, required
action removal, browser automation or HTML form submission is substituted.
A backend pass plus this blocked outcome is not a full onboarding pass.

For JUnit evidence, add `-o junit_family=legacy --junitxml=/tmp/onboarding.xml`.
Only boolean check results and blocked-step names are recorded. Password files
and CLI configs stay in private temporary directories and are removed. Teardown
checks natural deletion of the tenant, namespace, organization, user, credential
Secret and Vault namespace; a cleanup error is an error even after SKIPPED.

Ordinary pytest/regression execution prints an **Onboarding coverage gap**
section naming OSAC-9495 and the untested steps; no AI-generated explanation or
extra reporting flag is needed. The same limitation is attached to selected
generated-breakglass cases as the `onboarding_coverage_gap` JUnit property,
including when setup fails. The skip reason also contains the issue link.
Supported-check failures remain failures; they are never converted to skips.
Remove the documented exclusion after OSAC-9495 is implemented and validated.

Parallel runs use unique tenant names and full per-run ownership markers. Each
CLI configuration, keyring scope and CLI cache/log directory is private to that
case. Cleanup never deletes a resource without matching its ownership marker.
The isolated pytest invocation can run concurrently with other suites; inherited
baseline/quota setup remains excluded. Set an invocation-specific pytest log/JUnit
output path when separate processes collect their own artifacts. The tenant's
automatic default resources may still require ordinary shared-provider capacity.

For laptop tunnels, set `OSAC_KEYCLOAK_URL` to the reachable HTTPS endpoint,
including its forwarded port. Both direct token checks and the CLI's supported
`--issuer` option use this endpoint; no port is hardcoded. A CLI that ignores an
explicit issuer is reported as a failed native CLI check, not hidden by a TLS
bypass or token-script substitution.
