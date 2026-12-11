"""Check tenant storage readiness for OSAC and CSP-managed tiers."""

from __future__ import annotations

import warnings
from typing import Any
from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState

# The unit suite does not load the E2E conftest that registers its markers.
with warnings.catch_warnings():
    warnings.simplefilter("ignore", pytest.PytestUnknownMarkWarning)
    from tests.e2e.vmaas.regression import test_tenant_quota as quota


@pytest.mark.parametrize(
    ("csp_managed", "expected_condition"),
    [(None, "ClusterStorageReady"), (False, "ClusterStorageReady"), (True, "StorageReady")],
    ids=["default-osac", "osac", "csp"],
)
def test_waits_for_selected_tier_with_the_backend_condition(
    monkeypatch: pytest.MonkeyPatch, csp_managed: bool | None, expected_condition: str
) -> None:
    grpc = Mock(spec=GRPCClient)
    spec: dict[str, Any] = {} if csp_managed is None else {"cspManaged": csp_managed}
    grpc.call.return_value = {"object": {"spec": spec}}
    tier = {"metadata": {"name": "chosen"}, "spec": {"backends": [{"backendId": "first"}, {"backendId": "other"}]}}
    wrong_condition = "ClusterStorageReady" if csp_managed else "StorageReady"
    k8s = Mock(spec=K8sClient)

    def status(condition: str, state: str, classes: list[dict[str, str]]) -> dict[str, Any]:
        return {
            "status": {
                "conditions": [{"type": condition, "status": state, "message": 'tier "chosen": StorageClass "old"'}],
                "storageClasses": classes,
            }
        }

    k8s.get_json.side_effect = [
        status(wrong_condition, "True", [{"tier": "chosen", "name": "class"}]),
        status(expected_condition, "False", [{"tier": "chosen", "name": "class"}]),
        status(expected_condition, "True", [{"tier": "other", "name": "class"}]),
        status(expected_condition, "True", [{"tier": "chosen", "name": ""}]),
        status(expected_condition, "True", [{"tier": "chosen", "name": "class"}]),
    ]
    monkeypatch.setattr("tests.e2e.core.runner.time.sleep", lambda _: None)

    quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    grpc.call.assert_called_once_with(service=f"{PRIVATE_API}.StorageBackends/Get", data={"id": "first"})
    assert k8s.get_json.call_count == 5


def test_rejects_non_boolean_backend_ownership() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.call.return_value = {"object": {"spec": {"cspManaged": "false"}}}
    k8s = Mock(spec=K8sClient)
    tier = {"metadata": {"name": "chosen"}, "spec": {"backends": [{"backendId": "first"}]}}

    with pytest.raises(AssertionError, match="cspManaged must be a boolean"):
        quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    k8s.get_json.assert_not_called()


@pytest.fixture
def osac_storage_clients() -> tuple[Mock, Mock, dict[str, Any]]:
    grpc = Mock(spec=GRPCClient)
    grpc.call.return_value = {"object": {"spec": {}}}
    k8s = Mock(spec=K8sClient)
    k8s._is_not_found.side_effect = K8sClient(namespace="osac")._is_not_found
    tier = {"metadata": {"name": "chosen"}, "spec": {"backends": [{"backendId": "first"}]}}
    return grpc, k8s, tier


@pytest.mark.parametrize(
    "output",
    [
        'Error from server (NotFound): tenants "tenant" not found',
        b'Error from server (NotFound): tenants.osac.openshift.io "tenant" not found',
    ],
    ids=["plural-name", "qualified-name-bytes"],
)
def test_retries_missing_tenant_before_readiness(
    monkeypatch: pytest.MonkeyPatch, osac_storage_clients: tuple[Mock, Mock, dict[str, Any]], output: str | bytes
) -> None:
    grpc, k8s, tier = osac_storage_clients
    k8s.get_json.side_effect = [
        CommandFailed(1, ["kubectl"], stderr=output),
        {
            "status": {
                "conditions": [{"type": "ClusterStorageReady", "status": "True"}],
                "storageClasses": [{"tier": "chosen", "name": "class"}],
            }
        },
    ]
    monkeypatch.setattr("tests.e2e.core.runner.time.sleep", lambda _: None)

    quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    assert k8s.get_json.call_count == 2


def test_missing_tenant_times_out_after_bounded_retries(
    monkeypatch: pytest.MonkeyPatch, osac_storage_clients: tuple[Mock, Mock, dict[str, Any]]
) -> None:
    grpc, k8s, tier = osac_storage_clients
    k8s.get_json.side_effect = CommandFailed(
        1, ["kubectl"], stderr='Error from server (NotFound): tenants "tenant" not found'
    )
    monkeypatch.setattr("tests.e2e.core.runner.time.sleep", lambda _: None)

    with pytest.raises(StuckState, match="tenant tenant storage tier chosen ready"):
        quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    assert k8s.get_json.call_count == 180


@pytest.mark.parametrize(
    "message",
    [
        'Error from server (NotFound): tenants "other" not found',
        'Error from server (NotFound): namespaces "osac" not found',
        'Error from server (Forbidden): tenants.osac.openshift.io "tenant" is forbidden',
        "Unable to connect to the server: connection refused",
        'error: the server doesn\'t have a resource type "tenants"',
    ],
    ids=["different-tenant", "namespace", "forbidden", "connection", "missing-resource-type"],
)
def test_other_kubernetes_errors_fail_immediately(
    osac_storage_clients: tuple[Mock, Mock, dict[str, Any]], message: str
) -> None:
    grpc, k8s, tier = osac_storage_clients
    error = CommandFailed(1, ["kubectl"], stderr=message)
    k8s.get_json.side_effect = error

    with pytest.raises(CommandFailed) as failure:
        quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    assert failure.value is error
    k8s.get_json.assert_called_once()


def test_tenant_disappearance_after_observation_is_fatal(
    monkeypatch: pytest.MonkeyPatch, osac_storage_clients: tuple[Mock, Mock, dict[str, Any]]
) -> None:
    grpc, k8s, tier = osac_storage_clients
    error = CommandFailed(1, ["kubectl"], stderr='Error from server (NotFound): tenants "tenant" not found')
    k8s.get_json.side_effect = [{"status": {}}, error]
    monkeypatch.setattr("tests.e2e.core.runner.time.sleep", lambda _: None)

    with pytest.raises(CommandFailed) as failure:
        quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    assert failure.value is error
    assert k8s.get_json.call_count == 2


def test_kubernetes_command_timeout_is_fatal(osac_storage_clients: tuple[Mock, Mock, dict[str, Any]]) -> None:
    grpc, k8s, tier = osac_storage_clients
    error = CommandTimedOut(["kubectl"], timeout=1)
    k8s.get_json.side_effect = error

    with pytest.raises(CommandTimedOut) as failure:
        quota._wait_tenant_storage(grpc, k8s, "tenant", tier)

    assert failure.value is error
    k8s.get_json.assert_called_once()
