from __future__ import annotations

import json

import pytest

from tests.e2e.core import k8s_client
from tests.e2e.core.k8s_client import K8sClient


@pytest.fixture(autouse=True)
def _default_to_non_conformance(monkeypatch: pytest.MonkeyPatch) -> None:
    """Keep these tests independent of OSAC_CONFORMANCE_TARGET in the ambient environment."""
    monkeypatch.delenv("OSAC_CONFORMANCE_TARGET", raising=False)


def test_get_json_supports_an_explicit_namespace(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"metadata": {"name": "order"}})

    monkeypatch.setattr(k8s_client, "run", fake_run)

    result = K8sClient(namespace="osac", kubeconfig="/tmp/hub-kubeconfig").get_json(
        resource="hostedcluster", name="order", namespace="osac-order"
    )

    assert result["metadata"]["name"] == "order"
    assert calls == [
        (
            "kubectl",
            "--kubeconfig",
            "/tmp/hub-kubeconfig",
            "--as",
            "system:admin",
            "get",
            "hostedcluster",
            "order",
            "-n",
            "osac-order",
            "-o",
            "json",
        )
    ]


def test_list_json_omits_namespace_for_cluster_scoped_resources(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"items": []})

    monkeypatch.setattr(k8s_client, "run", fake_run)

    result = K8sClient(namespace="osac").list_json(resource="nodes")

    assert result == {"items": []}
    assert calls == [("kubectl", "--as", "system:admin", "get", "nodes", "-o", "json")]


def test_conformance_target_does_not_impersonate(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"items": []})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.setenv("OSAC_CONFORMANCE_TARGET", "1")

    K8sClient(namespace="osac").list_json(resource="pods")

    assert calls == [("kubectl", "get", "pods", "-o", "json")]


def test_non_conformance_defaults_to_impersonating_system_admin(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"items": []})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.delenv("OSAC_CONFORMANCE_TARGET", raising=False)

    K8sClient(namespace="osac").list_json(resource="pods")

    assert calls == [("kubectl", "--as", "system:admin", "get", "pods", "-o", "json")]


def test_list_json_can_use_the_credentials_from_the_kubeconfig(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"items": []})

    monkeypatch.setattr(k8s_client, "run", fake_run)

    K8sClient(namespace="osac", kubeconfig="/tmp/workload-kubeconfig", as_system_admin=False).list_json(
        resource="nodes"
    )

    assert calls == [("kubectl", "--kubeconfig", "/tmp/workload-kubeconfig", "get", "nodes", "-o", "json")]


