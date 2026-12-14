# aviz.ones

Ansible modules for the Aviz ONES Fabric Manager (FM) tenant API, used by the
OSAC Fabric Manager role `osac.templates.ones` for physical multi-tenancy.

| Module | What it does | ONES calls |
|---|---|---|
| `aviz.ones.ones_tenant` | Get-or-create or delete a tenant; waits for the operation and `config_status` PASS. Refuses a tenant whose description lacks `owner_marker`. | `GET/POST/DELETE /api/fm/fabrics/{f}/tenants[/{t}]`, `GET /api/fm/operations/{id}` |
| `aviz.ones.ones_tenant_server` | Add a whole server to a tenant or remove it; refuses a server already in another tenant. | `PATCH /api/fm/fabrics/{f}/tenants/{t}` `{"operation": "ADD"\|"DELETE", "servers": [...]}` |
| `aviz.ones.ones_tenant_info` | Read a tenant and a server's IPAM address in it. | `GET /api/fm/fabrics/{f}/tenants/{t}`, FM direct `GET /fabrics/{f}/tenants/{t}/computes/{s}/ip-address` |
| `aviz.ones.ones_tenant_name` | Pick the tenant name of a resource from its candidate names (owner marker in the description). | `GET /api/fm/fabrics/{f}/tenants/{t}` per candidate |
| `aviz.ones.ones_tenant_internet_access` | Turn a tenant's NAT pool (source NAT) on or off at the Aviz Gateway; the PUT merges, so elastic IPs are kept; off sends `pool: []` while elastic IPs remain and deletes the internet access otherwise; refuses a foreign tenant; falls back to the legacy gateway-level route on an older FM. | FM direct `PUT/GET/DELETE /fabrics/{f}/tenants/{t}/gateway/internet-access` `{enabled, pool, session_limit, announce_pool}`; legacy `PUT /fabrics/{f}/gateways/{g}/tenants/{t}/internet-access` |
| `aviz.ones.ones_external_ip_pool` | Create or delete an external address pool; an existing pool with other CIDRs is refused; delete with reservations left is retryable. | FM direct `GET/POST /fabrics/{f}/external-ip-pools`, `DELETE .../{pool}` |
| `aviz.ones.ones_external_ip_reservation` | Reserve one address of a pool under an ID (same ID, same address) or release it; a full pool is final; the address is checked against the pool CIDR. | FM direct `POST /fabrics/{f}/external-ip-pools/{pool}/reservations` `{id}`, `DELETE .../reservations/{id}` |
| `aviz.ones.ones_elastic_ip` | Attach or detach one inbound-only elastic IP (`inbound_only: true` on every write); a tenant without internet access gets a pool-less one; a repeated attach is read back; the last address of a pool-less tenant is removed with the internet access. | FM direct `POST /fabrics/{f}/tenants/{t}/gateway/internet-access/elastic-ips`, `DELETE .../elastic-ips/{external}`, `GET/PUT/DELETE .../internet-access` |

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
