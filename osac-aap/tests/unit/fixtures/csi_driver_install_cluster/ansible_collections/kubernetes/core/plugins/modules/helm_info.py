#!/usr/bin/python
# Test-only kubernetes.core.helm_info over fake_cluster. Like the real module,
# it omits status for a release that is not installed.

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.kubernetes.core.plugins.module_utils import fake_cluster


def main():
    module = AnsibleModule(argument_spec={
        "name": {"type": "str", "required": True}, "release_namespace": {"type": "str"},
        "kubeconfig": {"type": "raw"}, "validate_certs": {"type": "bool"},
    })
    release = fake_cluster.load()["releases"].get(module.params["name"])
    if release is None:
        module.exit_json(changed=False)
    module.exit_json(changed=False, status=release)


if __name__ == "__main__":
    main()
