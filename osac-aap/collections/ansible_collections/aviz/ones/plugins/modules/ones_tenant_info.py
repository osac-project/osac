#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Read an ONES tenant and, optionally, a server's address in it."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_tenant_info
short_description: Read an ONES tenant and a server's IPAM address in it
description:
  - Returns the tenant or null when it does not exist.
  - With I(server), also reads
    C(GET /fabrics/{fabric}/tenants/{tenant}/computes/{server}/ip-address)
    (a Fabric Manager direct route) and returns the address, or empty
    strings when ONES has none yet.
extends_documentation_fragment:
  - aviz.ones.connection
options:
  name:
    description: Tenant name.
    type: str
    required: true
  server:
    description: Server whose address in the tenant to read.
    type: str
    default: ""
"""

RETURN = r"""
tenant:
  description: The tenant, or null.
  type: dict
  returned: always
ip_address:
  description: The server's address in the tenant, without prefix; empty when none.
  type: str
  returned: always
mac_address:
  description: The MAC ONES reports with the address (lowercase), when it reports one.
  type: str
  returned: always
"""

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    allocation_ip,
    allocation_mac,
    tenant_servers,
)


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(CONNECTION_ARGS, name=dict(type="str", required=True), server=dict(type="str", default="")),
        supports_check_mode=True,
    )
    p = module.params
    client = OnesClient(p)
    try:
        tenant = client.get_tenant(p["name"])
        ip = mac = ""
        if tenant is not None and p["server"]:
            alloc = client.tenant_compute_ip(p["name"], p["server"])
            ip, mac = allocation_ip(alloc), allocation_mac(alloc)
        module.exit_json(changed=False,
                         tenant=dict(tenant, servers=tenant_servers(tenant)) if tenant is not None else None,
                         ip_address=ip, mac_address=mac)
    except OnesError as exc:
        module.fail_json(msg=f"ONES tenant {p['name']}: {exc.describe()}", tenant=None,
                         ip_address="", mac_address="", **exc.result())


if __name__ == "__main__":
    main()
