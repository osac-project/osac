"""Verify worker-network only mutates the controller-owned InfraEnv."""

from pathlib import Path

import yaml


ROLE_TASKS = (
    Path(__file__).resolve().parents[2]
    / "collections/ansible_collections/osac/service/roles/worker_network/tasks/main.yml"
)


def test_infraenv_waits_for_clusterorder_owner_and_uses_update_patch() -> None:
    tasks = yaml.safe_load(ROLE_TASKS.read_text())
    wait = next(task for task in tasks if "controller-owned InfraEnv" in task["name"])
    assert "kubernetes.core.k8s_info" in wait
    assert "until" in wait
    until = " ".join(str(condition) for condition in wait["until"])
    assert "ownerReferences" in until
    assert "ClusterOrder" in until
    assert "worker_network_cluster_order.metadata.uid" in until

    normalize = next(task for task in tasks if "Normalize worker NMStateConfig selector" in task["name"])
    assert "kubernetes.core.k8s_json_patch" in normalize
    patch = normalize["kubernetes.core.k8s_json_patch"]["patch"]
    assert patch == [
        {
            "op": "add",
            "path": "/spec/nmStateConfigLabelSelector",
            "value": {"matchLabels": {"osac.openshift.io/clusterorder": "{{ worker_network_cluster_order.metadata.name }}"}},
        }
    ]

    assert not any("InfraEnv" in task.get("name", "") and "kubernetes.core.k8s" in task for task in tasks)

    nodepool = next(task for task in tasks if "Add worker network MachineConfig bundle" in task["name"])
    patch = nodepool["kubernetes.core.k8s_json_patch"]["patch"]
    assert patch[0] == {
        "op": "test",
        "path": "/metadata/resourceVersion",
        "value": "{{ item.metadata.resourceVersion }}",
    }
