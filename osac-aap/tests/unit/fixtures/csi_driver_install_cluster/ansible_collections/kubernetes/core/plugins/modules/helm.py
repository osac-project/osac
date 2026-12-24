#!/usr/bin/python
# Test-only kubernetes.core.helm over fake_cluster. Like the real module
# without helm-diff (default_check), it upgrades when the chart differs or the
# release's stored values differ from this call's own values, compared before
# reuse_values merges them. An upgrade renders the controller Deployment's
# template from the merged values and, like Helm 3's three-way merge, keeps
# annotations added outside Helm.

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
    chart = f"csi-driver-{module.params['chart_version']}"
    if (existing and existing["chart"] == chart and existing["values"] == module.params["values"]
            and not module.params["force"]):
        module.exit_json(changed=False)
    values = copy.deepcopy(existing["values"]) if existing and module.params["reuse_values"] else {}
    fake_cluster.merge(values, module.params["values"])
    state["releases"][name] = {"chart": chart, "values": values,
                               "revision": (existing or {}).get("revision", 0) + 1}
    namespace = module.params["release_namespace"]
    live = state["objects"].get(fake_cluster.key("Deployment", namespace, fake_cluster.CONTROLLER)) or {}
    outside = (live.get("spec", {}).get("template", {}).get("metadata", {}).get("annotations")) or {}
    template_metadata = {"labels": {"app": fake_cluster.CONTROLLER, "helm.sh/chart": chart}}
    if outside:
        template_metadata["annotations"] = copy.deepcopy(outside)
    fake_cluster.put(state, {
        "apiVersion": "apps/v1", "kind": "Deployment",
        "metadata": {"name": fake_cluster.CONTROLLER, "namespace": namespace},
        "spec": {"template": {"metadata": template_metadata,
                              "spec": {"containers": [{"name": "osac-csi-driver",
                                                       "args": [json.dumps(values, sort_keys=True)]}]}}},
    })
    fake_cluster.save(state)
    module.exit_json(changed=True)


if __name__ == "__main__":
    main()
