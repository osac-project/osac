#!/usr/bin/python
# Test-only kubernetes.core.k8s over fake_cluster: present replaces an object
# (a Lease held by another holder is refused, like a server-side apply
# conflict), patched merges into one, absent deletes one.

import copy

from ansible.module_utils.basic import AnsibleModule
from ansible_collections.kubernetes.core.plugins.module_utils import fake_cluster


def main():
    module = AnsibleModule(argument_spec={
        "state": {"type": "str", "default": "present"},
        "definition": {"type": "dict"},
        "apply": {"type": "bool"},
        "server_side_apply": {"type": "dict"},
        "api_version": {"type": "str"}, "kind": {"type": "str"},
        "name": {"type": "str"}, "namespace": {"type": "str"},
        "kubeconfig": {"type": "raw"}, "validate_certs": {"type": "bool"},
        "wait": {"type": "bool"}, "wait_timeout": {"type": "int"},
    })
    state = fake_cluster.load()
    definition = copy.deepcopy(module.params["definition"] or {})
    meta = definition.setdefault("metadata", {})
    kind = definition.get("kind") or module.params["kind"]
    namespace = meta.get("namespace") or module.params["namespace"]
    name = meta.get("name") or module.params["name"]
    object_key = fake_cluster.key(kind, namespace, name)
    existing = state["objects"].get(object_key)

    if module.params["state"] == "absent":
        changed = state["objects"].pop(object_key, None) is not None
        fake_cluster.save(state)
        module.exit_json(changed=changed)

    if module.params["state"] == "patched":
        if existing is None:
            module.fail_json(msg=f"{kind} {namespace}/{name} not found")
        merged = copy.deepcopy(existing)
        meta.pop("resourceVersion", None)
        fake_cluster.merge(merged, definition)
        if merged == existing:
            module.exit_json(changed=False, result=existing)
        fake_cluster.put(state, merged)
        fake_cluster.save(state)
        module.exit_json(changed=True, result=merged)

    if kind == "Lease" and existing is not None:
        holder = (existing.get("spec") or {}).get("holderIdentity")
        if holder != (definition.get("spec") or {}).get("holderIdentity"):
            module.fail_json(msg=f"Lease {name} is held by {holder}")
    if existing is not None:
        current = copy.deepcopy(existing)
        current["metadata"].pop("resourceVersion", None)
        if current == definition:
            module.exit_json(changed=False, result=existing)
    fake_cluster.put(state, definition)
    fake_cluster.save(state)
    module.exit_json(changed=True, result=definition)


if __name__ == "__main__":
    main()
