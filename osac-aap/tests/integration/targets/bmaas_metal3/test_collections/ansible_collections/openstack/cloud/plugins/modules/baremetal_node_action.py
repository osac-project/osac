#!/usr/bin/python

# Fake deploy driver for bm_host_provisioning OpenStack unit tests. Every
# action is recorded to the shared test state file with the exact deploy
# payload (instance_info, config_drive) handed by the role under test.

import json
import os

from ansible.module_utils.basic import AnsibleModule


def main():
    module = AnsibleModule(
        argument_spec={
            "name": {"type": "str", "required": True},
            "state": {"type": "str"},
            "deploy": {"type": "bool", "default": False},
            "wait": {"type": "bool", "default": False},
            "instance_info": {"type": "dict"},
            "config_drive": {"type": "raw"},
        },
        supports_check_mode=True,
    )
    state_path = os.environ.get("OSAC_BM_HOST_PROVISIONING_STATE")
    if not state_path:
        module.fail_json(msg="OSAC_BM_HOST_PROVISIONING_STATE is required")

    with open(state_path, encoding="utf-8") as state_file:
        state = json.load(state_file)

    state.setdefault("operations", []).append(
        {
            "module": "baremetal_node_action",
            "name": module.params["name"],
            "state": module.params["state"],
            "deploy": module.params["deploy"],
            "instance_info": module.params["instance_info"],
            "config_drive": module.params["config_drive"],
        }
    )

    with open(state_path, "w", encoding="utf-8") as state_file:
        json.dump(state, state_file)

    module.exit_json(changed=True, provision_state="active")


if __name__ == "__main__":
    main()
