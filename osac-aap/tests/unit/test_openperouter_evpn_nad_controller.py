"""The NetworkAttachmentDefinition controller of the openperouter_evpn Kind target."""

from __future__ import annotations

import importlib.util
from pathlib import Path
from types import SimpleNamespace

import pytest
from kubernetes.client.exceptions import ApiException

SCRIPT = Path(__file__).resolve().parents[1] / "integration/targets/openperouter_evpn/files/nad_controller.py"
_spec = importlib.util.spec_from_file_location("nad_controller", SCRIPT)
nc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(nc)


class FakeCluster:
    """Namespaces with labels, networks, and NADs that conflict like an API server's."""

    def __init__(self, namespaces: dict, networks: list, nads: dict | None = None, served: bool = True) -> None:
        self.namespaces, self.networks, self.nads, self.served = namespaces, networks, nads or {}, served

    def list_namespace(self) -> SimpleNamespace:
        return SimpleNamespace(items=[
            SimpleNamespace(metadata=SimpleNamespace(name=n, labels=labels, deletion_timestamp=None))
            for n, labels in self.namespaces.items()])

    def list_cluster_custom_object(self, _group: str, _version: str, plural: str) -> dict:
        if not self.served:
            raise ApiException(status=404)
        if plural == "clusteruserdefinednetworks":
            return {"items": self.networks}
        return {"items": [{"metadata": {"namespace": ns, "name": name, "labels": labels}} for (ns, name), labels in self.nads.items()]}

    def create_namespaced_custom_object(self, _group, _version, namespace, _plural, body) -> None:
        key = (namespace, body["metadata"]["name"])
        if key in self.nads:
            raise ApiException(status=409)
        self.nads[key] = body["metadata"]["labels"]

    def delete_namespaced_custom_object(self, _group, _version, namespace, _plural, name) -> None:
        del self.nads[(namespace, name)]


def network(name: str, labels: dict | None) -> dict:
    return {"metadata": {"name": name}, "spec": {"namespaceSelector": {"matchLabels": labels} if labels else {}}}


def reconcile(cluster: FakeCluster) -> set:
    nc.reconcile(cluster, cluster)
    return set(cluster.nads)


def test_the_nad_follows_the_namespace_label() -> None:
    cluster = FakeCluster({"a": {"s": "true"}, "b": None}, [network("net", {"s": "true"})])
    assert reconcile(cluster) == {("a", "net")}
    assert reconcile(cluster) == {("a", "net")}
    cluster.namespaces["a"] = {}
    assert reconcile(cluster) == set()


def test_a_removed_network_removes_its_nad() -> None:
    cluster = FakeCluster({"a": {"s": "true"}}, [network("net", {"s": "true"})])
    reconcile(cluster)
    cluster.networks = []
    assert reconcile(cluster) == set()


def test_a_nad_of_someone_else_stays_and_does_not_stop_the_rest() -> None:
    cluster = FakeCluster(
        {"a": {"s": "true"}, "b": {}}, [network("net", {"s": "true"})],
        {("a", "net"): {}, ("b", "old"): {nc.LABEL: ""}, ("b", "foreign"): {}})
    assert reconcile(cluster) == {("a", "net"), ("b", "foreign")}


@pytest.mark.parametrize("cluster", [
    FakeCluster({"a": {}}, [network("net", None)]),
    FakeCluster({"a": {"s": "true"}}, [network("net", {"s": "true"})], served=False),
])
def test_no_selector_or_no_api_means_no_nad(cluster: FakeCluster) -> None:
    assert reconcile(cluster) == set()
