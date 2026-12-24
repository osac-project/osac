# Test-only in-memory cluster for csi_driver_install, stored as JSON in the
# file named by OSAC_CSI_FAKE_CLUSTER. Every write appends its kind to "log".
# Every controller Deployment pod template change is a rollout: it appends
# what the new pods load, the credential Secret and CA bundle copies in the
# driver namespace at that moment.

import copy
import json
import os

DRIVER_NAMESPACE = "osac-csi"
CREDENTIALS = "fulfillment-controller-credentials"
CA_BUNDLE = "ca-bundle"
CONTROLLER = "csi-driver-controller"


def key(kind, namespace, name):
    return "|".join([kind or "", namespace or "", name or ""])


def load():
    with open(os.environ["OSAC_CSI_FAKE_CLUSTER"], encoding="utf-8") as state_file:
        return json.load(state_file)


def save(state):
    with open(os.environ["OSAC_CSI_FAKE_CLUSTER"], "w", encoding="utf-8") as state_file:
        json.dump(state, state_file, indent=1, sort_keys=True)


def merge(target, patch):
    for name, value in patch.items():
        if isinstance(value, dict) and isinstance(target.get(name), dict):
            merge(target[name], value)
        else:
            target[name] = copy.deepcopy(value)


def put(state, obj):
    """Store obj, bump its resourceVersion, and record a rollout when the controller template changed."""
    meta = obj.setdefault("metadata", {})
    object_key = key(obj.get("kind"), meta.get("namespace"), meta.get("name"))
    previous = state["objects"].get(object_key)
    state["version"] += 1
    meta["resourceVersion"] = str(state["version"])
    state["objects"][object_key] = obj
    state["log"].append(obj.get("kind"))
    if obj.get("kind") == "Deployment" and meta.get("name") == CONTROLLER:
        old_template = (previous or {}).get("spec", {}).get("template")
        if previous is None or old_template != obj.get("spec", {}).get("template"):
            secret = state["objects"].get(key("Secret", DRIVER_NAMESPACE, CREDENTIALS)) or {}
            ca = state["objects"].get(key("ConfigMap", DRIVER_NAMESPACE, CA_BUNDLE)) or {}
            state["rollouts"].append({"credential": (secret.get("data") or {}).get("client-secret"),
                                      "ca": (ca.get("data") or {}).get("bundle.pem")})
