#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Attach or detach one inbound-only elastic IP (ExternalIP) of an ONES tenant at the Aviz Gateway."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_elastic_ip
short_description: Attach or detach one inbound-only elastic IP of an ONES tenant
description:
  - C(present) sends C(external), C(local) and C(inbound_only=true) to
    C(POST /fabrics/{fabric}/tenants/{tenant}/gateway/internet-access/elastic-ips),
    a one-to-one inbound NAT from
    I(external) to I(local), all protocols and ports, client source kept.
    The host's own connections leave through the tenant's NAT pool, never as
    I(external). C(inbound_only) is sent on every write, because the
    gateway resets an elastic IP without it to two-way.
  - A tenant without internet access (no NATGateway) gets it created with
    an empty NAT pool and this elastic IP, by
    C(PUT .../internet-access) with C(enabled=true), an empty C(pool) and
    the elastic IPs.
  - A repeated attach (409 "already exists") reads the tenant's elastic IPs;
    the same I(local) is a success, another is a final conflict.
  - C(absent) sends C(DELETE .../elastic-ips/{external}); a missing one is a
    success, and one mapped to another I(local) is left alone. The gateway
    refuses to drop the last elastic IP of a tenant with no NAT pool, so then
    the tenant's internet access is deleted instead.
  - The tenant must exist and carry I(owner_marker). A missing tenant fails
    as retryable for C(present) and is a success for C(absent). A tenant
    without the marker is final for C(present); for C(absent) it is left
    alone and the module succeeds. A tenant
    ONES has not put on the gateway yet fails as retryable.
  - An ONES Fabric Manager without the elastic-ips route fails as retryable
    for C(present) and is a success for C(absent).
extends_documentation_fragment:
  - aviz.ones.connection
options:
  tenant:
    description: Tenant name.
    type: str
    required: true
  external:
    description: The external (public) IPv4 address.
    type: str
    required: true
  local:
    description: The host's IPv4 address in the tenant. Required with I(state=present).
    type: str
    default: ""
  state:
    description: Whether the elastic IP is attached.
    type: str
    choices: [present, absent]
    default: present
  owner_marker:
    description: Text the tenant description must contain; another tenant is refused.
    type: str
    default: ""
"""

RETURN = r"""
request:
  description: The elastic IP sent to ONES, or null.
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
    gateway_last_address,
    gateway_not_attached,
    gateway_pool_conflict,
    owned_tenant,
    route_missing,
)

NOT_ON_GATEWAY = ("ONES tenant {name} is not on the Aviz Gateway yet; ONES puts it there once it holds "
                  "a server (ONES capability O7).")


def entry_for(doc: dict | None, external: str) -> dict | None:
    for item in (doc or {}).get("elastic_ips") or []:
        if isinstance(item, dict) and item.get("external") == external:
            return item
    return None


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            tenant=dict(type="str", required=True),
            external=dict(type="str", required=True),
            local=dict(type="str", default=""),
            state=dict(type="str", choices=["present", "absent"], default="present"),
            owner_marker=dict(type="str", default=""),
        ),
        supports_check_mode=True,
    )
    p = module.params
    name, external, local, present = p["tenant"], p["external"], p["local"], p["state"] == "present"
    for label, value in (("external", external), ("local", local if present else external)):
        try:
            ok = str(ipaddress.IPv4Address(value)) == value
        except ValueError:
            ok = False
        if not ok:
            module.fail_json(msg=f"ONES elastic IP: {label} {value!r} is not a canonical IPv4 address",
                             ones_status=0, ones_code="INVALID_ARGUMENT", retryable=False, request=None)
    spec = {"external": external, "local": local, "inbound_only": True}
    client = OnesClient(p)
    try:
        tenant = owned_tenant(client, name, p["owner_marker"])
        if tenant is None:
            if not present:
                module.exit_json(changed=False, request=None)
            module.fail_json(msg=f"ONES tenant {name} does not exist.", ones_status=404,
                             ones_code="TENANT_NOT_FOUND", retryable=True, request=None)
        if not present:
            try:
                current = entry_for(client.get_tenant_internet(name), external)
            except OnesError as exc:
                if gateway_not_attached(exc):
                    module.exit_json(changed=False, request=None)
                raise
            if current is None or (local and current.get("local") != local):
                module.exit_json(changed=False, request=None)
            if module.check_mode:
                module.exit_json(changed=True, request=None)
            try:
                client.remove_elastic_ip(name, external)
            except OnesError as exc:
                if not gateway_last_address(exc):
                    raise
                client.delete_tenant_internet(name)
            module.exit_json(changed=True, request=None)

        if module.check_mode:
            module.exit_json(changed=True, request=spec)
        try:
            client.add_elastic_ip(name, spec)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc) and not gateway_not_attached(exc):
                # No internet access yet (no NATGateway): create it pool-less.
                client.put_tenant_internet(name, {"enabled": True, "pool": [], "elastic_ips": [spec]})
            elif exc.status in (409, 502) and "already exists" in exc.detail:
                current = entry_for(client.get_tenant_internet(name), external)
                if current is None or current.get("local") != local:
                    module.fail_json(msg=f"ONES elastic IP {external} of tenant {name} is mapped to "
                                         f"{(current or {}).get('local', 'another host')}, not {local}.",
                                     ones_status=exc.status, ones_code="ELASTIC_IP_CONFLICT", retryable=False,
                                     request=spec)
                module.exit_json(changed=False, request=spec)
            else:
                raise
        module.exit_json(changed=True, request=spec)
    except OnesError as exc:
        if not present and foreign_tenant(exc):
            # Not our tenant: our state is absent; never touch it (contract §4.7).
            module.exit_json(changed=False, request=None)
        if route_missing(exc) and not present:
            # No elastic-ips route: no elastic IP can have been attached through it.
            module.exit_json(changed=False, request=None)
        if gateway_not_attached(exc):
            module.fail_json(msg=NOT_ON_GATEWAY.format(name=name), ones_status=exc.status,
                             ones_code="TENANT_NOT_ON_GATEWAY", retryable=True, request=spec)
        other = gateway_pool_conflict(exc)
        if other:
            module.fail_json(msg=f"ONES elastic IP {external} is already used by tenant {other} at the gateway.",
                             ones_status=exc.status, ones_code="ELASTIC_IP_CONFLICT", retryable=False,
                             request=spec)
        if route_missing(exc):
            module.fail_json(msg="ONES Fabric Manager has no elastic-ips route; it needs an ONES build with "
                                 "per-address ExternalIP attach (ONES capability O9).", ones_status=404,
                             ones_code="ROUTE_MISSING", retryable=True, request=spec)
        module.fail_json(msg=f"ONES elastic IP {external} of tenant {name}: {exc.describe()}", request=spec,
                         **exc.result())


if __name__ == "__main__":
    main()
