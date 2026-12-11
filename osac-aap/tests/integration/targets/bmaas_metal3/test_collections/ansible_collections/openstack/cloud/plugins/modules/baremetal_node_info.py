#!/usr/bin/python

# Fake Ironic node lookup for bm_host_provisioning OpenStack unit tests. The
# fake boundary reports a deployable node so the role under test reaches the
# config-drive assembly that these tests assert on.

from ansible.module_utils.basic import AnsibleModule


def main():
    module = AnsibleModule(
        argument_spec={"name": {"type": "str", "required": True}},
        supports_check_mode=True,
    )
    module.exit_json(
        changed=False,
        nodes=[{"name": module.params["name"], "provision_state": "available"}],
    )


if __name__ == "__main__":
    main()
