#!/usr/bin/python
# Test-only kubernetes.core.helm over fake_cluster. An install or a changed
# upgrade (new chart, new merged values, or force) writes the controller
# Deployment's template from the values, dropping annotations added outside
# Helm, which is the worst case a real upgrade can do to them.

import copy
import json

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.kubernetes.core.plugins.module_utils import fake_cluster


def main():
    module = AnsibleModule(argument_spec={
        "name": {"type": "str", "required": True}, "chart_ref": {"type": "str"},
        "chart_version": {"type": "str"}, "release_namespace": {"type": "str"},
        "state": {"type": "str", "default": "present"}, "reuse_values": {"type": "bool"},
        "reset_values": {"type": "bool"}, "values": {"type": "dict", "default": {}},
        "force": {"type": "bool", "default": False}, "wait": {"type": "bool"},
        "create_namespace": {"type": "bool"},
        "kubeconfig": {"type": "raw"}, "validate_certs": {"type": "bool"},
    })
    state = fake_cluster.load()
    name = module.params["name"]
    existing = state["releases"].get(name)
    values = copy.deepcopy(existing["values"]) if existing and module.params["reuse_values"] else {}
    fake_cluster.merge(values, module.params["values"])
    chart = f"csi-driver-{module.params['chart_version']}"
    if existing and existing["chart"] == chart and existing["values"] == values and not module.params["force"]:
        module.exit_json(changed=False)
    state["releases"][name] = {"chart": chart, "values": values,
                               "revision": (existing or {}).get("revision", 0) + 1}
    namespace = module.params["release_namespace"]
    fake_cluster.put(state, {
        "apiVersion": "apps/v1", "kind": "Deployment",
        "metadata": {"name": fake_cluster.CONTROLLER, "namespace": namespace},
        "spec": {"template": {"metadata": {"labels": {"app": fake_cluster.CONTROLLER}},
                              "spec": {"containers": [{"name": "osac-csi-driver",
                                                       "args": [json.dumps(values, sort_keys=True)]}]}}},
    })
    fake_cluster.save(state)
    module.exit_json(changed=True)


if __name__ == "__main__":
    main()
