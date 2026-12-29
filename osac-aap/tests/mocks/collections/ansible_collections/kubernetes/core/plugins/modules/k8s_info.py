#!/usr/bin/python
from ansible.module_utils.basic import AnsibleModule


def main():
    module = AnsibleModule(
        argument_spec={
            "api_version": {"type": "str", "required": True},
            "kind": {"type": "str", "required": True},
            "namespace": {"type": "str", "required": True},
            "name": {"type": "str", "required": True},
        }
    )
    module.exit_json(
        changed=False,
        resources=[{"metadata": {"uid": "tenant-storage-test-uid"}}],
    )


if __name__ == "__main__":
    main()
