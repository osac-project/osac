"""Unit tests for pared-down CLaaS StorageClasses in osac_csi_storage."""

import json

from .storage_runner import run_tasks

DRIVER_NAME = "csi.osac.openshift.io"


def _csi_driver_fixture():
    return {
        "apiVersion": "storage.k8s.io/v1",
        "kind": "CSIDriver",
        "metadata": {"name": DRIVER_NAME},
    }


def _include_role(tasks_from):
    return [{
        "name": f"Run osac_csi_storage {tasks_from}",
        "ansible.builtin.include_role": {
            "name": "osac.templates.osac_csi_storage",
            "tasks_from": tasks_from,
        },
    }]


def _role_vars():
    return {
        "tenant_name": "tenant-a",
        "_remote_kubeconfig": "fixture.kubeconfig",
        "_provider_tiers": [
            {"name": "gold", "protocol": "nfs", "provider": "osac-csi"},
            {"name": "silver", "protocol": "block", "provider": "osac-csi"},
        ],
    }


def test_ensure_storage_class_sets_only_osac_tier_and_managed_by(tmp_path):
    result, calls = run_tasks(
        tmp_path,
        _include_role("ensure_storage_class"),
        variables=_role_vars(),
        existing=[_csi_driver_fixture()],
    )
    assert result.returncode == 0, result.stdout + result.stderr
    created = [
        call["definition"]
        for call in calls
        if call["module"] == "k8s"
        and call.get("state") == "present"
        and (call.get("definition") or {}).get("kind") == "StorageClass"
    ]
    assert len(created) == 2
    for sc, tier in zip(created, ("gold", "silver")):
        assert sc["metadata"]["name"] == f"osac-tenant-a-{tier}"
        assert sc["metadata"]["labels"] == {"osac.openshift.io/managed-by": "osac-csi-driver"}
        assert sc["parameters"] == {"osac.tier": tier}
        assert sc["provisioner"] == DRIVER_NAME


def test_teardown_deletes_managed_classes_without_tenant_label_and_keeps_unmanaged(tmp_path):
    existing = [
        {
            "apiVersion": "storage.k8s.io/v1",
            "kind": "StorageClass",
            "metadata": {
                "name": "osac-tenant-a-gold",
                "labels": {"osac.openshift.io/managed-by": "osac-csi-driver"},
            },
            "provisioner": DRIVER_NAME,
            "parameters": {"osac.tier": "gold"},
        },
        {
            "apiVersion": "storage.k8s.io/v1",
            "kind": "StorageClass",
            "metadata": {
                "name": "osac-tenant-a-silver",
                "labels": {
                    "app.kubernetes.io/managed-by": "osac-aap",
                    "osac.openshift.io/managed-by": "osac-csi-driver",
                    "osac.openshift.io/tenant": "tenant-a",
                    "osac.openshift.io/storage-tier": "silver",
                    "osac.openshift.io/storage-protocol": "block",
                },
            },
            "provisioner": DRIVER_NAME,
            "parameters": {"tier": "silver", "tenant": "tenant-a"},
        },
        {
            "apiVersion": "storage.k8s.io/v1",
            "kind": "StorageClass",
            "metadata": {
                "name": "user-custom-sc",
                "labels": {"example.com/owner": "user"},
            },
            "provisioner": "kubernetes.io/no-provisioner",
        },
    ]
    result, _ = run_tasks(
        tmp_path,
        _include_role("teardown_cluster_storage"),
        variables=_role_vars(),
        existing=existing,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    remaining = json.loads((tmp_path / "objects.json").read_text())
    remaining_names = [obj["metadata"]["name"] for obj in remaining if obj.get("kind") == "StorageClass"]
    assert remaining_names == ["user-custom-sc"]


def test_ensure_storage_class_skips_existing_legacy_class_and_creates_missing(tmp_path):
    legacy_gold = {
        "apiVersion": "storage.k8s.io/v1",
        "kind": "StorageClass",
        "metadata": {
            "name": "osac-tenant-a-gold",
            "labels": {
                "app.kubernetes.io/managed-by": "osac-aap",
                "osac.openshift.io/managed-by": "osac-csi-driver",
                "osac.openshift.io/tenant": "tenant-a",
                "osac.openshift.io/storage-tier": "gold",
                "osac.openshift.io/storage-protocol": "nfs",
            },
        },
        "provisioner": DRIVER_NAME,
        "parameters": {
            "tier": "gold",
            "tenant": "tenant-a",
            "osac.openshift.io/tenant": "tenant-a",
            "osac.openshift.io/storage-tier": "gold",
        },
    }
    result, calls = run_tasks(
        tmp_path,
        _include_role("ensure_storage_class"),
        variables=_role_vars(),
        existing=[_csi_driver_fixture(), legacy_gold],
    )
    assert result.returncode == 0, result.stdout + result.stderr
    created = [
        call["definition"]
        for call in calls
        if call["module"] == "k8s"
        and call.get("state") == "present"
        and (call.get("definition") or {}).get("kind") == "StorageClass"
    ]
    assert [sc["metadata"]["name"] for sc in created] == ["osac-tenant-a-silver"]
    assert created[0]["parameters"] == {"osac.tier": "silver"}
    assert created[0]["metadata"]["labels"] == {"osac.openshift.io/managed-by": "osac-csi-driver"}
    assert "osac-tenant-a-gold" in result.stdout
