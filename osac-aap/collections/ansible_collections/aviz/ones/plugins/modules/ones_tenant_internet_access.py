#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Turn source NAT (the NAT pool of internet access) of an ONES tenant on or off at the Aviz Gateway."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_tenant_internet_access
short_description: Turn the NAT pool (source NAT) of an ONES tenant on or off
description:
  - With I(state=present), sends
    C(PUT /fabrics/{fabric}/tenants/{tenant}/gateway/internet-access)
    C(enabled=true), C(pool), C(session_limit) and C(announce_pool). The Aviz Gateway
    translates the tenant's outbound traffic to the addresses of I(pool) and
    allows no new inbound connections. The PUT merges, so the tenant's
    elastic IPs (ExternalIP attachments) are kept.
  - With I(state=absent), removes the NAT pool. When the tenant still has
    elastic IPs it sends an empty C(pool) so they keep working inbound;
    otherwise it deletes the tenant's internet access.
  - A write is done only when ONES reports C(converged); otherwise the
    module fails as retryable.
  - An ONES Fabric Manager without the tenant-level route (builds before
    fmd-596bfe09) gets the legacy
    C(PUT /fabrics/{fabric}/gateways/{gateway}/tenants/{tenant}/internet-access)
    C({enabled, pool, sessionLimit, announcePool}) instead, which needs
    I(gateway).
  - The tenant must exist and, when I(owner_marker) is set, carry it in its
    description. A missing tenant fails as retryable for C(present) and is a
    success for C(absent). A tenant without the marker is refused (final)
    for C(present); for C(absent) it is left alone and the module succeeds.
  - A tenant ONES has not put on the gateway yet (today, until its first
    server) fails as retryable for C(present) and is a success for
    C(absent).
  - An address of I(pool) that another tenant already uses at the gateway
    fails as final (C(NAT_ADDRESS_CONFLICT)).
extends_documentation_fragment:
  - aviz.ones.connection
options:
  tenant:
    description: Tenant name.
    type: str
    required: true
  gateway:
    description:
      - Name of the Aviz Gateway in the fabric. Used for the legacy route
        and to report the gateway status.
    type: str
    default: ""
  state:
    description: Whether the NAT pool is on.
    type: str
    choices: [present, absent]
    default: present
  pool:
    description:
      - Source NAT addresses, each an IPv4 address or a range C(a.b.c.d-a.b.c.e).
      - Required with I(state=present).
    type: list
    elements: str
    default: []
  session_limit:
    description: Maximum translated sessions of the tenant.
    type: int
    default: 4096
  announce_pool:
    description: Announce each pool address as a /32 to the gateway's internet-facing peers.
    type: bool
    default: true
  owner_marker:
    description: Text the tenant description must contain; another tenant is refused.
    type: str
    default: ""
"""

RETURN = r"""
request:
  description: The body sent to ONES, or null when nothing was sent.
  type: dict
  returned: always
route:
  description: C(tenant) for the tenant-level route, C(legacy) for the gateway-level one, or null.
  type: str
  returned: always
gateway:
  description: The gateway as ONES reports it after the change (name, mode, lastStatus, ...), or null.
  type: dict
  returned: always
