#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Add a server to an ONES tenant or remove it."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_tenant_server
short_description: Put a whole server in an ONES tenant or take it out
description:
  - Sends C(PATCH /fabrics/{fabric}/tenants/{tenant}) with operation ADD or
    DELETE. Fabric Manager resolves the server's leaf ports from the fabric
    topology and moves them into (or out of) the tenant's VLAN/VRF.
  - Waits for the operation and for the tenant's C(config_status) PASS.
  - With I(state=present) the server must not be in any other tenant unless
    that tenant is in I(allowed_other_tenants); remove it from those first.
  - A missing tenant is an error for C(present) and a success for C(absent).
extends_documentation_fragment:
  - aviz.ones.connection
options:
  tenant:
    description: Tenant name.
    type: str
    required: true
  server:
    description: Server name as ONES knows it.
    type: str
    required: true
  state:
    description: Whether the server must be in the tenant.
    type: str
    choices: [present, absent]
    default: present
  owner_marker:
    description: Text the tenant description must contain; another tenant is refused.
    type: str
    default: ""
  allowed_other_tenants:
    description: Tenants the server may still be in when it is added (for example a provisioning tenant).
    type: list
    elements: str
    default: []
"""

RETURN = r"""
tenant:
  description: The tenant after the change, or null when it does not exist.
  type: dict
  returned: always
other_tenants:
  description: Other tenants that hold the server.
  type: list
  returned: always
"""

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    tenant_servers,
)


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            tenant=dict(type="str", required=True),
            server=dict(type="str", required=True),
            state=dict(type="str", choices=["present", "absent"], default="present"),
            owner_marker=dict(type="str", default=""),
            allowed_other_tenants=dict(type="list", elements="str", default=[]),
        ),
        supports_check_mode=True,
    )
    p = module.params
    client = OnesClient(p)
    name, server = p["tenant"], p["server"]
    try:
        tenant = client.get_tenant(name)
        if tenant is not None and p["owner_marker"] and p["owner_marker"] not in str(tenant.get("description") or ""):
            module.fail_json(msg=f"ONES tenant {name} does not belong to this resource; refusing to change its servers.",
                             ones_status=0, ones_code="FOREIGN_TENANT", retryable=False, tenant=None, other_tenants=[])
        if tenant is None:
            if p["state"] == "absent":
                module.exit_json(changed=False, tenant=None, other_tenants=[])
            module.fail_json(msg=f"ONES tenant {name} does not exist.", ones_status=404,
                             ones_code="TENANT_NOT_FOUND", retryable=True, tenant=None, other_tenants=[])

        member = server in tenant_servers(tenant)
        if p["state"] == "absent":
            if member and not module.check_mode:
                client.patch_servers(name, "DELETE", [server])
                # Without its last server the tenant may go back to NOT_STARTED.
                tenant = client.wait_config(name, empty_ok=True)
            module.exit_json(changed=member, tenant=dict(tenant, servers=tenant_servers(tenant)), other_tenants=[])

        others = [t.get("name") for t in client.list_tenants()
                  if t.get("name") != name and server in tenant_servers(t)]
        blocking = [t for t in others if t not in p["allowed_other_tenants"]]
        if blocking:
            module.fail_json(msg=f"ONES server {server} is in tenant(s) {', '.join(map(str, blocking))}; "
                                 "refusing to add it to a second tenant.",
                             ones_status=0, ones_code="SERVER_IN_OTHER_TENANT", retryable=False,
                             tenant=None, other_tenants=others)
        if not member and not module.check_mode:
            client.patch_servers(name, "ADD", [server])
            tenant = client.wait_config(name)
            if server not in tenant_servers(tenant):
                raise OnesError(0, "SERVER_NOT_ADDED",
                                f"ONES reports success but server {server} is not in tenant {name}", retryable=True)
        module.exit_json(changed=not member, tenant=dict(tenant, servers=tenant_servers(tenant)), other_tenants=others)
    except OnesError as exc:
        module.fail_json(msg=f"ONES tenant {name} server {server}: {exc.describe()}",
                         tenant=None, other_tenants=[], **exc.result())


if __name__ == "__main__":
    main()
