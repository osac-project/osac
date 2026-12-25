#!/usr/bin/python
# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Pick the ONES tenant name of a resource from its candidate names."""

from __future__ import annotations

DOCUMENTATION = r"""
module: ones_tenant_name
short_description: Pick the tenant name that belongs to a resource
description:
  - Tenant names are short (ONES names the switch VRF C(VRF) + tenant name),
    so OSAC derives a few candidate names per resource and keeps the full
    resource ID in the tenant description as the owner marker.
  - Reads each candidate with C(GET /api/fm/fabrics/{fabric}/tenants/{tenant})
    and returns the first one whose description holds I(owner_marker); else
    the first candidate that does not exist; else the first candidate (all
    taken by other resources; the next task refuses it as a foreign tenant).
  - Reads every candidate until one is ours, so a free candidate before ours
    (its owner was deleted) does not hide our tenant.
extends_documentation_fragment:
  - aviz.ones.connection
options:
  candidates:
    description: Candidate tenant names, in order of preference.
    type: list
    elements: str
    required: true
  owner_marker:
    description: Text the description of our tenant holds.
    type: str
    required: true
"""

RETURN = r"""
name:
  description: The tenant name to use.
  type: str
  returned: always
exists:
  description: Whether a tenant of that name with our owner marker exists.
  type: bool
  returned: always
"""

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.aviz.ones.plugins.module_utils.ones_client import (
    CONNECTION_ARGS,
    OnesClient,
    OnesError,
)


def pick(client: OnesClient, candidates: list[str], marker: str) -> tuple[str, bool]:
    free = ""
    for name in candidates:
        tenant = client.get_tenant(name)
        if tenant is None:
            free = free or name
        elif marker in str(tenant.get("description") or ""):
            return name, True
    return (free or candidates[0]), False


def main() -> None:
    module = AnsibleModule(
        argument_spec=dict(CONNECTION_ARGS,
                           candidates=dict(type="list", elements="str", required=True),
                           owner_marker=dict(type="str", required=True, no_log=False)),
        supports_check_mode=True,
    )
    p = module.params
    if not p["candidates"] or not p["owner_marker"]:
        module.fail_json(msg="ones_tenant_name needs candidates and owner_marker", retryable=False)
    try:
        name, exists = pick(OnesClient(p), p["candidates"], p["owner_marker"])
        module.exit_json(changed=False, name=name, exists=exists)
    except OnesError as exc:
        module.fail_json(msg=f"ONES tenant {p['candidates'][0]}: {exc.describe()}",
                         name="", exists=False, **exc.result())


if __name__ == "__main__":
    main()
