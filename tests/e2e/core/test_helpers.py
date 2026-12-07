from __future__ import annotations

import base64
import json
import logging
import subprocess
from collections.abc import Callable
from pathlib import Path
from unittest.mock import Mock, call

import pytest

from tests.e2e.core import helpers, runner
from tests.e2e.core import k8s_client as k8s_client_module
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas import networking_lifecycle_helpers
from tests.e2e.vmaas.regression.lifecycle import test_vm_lifecycle
from tests.e2e.vmaas.regression.ssh_key_registry import external_ssh
from tests.e2e.vmaas.regression.ssh_key_registry import helpers as ssh_key_helpers
from tests.e2e.vmaas.regression.ssh_key_registry import test_ssh_key_vm_lifecycle as ssh_key_lifecycle

_AGENT_PROVIDER_ID = "agent://osac-order-agent/6b0b0c1e-0000-4000-8000-000000000000"
# A credential an operator could echo back in the message of a failed condition.
# Built at runtime from non-secret fragments, so no recognizable bearer token is
# committed for scanners and reviewers to chase: it decodes to nothing, and
# sanitize_text still has a quoted credential to redact.
_FAKE_QUOTED_CREDENTIAL = "Bearer " + ".".join(["eyJ" + "a" * 20, "eyJ" + "b" * 20, "c" * 20])
_REDACTED_CREDENTIAL = "Bearer <redacted>"


def _node(*, name: str, provider_id: str = _AGENT_PROVIDER_ID) -> dict[str, object]:
    spec: dict[str, str] = {"providerID": provider_id} if provider_id else {}
    return {
        "metadata": {"name": name, "labels": {"node-role.kubernetes.io/worker": ""}},
        "spec": spec,
        "status": {"conditions": [{"type": "Ready", "status": "True"}]},
    }


def _hosted_cluster(
    *, succeeding: str = "True", available: str = "True", progressing: str = "False"
) -> dict[str, object]:
    # HyperShift does not copy ClusterVersionFailing onto the HostedCluster.
    return {
        "status": {
            "conditions": [
                {"type": "ClusterVersionSucceeding", "status": succeeding},
                {"type": "ClusterVersionAvailable", "status": available},
                {"type": "ClusterVersionProgressing", "status": progressing},
            ]
        }
    }


def _hosted_control_plane(*, failing: str = "False") -> dict[str, object]:
    return {"status": {"conditions": [{"type": "ClusterVersionFailing", "status": failing}]}}


def test_wait_for_grpc_removal_polls_the_exact_instance_until_not_found(monkeypatch: pytest.MonkeyPatch) -> None:
    grpc = Mock()
    grpc.get_compute_instance.side_effect = [
        {"object": {"id": "test-vm"}},
        runner.CommandFailed(69, ["grpcurl"], stderr="ERROR:\n  Code: NotFound"),
    ]
    monkeypatch.setattr(runner.time, "sleep", Mock())

    helpers.wait_for_grpc_removal(grpc=grpc, uuid="test-vm")

    assert grpc.get_compute_instance.call_args_list == [call(ci_id="test-vm"), call(ci_id="test-vm")]


def test_wait_for_grpc_removal_propagates_other_rpc_errors() -> None:
    grpc = Mock()
    error = runner.CommandFailed(
        71, ["grpcurl"], stderr="ERROR:\n  Code: PermissionDenied\n  Message:\n  Code: NotFound"
    )
    grpc.get_compute_instance.side_effect = error

    with pytest.raises(runner.CommandFailed) as exc_info:
        helpers.wait_for_grpc_removal(grpc=grpc, uuid="test-vm")

    assert exc_info.value is error
    grpc.get_compute_instance.assert_called_once_with(ci_id="test-vm")


def test_lifecycle_private_removal_polls_until_not_found(monkeypatch: pytest.MonkeyPatch) -> None:
    grpc = Mock()
    grpc.call.side_effect = [{"object": {"id": "test-image"}}, runner.CommandFailed(69, ["grpcurl"])]
    sleep = Mock()
    monkeypatch.setattr(runner.time, "sleep", sleep)

    test_vm_lifecycle._wait_private_removal(grpc, "DiskImages", "test-image", WaitResourceKind.DISK_IMAGE)

    assert grpc.call.call_args_list == [call(service="osac.private.v1.DiskImages/Get", data={"id": "test-image"})] * 2
    sleep.assert_called_once_with(5)


@pytest.mark.parametrize("returncode", [1, 71])
def test_lifecycle_private_removal_propagates_other_rpc_errors(
    monkeypatch: pytest.MonkeyPatch, returncode: int
) -> None:
    grpc = Mock()
    error = runner.CommandFailed(
        returncode, ["grpcurl"], stderr="ERROR:\n  Code: PermissionDenied\n  Message:\n  Code: NotFound"
    )
    grpc.call.side_effect = error
    sleep = Mock()
    monkeypatch.setattr(runner.time, "sleep", sleep)

    with pytest.raises(runner.CommandFailed) as exc_info:
        test_vm_lifecycle._wait_private_removal(grpc, "DiskImages", "test-image", WaitResourceKind.DISK_IMAGE)

    assert exc_info.value is error
    grpc.call.assert_called_once_with(service="osac.private.v1.DiskImages/Get", data={"id": "test-image"})
    sleep.assert_not_called()


@pytest.mark.parametrize(
    ("cleanup", "get_method", "id_keyword"),
    [
        (networking_lifecycle_helpers.delete_and_wait_for_virtual_network, "get_virtual_network", "vn_id"),
        (networking_lifecycle_helpers.delete_and_wait_for_subnet, "get_subnet", "subnet_id"),
        (networking_lifecycle_helpers.delete_and_wait_for_security_group, "get_security_group", "sg_id"),
    ],
)
@pytest.mark.parametrize("outcome", ["removed", "permission-denied", "unconfirmed-not-found", "timeout"])
def test_network_cleanup_waits_for_exact_id(
    monkeypatch: pytest.MonkeyPatch, cleanup: Callable[..., None], get_method: str, id_keyword: str, outcome: str
) -> None:
    grpc = Mock()
    resource_id = "test-network-resource"
    get = getattr(grpc, get_method)
    get.return_value = {"object": {"id": resource_id}}
    # A list page can omit the resource while its exact-ID Get still succeeds.
    grpc.list_virtual_network_ids.return_value = []
    grpc.list_subnet_ids.return_value = []
    grpc.list_security_group_ids.return_value = []
    sleep = Mock()
    monkeypatch.setattr(runner.time, "sleep", sleep)

    if outcome == "removed":
        get.side_effect = [get.return_value, runner.CommandFailed(69, ["grpcurl"], stderr="Code: NotFound")]
        cleanup(grpc, Mock(), resource_id, None)
        expected_calls = 2
    elif outcome == "timeout":
        with pytest.raises(runner.StuckState, match=resource_id):
            cleanup(grpc, Mock(), resource_id, None)
        expected_calls = 30
    else:
        error = runner.CommandFailed(
            71 if outcome == "permission-denied" else 1,
            ["grpcurl"],
            stderr="ERROR:\n  Code: PermissionDenied\n  Message:\n  Code: NotFound",
        )
        get.side_effect = error
        with pytest.raises(runner.CommandFailed) as exc_info:
            cleanup(grpc, Mock(), resource_id, None)
        assert exc_info.value is error
        expected_calls = 1

    assert get.call_args_list == [call(**{id_keyword: resource_id})] * expected_calls
    assert sleep.call_count == expected_calls - 1
    grpc.list_virtual_network_ids.assert_not_called()
    grpc.list_subnet_ids.assert_not_called()
    grpc.list_security_group_ids.assert_not_called()