"""

import ipaddress

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    foreign_tenant,
    gateway_not_attached,
    gateway_pool_conflict,
    gateway_unknown_tenant,
    owned_tenant,
    route_missing,
)

GATEWAY_FIELDS = ("name", "mode", "enabled", "lastStatus", "lastAppliedRevision", "lastRevision")
NOT_ON_GATEWAY = ("ONES tenant {name} is not on the Aviz Gateway yet; ONES puts it there once it holds "
                  "a server (ONES capability O7). Attach a host first.")


def pool_error(pool: list) -> str:
    """"" when every entry is an IPv4 address or an ascending range of them."""
    if not pool:
        return "pool must hold at least one address"
    for entry in pool:
        try:
            if "-" in entry:
                first, last = (ipaddress.IPv4Address(p.strip()) for p in entry.split("-", 1))
                if last < first:
                    return f"pool range {entry} ends before it starts"
            else:
                ipaddress.IPv4Address(entry.strip())
        except ValueError:
            return f"pool entry {entry!r} is not an IPv4 address or range"
    return ""


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            tenant=dict(type="str", required=True),
            gateway=dict(type="str", default=""),
            state=dict(type="str", choices=["present", "absent"], default="present"),
            pool=dict(type="list", elements="str", default=[]),
            session_limit=dict(type="int", default=4096),
            announce_pool=dict(type="bool", default=True),
            owner_marker=dict(type="str", default=""),
        ),
        supports_check_mode=True,
    )
    p = module.params
    name, gw_name, present = p["tenant"], p["gateway"], p["state"] == "present"
    none = dict(request=None, route=None, gateway=None)

    def fail(msg: str, code: str, retryable: bool, status: int = 0, **extra) -> None:
        module.fail_json(msg=msg, ones_status=status, ones_code=code, retryable=retryable, **dict(none, **extra))

    if present:
        bad = pool_error(p["pool"])
        if not bad and p["session_limit"] <= 0:
            bad = "session_limit must be positive"
        if bad:
            fail(f"ONES internet access for tenant {name}: {bad}", "INVALID_ARGUMENT", False)
    client = OnesClient(p)

    def gateway_view() -> dict | None:
        if not gw_name:
            return None
        try:
            gw = client.get_gateway(gw_name)
        except OnesError:
            return None
        return {k: gw.get(k) for k in GATEWAY_FIELDS} if gw else None

    try:
        tenant = owned_tenant(client, name, p["owner_marker"])
        if tenant is None:
            if not present:
                module.exit_json(changed=False, **none)
            fail(f"ONES tenant {name} does not exist.", "TENANT_NOT_FOUND", True, 404)

        pool = [e.strip() for e in p["pool"]]
        if present:
            body = {"enabled": True, "pool": pool, "session_limit": p["session_limit"],
                    "announce_pool": p["announce_pool"]}
            if module.check_mode:
                module.exit_json(changed=True, request=body, route="tenant", gateway=None)
            try:
                client.put_tenant_internet(name, body)
                route = "tenant"
            except OnesError as exc:
                if not route_missing(exc):
                    raise
                if not gw_name:
                    fail(f"ONES FM has no tenant-level internet-access route and ONES_GATEWAY is not set; "
                         f"cannot turn on NAT for tenant {name}.", "ROUTE_MISSING", True, 404)
                body = {"enabled": True, "pool": pool, "sessionLimit": p["session_limit"],
                        "announcePool": p["announce_pool"]}
                client.set_internet_access(gw_name, name, body)
                route = "legacy"
            module.exit_json(changed=True, request=body, route=route, gateway=gateway_view())

        # absent
        try:
            current = client.get_tenant_internet(name)
            route = "tenant"
        except OnesError as exc:
            if gateway_not_attached(exc):
                module.exit_json(changed=False, **none)
            if not route_missing(exc):
                raise
            current, route = None, "legacy"
        if route == "legacy":
            body = {"enabled": False}
            if not gw_name or module.check_mode:
                module.exit_json(changed=bool(gw_name), request=body if gw_name else None, route=route, gateway=None)
            try:
                client.set_internet_access(gw_name, name, body)
            except OnesError as exc:
                if gateway_unknown_tenant(exc):
                    module.exit_json(changed=False, request=body, route=route, gateway=None)
                raise
            module.exit_json(changed=True, request=body, route=route, gateway=gateway_view())
        if current is None:
            module.exit_json(changed=False, **none)
        if current.get("elastic_ips"):
            if not current.get("pool"):
                module.exit_json(changed=False, **none)
            body = {"pool": []}
            if not module.check_mode:
                client.put_tenant_internet(name, body)
        else:
            body = None
            if not module.check_mode:
                client.delete_tenant_internet(name)
        module.exit_json(changed=True, request=body, route=route, gateway=gateway_view())
    except OnesError as exc:
        if not present and foreign_tenant(exc):
            # Not our tenant: our state is absent; never touch it (contract §4.7).
            module.exit_json(changed=False, **none)
        if present and gateway_not_attached(exc):
            fail(NOT_ON_GATEWAY.format(name=name), "TENANT_NOT_ON_GATEWAY", True, exc.status)
        other = gateway_pool_conflict(exc)
        if other:
            fail(f"ONES internet access for tenant {name}: an address of {p['pool']} is already used by "
                 f"tenant {other} at the gateway.", "NAT_ADDRESS_CONFLICT", False, exc.status)
        module.fail_json(msg=f"ONES internet access for tenant {name}: {exc.describe()}", **none, **exc.result())


if __name__ == "__main__":
    main()
