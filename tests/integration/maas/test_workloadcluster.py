from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
from collections.abc import Callable
from typing import Any

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, poll_until, run, run_unchecked
from tests.e2e.core.wait_kinds import WaitResourceKind

_MANAGED_CLUSTER_API = "cluster.open-cluster-management.io/v1"


def _find_registration(client: GRPCClient, name: str) -> dict[str, Any] | None:
    return client.find_workloadcluster(filter_expr=f"this.metadata.name == {json.dumps(name)}")


def _condition(registration: dict[str, Any], condition_type: str) -> dict[str, Any] | None:
    return next(
        (
            condition
            for condition in registration.get("status", {}).get("conditions", [])
            if condition.get("type") == condition_type
        ),
        None,
    )


def _managed_cluster_status(registration: dict[str, Any]) -> dict[str, Any]:
    return registration.get("status", {}).get("maasSpokeStatus", {}).get("managedCluster", {})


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
    kubeconfig: str,
    name: str,
    labels: dict[str, str],
    available: bool,
    reason: str,
    identity: str | None = None,
    annotations: dict[str, str] | None = None,
) -> dict[str, Any]:
    manifest: dict[str, Any] = {
        "apiVersion": _MANAGED_CLUSTER_API,
        "kind": "ManagedCluster",
        "metadata": {"name": name, "labels": {**labels, "openshiftVersion": "4.17.3"}},
        "spec": {"hubAcceptsClient": True},
    }
    if annotations:
        manifest["metadata"]["annotations"] = annotations
    with tempfile.NamedTemporaryFile(mode="w", suffix=".json", encoding="utf-8") as file:
        json.dump(manifest, file)
        file.flush()
        run("kubectl", "--kubeconfig", kubeconfig, "apply", "-f", file.name)

    status = {
        "clusterClaims": [
            {"name": "id.k8s.io", "value": identity or f"test-{name}"},
            {"name": "platform.open-cluster-management.io", "value": "AWS"},
            {"name": "product.open-cluster-management.io", "value": "OpenShift"},
            {"name": "consoleurl.cluster.open-cluster-management.io", "value": "https://console.example.com"},
            {"name": "version.openshift.io", "value": "4.17"},
            {"name": "apiserverurl.openshift.io", "value": "https://api.example.com:6443"},
        ],
        "conditions": [
            {
                "type": "HubAcceptedManagedCluster",
                "status": "True",
                "reason": "HubClusterAdminAccepted",
                "message": "Accepted by hub cluster admin.",
            },
            {
                "type": "ManagedClusterJoined",
                "status": "True",
                "reason": "ManagedClusterJoined",
                "message": "Managed cluster joined.",
            },
            {
                "type": "ManagedClusterConditionAvailable",
                "status": "True" if available else "False",
                "reason": reason,
                "message": "ManagedCluster is available." if available else "ManagedCluster is unavailable.",
            },
        ],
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
            "maasSpokeConfig": {"maasHub": "hub-id", "managedCluster": {"labels": {"ai-grid/role": "inference"}}},
        },
    }
    with tempfile.NamedTemporaryFile(mode="w", suffix=".json", encoding="utf-8") as file:
        json.dump(manifest, file)
        file.flush()
        output, return_code = run_unchecked(
            "kubectl", "--kubeconfig", kubeconfig, "apply", "--dry-run=server", "-f", file.name, include_stderr=True
        )
    assert return_code != 0, "Kubernetes accepted a WorkloadCluster with both MaaS roles"
    assert "cannot be both a MaaS Hub and a MaaS spoke" in output


def _clean_fixtures(kubeconfig: str, kind: str, names: tuple[str, ...], *options: str) -> None:
    primary_error = sys.exc_info()[1]
    failures = []
    for name in names:
        try:
            run("kubectl", "--kubeconfig", kubeconfig, "delete", kind, name, *options, "--ignore-not-found=true")
        except (CommandFailed, CommandTimedOut) as exc:
            failures.append(str(exc))
    if failures:
        message = f"Failed to clean up {kind} fixtures: " + "; ".join(failures)
        if primary_error is None:
            raise RuntimeError(message)
        primary_error.add_note(message)