@pytest.mark.parametrize("phase", ["attachment_delete", "attachment_get", "ip_delete", "ip_get"])
@pytest.mark.parametrize("returncode", [1, 69, 71])
def test_external_ssh_cleanup_requires_grpc_not_found_exit_code(
    monkeypatch: pytest.MonkeyPatch, phase: str, returncode: int
) -> None:
    grpc = Mock()
    private_grpc = Mock()
    k8s = Mock()
    private_grpc.call.return_value = {"object": {"metadata": {}, "status": {"hub": "test-hub"}}}
    private_grpc.list_external_ip_pool_ids.return_value = ["pool-id"]
    private_grpc.get_external_ip_pool.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_POOL_STATE_READY", "hub": "test-hub", "available": 1}}
    }
    grpc.get_external_ip.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_STATE_ALLOCATED", "address": "192.0.2.1"}}
    }
    grpc.get_external_ip_attachment.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_ATTACHMENT_STATE_READY"}}
    }
    error = runner.CommandFailed(returncode, ["grpcurl"], stderr="Code: NotFound" if returncode != 69 else "")
    gets = {"attachment_get": 0, "ip_get": 0}

    def call_rpc(*, service: str, data: dict[str, object]) -> dict[str, object]:
        if service.endswith("ExternalIPs/Create"):
            return {"object": {"id": "ip-id"}}
        if service.endswith("ExternalIPAttachments/Create"):
            return {"object": {"id": "attachment-id"}}
        if service.endswith("ExternalIPAttachments/Get"):
            assert data == {"id": "attachment-id"}
            gets["attachment_get"] += 1
            if gets["attachment_get"] == 1 and (phase != "attachment_get" or returncode == 69):
                return {"object": {"id": "attachment-id"}}
            raise error if phase == "attachment_get" else runner.CommandFailed(69, ["grpcurl"], stderr="Code: NotFound")
        if service.endswith("ExternalIPs/Get"):
            assert data == {"id": "ip-id"}
            gets["ip_get"] += 1
            if gets["ip_get"] == 1 and (phase != "ip_get" or returncode == 69):
                return {"object": {"id": "ip-id"}}
            raise error if phase == "ip_get" else runner.CommandFailed(69, ["grpcurl"], stderr="Code: NotFound")
        raise AssertionError(f"Unexpected RPC: {service}")

    grpc.call.side_effect = call_rpc
    if phase == "attachment_delete":
        grpc.delete_external_ip_attachment.side_effect = error
    if phase == "ip_delete":
        grpc.delete_external_ip.side_effect = error
    monkeypatch.setattr(external_ssh, "_verified_kubernetes_environment", Mock())
    monkeypatch.setattr(external_ssh, "_labeled_crs", Mock(return_value=[]))
    monkeypatch.setattr(runner.time, "sleep", Mock())

    def use_route() -> None:
        with external_ssh.external_ssh_ip(grpc, private_grpc, k8s, "vm-id") as address:
            assert address == "192.0.2.1"

    if returncode == 69 or (returncode == 1 and phase == "attachment_delete"):
        use_route()
        grpc.delete_external_ip.assert_called_once_with(external_ip_id="ip-id")
        assert external_ssh._labeled_crs.call_count == 2
        assert gets == {"attachment_get": 2, "ip_get": 2}
    else:
        with pytest.raises(external_ssh.RouteCleanupError, match="preserve the VM") as exc_info:
            use_route()
        assert exc_info.value.__cause__ is error
        if phase.startswith("attachment"):
            grpc.delete_external_ip.assert_not_called()
            external_ssh._labeled_crs.assert_not_called()
        else:
            assert external_ssh._labeled_crs.call_count == 1


@pytest.mark.parametrize(
    "server,insecure,allowed",
    [("http://cluster", False, False), ("https://cluster", True, False), ("https://cluster", False, True)],
)
def test_guest_tunnel_requires_verified_https(
    monkeypatch: pytest.MonkeyPatch, server: str, insecure: bool, allowed: bool
) -> None:
    config = {
        "current-context": "active",
        "contexts": [{"name": "active", "context": {"cluster": "test"}}],
        "clusters": [{"name": "test", "cluster": {"server": server, "insecure-skip-tls-verify": insecure}}],
    }
    monkeypatch.setattr(ssh_key_helpers.subprocess, "run", Mock(return_value=Mock(stdout=json.dumps(config))))
    client = Mock(kubeconfig="/test/kubeconfig")
    if allowed:
        assert ssh_key_helpers._verified_kubernetes_environment(client)["KUBECONFIG"] == "/test/kubeconfig"
    else:
        with pytest.raises(pytest.skip.Exception):
            ssh_key_helpers._verified_kubernetes_environment(client)


def test_external_service_skips_pools_not_available_for_automatic_assignment(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.base_args.return_value = ["kubectl"]
    k8s.list_json_all_namespaces.return_value = {"items": [{"spec": {"autoAssign": False}}]}
    monkeypatch.setattr(external_ssh, "_verified_kubernetes_environment", Mock())
    monkeypatch.setattr(external_ssh.subprocess, "run", Mock(return_value=Mock(stdout="ipaddresspools.metallb.io\n")))
    with pytest.raises(pytest.skip.Exception), external_ssh.external_ssh_service(k8s, {}):
        pytest.fail("a Service must not be created")


@pytest.mark.parametrize("committed", [False, True])
def test_external_ip_capacity_rejection_checks_ownership_before_retry(
    monkeypatch: pytest.MonkeyPatch, committed: bool
) -> None:
    grpc, private_grpc, k8s = Mock(), Mock(), Mock()
    private_grpc.call.return_value = {"object": {"metadata": {}, "status": {"hub": "test-hub"}}}
    private_grpc.list_external_ip_pool_ids.return_value = ["pool-a", "pool-b"]
    private_grpc.get_external_ip_pool.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_POOL_STATE_READY", "hub": "test-hub", "available": 1}}
    }
    grpc.get_external_ip.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_STATE_ALLOCATED", "address": "192.0.2.1"}}
    }
    grpc.get_external_ip_attachment.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_ATTACHMENT_STATE_READY"}}
    }
    error = runner.CommandFailed(
        73, ["grpcurl"], stderr="Code: FailedPrecondition\nMessage: pool has no available capacity"
    )
    created: list[str] = []
    metadata: dict[str, object] = {}

    def call_rpc(*, service: str, data: dict[str, object]) -> dict[str, object]:
        if service.endswith("ExternalIPs/Create"):
            obj = data["object"]
            metadata.update(obj["metadata"])
            pool = obj["spec"]["pool"]["id"]
            created.append(pool)
            if pool == "pool-a":
                raise error
            return {"object": {"id": "ip-id"}}
        if service.endswith("ExternalIPs/List"):
            return {"items": [{"id": "ip-id", "metadata": metadata}]} if committed else {"items": []}
        if service.endswith("ExternalIPAttachments/Create"):
            return {"object": {"id": "attachment-id"}}
        if service.endswith(("ExternalIPs/Get", "ExternalIPAttachments/Get")):
            raise runner.CommandFailed(69, ["grpcurl"])
        raise AssertionError(f"Unexpected RPC: {service}")

    grpc.call.side_effect = call_rpc
    monkeypatch.setattr(external_ssh, "_verified_kubernetes_environment", Mock())
    monkeypatch.setattr(external_ssh, "_labeled_crs", Mock(return_value=[]))
    if committed:
        with (
            pytest.raises(runner.CommandFailed) as exc_info,
            external_ssh.external_ssh_ip(grpc, private_grpc, k8s, "vm-id"),
        ):
            pytest.fail("must not use a partially created allocation")
        assert exc_info.value is error
        assert created == ["pool-a"]
    else:
        with external_ssh.external_ssh_ip(grpc, private_grpc, k8s, "vm-id") as address:
            assert address == "192.0.2.1"
        assert created == ["pool-a", "pool-b"]
    grpc.delete_external_ip.assert_called_once_with(external_ip_id="ip-id")