def test_infra_env_of_a_cluster_order_is_found_by_label_on_the_target_cluster(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        infra_env = {"metadata": {"name": "order-infraenv", "labels": {"osac.openshift.io/cluster-order": "order"}}}
        return json.dumps({"items": [infra_env]})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.setenv("OSAC_VM_KUBECONFIG", "/tmp/outer-kubeconfig")

    assert K8sClient(namespace="osac").get_cluster_order_infra_env_name(name="order") == "order-infraenv"
    assert calls[0][:3] == ("kubectl", "--kubeconfig", "/tmp/outer-kubeconfig")


def test_get_storage_class_for_tier_and_datavolume_support_tenant_and_vm_namespace(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        if "tenant" in args:
            return json.dumps({"status": {"storageClasses": [{"name": "netapp-gold-sc", "tier": "gold"}]}})
        return json.dumps({"spec": {"pvc": {"storageClassName": "netapp-gold-sc"}}})

    monkeypatch.setattr(k8s_client, "run", fake_run)

    client = K8sClient(namespace="osac-devel")
    assert client.get_storage_class_for_tier(tier_name=" GOLD ", tenant_name=" tenant1 ") == "netapp-gold-sc"
    assert client.get_datavolume_storage_class(name="vm-1-root-disk", namespace="subnet-ns") == "netapp-gold-sc"
    assert ("kubectl", "--as", "system:admin", "get", "tenant", "tenant1", "-n", "osac-devel", "-o", "json") in calls
    assert (
        "kubectl",
        "--as",
        "system:admin",
        "get",
        "datavolume",
        "vm-1-root-disk",
        "-n",
        "subnet-ns",
        "-o",
        "json",
    ) in calls


def test_get_storage_class_for_tier_fallback_uses_target_tenant(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        if "tenant" in args:
            return json.dumps({"status": {"storageClasses": []}})
        return json.dumps(
            {
                "items": [
                    {
                        "metadata": {
                            "name": "shared-gold-sc",
                            "labels": {"osac.openshift.io/storage-tier": "gold", "osac.openshift.io/tenant": "shared"},
                        }
                    },
                    {
                        "metadata": {
                            "name": "csp-gold-sc",
                            "labels": {
                                "osac.openshift.io/storage-tier": " GOLD ",
                                "osac.openshift.io/tenant": "csp-managed",
                            },
                        }
                    },
                    {
                        "metadata": {
                            "name": "tenant-gold-sc",
                            "labels": {
                                "osac.openshift.io/storage-tier": " GOLD ",
                                "osac.openshift.io/tenant": "tenant1",
                            },
                        }
                    },
                ]
            }
        )

    monkeypatch.setattr(k8s_client, "run", fake_run)

    hub_client = K8sClient(namespace="osac-devel", kubeconfig="/tmp/hub-kubeconfig")
    virt_client = K8sClient(namespace="osac-devel", kubeconfig="/tmp/virt-kubeconfig")
    assert (
        hub_client.get_storage_class_for_tier(tier_name="gold", tenant_name="tenant1", storage_class_client=virt_client)
        == "tenant-gold-sc"
    )
    assert (
        "kubectl",
        "--kubeconfig",
        "/tmp/hub-kubeconfig",
        "--as",
        "system:admin",
        "get",
        "tenant",
        "tenant1",
        "-n",
        "osac-devel",
        "-o",
        "json",
    ) in calls
    assert (
        "kubectl",
        "--kubeconfig",
        "/tmp/virt-kubeconfig",
        "--as",
        "system:admin",
        "get",
        "storageclass",
        "-o",
        "json",
    ) in calls


def test_target_resources_route_to_the_vm_kubeconfig(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"metadata": {"name": "order"}})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.setenv("OSAC_VM_KUBECONFIG", "/tmp/vm-kubeconfig")

    client = K8sClient(namespace="osac", kubeconfig="/tmp/hub-kubeconfig")

    # Fully qualified, bare plural and short alias spellings all route.
    for resource in (
        "hostedclusters.hypershift.openshift.io",
        "hostedcluster",
        "infraenvs.agent-install.openshift.io",
        "agents",
        "managedclusters.cluster.open-cluster-management.io",
    ):
        client.get_json(resource=resource, name="order", namespace="osac-order")

    assert calls, "expected routed reads"
    for call in calls:
        assert call[:3] == ("kubectl", "--kubeconfig", "/tmp/vm-kubeconfig")


def test_local_resources_stay_on_the_client_cluster(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"metadata": {"name": "order"}})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.setenv("OSAC_VM_KUBECONFIG", "/tmp/vm-kubeconfig")

    client = K8sClient(namespace="osac", kubeconfig="/tmp/hub-kubeconfig")

    for resource in ("clusterorders.osac.openshift.io", "secret", "namespace", "pods"):
        client.get_json(resource=resource, name="order", namespace="osac")

    assert calls, "expected local reads"
    for call in calls:
        assert call[:3] == ("kubectl", "--kubeconfig", "/tmp/hub-kubeconfig")


def test_routing_is_inert_without_the_vm_kubeconfig(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return json.dumps({"metadata": {"name": "order"}})

    monkeypatch.setattr(k8s_client, "run", fake_run)
    monkeypatch.delenv("OSAC_VM_KUBECONFIG", raising=False)

    client = K8sClient(namespace="osac")
    client.get_json(resource="hostedclusters.hypershift.openshift.io", name="order", namespace="osac-order")

    assert calls == [
        (
            "kubectl",
            "--as",
            "system:admin",
            "get",
            "hostedclusters.hypershift.openshift.io",
            "order",
            "-n",
            "osac-order",
            "-o",
            "json",
        )
    ]