def _assert_manual_spoke_role_can_change_without_auto_discovered(kubeconfig: str, namespace: str) -> None:
    name = unique_name("manual-spoke-cel")
    manifest = {
        "apiVersion": "osac.openshift.io/v1alpha1",
        "kind": "WorkloadCluster",
        "metadata": {"name": name, "namespace": namespace},
        "spec": {
            "sourceHub": "source-hub-id",
            "clusterTypes": ["MAAS_SPOKE", "VMAAS"],
            "maasSpokeConfig": {"maasHub": "maas-hub-id", "managedCluster": {"labels": {"ai-grid/role": "inference"}}},
        },
    }
    try:
        with tempfile.NamedTemporaryFile(mode="w", suffix=".json", encoding="utf-8") as file:
            json.dump(manifest, file)
            file.flush()
            run("kubectl", "--kubeconfig", kubeconfig, "apply", "-f", file.name)
        run(
            "kubectl",
            "--kubeconfig",
            kubeconfig,
            "patch",
            "workloadcluster",
            name,
            "-n",
            namespace,
            "--type=merge",
            "--patch",
            json.dumps({"spec": {"maasSpokeConfig": {"managedCluster": {"labels": {"ai-grid/role": "ingress"}}}}}),
        )
    finally:
        _clean_fixtures(kubeconfig, "workloadcluster", (name,), "-n", namespace)