def test_external_attachment_precondition_rejection_cleans_owned_ip(monkeypatch: pytest.MonkeyPatch) -> None:
    grpc, private_grpc, k8s = Mock(), Mock(), Mock()
    private_grpc.call.return_value = {"object": {"metadata": {}, "status": {"hub": "test-hub"}}}
    private_grpc.list_external_ip_pool_ids.return_value = ["pool"]
    private_grpc.get_external_ip_pool.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_POOL_STATE_READY", "hub": "test-hub", "available": 1}}
    }
    grpc.get_external_ip.return_value = {
        "object": {"status": {"state": "EXTERNAL_IP_STATE_ALLOCATED", "address": "192.0.2.1"}}
    }
    error = runner.CommandFailed(73, ["grpcurl"], stderr="Code: FailedPrecondition\nMessage: target not ready")

    def call_rpc(*, service: str, data: dict[str, object]) -> dict[str, object]:
        if service.endswith("ExternalIPs/Create"):
            return {"object": {"id": "ip-id"}}
        if service.endswith("ExternalIPAttachments/Create"):
            raise error
        if service.endswith("ExternalIPs/Get"):
            raise runner.CommandFailed(69, ["grpcurl"])
        raise AssertionError(f"Unexpected RPC: {service}")

    grpc.call.side_effect = call_rpc
    monkeypatch.setattr(external_ssh, "_verified_kubernetes_environment", Mock())
    monkeypatch.setattr(external_ssh, "_labeled_crs", Mock(return_value=[]))
    with (
        pytest.raises(runner.CommandFailed) as exc_info,
        external_ssh.external_ssh_ip(grpc, private_grpc, k8s, "vm-id"),
    ):
        pytest.fail("a rejected attachment cannot yield an address")
    assert exc_info.value is error
    grpc.delete_external_ip.assert_called_once_with(external_ip_id="ip-id")


