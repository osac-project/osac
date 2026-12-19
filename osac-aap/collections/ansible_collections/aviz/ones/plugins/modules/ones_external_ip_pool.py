#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Create or delete an external address pool in the ONES Fabric Manager."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_external_ip_pool
short_description: Create or delete an ONES external address pool
description:
  - C(POST /fabrics/{fabric}/external-ip-pools) C({name, cidrs}) and
    C(DELETE /fabrics/{fabric}/external-ip-pools/{name}). The pool lives in
    the ONES Fabric Manager; the Aviz Gateway announces an address only once
    it is in use (a NAT pool address or an elastic IP).
  - C(present) on an existing pool with the same CIDRs changes nothing; with
    other CIDRs it fails as final.
  - C(absent) on a missing pool is a success. A pool that still has
    reservations fails as retryable.
  - An ONES Fabric Manager without the pool routes fails as retryable
    (C(ROUTE_MISSING)) for C(present); the operator upgrades ONES. For
    C(absent) it is a success, since nothing can have been created.
extends_documentation_fragment:
  - aviz.ones.connection
options:
  name:
    description: Pool name in ONES.
    type: str
    required: true
  cidrs:
    description: IPv4 CIDRs of the pool. Required with I(state=present).
    type: list
    elements: str
    default: []
  state:
    description: Whether the pool exists.
    type: str
    choices: [present, absent]
    default: present
"""

RETURN = r"""
pool:
  description: The pool as ONES reports it, or null.
  type: dict
  returned: always
"""

import ipaddress

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    route_missing,
)

ROUTE_MSG = ("ONES Fabric Manager has no external-ip-pools route; it needs an ONES build with "
             "external address pools (ONES capability O8).")


def canonical(cidrs: list) -> list[str]:
    return sorted(str(ipaddress.IPv4Network(str(c).strip(), strict=True)) for c in cidrs)


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            name=dict(type="str", required=True),
            cidrs=dict(type="list", elements="str", default=[]),
            state=dict(type="str", choices=["present", "absent"], default="present"),
        ),
        supports_check_mode=True,
    )
    p = module.params
    name, present = p["name"], p["state"] == "present"
    if present:
        try:
            wanted = canonical(p["cidrs"])
        except ValueError:
            wanted = []
        if not wanted:
            module.fail_json(msg=f"ONES pool {name}: cidrs must hold IPv4 CIDRs", ones_status=0,
                             ones_code="INVALID_ARGUMENT", retryable=False, pool=None)
    client = OnesClient(p)

    def same(pool: dict) -> bool:
        try:
            return canonical(pool.get("cidrs") or []) == wanted
        except ValueError:
            return False

    try:
        pool = client.get_pool(name)
        if not present:
            if pool is None:
                module.exit_json(changed=False, pool=None)
            if not module.check_mode:
                try:
                    client.delete_pool(name)
                except OnesError as exc:
                    if exc.status == 409:
                        module.fail_json(msg=f"ONES pool {name} still has reserved addresses; OSAC releases "
                                             "them first.", ones_status=409, ones_code="POOL_IN_USE",
                                         retryable=True, pool=pool)
                    raise
            module.exit_json(changed=True, pool=pool)
        if pool is not None:
            if not same(pool):
                module.fail_json(msg=f"ONES pool {name} exists with CIDRs {pool.get('cidrs')}, not {wanted}.",
                                 ones_status=0, ones_code="POOL_MISMATCH", retryable=False, pool=pool)
            module.exit_json(changed=False, pool=pool)
        if module.check_mode:
            module.exit_json(changed=True, pool=None)
        try:
            client.create_pool(name, wanted)
        except OnesError as exc:
            if exc.status != 409 or route_missing(exc):
                raise
            # Created by a run that lost its answer: compare.
            pool = client.get_pool(name)
            if pool is None or not same(pool):
                raise
            module.exit_json(changed=False, pool=pool)
        module.exit_json(changed=True, pool=client.get_pool(name))
    except OnesError as exc:
        if route_missing(exc) and not present:
            # No pool route: no pool can have been created through it.
            module.exit_json(changed=False, pool=None)
        if route_missing(exc):
            module.fail_json(msg=ROUTE_MSG, ones_status=404, ones_code="ROUTE_MISSING", retryable=True, pool=None)
        module.fail_json(msg=f"ONES pool {name}: {exc.describe()}", pool=None, **exc.result())


if __name__ == "__main__":
    main()
