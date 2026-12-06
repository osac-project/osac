"""Centralized outer-cluster cleanup for vcluster e2e runs.

A vcluster run keeps its custom resources in the vcluster (the hub) and
projects the real objects -- InfraEnvs, Agents, HostedClusters, NodePools,
virtual machines, ACM imports -- onto the OUTER cluster. Cross-cluster
owner references cannot work, so a failed or interrupted suite leaks those
objects, and every leaked object is a stuck namespace or a stale host the
next run trips over.

This module is the single place that cleans them up. The session fixture
in tests/e2e/conftest.py calls it when the suite ends; no test or developer
needs to know it exists.

What it deletes, in order:
  1. Every object labelled osac.openshift.io/instance=<run> on the outer
     cluster, across every API resource that supports list+delete. The
     label is scoped to the run, so the sweep cannot touch another run's
     objects or the shared infrastructure.
  2. Every namespace labelled with the run (the ClusterOrder working
     namespaces the AAP workflow creates). Hosted control plane objects
     inside are deleted first, and objects or namespaces left in
     Terminating by a finalizer whose owner lived in the vcluster have the
     finalizer removed -- the vcluster operator that would have released
     it is gone with the run.
  3. ACM imports named after the run's cluster orders (cluster-scoped
     objects never carried the label).

The harness teardown (osac-test-infra) still owns the run's own
infrastructure: the vcluster, BMHs, realm, AAP organization, databases and
Kafka users. This sweeper ends where that begins; both are idempotent.
"""

from __future__ import annotations

import json
import os
import subprocess
import time
from typing import Iterable

OUTER_INSTANCE_LABEL = "osac.openshift.io/instance"
# Finalizers whose owners live inside the vcluster: once the run is gone
# nothing can release them, and the object (or its namespace) hangs in
# Terminating forever. Stripping them is safe precisely because the owner
# is gone.
ORPHANED_FINALIZERS = (
    "osac.openshift.io/infrastructure",
    "hypershift.openshift.io/cluster-finalizer",
    "hypershift.openshift.io/hostedcluster-finalizer",
)

_VERBOSE = os.environ.get("OSAC_CLEANUP_VERBOSE") == "1"


def _log(message: str) -> None:
    if _VERBOSE:
        print(f"[outer-cleanup] {message}", flush=True)


def _kubectl(kubeconfig: str, *args: str, check: bool = False) -> subprocess.CompletedProcess:
    return subprocess.run(
        ["kubectl", "--kubeconfig", kubeconfig, *args],
        capture_output=True, text=True, check=check, timeout=120,
    )


def _delete_resource_types(kubeconfig: str) -> list[str]:
    """API resources that can be listed and deleted, namespaced and not."""
    out = _kubectl(kubeconfig, "api-resources", "--verbs=list,delete",
                   "--cached", "-o", "name")
    if out.returncode != 0:
        return []
    return [line.strip() for line in out.stdout.splitlines() if line.strip()]


def sweep_labelled(kubeconfig: str, run_id: str) -> int:
    """Delete every outer-cluster object labelled with this run."""
    deleted = 0
    for kind in _delete_resource_types(kubeconfig):
        out = _kubectl(kubeconfig, "get", kind, "-A", "-l",
                       f"{OUTER_INSTANCE_LABEL}={run_id}", "-o", "name")
        if out.returncode != 0 or not out.stdout.strip():
            continue
        names = [line.strip() for line in out.stdout.splitlines() if line.strip()]
        if not names:
            continue
        _log(f"{kind}: {len(names)} labelled object(s)")
        _kubectl(kubeconfig, "delete", *names, "--ignore-not-found",
                 "--wait=false")
        deleted += len(names)
    return deleted


