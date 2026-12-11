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

The non-IdP breakglass journey and CLI/UI comparison planned in
[OSAC-8923](https://redhat.atlassian.net/browse/OSAC-8923) are not yet implemented.
The directory placement is provisional while that task is developed.
