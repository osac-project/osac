"""Cluster-free coverage of CaaS upgrade resource selection."""

from unittest.mock import Mock

import pytest

from tests.e2e.caas.regression import cluster_upgrade
from tests.e2e.core import runner
from tests.e2e.core.k8s_client import K8sClient


def test_resolve_cluster_references_selects_owned_node_pools(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock(spec=K8sClient)
    namespace = "order-a-work"
    k8s.get_cluster_order_name.return_value = "order-a"
    k8s.get_cluster_order_hosted_cluster_name.return_value = "order-a-hosted"
    k8s.get_cluster_order_namespace.return_value = namespace
    # Use literal wire keys so a change to the selector cannot also change the fixture.
    k8s.list_json.return_value = {
        "items": [
            {
                "apiVersion": "hypershift.openshift.io/v1beta1",
                "kind": "NodePool",
                "metadata": {
                    "name": f"{order}-{node_set}",
                    "namespace": namespace,
                    "labels": {"osac.openshift.io/cluster-order": order, "osac.openshift.io/node-set": node_set},
                },
                "spec": {"clusterName": f"{order}-hosted", "replicas": replicas},
            }
            for order, node_set, replicas in (
                ("order-a", "compute", 2),
                ("order-b", "compute", 3),
                ("order-a", "gpu", 1),
            )
        ]
    }
    monkeypatch.setattr(
        cluster_upgrade, "poll_until", lambda *, retries, **kwargs: runner.poll_until(retries=1, **kwargs)
    )

    refs, node_counts = cluster_upgrade.resolve_cluster_references(
        k8s=k8s, uuid="cluster-a", expected_node_sets={"compute", "gpu"}
    )

    k8s.list_json.assert_called_once_with(resource="nodepools.hypershift.openshift.io", namespace=namespace)
    assert refs == cluster_upgrade.ClusterRefs(
        uuid="cluster-a",
        co_name="order-a",
        namespace=namespace,
        hosted_name="order-a-hosted",
        pool_names={"compute": "order-a-compute", "gpu": "order-a-gpu"},
    )
    assert node_counts == {"compute": 2, "gpu": 1}
