#!/usr/bin/python
# Test-only kubernetes.core.k8s_info over fake_cluster: one named object.

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.kubernetes.core.plugins.module_utils import fake_cluster


def main():
    module = AnsibleModule(argument_spec={
        "api_version": {"type": "str"}, "kind": {"type": "str", "required": True},
        "name": {"type": "str"}, "namespace": {"type": "str"},
        "label_selectors": {"type": "list", "elements": "str"},
        "kubeconfig": {"type": "raw"}, "validate_certs": {"type": "bool"},
    })
    state = fake_cluster.load()
    found = state["objects"].get(fake_cluster.key(module.params["kind"], module.params["namespace"],
                                                  module.params["name"]))
    module.exit_json(changed=False, resources=[found] if found is not None else [])


if __name__ == "__main__":
    main()
