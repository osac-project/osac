#!/usr/bin/env python3
"""Play OVN-Kubernetes' NetworkAttachmentDefinition controller on a test cluster.

For every ClusterUserDefinedNetwork, each namespace its namespaceSelector's
matchLabels select gets a NetworkAttachmentDefinition named after the network,
which is removed when the namespace or the network no longer matches. Only
objects with this controller's label are removed. It polls, and it treats an
API that is not served as one without objects, because tests remove the CRDs.

  python nad_controller.py --kubeconfig <file>
"""

from __future__ import annotations

import argparse
import sys
import time

from kubernetes import client, config
from kubernetes.client.exceptions import ApiException

LABEL = "osac.openshift.io/test-nad-controller"
NADS = ("k8s.cni.cncf.io", "v1", "network-attachment-definitions")
CUDNS = ("k8s.ovn.org", "v1", "clusteruserdefinednetworks")


def items(api: client.CustomObjectsApi, resource: tuple[str, str, str]) -> list[dict]:
    try:
        return api.list_cluster_custom_object(*resource)["items"]
    except ApiException as exc:
        if exc.status == 404:
            return []
        raise


def reconcile(core: client.CoreV1Api, api: client.CustomObjectsApi) -> None:
    namespaces = {n.metadata.name: n.metadata.labels or {} for n in core.list_namespace().items
                  if not n.metadata.deletion_timestamp}
    wanted = set()
    for network in items(api, CUDNS):
        selector = (network["spec"].get("namespaceSelector") or {}).get("matchLabels") or {}
        if selector and not network["metadata"].get("deletionTimestamp"):
            wanted |= {(name, network["metadata"]["name"]) for name, labels in namespaces.items()
                       if selector.items() <= labels.items()}
    existing = {(n["metadata"]["namespace"], n["metadata"]["name"]): n["metadata"].get("labels") or {} for n in items(api, NADS)}
    group, version, plural = NADS
    for namespace, name in wanted - existing.keys():
        api.create_namespaced_custom_object(group, version, namespace, plural, {
            "apiVersion": f"{group}/{version}", "kind": "NetworkAttachmentDefinition",
            "metadata": {"name": name, "labels": {LABEL: ""}},
        })
    for namespace, name in {key for key, labels in existing.items() if LABEL in labels} - wanted:
        api.delete_namespaced_custom_object(group, version, namespace, plural, name)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--kubeconfig", required=True)
    config.load_kube_config(parser.parse_args().kubeconfig)
    core, api = client.CoreV1Api(), client.CustomObjectsApi()
    while True:
        try:
            reconcile(core, api)
        except ApiException as exc:
            # The cluster changed between the reads and the write; the next pass sees it.
            print(f"retrying after HTTP {exc.status} {exc.reason}", file=sys.stderr, flush=True)
        time.sleep(0.5)


if __name__ == "__main__":
    sys.exit(main())