def test_aap_hygiene_scans_only_recorded_vm_jobs(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[str] = []
    statuses = iter(["running", "successful", "failed"])

    def request(*, controller_url: str, token: str, path: str) -> dict[str, object]:
        calls.append(path)
        if path in {"jobs/42/", "jobs/43/"}:
            return {"status": next(statuses)}
        if path in {"jobs/42/stdout/?format=json", "jobs/43/stdout/?format=json"}:
            return {"content": "safe output"}
        raise AssertionError(f"Unexpected or unrelated AAP request: {path}")

    monkeypatch.setattr(ssh_key_lifecycle, "_controller_request", request)
    monkeypatch.setattr(runner.time, "sleep", Mock())
    ssh_key_lifecycle._scan_aap_job_outputs(
        controller_url="http://localhost", token="test-token", job_ids=["42", "43"], needles={"marker": [b"canary"]}
    )
    assert calls == ["jobs/42/", "jobs/42/", "jobs/42/stdout/?format=json", "jobs/43/", "jobs/43/stdout/?format=json"]


def test_aap_hygiene_retries_transient_status_and_stdout_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[str] = []

    def request(*, controller_url: str, token: str, path: str) -> dict[str, object]:
        calls.append(path)
        if calls.count(path) == 1:
            raise ssh_key_lifecycle._RetryableControllerError("temporary")
        return {"status": "successful"} if path == "jobs/42/" else {"content": "safe output"}

    monkeypatch.setattr(ssh_key_lifecycle, "_controller_request", request)
    monkeypatch.setattr(runner.time, "sleep", Mock())
    ssh_key_lifecycle._scan_aap_job_outputs(
        controller_url="http://localhost", token="test-token", job_ids=["42"], needles={"marker": [b"canary"]}
    )
    assert calls == ["jobs/42/", "jobs/42/", "jobs/42/stdout/?format=json", "jobs/42/stdout/?format=json"]


def test_aap_hygiene_does_not_retry_permanent_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    request = Mock(side_effect=RuntimeError("HTTP 403"))
    monkeypatch.setattr(ssh_key_lifecycle, "_controller_request", request)
    with pytest.raises(RuntimeError, match="HTTP 403"):
        ssh_key_lifecycle._scan_aap_job_outputs(
            controller_url="http://localhost", token="test-token", job_ids=["42"], needles={"marker": [b"canary"]}
        )
    assert request.call_count == 1


def test_pod_hygiene_scans_previous_container_logs(monkeypatch: pytest.MonkeyPatch) -> None:
    client = Mock()
    client.base_args.return_value = ["kubectl"]
    pod = {"metadata": {"name": "core"}, "status": {"containerStatuses": [{"name": "server", "restartCount": 1}]}}
    process = Mock(
        side_effect=[Mock(returncode=0, stdout=b"safe", stderr=b""), Mock(returncode=0, stdout=b"canary", stderr=b"")]
    )
    monkeypatch.setattr(ssh_key_lifecycle.subprocess, "run", process)
    with pytest.raises(AssertionError, match="Sensitive test material"):
        ssh_key_lifecycle._scan_pod_log_streams(
            client, "osac", pod, "2026-01-01T00:00:00Z", {"marker": [b"canary"]}, required=True
        )
    assert "--all-containers=true" in process.call_args_list[0].args[0]
    assert process.call_args_list[1].args[0][-4:] == ["-c", "server", "--previous", "--since-time=2026-01-01T00:00:00Z"]


@pytest.mark.parametrize("required", [False, True])
def test_pod_hygiene_handles_stream_timeout_by_source(monkeypatch: pytest.MonkeyPatch, required: bool) -> None:
    client = Mock()
    client.base_args.return_value = ["kubectl"]
    pod = {"metadata": {"name": "test"}, "status": {}}
    monkeypatch.setattr(
        ssh_key_lifecycle.subprocess, "run", Mock(side_effect=subprocess.TimeoutExpired("kubectl", 300))
    )
    if required:
        with pytest.raises(RuntimeError, match=r"required.*timed out"):
            ssh_key_lifecycle._scan_pod_log_streams(client, "osac", pod, "start", {}, required=True)
    else:
        assert ssh_key_lifecycle._scan_pod_log_streams(client, "osac", pod, "start", {}, required=False) == 1


@pytest.mark.parametrize("result", ["missing", "empty", "leak"])
def test_aap_hygiene_rejects_missing_or_sensitive_job_output(monkeypatch: pytest.MonkeyPatch, result: str) -> None:
    def request(*, controller_url: str, token: str, path: str) -> dict[str, object]:
        if path == "jobs/42/":
            return {"status": "successful"}
        if result == "missing":
            raise RuntimeError("job output unavailable")
        return {"content": "canary" if result == "leak" else ""}

    monkeypatch.setattr(ssh_key_lifecycle, "_controller_request", request)
    with pytest.raises(AssertionError if result == "leak" else RuntimeError):
        ssh_key_lifecycle._scan_aap_job_outputs(
            controller_url="http://localhost", token="test-token", job_ids=["42"], needles={"marker": [b"canary"]}
        )


@pytest.mark.parametrize("job_ids", [[], ["../99"], ["0"], ["42", "invalid"]])
def test_aap_hygiene_rejects_missing_or_invalid_job_ids(monkeypatch: pytest.MonkeyPatch, job_ids: list[str]) -> None:
    request = Mock()
    monkeypatch.setattr(ssh_key_lifecycle, "_controller_request", request)
    with pytest.raises(RuntimeError):
        ssh_key_lifecycle._scan_aap_job_outputs(
            controller_url="http://localhost", token="test-token", job_ids=job_ids, needles={"marker": [b"canary"]}
        )
    request.assert_not_called()


@pytest.mark.parametrize("broken", [None, "cr", "secret", "secret-reference", "propagation"])
def test_ssh_injection_checks_vm_secret_and_configdrive(broken: str | None) -> None:
    expected = "ssh-ed25519 test-key"
    cr = {
        "metadata": {"name": "test-cr"},
        "spec": {"sshKey": expected if broken != "cr" else "wrong"},
        "status": {"virtualMachineReference": {"name": "test-vm", "namespace": "test-namespace"}},
    }
    key = expected if broken != "secret" else "wrong"
    secret = {"data": {"ssh-public-key": base64.b64encode(key.encode()).decode()}}
    secret_name = "wrong" if broken == "secret-reference" else "test-cr-ssh-public-key"
    propagation = {"noCloud": {}} if broken == "propagation" else {"configDrive": {}}
    vm = {
        "spec": {
            "template": {
                "spec": {
                    "accessCredentials": [
                        {
                            "sshPublicKey": {
                                "source": {"secret": {"secretName": secret_name}},
                                "propagationMethod": propagation,
                            }
                        }
                    ]
                }
            }
        }
    }
    k8s = Mock()
    k8s.get_json.side_effect = [secret, vm]
    if broken:
        with pytest.raises(AssertionError):
            ssh_key_helpers._assert_vm_key_injected(cr, k8s, expected)
    else:
        ssh_key_helpers._assert_vm_key_injected(cr, k8s, expected)
        assert k8s.get_json.call_args_list == [
            call(resource="secret", name="test-cr-ssh-public-key", namespace="test-namespace"),
            call(resource="virtualmachine", name="test-vm", namespace="test-namespace"),
        ]


def test_guest_key_check_validates_injection_before_ssh(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    key = tmp_path / "key"
    key.with_suffix(".pub").write_text("ssh-ed25519 test-key", encoding="utf-8")
    injection = Mock(side_effect=AssertionError("injection failed"))
    monkeypatch.setattr(ssh_key_helpers, "_assert_vm_key_injected", injection)
    ssh = Mock()
    monkeypatch.setattr(ssh_key_helpers.subprocess, "run", ssh)
    k8s = Mock()
    with pytest.raises(AssertionError, match="injection failed"):
        ssh_key_helpers._assert_guest_key_access({}, key, tmp_path / "other", tmp_path, {}, k8s_virt_client=k8s)
    injection.assert_called_once_with({}, k8s, "ssh-ed25519 test-key")
    ssh.assert_not_called()


def test_wait_for_cluster_ready_fails_immediately_on_failed_order(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.get_cluster_order_phase.return_value = "Failed"

    def run_once(*, fn: Callable[[], str], until: Callable[[str], bool], **_kwargs: object) -> str:
        return fn()

    monkeypatch.setattr(helpers, "poll_until", run_once)

    with pytest.raises(AssertionError, match="order-test entered Failed phase"):
        helpers.wait_for_cluster_ready(k8s=k8s, name="order-test")


def test_wait_for_cluster_ready_logs_sanitized_timeout_diagnostics(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    k8s = Mock()
    k8s.get_cluster_order_phase.return_value = "Progressing"
    diagnostics = ["clusterorder phase=Progressing", "agent state=installing count=1"]
    monkeypatch.setattr(helpers, "snapshot_cluster_readiness", Mock(return_value=diagnostics))

    def run_once(**_kwargs: object) -> None:
        raise runner.StuckState("order-test ClusterOrder Ready", "'Progressing'", 7185)

    monkeypatch.setattr(helpers, "poll_until", run_once)
    caplog.set_level(logging.ERROR)

    with pytest.raises(runner.StuckState):
        helpers.wait_for_cluster_ready(k8s=k8s, name="order-test")

    assert "CaaS readiness timeout: clusterorder phase=Progressing" in caplog.text
    assert "CaaS readiness timeout: agent state=installing count=1" in caplog.text
    helpers.snapshot_cluster_readiness.assert_called_once_with(k8s, "order-test")


def test_node_pool_ready_node_count_uses_node_versions() -> None:
    node_pool = {"status": {"nodesInfo": {"nodeVersions": [{"readyNodeCount": 1}, {"readyNodeCount": 2}]}}}

    assert helpers.node_pool_ready_node_count(node_pool) == 3


def test_node_pool_readiness_requires_replicas_to_match_ready_nodes() -> None:
    node_pool = {"status": {"replicas": 0, "nodesInfo": {"nodeVersions": [{"readyNodeCount": 1}]}}}

    assert helpers.node_pool_ready(node_pool, expected_ready_nodes=1) is False


def test_wait_for_hosted_cluster_kubeconfig_reads_hcp_secret(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.get_json.side_effect = [
        {"status": {"kubeConfig": {"name": "admin-kubeconfig", "key": "kubeconfig"}}},
        {"data": {"kubeconfig": base64.b64encode(b"apiVersion: v1\n").decode()}},
    ]

    def run_once(*, fn: Callable[[], bytes], until: Callable[[bytes], bool], **_kwargs: object) -> bytes:
        value = fn()
        assert until(value)
        return value

    monkeypatch.setattr(helpers, "poll_until", run_once)

    result = helpers.wait_for_hosted_cluster_kubeconfig(
        k8s=k8s, hosted_cluster_namespace="osac-order", hosted_cluster_name="order"
    )

    assert result == b"apiVersion: v1\n"
    assert k8s.get_json.call_args_list[0].kwargs == {
        "resource": "hostedcontrolplane",
        "name": "order",
        "namespace": "osac-order-order",
    }
    assert k8s.get_json.call_args_list[1].kwargs == {
        "resource": "secret",
        "name": "admin-kubeconfig",
        "namespace": "osac-order-order",
    }


def test_wait_for_hosted_cluster_kubeconfig_recovers_after_a_command_error(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.get_json.side_effect = [
        subprocess.CalledProcessError(1, ["kubectl"], stderr="Forbidden"),
        {"status": {"kubeConfig": {"name": "admin-kubeconfig", "key": "kubeconfig"}}},
        {"data": {"kubeconfig": base64.b64encode(b"apiVersion: v1\n").decode()}},
    ]
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    assert (
        helpers.wait_for_hosted_cluster_kubeconfig(
            k8s=k8s, hosted_cluster_namespace="osac-order", hosted_cluster_name="order"
        )
        == b"apiVersion: v1\n"
    )


def test_workload_cluster_health_waits_for_worker_and_all_operators() -> None:
    nodes = [
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        }
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1)


def test_workload_cluster_health_ignores_control_plane_nodes() -> None:
    nodes = [
        {
            "metadata": {"name": "control-plane-0", "labels": {"node-role.kubernetes.io/control-plane": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "False"}]},
        },
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        },
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is True


def test_workload_cluster_health_waits_for_worker_before_checking_operators() -> None:
    operators = [{"metadata": {"name": "ingress"}, "status": {"conditions": [{"type": "Degraded", "status": "True"}]}}]

    assert helpers.workload_cluster_health_ready(nodes=[], operators=operators, expected_workers=1) is False


def test_workload_cluster_health_requires_worker_role_label() -> None:
    nodes = [
        {
            "metadata": {"name": "infra-0", "labels": {"node-role.kubernetes.io/infra": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        }
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is False


def test_workload_cluster_health_rejects_worker_without_ready_true() -> None:
    nodes = [
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        },
        {
            "metadata": {"name": "worker-1", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "Unknown"}]},
        },
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is False


def test_workload_cluster_health_rejects_worker_without_ready_condition() -> None:
    nodes = [
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "MemoryPressure", "status": "False"}]},
        }
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is False


def test_workload_cluster_health_rejects_not_ready_worker_with_control_plane_role() -> None:
    nodes = [
        {
            "metadata": {
                "name": "worker-control-plane-0",
                "labels": {"node-role.kubernetes.io/worker": "", "node-role.kubernetes.io/control-plane": ""},
            },
            "status": {"conditions": [{"type": "Ready", "status": "False"}]},
        },
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        },
    ]
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is False


def test_workload_cluster_health_waits_for_degraded_operator_to_clear() -> None:
    nodes = [
        {
            "metadata": {"name": "worker-0", "labels": {"node-role.kubernetes.io/worker": ""}},
            "status": {"conditions": [{"type": "Ready", "status": "True"}]},
        }
    ]
    operators = [{"metadata": {"name": "network"}, "status": {"conditions": [{"type": "Degraded", "status": "True"}]}}]

    assert helpers.workload_cluster_health_ready(nodes=nodes, operators=operators, expected_workers=1) is False


def test_workload_provider_ids_assigned_for_agent_bound_workers() -> None:
    nodes = [_node(name="worker-0")]

    assert helpers.workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=1) is True


