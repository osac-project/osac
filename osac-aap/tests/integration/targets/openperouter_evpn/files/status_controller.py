#!/usr/bin/env python3
"""Play the status of OVN-Kubernetes and NMState on a test cluster.

The NodeNetworkState of every VM-capable node has the bridge of every L2VNI, as
if OpenPERouter had created it.

Every ClusterUserDefinedNetwork of the tenant gets NetworkCreated, every
NodeNetworkConfigurationPolicy gets Available, and every VM-capable node an
enactment with the policy's generation; the enactments of a removed policy are
removed. The holds file, read on every pass and copied to <file>.used after it,
says otherwise for one object:

  {"<Kind>/<name>": {"conditions": [...], "enactments": {"<node>": [...] or null}},
   "L2VNI/<name>": {"no_bridge": ["<node>"]}}

A null enactment is left as it is, so it keeps an older generation. Like
nad_controller.py it polls and treats an unserved API as one without objects.

  python status_controller.py --kubeconfig <file> --holds <file> --tenant <id>
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path

from kubernetes import client, config
from kubernetes.client.exceptions import ApiException
from nad_controller import CUDNS, items

POLICIES = ("nmstate.io", "v1", "nodenetworkconfigurationpolicies")
L2VNIS = ("network.openperouter.io", "v1alpha1", "l2vnis")
NODE_STATES = ("nmstate.io", "v1beta1", "nodenetworkstates")
ENACTMENTS = ("nmstate.io", "v1beta1", "nodenetworkconfigurationenactments")
AVAILABLE = [{"type": "Available", "status": "True", "reason": "SuccessfullyConfigured", "message": "applied"}]
CREATED = [{"type": "NetworkCreated", "status": "True", "reason": "NetworkAttachmentDefinitionCreated", "message": "created"}]


def set_conditions(api: client.CustomObjectsApi, resource: tuple[str, str, str], obj: dict, conditions: list) -> None:
    if (obj.get("status") or {}).get("conditions") != conditions:
        api.replace_cluster_custom_object_status(*resource, obj["metadata"]["name"], obj | {"status": {"conditions": conditions}})


def set_bridges(api: client.CustomObjectsApi, nodes: list[str], holds: dict) -> None:
    live = {s["metadata"]["name"]: s for s in items(api, NODE_STATES)}
    vnis = items(api, L2VNIS)
    for node in nodes:
        bridges = sorted({f"br-hs-{v['spec']['vni']}" for v in vnis
                          if node not in holds.get(f"L2VNI/{v['metadata']['name']}", {}).get("no_bridge", [])})
        status = {"currentState": {"interfaces": [{"name": b, "type": "ovs-bridge", "state": "up"} for b in bridges]}}
        if node not in live:
            api.create_cluster_custom_object(*NODE_STATES, {
                "apiVersion": "nmstate.io/v1beta1", "kind": "NodeNetworkState", "metadata": {"name": node}, "status": status})
        elif live[node].get("status") != status:
            api.replace_cluster_custom_object(*NODE_STATES, node, live[node] | {"status": status})


def reconcile(core: client.CoreV1Api, api: client.CustomObjectsApi, holds: dict, tenant: str) -> None:
    for network in items(api, CUDNS):
        # The cluster can have networks of others: this CRD may be shared.
        if (network["metadata"].get("labels") or {}).get("osac.openshift.io/tenant") != tenant:
            continue
        hold = holds.get(f"ClusterUserDefinedNetwork/{network['metadata']['name']}", {})
        set_conditions(api, CUDNS, network, hold.get("conditions", CREATED))
    nodes = [n.metadata.name for n in core.list_node(label_selector="kubevirt.io/schedulable=true").items]
    set_bridges(api, nodes, holds)
    enactments = {e["metadata"]["name"]: e for e in items(api, ENACTMENTS)}
    policies = {p["metadata"]["name"]: p for p in items(api, POLICIES)}
    for name, policy in policies.items():
        hold = holds.get(f"NodeNetworkConfigurationPolicy/{name}", {})
        for node in nodes:
            conditions = hold.get("enactments", {}).get(node, AVAILABLE)
            if conditions is None:
                continue
            wanted = {"policyGeneration": policy["metadata"]["generation"], "conditions": conditions}
            live = enactments.get(f"{node}.{name}")
            if live is None:
                api.create_cluster_custom_object(*ENACTMENTS, {
                    "apiVersion": "nmstate.io/v1beta1", "kind": "NodeNetworkConfigurationEnactment", "status": wanted,
                    "metadata": {"name": f"{node}.{name}", "labels": {"nmstate.io/policy": name, "nmstate.io/node": node}}})
            elif live["status"] != wanted:
                api.replace_cluster_custom_object(*ENACTMENTS, f"{node}.{name}", live | {"status": wanted})
        set_conditions(api, POLICIES, policy, hold.get("conditions", AVAILABLE))
    for name, enactment in enactments.items():
        if enactment["metadata"]["labels"]["nmstate.io/policy"] not in policies:
            api.delete_cluster_custom_object(*ENACTMENTS, name)


def run_pass(core: client.CoreV1Api, api: client.CustomObjectsApi, path: Path, tenant: str) -> None:
    text = path.read_text()
    reconcile(core, api, json.loads(text), tenant)
    written = path.with_name(f"{path.name}.tmp")
    written.write_text(text)
    written.replace(f"{path}.used")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--kubeconfig", required=True)
    parser.add_argument("--holds", required=True, type=Path)
    parser.add_argument("--tenant", required=True)
    args = parser.parse_args()
    config.load_kube_config(args.kubeconfig)
    core, api = client.CoreV1Api(), client.CustomObjectsApi()
    while True:
        try:
            run_pass(core, api, args.holds, args.tenant)
        except ApiException as exc:
            # The cluster changed between the reads and the write; the next pass sees it.
            print(f"retrying after HTTP {exc.status} {exc.reason}", file=sys.stderr, flush=True)
        time.sleep(0.3)


if __name__ == "__main__":
    sys.exit(main())
