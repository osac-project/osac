#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Reserve or release one address of an ONES external address pool."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_external_ip_reservation
short_description: Reserve or release one address of an ONES external address pool
description:
  - C(POST /fabrics/{fabric}/external-ip-pools/{pool}/reservations) C({id})
    returns the reserved address; the same I(id) again returns the same
    address. C(DELETE .../reservations/{id}) releases it.
  - ONES allocates, so two jobs never get one address.
  - With I(cidr), the address must be an eligible address of it (not the
    network or broadcast address, except in a /31 or /32); anything else
    fails as final.
  - A full pool fails as final with a message that says so. A missing pool
    fails as retryable for C(present) and is a success for C(absent).
  - An ONES Fabric Manager without the pool routes fails as retryable for
    C(present) and is a success for C(absent).
extends_documentation_fragment:
  - aviz.ones.connection
options:
  pool:
    description: Pool name in ONES.
    type: str
    required: true
  id:
    description: Reservation key, the OSAC ExternalIP API ID.
    type: str
    required: true
  cidr:
    description: The pool CIDR the address must fall in.
    type: str
    default: ""
  state:
    description: Whether the reservation exists.
    type: str
    choices: [present, absent]
    default: present
"""

RETURN = r"""
address:
  description: The reserved address, or null.
  type: str
  returned: always
"""

import ipaddress

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    request_in_flight,
    route_missing,
)

FULL_WORDS = ("full", "exhausted", "no free", "no address")


def eligible(address: str, cidr: str) -> bool:
    net = ipaddress.IPv4Network(cidr, strict=True)
    addr = ipaddress.IPv4Address(address)
    if addr not in net:
        return False
    return net.prefixlen >= 31 or addr not in (net.network_address, net.broadcast_address)


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            pool=dict(type="str", required=True),
            id=dict(type="str", required=True),
            cidr=dict(type="str", default=""),
            state=dict(type="str", choices=["present", "absent"], default="present"),
        ),
        supports_check_mode=True,
    )
    p = module.params
    pool, rid, present = p["pool"], p["id"], p["state"] == "present"
    client = OnesClient(p)
    try:
        if not present:
            changed = False if module.check_mode else client.release_address(pool, rid)
            module.exit_json(changed=bool(changed), address=None)
        if module.check_mode:
            module.exit_json(changed=True, address=None)
        try:
            address = client.reserve_address(pool, rid)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                module.fail_json(msg=f"ONES pool {pool} does not exist yet.", ones_status=404,
                                 ones_code="POOL_NOT_FOUND", retryable=True, address=None)
            text = exc.detail.lower()
            if 400 <= exc.status < 500 and not request_in_flight(exc) and exc.status != 404 and (
                    exc.status != 409 or any(w in text for w in FULL_WORDS)):
                reason = "the pool is full" if any(w in text for w in FULL_WORDS) else exc.describe()
                module.fail_json(msg=f"ONES pool {pool} cannot reserve an address for {rid}: {reason}.",
                                 ones_status=exc.status, ones_code=exc.code or "POOL_FULL", retryable=False,
                                 address=None)
            raise
        try:
            canonical = str(ipaddress.IPv4Address(address))
            ok = canonical == address and (not p["cidr"] or eligible(address, p["cidr"]))
        except ValueError:
            ok = False
        if not ok:
            module.fail_json(msg=f"ONES reserved {address!r} for {rid}, which is not an eligible address of "
                                 f"{p['cidr'] or 'the pool'}.", ones_status=0, ones_code="BAD_ADDRESS",
                             retryable=False, address=None)
        module.exit_json(changed=True, address=address)
    except OnesError as exc:
        if route_missing(exc) and not present:
            module.exit_json(changed=False, address=None)
        if route_missing(exc):
            module.fail_json(msg="ONES Fabric Manager has no external-ip-pools route; it needs an ONES build "
                                 "with external address pools (ONES capability O8).", ones_status=404,
                             ones_code="ROUTE_MISSING", retryable=True, address=None)
        module.fail_json(msg=f"ONES reservation {rid} in pool {pool}: {exc.describe()}", address=None,
                         **exc.result())


if __name__ == "__main__":
    main()
