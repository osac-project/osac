#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Create or delete an ONES Fabric Manager tenant."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_tenant
short_description: Create or delete an ONES tenant (its VLAN, VNI and VRF)
description:
  - A tenant is the unit of physical multi-tenancy in ONES. Fabric Manager
    allocates its VLAN, VNIs, VRF/VNet and subnets and pushes them to the
    leaves.
  - Get-or-create by name. With I(owner_marker), a tenant whose description
    does not contain the marker is refused (it belongs to someone else).
  - Creation waits for the operation and for C(config_status) PASS. A tenant
    without servers stays NOT_STARTED in ONES and is accepted as it is.
  - Deletion of a tenant that still holds servers fails with ONES code
    C(GPUS_ALLOCATED); remove the servers first.
extends_documentation_fragment:
  - aviz.ones.connection
options:
  name:
    description: Tenant name.
    type: str
    required: true
  state:
    description: Whether the tenant must exist.
    type: str
    choices: [present, absent]
    default: present
  description:
    description: Tenant description used at creation.
    type: str
    default: ""
  owner_marker:
    description: Text the tenant description must contain for this caller to use or delete it.
    type: str
    default: ""
  max_gpus:
    description: maxGpusAllowed at creation; -1 is unlimited.
    type: int
    default: -1
  wait:
    description: Wait for config_status PASS after creation, and on an existing tenant.
    type: bool
    default: true
"""

RETURN = r"""
tenant:
  description: The tenant as ONES reports it, or null after deletion.
  type: dict
  returned: always
ones_status:
  description: HTTP status of a failed call (0 when ONES did not answer).
  type: int
  returned: failure
ones_code:
  description: ONES error code of a failed call.
  type: str
  returned: failure
retryable:
  description: Whether the same call could succeed later.
  type: bool
  returned: failure
"""

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
    tenant_servers,
)


def owned(tenant: dict, marker: str) -> bool:
    return not marker or marker in str(tenant.get("description") or "")


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(
            CONNECTION_ARGS,
            name=dict(type="str", required=True),
            state=dict(type="str", choices=["present", "absent"], default="present"),
            description=dict(type="str", default=""),
            owner_marker=dict(type="str", default=""),
            max_gpus=dict(type="int", default=-1),
            wait=dict(type="bool", default=True),
        ),
        supports_check_mode=True,
    )
    p = module.params
    client = OnesClient(p)
    name = p["name"]
    try:
        tenant = client.get_tenant(name)
        if tenant is not None and not owned(tenant, p["owner_marker"]):
            module.fail_json(
                msg=f"ONES tenant {name} exists but does not belong to this resource "
                    f"(its description lacks {p['owner_marker']!r}); refusing to use or delete it.",
                ones_status=0, ones_code="FOREIGN_TENANT", retryable=False, tenant=None,
            )
        if p["state"] == "absent":
            if tenant is None:
                module.exit_json(changed=False, tenant=None)
            if module.check_mode:
                module.exit_json(changed=True, tenant=None)
            client.delete_tenant(name)
            module.exit_json(changed=True, tenant=None)

        changed = False
        if tenant is None:
            if module.check_mode:
                module.exit_json(changed=True, tenant=None)
            body = {"tenantName": name, "description": p["description"], "maxGpusAllowed": p["max_gpus"], "shared": False}
            try:
                client.create_tenant(body)
            except OnesError as exc:
                # A lost response: the tenant exists now. Anything else stands.
                if exc.status != 409 or client.get_tenant(name) is None:
                    raise
            changed = True
            tenant = client.get_tenant(name)
            if tenant is None:
                raise OnesError(0, "TENANT_NOT_FOUND", f"ONES did not report tenant {name} after creating it", retryable=True)
            if not owned(tenant, p["owner_marker"]):
                module.fail_json(msg=f"ONES tenant {name} was created by someone else meanwhile.",
                                 ones_status=0, ones_code="FOREIGN_TENANT", retryable=False, tenant=None)
        if p["wait"] and not module.check_mode:
            tenant = client.wait_config(name, empty_ok=True)
        tenant = dict(tenant, servers=tenant_servers(tenant))
        module.exit_json(changed=changed, tenant=tenant)
    except OnesError as exc:
        module.fail_json(msg=f"ONES tenant {name}: {exc.describe()}", tenant=None, **exc.result())


if __name__ == "__main__":
    main()
