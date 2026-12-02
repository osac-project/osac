from __future__ import annotations

import json
import os
import subprocess
import tempfile
from collections.abc import Callable
from pathlib import Path
from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until, run, run_unchecked
from tests.e2e.core.wait_kinds import WaitResourceKind

_MANAGED_CLUSTER_API = "cluster.open-cluster-management.io/v1"


def _workloadclusters(client: GRPCClient) -> list[dict[str, Any]]:
    response = client.call(service=f"{PRIVATE_API}.WorkloadClusters/List")
    return response.get("items", [])


def _find_registration(client: GRPCClient, name: str) -> dict[str, Any] | None:
    return next((item for item in _workloadclusters(client) if item.get("metadata", {}).get("name") == name), None)


def _condition(registration: dict[str, Any], condition_type: str) -> dict[str, Any] | None:
    return next(
        (
            condition
            for condition in registration.get("status", {}).get("conditions", [])
            if condition["type"] == condition_type
        ),
        None,
    )


def _wait_for_registration(
    client: GRPCClient, name: str, predicate: Callable[[dict[str, Any]], bool], description: str
) -> dict[str, Any]:
    return poll_until(
        fn=lambda: _find_registration(client, name),
        until=lambda registration: registration is not None and predicate(registration),
        retries=60,
        delay=3,
        description=description,
        retry_on_error=True,
        resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
        resource_id=name,
    )


def _apply_managedcluster(
    kubeconfig: str, name: str, labels: dict[str, str], available: bool, reason: str
) -> dict[str, Any]:
    manifest: dict[str, Any] = {
        "apiVersion": _MANAGED_CLUSTER_API,
        "kind": "ManagedCluster",
        "metadata": {"name": name, "labels": labels},
        "spec": {"hubAcceptsClient": True},
    }
    with tempfile.NamedTemporaryFile(mode="w", suffix=".json", encoding="utf-8") as file:
        json.dump(manifest, file)
        file.flush()
        run("kubectl", "--kubeconfig", kubeconfig, "apply", "-f", file.name)

    status = {
        "conditions": [
            {
                "type": "ManagedClusterConditionAvailable",
                "status": "True" if available else "False",
                "reason": reason,
                "message": "ManagedCluster is available." if available else "ManagedCluster is unavailable.",
            }
        ]
    }
    run(
        "kubectl",
        "--kubeconfig",
        kubeconfig,
        "patch",
        "managedcluster",
        name,
        "--subresource=status",
        "--type=merge",
        "--patch",
        json.dumps({"status": status}),
    )
    return manifest


def _get_managedcluster(kubeconfig: str, name: str) -> dict[str, Any]:
    return json.loads(run("kubectl", "--kubeconfig", kubeconfig, "get", "managedcluster", name, "-o", "json"))


def _assert_crd_rejects_dual_maas_role(kubeconfig: str, namespace: str) -> None:
    manifest = {
        "apiVersion": "osac.openshift.io/v1alpha1",
        "kind": "WorkloadCluster",
        "metadata": {"name": unique_name("invalid-maas-role"), "namespace": namespace},
        "spec": {
            "sourceHub": "source-hub-id",
            "secret": "credential-secret-id",
            "clusterTypes": ["MAAS_HUB", "MAAS_SPOKE"],
            "maasHubConfig": {"namespace": "ai-grid"},
            "maasSpokeConfig": {"maasHub": "hub-id", "role": "INFERENCE"},
        },
    }
    with tempfile.NamedTemporaryFile(mode="w", suffix=".json", encoding="utf-8") as file:
        json.dump(manifest, file)
        file.flush()
        output, return_code = run_unchecked(
            "kubectl", "--kubeconfig", kubeconfig, "apply", "-f", file.name, include_stderr=True
        )
    assert return_code != 0, "Kubernetes accepted a WorkloadCluster with both MaaS roles"
    assert "cannot be both a MaaS Hub and a MaaS spoke" in output


def _delete_by_id(client: GRPCClient, service: str, resource_id: str) -> None:
    client.call(service=f"{PRIVATE_API}.{service}/Delete", data={"id": resource_id})