def test_workload_provider_ids_reject_an_unbound_worker() -> None:
    nodes = [_node(name="worker-0"), _node(name="worker-1", provider_id="")]

    assert helpers.workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=2) is False


def test_workload_provider_ids_reject_a_foreign_scheme() -> None:
    nodes = [_node(name="worker-0", provider_id="aws:///eu-west-1a/i-0123456789")]

    assert helpers.workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=1) is False


def test_workload_provider_ids_reject_a_bare_scheme() -> None:
    nodes = [_node(name="worker-0", provider_id="agent://")]

    assert helpers.workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=1) is False


def test_workload_provider_ids_require_every_expected_worker() -> None:
    nodes = [_node(name="worker-0")]

    assert helpers.workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=2) is False


def test_wait_for_workload_node_provider_ids_reports_the_unbound_node(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.list_json.return_value = {"items": [_node(name="worker-0"), _node(name="worker-1", provider_id="")]}

    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    with pytest.raises(AssertionError, match=r"missing on \['worker-1'\]"):
        helpers.wait_for_workload_node_provider_ids(k8s=k8s, cluster_name="guest-cluster", expected_workers=2)


def test_wait_for_workload_node_provider_ids_reports_why_nodes_were_unreadable(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.list_json.side_effect = runner.CommandFailed(
        returncode=1, cmd=["kubectl", "get", "nodes"], stderr="connection refused"
    )
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    with pytest.raises(AssertionError) as failure:
        helpers.wait_for_workload_node_provider_ids(k8s=k8s, cluster_name="guest-cluster", expected_workers=1)

    # A read that never completed is not a cluster with no workers: the failure
    # says the Nodes were unreadable and why, through the StuckState message.
    message = str(failure.value)
    assert "guest cluster Nodes were never readable" in message
    assert "last call failed: CommandFailed: kubectl get nodes exited 1: connection refused" in message
    assert "saw 0 worker node(s)" not in message


def test_workload_cluster_health_checks_provider_ids_before_operators(monkeypatch: pytest.MonkeyPatch) -> None:
    events: list[str] = []

    monkeypatch.setattr(helpers, "wait_for_workload_node_provider_ids", lambda **_kwargs: events.append("provider-id"))
    monkeypatch.setattr(helpers, "poll_until", lambda **_kwargs: events.append("operators"))

    helpers.wait_for_workload_cluster_health(k8s=Mock(), cluster_name="guest-cluster", expected_workers=1)

    assert events == ["provider-id", "operators"]


def test_hosted_cluster_version_conditions_settled_when_cvo_is_healthy() -> None:
    assert helpers.hosted_cluster_version_conditions_settled(_hosted_cluster(), _hosted_control_plane()) is True


@pytest.mark.parametrize("unhealthy", [{"succeeding": "False"}, {"available": "False"}, {"progressing": "True"}])
def test_hosted_cluster_version_conditions_reject_an_installing_cvo(unhealthy: dict[str, str]) -> None:
    assert (
        helpers.hosted_cluster_version_conditions_settled(_hosted_cluster(**unhealthy), _hosted_control_plane())
        is False
    )


def test_hosted_cluster_version_conditions_reject_a_failing_control_plane() -> None:
    assert (
        helpers.hosted_cluster_version_conditions_settled(_hosted_cluster(), _hosted_control_plane(failing="True"))
        is False
    )


def test_hosted_cluster_version_conditions_reject_a_missing_condition() -> None:
    empty: dict[str, object] = {"status": {"conditions": []}}

    assert helpers.hosted_cluster_version_conditions_settled(empty, _hosted_control_plane()) is False
    assert helpers.hosted_cluster_version_conditions_settled(_hosted_cluster(), empty) is False


def test_wait_for_hosted_cluster_version_health_reports_unsettled_conditions(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.get_json.side_effect = lambda *, resource, **_kwargs: (
        _hosted_control_plane(failing="True") if resource == "hostedcontrolplane" else _hosted_cluster()
    )

    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    with pytest.raises(AssertionError, match=r"'ClusterVersionFailing': 'True'"):
        helpers.wait_for_hosted_cluster_version_health(k8s=k8s, name="order-test", namespace="osac-order-test")

    # Retried until the budget runs out, so each iteration reads both resources.
    assert k8s.get_json.call_args_list[:2] == [
        call(resource="hostedcluster", name="order-test", namespace="osac-order-test"),
        call(resource="hostedcontrolplane", name="order-test", namespace="osac-order-test-order-test"),
    ]


def test_guest_health_recovers_from_access_and_readiness_delays(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.list_json.side_effect = [
        subprocess.CalledProcessError(1, ["kubectl"], stderr="Forbidden"),
        {"items": []},
        {"items": [_node(name="worker-0")]},
        {"items": [_node(name="worker-0")]},
        {
            "items": [
                {
                    "metadata": {"name": "network"},
                    "status": {
                        "conditions": [
                            {"type": "Available", "status": "True"},
                            {"type": "Progressing", "status": "False"},
                            {"type": "Degraded", "status": "False"},
                        ]
                    },
                }
            ]
        },
    ]

    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    helpers.wait_for_workload_cluster_health(k8s=k8s, cluster_name="guest-cluster", expected_workers=1)


def test_workload_cluster_unhealthy_is_empty_for_a_healthy_cluster() -> None:
    operators = [
        {
            "metadata": {"name": "network"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        }
    ]

    assert (
        helpers.workload_cluster_unhealthy(nodes=[_node(name="worker-0")], operators=operators, expected_workers=1)
        == []
    )


def test_workload_cluster_unhealthy_names_the_operator_and_workers() -> None:
    operators = [
        {
            "metadata": {"name": "insights"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "False"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "True"},
                ]
            },
        },
        {
            "metadata": {"name": "storage"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {"type": "Degraded", "status": "False"},
                ]
            },
        },
    ]
    not_ready = _node(name="worker-0")
    not_ready["status"] = {"conditions": [{"type": "Ready", "status": "False"}]}  # type: ignore[index]

    problems = helpers.workload_cluster_unhealthy(nodes=[not_ready], operators=operators, expected_workers=2)

    # Only the operator and the worker that actually failed are named.
    assert "worker nodes not Ready: ['worker-0']" in problems
    assert "saw 1 worker node(s), expected 2" in problems
    assert "ClusterOperator insights: Available=False, Degraded=True" in problems
    assert not any("storage" in problem for problem in problems)


def test_wait_for_workload_cluster_health_names_the_operator_it_saw(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.list_json.side_effect = lambda *, resource, **_kwargs: (
        {"items": [_node(name="worker-0")]}
        if resource == "nodes"
        else {
            "items": [
                {
                    "metadata": {"name": "insights"},
                    "status": {
                        "conditions": [
                            {"type": "Available", "status": "False"},
                            {"type": "Progressing", "status": "False"},
                            {"type": "Degraded", "status": "True"},
                        ]
                    },
                }
            ]
        }
    )

    monkeypatch.setattr(helpers, "wait_for_workload_node_provider_ids", lambda **_kwargs: None)
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    with pytest.raises(AssertionError, match="ClusterOperator insights: Available=False, Degraded=True"):
        helpers.wait_for_workload_cluster_health(k8s=k8s, cluster_name="guest-cluster", expected_workers=1)


def test_wait_for_workload_cluster_health_reports_why_nothing_was_readable(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = Mock()
    k8s.list_json.side_effect = runner.CommandFailed(
        returncode=1, cmd=["kubectl", "get", "nodes"], stderr=f"connection refused after {_FAKE_QUOTED_CREDENTIAL}"
    )
    monkeypatch.setattr(helpers, "wait_for_workload_node_provider_ids", lambda **_kwargs: None)
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)

    with pytest.raises(AssertionError) as failure:
        helpers.wait_for_workload_cluster_health(k8s=k8s, cluster_name="guest-cluster", expected_workers=1)

    # Nothing was ever read, so the read failure is the whole diagnosis: it
    # reaches the failure through the StuckState's sanitized message only.
    message = str(failure.value)
    assert "no Nodes or ClusterOperators were readable" in message
    assert "last call failed: CommandFailed: kubectl get nodes exited 1: " in message
    assert f"connection refused after {_REDACTED_CREDENTIAL}" in message
    assert _FAKE_QUOTED_CREDENTIAL not in message


def test_guest_health_has_at_most_fifteen_minutes_of_scheduled_waits() -> None:
    scheduled_wait = (helpers._WORKLOAD_HEALTH_RETRIES - 1) * helpers._WORKLOAD_HEALTH_DELAY

    assert 0 < scheduled_wait <= 15 * 60


def test_wait_for_cluster_guest_readiness_waits_for_hub_ready_before_guest_checks(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    events: list[str] = []
    poll_identity: dict[str, object] = {}
    node_pool = {"status": {"replicas": 1, "nodesInfo": {"nodeVersions": [{"readyNodeCount": 1}]}}}

    monkeypatch.setattr(helpers, "wait_for_workload_cluster_health", lambda **_kwargs: events.append("guest"))
    monkeypatch.setattr(helpers, "wait_for_cluster_ready", lambda **_kwargs: events.append("ready"))
    monkeypatch.setattr(helpers, "wait_for_hosted_cluster_version_health", lambda **_kwargs: events.append("version"))

    def run_once(
        *,
        fn: Callable[[], dict[str, object] | None],
        until: Callable[[dict[str, object] | None], bool],
        **kwargs: object,
    ) -> dict[str, object] | None:
        poll_identity["resource_kind"] = kwargs["resource_kind"]
        poll_identity["resource_id"] = kwargs["resource_id"]
        events.append("nodepool")
        value = fn()
        assert until(value)
        return value

    monkeypatch.setattr(helpers, "poll_until", run_once)

    helpers.wait_for_cluster_guest_readiness(
        k8s=Mock(),
        name="order-test",
        workload_k8s=Mock(),
        cluster_name="guest-cluster",
        expected_workers=1,
        get_node_pool=lambda: node_pool,
        expected_ready_nodes=1,
        node_pool_description="order-test NodePool",
        node_pool_id="nodepool-guest-cluster-worker-node-set",
        hosted_cluster_namespace="osac-order-test",
    )

    assert events == ["ready", "guest", "nodepool", "version"]
    assert poll_identity == {
        "resource_kind": WaitResourceKind.NODE_POOL,
        "resource_id": "nodepool-guest-cluster-worker-node-set",
    }


def test_guest_health_checks_the_guest_before_the_hosted_cluster_conditions(monkeypatch: pytest.MonkeyPatch) -> None:
    events: list[str] = []
    guest = Mock()

    monkeypatch.setattr(
        helpers, "wait_for_hosted_cluster_reference", lambda **_kwargs: ("order-test", "osac-order-test")
    )
    monkeypatch.setattr(helpers, "wait_for_hosted_cluster_kubeconfig", lambda **_kwargs: b"apiVersion: v1\n")
    monkeypatch.setattr(helpers, "K8sClient", lambda **_kwargs: guest)
    monkeypatch.setattr(
        helpers,
        "wait_for_workload_cluster_health",
        lambda **kwargs: events.append(f"guest:{kwargs['k8s'] is guest}:{kwargs['expected_workers']}"),
    )
    monkeypatch.setattr(
        helpers,
        "wait_for_hosted_cluster_version_health",
        lambda **kwargs: events.append(f"version:{kwargs['name']}/{kwargs['namespace']}"),
    )

    helpers.wait_for_guest_cluster_health(k8s=Mock(), co_name="order-test", expected_workers=2)

    assert events == ["guest:True:2", "version:order-test/osac-order-test"]


def test_guest_k8s_client_does_not_impersonate_system_admin() -> None:
    client = K8sClient(namespace="guest", kubeconfig="guest.kubeconfig", as_system_admin=False)

    assert client._base() == ["kubectl", "--kubeconfig", "guest.kubeconfig"]


def test_k8s_client_supports_explicit_namespaces_and_cluster_scoped_lists(monkeypatch: pytest.MonkeyPatch) -> None:
    commands: list[tuple[str, ...]] = []

    def run(*args: str, **_kwargs: object) -> str:
        commands.append(args)
        return '{"items": []}'

    monkeypatch.setattr(k8s_client_module, "run", run)
    client = K8sClient(namespace="hub", as_system_admin=False)

    client.get_json(resource="hostedcontrolplane", name="cluster", namespace="hcp")
    client.list_json(resource="nodes")
    client.list_json(resource="nodepools", namespace="hcp")

    assert commands == [
        ("kubectl", "get", "hostedcontrolplane", "cluster", "-n", "hcp", "-o", "json"),
        ("kubectl", "get", "nodes", "-o", "json"),
        ("kubectl", "get", "nodepools", "-n", "hcp", "-o", "json"),
    ]


def test_workload_cluster_health_reports_what_it_found(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    # A run has to be able to show that the guest really was inspected: the
    # provider ID behind each worker, the operators that were holding it up, and
    # a tally once they all cleared.
    healthy_operator = {
        "metadata": {"name": "network"},
        "status": {
            "conditions": [
                {"type": "Available", "status": "True"},
                {"type": "Progressing", "status": "False"},
                {"type": "Degraded", "status": "False"},
            ]
        },
    }
    degraded_operator = {
        "metadata": {"name": "insights"},
        "status": {
            "conditions": [
                {"type": "Available", "status": "False"},
                {"type": "Progressing", "status": "False"},
                {"type": "Degraded", "status": "True"},
            ]
        },
    }
    # The operator stays degraded for two checks and clears on the third, so the
    # log has to show the holdout once and not repeat it.
    operators = iter([[healthy_operator, degraded_operator], [healthy_operator, degraded_operator], [healthy_operator]])
    k8s = Mock()
    k8s.list_json.side_effect = lambda *, resource, **_kwargs: (
        {"items": [_node(name="worker-0")]} if resource == "nodes" else {"items": next(operators)}
    )
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)
    caplog.set_level("INFO", logger="tests.e2e.core.helpers")

    helpers.wait_for_workload_cluster_health(k8s=k8s, cluster_name="guest-cluster", expected_workers=1)

    messages = [record.getMessage() for record in caplog.records]
    assert "CaaS phase: waiting for worker provider IDs" in messages
    assert "CaaS phase: provider IDs assigned" in messages
    assert f"CaaS: worker provider IDs: worker-0={_AGENT_PROVIDER_ID}" in messages
    assert "CaaS phase: waiting for a healthy guest cluster" in messages
    assert "guest cluster not healthy yet: ClusterOperator insights: Available=False, Degraded=True" in messages
    assert "CaaS phase: all ClusterOperators healthy" in messages
    healthy = "CaaS: guest cluster healthy: 1 worker node(s) and 1 ClusterOperators available"
    assert any(message.startswith(healthy) and message.endswith("(3 check(s))") for message in messages)


def _agent(*, name: str, state: str = "installing-in-progress", installed: bool = False, **progress: object) -> dict:
    return {
        "metadata": {
            "name": name,
            "namespace": "osac",
            "labels": {"infraenvs.agent-install.openshift.io": "order-a-infraenv"},
        },
        "status": {
            "debugInfo": {"state": state},
            "progress": progress,
            "conditions": [{"type": "Installed", "status": "True" if installed else "False"}],
        },
    }


def test_wait_for_worker_agents_reports_each_registration(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    unselected = _agent(name="unselected", installed=True)
    unselected["metadata"]["labels"] = {"osac.openshift.io/cluster-order": "order-a"}
    registrations = iter(
        [
            [unselected],
            [unselected, _agent(name="agent-0")],
            [unselected, _agent(name="agent-0"), _agent(name="agent-1")],
        ]
    )
    k8s = Mock()
    k8s.list_json.side_effect = lambda **_kwargs: {"items": next(registrations)}
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)
    caplog.set_level("INFO", logger="tests.e2e.core.helpers")

    agents = helpers.wait_for_worker_agents(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=2)

    assert len(agents) == 2
    messages = [record.getMessage() for record in caplog.records if record.name == helpers.logger.name]
    assert messages == [
        "CaaS phase: Agents binding",
        "CaaS: 1 of 2 worker Agent(s) registered",
        "CaaS: 2 of 2 worker Agent(s) registered",
        "CaaS: Agents bound: 2 worker Agent(s) registered",
    ]


def test_wait_for_worker_installation_reports_the_install_stage(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    installing = _agent(name="agent-0", currentStage="Rebooting", installationPercentage=55)
    installing["status"]["debugInfo"]["stateInfo"] = "Waiting for reboot"
    rebooted = _agent(name="agent-0", currentStage="Rebooting", installationPercentage=55)
    rebooted["status"]["debugInfo"]["stateInfo"] = "Host rebooted"
    finished = _agent(name="agent-0", state="installed", installed=True)
    unselected = _agent(name="unselected", installed=True)
    unselected["metadata"]["labels"] = {"osac.openshift.io/cluster-order": "order-a"}
    observations = iter([[unselected, installing], [installing], [rebooted], [finished]])
    k8s = Mock()
    k8s.list_json.side_effect = lambda **_kwargs: {"items": next(observations)}
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)
    caplog.set_level("INFO", logger="tests.e2e.core.helpers")

    helpers.wait_for_worker_installation(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=1)

    messages = [record.getMessage() for record in caplog.records if record.name == helpers.logger.name]
    assert messages == [
        "CaaS phase: starting install",
        "CaaS: installing, 0 of 1 done (installing-in-progress, Waiting for reboot, Rebooting, 55%)",
        "CaaS: installing, 0 of 1 done (installing-in-progress, Host rebooted, Rebooting, 55%)",
        "CaaS phase: install done",
        "CaaS: installation finished on 1 worker Agent(s)",
    ]


def _worker_installation_failure() -> tuple[dict, dict]:
    order = {
        "status": {
            "clusterReference": {"hostedClusterName": "guest", "namespace": "clusters"},
            "workers": [
                {
                    "name": "worker-0",
                    "kind": "BareMetalInstance",
                    "bareMetalInstance": {"id": "bmi-0"},
                    "phase": "Binding",
                    "attemptStartedAt": "2026-01-02T00:00:00Z",
                }
            ],
        }
    }
    agent = _agent(name="agent-0", state="error")
    agent["metadata"]["labels"].update(
        {"osac.openshift.io/cluster-order": "order-a", "osac.openshift.io/worker-name": "worker-0"}
    )
    agent["spec"] = {"clusterDeploymentName": {"name": "guest", "namespace": "clusters-guest"}}
    agent["status"]["conditions"][0].update(
        {
            "reason": "InstallationFailed",
            # A False -> False reason change need not advance the transition time.
            "lastTransitionTime": "2026-01-01T00:00:00Z",
            "message": f"Provider detail: {_FAKE_QUOTED_CREDENTIAL}",
        }
    )
    return order, agent


@pytest.mark.parametrize("read", [None, "list_json", "get_json"])
@pytest.mark.parametrize("error", [runner.CommandFailed(1, ["kubectl"]), runner.CommandTimedOut(["kubectl"], 1)])
def test_worker_installation_fails_promptly_after_retryable_reads(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture, read: str | None, error: Exception
) -> None:
    order, agent = _worker_installation_failure()
    k8s = Mock()
    k8s.get_json.return_value = order
    k8s.list_json.return_value = {"items": [_agent(name="agent-1", installed=True), agent]}
    if read:
        method = getattr(k8s, read)
        method.side_effect = [error, method.return_value]
    sleep = Mock()
    monkeypatch.setattr(runner.time, "sleep", sleep)

    with pytest.raises(AssertionError) as exc_info:
        helpers.wait_for_worker_installation(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=1)

    assert str(exc_info.value) == "order-a worker worker-0 (Agent agent-0): InstallationFailed"
    assert k8s.list_json.call_count == (2 if read else 1)
    assert sleep.call_args_list == ([call(helpers._WORKER_INSTALL_DELAY)] if read else [])
    assert "Provider detail" not in caplog.text
    assert _FAKE_QUOTED_CREDENTIAL not in caplog.text
    assert "install done" not in caplog.text


@pytest.mark.parametrize(
    ("target", "key", "value"),
    [
        ("labels", "osac.openshift.io/worker-name", "retired-worker"),
        ("labels", "osac.openshift.io/clusterorder", "another-order"),
        ("worker", "bareMetalInstance", {}),
        ("worker", "phase", "Failed"),
        ("worker", "phase", "Unbinding"),
        ("worker", "phase", "Deleting"),
        ("spec", "clusterDeploymentName", None),
        ("spec", "clusterDeploymentName", {"name": "guest", "namespace": "another-namespace"}),
        ("metadata", "deletionTimestamp", "2026-01-03T00:00:00Z"),
        ("condition", "reason", "InstallationInProgress"),
        ("condition", "status", "Unknown"),
        ("condition", "status", "True"),
    ],
)
def test_worker_installation_ignores_unassociated_or_nonterminal_failures(
    monkeypatch: pytest.MonkeyPatch, target: str, key: str, value: object
) -> None:
    order, agent = _worker_installation_failure()
    obj = {
        "metadata": agent["metadata"],
        "labels": agent["metadata"]["labels"],
        "worker": order["status"]["workers"][0],
        "spec": agent["spec"],
        "condition": agent["status"]["conditions"][0],
    }[target]
    obj[key] = value
    k8s = Mock()
    k8s.get_json.return_value = order
    k8s.list_json.return_value = {"items": [agent, _agent(name="agent-1", installed=True)]}
    sleep = Mock()
    monkeypatch.setattr(runner.time, "sleep", sleep)

    helpers.wait_for_worker_installation(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=1)

    sleep.assert_not_called()


@pytest.mark.parametrize("duplicate", ["worker", "agent"])
def test_wait_for_worker_installation_requires_unique_association(
    monkeypatch: pytest.MonkeyPatch, duplicate: str
) -> None:
    order, agent = _worker_installation_failure()
    installed = _agent(name="agent-1", installed=True)
    if duplicate == "worker":
        order["status"]["workers"].append(dict(order["status"]["workers"][0]))
    else:
        installed["metadata"]["labels"]["osac.openshift.io/worker-name"] = "worker-0"
    k8s = Mock()
    k8s.get_json.return_value = order
    k8s.list_json.return_value = {"items": [agent, installed]}
    monkeypatch.setattr(runner.time, "sleep", Mock())

    helpers.wait_for_worker_installation(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=1)

    k8s.list_json.assert_called_once()


def test_wait_for_worker_installation_preserves_timeout_diagnostics(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    k8s = Mock()
    k8s.list_json.side_effect = [{"items": [_agent(name="agent-0")]}, runner.CommandFailed(1, ["kubectl"])]
    monkeypatch.setattr(helpers, "_WORKER_INSTALL_RETRIES", 2)
    monkeypatch.setattr(runner.time, "sleep", Mock())

    with pytest.raises(runner.StuckState):
        helpers.wait_for_worker_installation(k8s=k8s, co_name="order-a", namespace="osac", expected_agents=1)

    assert k8s.list_json.call_count == 2
    assert "last observed Agents for osac/order-a: 1" in caplog.text
    assert '"name": "agent-0"' in caplog.text
    assert '"state": "installing-in-progress"' in caplog.text


@pytest.mark.parametrize(("section", "field"), [("debugInfo", "stateInfo"), ("progress", "currentStage")])
@pytest.mark.parametrize(
    ("text", "expected"),
    [
        ("Waiting for\n  reboot\tto finish", "Waiting for reboot to finish"),
        (f"Request failed: {_FAKE_QUOTED_CREDENTIAL}", f"Request failed: {_REDACTED_CREDENTIAL}"),
        ("x" * 400, "x" * 300),
    ],
    ids=["multiline", "quoted-credential", "long-message"],
)
def test_agent_install_progress_scrubs_free_form_fields(section: str, field: str, text: str, expected: str) -> None:
    agent = _agent(name="agent-0")
    agent["status"][section][field] = text

    assert helpers._agent_install_progress(agent) == f"installing-in-progress, {expected}"


def test_wait_for_worker_aggregates_reports_the_order_phase(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    def _order(*, ready: int, reason: str) -> dict:
        return {
            "status": {
                "desiredWorkers": 2,
                "currentWorkers": 2,
                "readyWorkers": ready,
                "conditions": [{"type": "Progressing", "status": "True", "reason": reason}],
            }
        }

    observations = iter([_order(ready=0, reason="PreparingInfrastructure"), _order(ready=2, reason="WorkersJoining")])
    k8s = Mock()
    k8s.get_json.side_effect = lambda **_kwargs: next(observations)
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)
    caplog.set_level("INFO", logger="tests.e2e.core.helpers")

    helpers.wait_for_worker_aggregates(k8s=k8s, co_name="order-a", expected_workers=2)

    messages = [record.getMessage() for record in caplog.records if record.name == helpers.logger.name]
    assert messages == [
        "CaaS phase: waiting for workers to join",
        "CaaS: workers desired 2, current 2, ready 0 (PreparingInfrastructure)",
        "CaaS: workers desired 2, current 2, ready 2 (WorkersJoining)",
        "CaaS phase: workers joined",
        "CaaS: 2 worker(s) joined and ready",
    ]


def test_wait_for_worker_aggregates_scrubs_a_credential_in_the_order_phase(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    # The reason is the operator's own wording, so it is quoted as written -- and
    # scrubbed as written, because a failure that echoes a request can echo its
    # Authorization header.
    order = {
        "status": {
            "desiredWorkers": 1,
            "currentWorkers": 1,
            "readyWorkers": 1,
            "conditions": [{"type": "Progressing", "status": "True", "reason": f"Retrying {_FAKE_QUOTED_CREDENTIAL}"}],
        }
    }
    k8s = Mock()
    k8s.get_json.side_effect = lambda **_kwargs: order
    monkeypatch.setattr(runner.time, "sleep", lambda _delay: None)
    caplog.set_level("INFO", logger="tests.e2e.core.helpers")

    helpers.wait_for_worker_aggregates(k8s=k8s, co_name="order-a", expected_workers=1)

    messages = [record.getMessage() for record in caplog.records if record.name == helpers.logger.name]
    assert f"CaaS: workers desired 1, current 1, ready 1 (Retrying {_REDACTED_CREDENTIAL})" in messages


def test_workload_cluster_unhealthy_names_why_the_operator_is_not_met() -> None:
    operators = [
        {
            "metadata": {"name": "ingress"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {
                        "type": "Degraded",
                        "status": "True",
                        "reason": "CanaryChecksSucceeding",
                        "message": (
                            "The canary route check failed:\n"
                            '  Get "http://canary-openshift-ingress-canary.apps.order-a.hosted.example/"\n  503'
                        ),
                    },
                ]
            },
        }
    ]

    problems = helpers.workload_cluster_unhealthy(
        nodes=[_node(name="worker-0")], operators=operators, expected_workers=1
    )

    # The status names the operator; the reason and message say what is wrong with it.
    assert problems == [
        "ClusterOperator ingress: Degraded=True (CanaryChecksSucceeding: The canary route check failed: "
        'Get "http://canary-openshift-ingress-canary.apps.order-a.hosted.example/" 503)'
    ]


def test_workload_cluster_unhealthy_scrubs_a_credential_the_operator_quotes() -> None:
    operators = [
        {
            "metadata": {"name": "ingress"},
            "status": {
                "conditions": [
                    {"type": "Available", "status": "True"},
                    {"type": "Progressing", "status": "False"},
                    {
                        "type": "Degraded",
                        "status": "True",
                        "reason": "CanaryChecksSucceeding",
                        "message": f"The canary route check failed: 503 after {_FAKE_QUOTED_CREDENTIAL}",
                    },
                ]
            },
        }
    ]

    problems = helpers.workload_cluster_unhealthy(
        nodes=[_node(name="worker-0")], operators=operators, expected_workers=1
    )

    # The message reaches the log and the failure it raises, so the credential
    # quoted in it must not.
    assert _FAKE_QUOTED_CREDENTIAL not in problems[0]
    assert _REDACTED_CREDENTIAL in problems[0]