def _strip_orphaned_finalizers(kubeconfig: str, kind: str, namespace: str, name: str) -> None:
    """Remove finalizers whose owner lived in the vcluster."""
    out = _kubectl(kubeconfig, "get", kind, name, "-n", namespace,
                   "-o", "json", "--ignore-not-found")
    if out.returncode != 0 or not out.stdout.strip():
        return
    try:
        obj = json.loads(out.stdout)
    except json.JSONDecodeError:
        return
    finalizers = obj.get("metadata", {}).get("finalizers") or []
    stale = [f for f in finalizers if f in ORPHANED_FINALIZERS]
    if not stale:
        return
    if kind == "namespace":
        # Namespaces only accept finalizer changes through the finalize
        # subresource; kubectl patch cannot reach it.
        obj["metadata"]["finalizers"] = [f for f in finalizers if f not in ORPHANED_FINALIZERS]
        subprocess.run(
            ["kubectl", "--kubeconfig", kubeconfig, "replace", "--raw",
             f"/api/v1/namespaces/{name}/finalize", "-f", "-"],
            input=json.dumps(obj), capture_output=True, text=True, timeout=120,
        )
    else:
        patch = json.dumps({"metadata": {"finalizers":
            [f for f in finalizers if f not in ORPHANED_FINALIZERS]}})
        _kubectl(kubeconfig, "patch", kind, name, "-n", namespace,
                 "--type", "merge", "-p", patch)
    _log(f"stripped {stale} from {kind}/{name}")


def _force_delete(kubeconfig: str, kind: str, namespace: str, names: Iterable[str]) -> None:
    for name in names:
        _kubectl(kubeconfig, "delete", kind, name, "-n", namespace,
                 "--ignore-not-found", "--wait=false")


def sweep_order_namespaces(kubeconfig: str, run_id: str) -> int:
    """Delete the run's ClusterOrder working namespaces on the outer cluster."""
    out = _kubectl(kubeconfig, "get", "namespaces", "-l",
                   f"{OUTER_INSTANCE_LABEL}={run_id}", "-o", "json")
    if out.returncode != 0:
        return 0
    try:
        items = json.loads(out.stdout).get("items", [])
    except json.JSONDecodeError:
        return 0
    for ns in items:
        name = ns["metadata"]["name"]
        _log(f"order namespace {name}")
        # Hosted control plane objects first: their controllers cannot
        # finish once the owning run is gone.
        for kind in ("hostedcluster", "nodepool", "hostedcontrolplane"):
            listed = _kubectl(kubeconfig, "get", kind, "-n", name,
                              "-o", "name", "--ignore-not-found")
            _force_delete(kubeconfig, kind, name,
                          (l.split("/")[-1] for l in listed.stdout.splitlines() if l.strip()))
        _kubectl(kubeconfig, "delete", "namespace", name,
                 "--ignore-not-found", "--wait=false")
    # Give the deletions a moment, then release anything still stuck.
    time.sleep(15)
    for ns in items:
        name = ns["metadata"]["name"]
        _strip_orphaned_finalizers(kubeconfig, "namespace", name, name)
        for kind in ("hostedcluster", "nodepool"):
            listed = _kubectl(kubeconfig, "get", kind, "-n", name,
                              "-o", "name", "--ignore-not-found")
            for line in listed.stdout.splitlines():
                if line.strip():
                    _strip_orphaned_finalizers(kubeconfig, kind, name,
                                               line.strip().split("/")[-1])
    return len(items)


def sweep_acm_imports(kubeconfig: str, run_id: str) -> None:
    """Cluster-scoped ACM objects named after the run's cluster orders."""
    ns_out = _kubectl(kubeconfig, "get", "namespaces", "-l",
                      f"{OUTER_INSTANCE_LABEL}={run_id}", "-o", "json")
    try:
        orders = [ns["metadata"]["name"].removeprefix("osac-order-")
                  for ns in json.loads(ns_out.stdout).get("items", [])]
    except json.JSONDecodeError:
        return
    if not orders:
        return
    for kind in ("managedclusters.cluster.open-cluster-management.io",
                 "klusterletaddonconfigs.agent.open-cluster-management.io"):
        for order in orders:
            _kubectl(kubeconfig, "delete", kind, order,
                     "--ignore-not-found", "--wait=false")


def sweep_outer_cluster(kubeconfig: str, run_id: str) -> dict[str, int]:
    """The one entry point: clean everything this run left on the outer cluster."""
    _log(f"sweeping outer cluster for run {run_id}")
    labelled = sweep_labelled(kubeconfig, run_id)
    namespaces = sweep_order_namespaces(kubeconfig, run_id)
    sweep_acm_imports(kubeconfig, run_id)
    _log(f"done: {labelled} labelled object(s), {namespaces} order namespace(s)")
    return {"labelled_objects": labelled, "order_namespaces": namespaces}
