# aviz.ones

Ansible modules for the Aviz ONES Fabric Manager (FM) tenant API, used by the
OSAC Fabric Manager role `osac.templates.ones` for physical multi-tenancy.

| Module | What it does | ONES calls |
|---|---|---|
| `aviz.ones.ones_tenant` | Get-or-create or delete a tenant; waits for the operation and `config_status` PASS. Refuses a tenant whose description lacks `owner_marker`. | `GET/POST/DELETE /api/fm/fabrics/{f}/tenants[/{t}]`, `GET /api/fm/operations/{id}` |
| `aviz.ones.ones_tenant_server` | Add a whole server to a tenant or remove it; refuses a server already in another tenant. | `PATCH /api/fm/fabrics/{f}/tenants/{t}` `{"operation": "ADD"\|"DELETE", "servers": [...]}` |
| `aviz.ones.ones_tenant_info` | Read a tenant and a server's IPAM address in it. | `GET /api/fm/fabrics/{f}/tenants/{t}`, FM direct `GET /fabrics/{f}/tenants/{t}/computes/{s}/ip-address` |

All modules share the connection options (`url`, `username`, `password`,
`fabric`, `fm_direct_url`, `validate_certs`, `ca_path`, `wait_timeout`,
`poll_interval`); set them once with
`module_defaults: {group/aviz.ones.ones: {...}}`.

Behaviour taken from the ONES GFX SDK (github.com/AvizNetworks/ones-gfx-sdk):

- Login `POST /api/user/login`; the token travels in a raw `authorization`
  header and a 401 triggers one re-login.
- Writes use `Prefer: respond-async` with a fresh `Idempotency-Key` and wait
  for the operation, then for the tenant's `config_status` "1" (PASS).
  "0" FAIL, "4" BROWN_FIELD and "5" SKIPPED stop the wait.
- A non-JSON 200 (the gateway's UI page for a route it does not proxy) is an
  error, not a success.
- On failure a module returns `ones_status`, `ones_code` and `retryable`;
  messages never contain credentials or response bodies.

Not verified against a live ONES yet: the exact IPAM `ip-address` field names
(`ipAddress`/`macAddress` and common variants are accepted), and whether the
token header needs a `Bearer` prefix on every ONES release.