def test_register_maas_hub_and_reconcile_manual_and_discovered_spokes(
    private_cli: OsacCLI, private_grpc: GRPCClient, k8s_hub_client: K8sClient, namespace: str
) -> None:
    """Exercise Fulfillment registration, Hub projection and ACM observation end to end."""
    osac_host_kubeconfig = os.environ["KUBECONFIG"]
    maas_kubeconfig = os.environ["MAAS_OPERATOR_KUBECONFIG"]
    maas_host_kubeconfig = os.environ["MAAS_HOST_KUBECONFIG"]

    secret_name = unique_name("maas-e2e-kubeconfig")
    hub_name = unique_name("maas-e2e-hub")
    manual_spoke_name = unique_name("maas-e2e-manual-spoke")
    manual_managedcluster_name = unique_name("maas-e2e-manual-mc")
    discovered_managedcluster_name = unique_name("maas-e2e-discovered-mc")
    discovered_spoke_name = ""
    created_ids: dict[str, str] = {}

    try:
        _assert_crd_rejects_dual_maas_role(osac_host_kubeconfig, namespace)
        run(
            "kubectl",
            "--kubeconfig",
            maas_host_kubeconfig,
            "apply",
            "-f",
            str(Path(__file__).with_name("managedcluster-crd.yaml")),
        )
        _apply_managedcluster(maas_host_kubeconfig, manual_managedcluster_name, {}, True, "ManualImport")
        manual_source_before = _get_managedcluster(maas_host_kubeconfig, manual_managedcluster_name)
        hubs = private_grpc.call(service=f"{PRIVATE_API}.Hubs/List").get("items", [])
        source_hub = next(item for item in hubs if item.get("metadata", {}).get("name") == "hub")
        source_hub_name = source_hub["metadata"]["name"]

        private_cli._run(
            "create",
            "secret",
            "--name",
            secret_name,
            "--type",
            "kubeconfig",
            "--from-file",
            f"kubeconfig={maas_kubeconfig}",
        )
        secrets = private_grpc.call(service=f"{PRIVATE_API}.Secrets/List").get("items", [])
        secret = next(item for item in secrets if item.get("metadata", {}).get("name") == secret_name)
        created_ids["secret"] = secret["id"]

        private_cli._run(
            "create",
            "workloadcluster",
            "--name",
            hub_name,
            "--source-hub",
            source_hub_name,
            "--types",
            "maas-hub",
            "--secret",
            secret_name,
            "--namespace",
            "ai-grid",
        )
        hub = _wait_for_registration(
            private_grpc,
            hub_name,
            lambda item: _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "True",
            "MaaS Hub WorkloadCluster",
        )
        created_ids["workloadcluster_hub"] = hub["id"]

        projected_hub = poll_until(
            fn=lambda: _get_projected_workloadcluster(k8s_hub_client, hub["id"], namespace),
            until=lambda item: item is not None
            and _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "True",
            retries=60,
            delay=3,
            description="projected MaaS Hub WorkloadCluster status",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=hub_name,
        )
        assert projected_hub["spec"]["sourceHub"] == source_hub["id"]

        private_cli._run(
            "create",
            "workloadcluster",
            "--name",
            manual_spoke_name,
            "--source-hub",
            source_hub_name,
            "--types",
            "maas-spoke",
            "--maas-hub",
            hub_name,
            "--role",
            "inference",
            "--managed-cluster-name",
            manual_managedcluster_name,
        )
        manual_spoke = _wait_for_registration(
            private_grpc,
            manual_spoke_name,
            lambda item: _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "True",
            "manually registered MaaS spoke",
        )
        created_ids["manual_spoke"] = manual_spoke["id"]
        assert manual_spoke["spec"]["maasSpokeConfig"]["maasHub"]["id"] == hub["id"]
        assert not manual_spoke["spec"]["maasSpokeConfig"].get("autoDiscovered", False)
        assert "secret" not in manual_spoke["spec"]
        assert _get_managedcluster(maas_host_kubeconfig, manual_managedcluster_name) == manual_source_before

        initial_labels = {"ai-grid/enabled": "true", "ai-grid/role": "inference"}
        _apply_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name, initial_labels, True, "Joined")
        discovered = poll_until(
            fn=lambda: _find_discovered_spoke(private_grpc, hub["id"], discovered_managedcluster_name),
            until=lambda item: item is not None
            and _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "True",
            retries=60,
            delay=3,
            description="label-discovered MaaS spoke",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        discovered_spoke_name = discovered["metadata"]["name"]
        created_ids["discovered_spoke"] = discovered["id"]
        assert discovered["spec"]["maasSpokeConfig"]["autoDiscovered"] is True
        assert discovered["spec"]["maasSpokeConfig"]["role"] == "AI_GRID_ROLE_INFERENCE"
        assert discovered["metadata"]["labels"]["ai-grid/role"] == "inference"

        _apply_managedcluster(
            maas_host_kubeconfig,
            discovered_managedcluster_name,
            {**initial_labels, "ai-grid/role": "ingress", "ai-grid/region": "demo"},
            False,
            "KubeAPINotReachable",
        )
        discovered_source_after_update = _get_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name)
        updated = _wait_for_registration(
            private_grpc,
            discovered_spoke_name,
            lambda item: _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "False"
            and _condition(item, "Available")["reason"] == "KubeAPINotReachable"
            and item.get("spec", {}).get("maasSpokeConfig", {}).get("role") == "AI_GRID_ROLE_INGRESS"
            and item.get("metadata", {}).get("labels", {}).get("ai-grid/region") == "demo",
            "spoke label and availability update",
        )
        assert _condition(updated, "Unreachable")["status"] == "False"

        poll_until(
            fn=lambda: _get_projected_workloadcluster(k8s_hub_client, updated["id"], namespace),
            until=lambda item: item is not None
            and item.get("spec", {}).get("maasSpokeConfig", {}).get("role") == "INGRESS"
            and item.get("metadata", {}).get("labels", {}).get("ai-grid/region") == "demo"
            and _condition(item, "Available") is not None
            and _condition(item, "Available")["status"] == "False",
            retries=60,
            delay=3,
            description="projected MaaS spoke status, role, and labels",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_spoke_name,
        )

        assert (
            _get_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name) == discovered_source_after_update
        )

        run(
            "kubectl",
            "--kubeconfig",
            maas_host_kubeconfig,
            "label",
            "managedcluster",
            discovered_managedcluster_name,
            "ai-grid/enabled-",
            "ai-grid/role-",
        )
        poll_until(
            fn=lambda: _find_discovered_spoke(private_grpc, hub["id"], discovered_managedcluster_name),
            until=lambda item: item is None,
            retries=60,
            delay=3,
            description="removal of label-discovered MaaS spoke",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        poll_until(
            fn=lambda: _get_projected_workloadcluster(k8s_hub_client, updated["id"], namespace),
            until=lambda item: item is None,
            retries=60,
            delay=3,
            description="removal of projected MaaS spoke",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_spoke_name,
        )
        created_ids.pop("discovered_spoke", None)
        assert _find_registration(private_grpc, manual_spoke_name) is not None
    finally:
        for key in ("discovered_spoke", "manual_spoke", "workloadcluster_hub"):
            if created_ids.get(key):
                _delete_by_id(private_grpc, "WorkloadClusters", created_ids[key])
        if created_ids.get("secret"):
            _delete_by_id(private_grpc, "Secrets", created_ids["secret"])
        for managed_cluster_name in (manual_managedcluster_name, discovered_managedcluster_name):
            run_unchecked(
                "kubectl",
                "--kubeconfig",
                maas_host_kubeconfig,
                "delete",
                "managedcluster",
                managed_cluster_name,
                "--ignore-not-found=true",
            )


def _find_discovered_spoke(client: GRPCClient, hub_id: str, managed_cluster_name: str) -> dict[str, Any] | None:
    return next(
        (
            item
            for item in _workloadclusters(client)
            if item.get("spec", {}).get("maasSpokeConfig", {}).get("maasHub", {}).get("id") == hub_id
            and item.get("spec", {}).get("maasSpokeConfig", {}).get("managedClusterName") == managed_cluster_name
        ),
        None,
    )


def _get_projected_workloadcluster(client: K8sClient, registration_id: str, namespace: str) -> dict[str, Any] | None:
    try:
        return client.get_json(resource="workloadclusters", name=registration_id, namespace=namespace)
    except subprocess.CalledProcessError as error:
        if "not found" in (error.stderr or "").lower():
            return None
        raise