def test_register_maas_hub_and_reconcile_manual_and_discovered_spokes(
    private_cli: OsacCLI, private_grpc: GRPCClient, k8s_hub_client: K8sClient, namespace: str
) -> None:
    """Exercise Fulfillment registration, Hub projection and ACM observation end to end."""
    osac_host_kubeconfig = os.environ["KUBECONFIG"]
    maas_kubeconfig = os.environ["MAAS_OPERATOR_KUBECONFIG"]
    maas_host_kubeconfig = os.environ["MAAS_HOST_KUBECONFIG"]

    secret_name = unique_name("maas-e2e-kubeconfig")
    hub_name = unique_name("maas-e2e-hub")
    manual_managedcluster_name = unique_name("maas-e2e-manual-mc")
    manual_spoke_name = manual_managedcluster_name
    discovered_managedcluster_name = unique_name("maas-e2e-discovered-mc")
    discovered_spoke_name = ""
    try:
        _assert_crd_rejects_dual_maas_role(osac_host_kubeconfig, namespace)
        _assert_manual_spoke_role_can_change_without_auto_discovered(osac_host_kubeconfig, namespace)
        _apply_managedcluster(
            maas_host_kubeconfig,
            manual_managedcluster_name,
            {"acm.example.com/owner": "acm"},
            True,
            "ManualImport",
            annotations={"acm.example.com/owner": "acm"},
        )
        source_hub = private_grpc.find_hub_by_name(name="hub")
        assert source_hub is not None, "expected the installer's default OSAC Hub"
        source_hub_name = source_hub["metadata"]["name"]

        private_cli.create_secret(
            name=secret_name, secret_type="kubeconfig", from_files={"kubeconfig": maas_kubeconfig}
        )

        private_cli.create_workloadcluster(
            name=hub_name, source_hub=source_hub_name, types="maas-hub", secret=secret_name
        )
        hub = _wait_for_registration(
            private_grpc,
            hub_name,
            lambda item: (
                _condition(item, "Available") is not None and _condition(item, "Available")["status"] == "True"
            ),
            "MaaS Hub WorkloadCluster",
        )

        projected_hub = poll_until(
            fn=lambda: _get_projected_workloadcluster(k8s_hub_client, hub["id"], namespace),
            until=lambda item: (
                item is not None
                and _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "True"
            ),
            retries=60,
            delay=3,
            description="projected MaaS Hub WorkloadCluster status",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=hub_name,
        )
        assert projected_hub["spec"]["sourceHub"] == source_hub["id"]

        private_cli.create_workloadcluster(
            name=manual_spoke_name,
            source_hub=source_hub_name,
            types="maas-spoke",
            maas_hub=hub_name,
            managed_cluster_labels=["ai-grid/enabled=true", "ai-grid/role=inference", "location=west"],
            managed_cluster_annotations=[
                "ai-grid/site-name=West",
                "ai-grid/latitude=47.6",
                "ai-grid/longitude=-122.3",
            ],
            hub_accepts_client=True,
        )
        manual_spoke = _wait_for_registration(
            private_grpc,
            manual_spoke_name,
            lambda item: (
                _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "True"
                and _condition(item, "LabelsReconciled") is not None
                and _condition(item, "LabelsReconciled")["status"] == "True"
                and _condition(item, "ManagedClusterReconciled") is not None
                and _condition(item, "ManagedClusterReconciled")["status"] == "True"
                and _managed_cluster_status(item).get("identity") == f"test-{manual_managedcluster_name}"
                and _managed_cluster_status(item).get("aiGridMember") is True
                and _managed_cluster_status(item).get("role") == "inference"
                and _managed_cluster_status(item).get("locationLabel") == "west"
                and _managed_cluster_status(item).get("openshiftVersion") == "4.17.3"
                and _managed_cluster_status(item).get("openshiftVersionClaim") == "4.17"
                and _managed_cluster_status(item).get("monitoringApiServerUrl") == "https://api.example.com:6443"
                and _managed_cluster_status(item).get("state") == "MANAGED_CLUSTER_STATE_READY"
                and _managed_cluster_status(item).get("location", {}).get("siteName") == "West"
            ),
            "manually registered MaaS spoke",
        )
        assert manual_spoke["spec"]["maasSpokeConfig"]["maasHub"]["id"] == hub["id"]
        assert not manual_spoke["spec"]["maasSpokeConfig"].get("autoDiscovered", False)
        assert "secret" not in manual_spoke["spec"]
        assert manual_spoke["spec"]["maasSpokeConfig"]["managedCluster"]["labels"] == {
            "ai-grid/enabled": "true",
            "ai-grid/role": "inference",
            "location": "west",
        }
        assert manual_spoke["spec"]["maasSpokeConfig"]["managedCluster"]["annotations"] == {
            "ai-grid/site-name": "West",
            "ai-grid/latitude": "47.6",
            "ai-grid/longitude": "-122.3",
        }
        assert manual_spoke["spec"]["maasSpokeConfig"]["managedCluster"]["hubAcceptsClient"] is True
        header, *rows = private_cli.get("workloadclusters").splitlines()
        # Use the aligned header widths because Hub rows have an empty LABELS-RECONCILED cell.
        columns = {m.group(1): slice(*m.span()) for m in re.finditer(r"(\S+) *", header)}
        assert [
            row[columns["LABELS-RECONCILED"]].strip()
            for row in rows
            if row[columns["NAME"]].strip() == manual_spoke_name
        ] == ["True"]
        manual_observed = poll_until(
            fn=lambda: _get_managedcluster(maas_host_kubeconfig, manual_managedcluster_name),
            until=lambda item: (
                item.get("metadata", {}).get("labels", {}).get("ai-grid/role") == "inference"
                and item.get("metadata", {}).get("labels", {}).get("ai-grid/enabled") == "true"
                and item.get("metadata", {}).get("labels", {}).get("location") == "west"
                and item.get("metadata", {}).get("annotations", {}).get("ai-grid/site-name") == "West"
                and item.get("spec", {}).get("hubAcceptsClient") is True
            ),
            retries=60,
            delay=3,
            description="manual spoke desired labels on ACM ManagedCluster",
            retry_on_error=True,
            resource_kind=WaitResourceKind.MANAGED_CLUSTER,
            resource_id=manual_managedcluster_name,
        )
        assert manual_observed["metadata"]["labels"]["acm.example.com/owner"] == "acm"
        assert manual_observed["metadata"]["annotations"]["acm.example.com/owner"] == "acm"

        manual_status = _managed_cluster_status(manual_spoke)
        assert manual_status["aiGridMember"] is True
        assert manual_status["role"] == "inference"
        assert manual_status["locationLabel"] == "west"
        assert manual_status["state"] == "MANAGED_CLUSTER_STATE_READY"
        assert manual_status["location"]["source"] == "ANNOTATIONS"
        assert manual_status["location"]["latitude"] == 47.6
        assert manual_status["location"]["longitude"] == -122.3

        original_identity = f"test-{manual_managedcluster_name}"
        run("kubectl", "--kubeconfig", maas_host_kubeconfig, "delete", "managedcluster", manual_managedcluster_name)
        replacement_labels = {
            "ai-grid/enabled": "replacement",
            "ai-grid/role": "ingress",
            "location": "east",
            "acm.example.com/owner": "replacement",
        }
        _apply_managedcluster(
            maas_host_kubeconfig,
            manual_managedcluster_name,
            replacement_labels,
            True,
            "Joined",
            identity="replacement-identity",
        )
        replacement = _wait_for_registration(
            private_grpc,
            manual_spoke_name,
            lambda item: (
                _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "False"
                and _condition(item, "Available")["reason"] == "ManagedClusterIdentityMismatch"
            ),
            "replacement ManagedCluster identity mismatch feedback",
        )
        assert replacement["status"]["maasSpokeStatus"]["managedCluster"]["identity"] == original_identity
        assert _condition(replacement, "Unreachable")["status"] == "False"
        replacement_observed = _get_managedcluster(maas_host_kubeconfig, manual_managedcluster_name)
        assert replacement_observed["metadata"]["labels"] == {**replacement_labels, "openshiftVersion": "4.17.3"}

        initial_labels = {"ai-grid/enabled": "true", "ai-grid/role": "inference", "acm.example.com/owner": "acm"}
        _apply_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name, initial_labels, True, "Joined")
        discovered = poll_until(
            fn=lambda: _find_discovered_spoke(private_grpc, hub["id"], discovered_managedcluster_name),
            until=lambda item: (
                item is not None
                and _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "True"
                and _condition(item, "LabelsReconciled") is not None
                and _condition(item, "LabelsReconciled")["status"] == "True"
                and _condition(item, "ManagedClusterReconciled") is not None
                and _condition(item, "ManagedClusterReconciled")["status"] == "True"
            ),
            retries=60,
            delay=3,
            description="label-discovered MaaS spoke",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        discovered_spoke_name = discovered["metadata"]["name"]
        assert discovered["spec"]["maasSpokeConfig"]["autoDiscovered"] is True
        assert discovered["spec"]["maasSpokeConfig"]["managedCluster"]["labels"] == {
            "ai-grid/enabled": "true",
            "ai-grid/role": "inference",
        }

        _apply_managedcluster(
            maas_host_kubeconfig,
            discovered_managedcluster_name,
            {**initial_labels, "ai-grid/role": "ingress", "ai-grid/region": "demo"},
            False,
            "KubeAPINotReachable",
        )
        updated = _wait_for_registration(
            private_grpc,
            discovered_spoke_name,
            lambda item: (
                _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "False"
                and _condition(item, "Available")["reason"] == "KubeAPINotReachable"
                and item.get("spec", {}).get("maasSpokeConfig", {}).get("managedCluster", {}).get("labels")
                == {"ai-grid/enabled": "true", "ai-grid/role": "inference"}
            ),
            "spoke availability feedback while desired role and labels remain unchanged",
        )
        assert _condition(updated, "Unreachable")["status"] == "False"

        poll_until(
            fn=lambda: _get_projected_workloadcluster(k8s_hub_client, updated["id"], namespace),
            until=lambda item: (
                item is not None
                and item.get("spec", {}).get("maasSpokeConfig", {}).get("managedCluster", {}).get("labels")
                == {"ai-grid/enabled": "true", "ai-grid/role": "inference"}
                and _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "False"
            ),
            retries=60,
            delay=3,
            description="projected MaaS spoke status and desired labels",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_spoke_name,
        )

        poll_until(
            fn=lambda: _get_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name),
            until=lambda item: (
                item.get("metadata", {}).get("labels", {}).get("ai-grid/enabled") == "true"
                and item.get("metadata", {}).get("labels", {}).get("ai-grid/role") == "inference"
            ),
            retries=60,
            delay=3,
            description="remote ManagedCluster labels restored before feedback assertions",
            retry_on_error=True,
            resource_kind=WaitResourceKind.MANAGED_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        observed_after_change = _get_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name)
        assert observed_after_change["metadata"]["labels"]["ai-grid/role"] == "inference"
        assert observed_after_change["metadata"]["labels"]["ai-grid/enabled"] == "true"
        assert observed_after_change["metadata"]["labels"]["acm.example.com/owner"] == "acm"
        assert "ai-grid/region" not in observed_after_change["metadata"]["labels"]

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
            until=lambda item: item is not None,
            retries=60,
            delay=3,
            description="Fulfillment desired labels preserve auto-discovered registration",
            retry_on_error=True,
            resource_kind=WaitResourceKind.WORKLOAD_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        poll_until(
            fn=lambda: _get_managedcluster(maas_host_kubeconfig, discovered_managedcluster_name),
            until=lambda item: (
                item.get("metadata", {}).get("labels", {}).get("ai-grid/enabled") == "true"
                and item.get("metadata", {}).get("labels", {}).get("ai-grid/role") == "inference"
            ),
            retries=60,
            delay=3,
            description="reconcile externally removed desired labels",
            retry_on_error=True,
            resource_kind=WaitResourceKind.MANAGED_CLUSTER,
            resource_id=discovered_managedcluster_name,
        )
        run("kubectl", "--kubeconfig", maas_host_kubeconfig, "delete", "managedcluster", discovered_managedcluster_name)
        missing_spoke = _wait_for_registration(
            private_grpc,
            discovered_spoke_name,
            lambda item: (
                _condition(item, "Available") is not None
                and _condition(item, "Available")["status"] == "False"
                and _condition(item, "Available")["reason"] == "ManagedClusterNotFound"
            ),
            "retained auto-discovered spoke with missing ManagedCluster condition",
        )
        assert missing_spoke["id"] == discovered["id"]
        assert _condition(missing_spoke, "LabelsReconciled")["status"] == "False"
        assert _condition(missing_spoke, "Available")["reason"] == "ManagedClusterNotFound"
        assert _find_registration(private_grpc, manual_spoke_name) is not None
    finally:
        # WorkloadCluster disconnect is intentionally unimplemented. This test
        # runs in a disposable environment, which removes its registrations
        # and referenced Secret at environment teardown.
        _clean_fixtures(
            maas_host_kubeconfig, "managedcluster", (manual_managedcluster_name, discovered_managedcluster_name)
        )


def _find_discovered_spoke(client: GRPCClient, hub_id: str, managed_cluster_name: str) -> dict[str, Any] | None:
    return client.find_workloadcluster(
        filter_expr=(
            f"has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == {json.dumps(hub_id)}"
            f" && this.spec.maas_spoke_config.managed_cluster.name == {json.dumps(managed_cluster_name)}"
        )
    )


def _get_projected_workloadcluster(client: K8sClient, registration_id: str, namespace: str) -> dict[str, Any] | None:
    try:
        return client.get_json(resource="workloadclusters", name=registration_id, namespace=namespace)
    except subprocess.CalledProcessError as error:
        if "not found" in (error.stderr or "").lower():
            return None
        raise
