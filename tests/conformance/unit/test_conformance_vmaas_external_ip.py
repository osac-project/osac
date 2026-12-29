"""Offline regressions for the shipped VMaaS ExternalIP lifecycle checks."""

from __future__ import annotations

import subprocess
from collections.abc import Callable
from unittest.mock import Mock, call

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.networking.vmaas import test_vmaas_networking as vmaas


@pytest.mark.parametrize("address", ["203.0.113.34", "198.51.100.2"])
def test_automatic_address_uses_the_pool_selected_by_fulfillment(address: str) -> None:
    grpc = Mock(spec=GRPCClient)
    pools = {"configured": {"spec": {"cidrs": ["198.51.100.0/29"]}}, "chosen": {"spec": {"cidrs": ["203.0.113.32/29"]}}}
    grpc.get_external_ip_pool.side_effect = lambda *, pool_id: {"object": pools[pool_id]}
    allocation = {"id": "automatic-ip", "spec": {"pool": {"id": "chosen"}}}

    if address == "203.0.113.34":
        vmaas._assert_auto_external_ip_pool(grpc, allocation, address)
    else:
        with pytest.raises(AssertionError, match="outside its selected pool chosen"):
            vmaas._assert_auto_external_ip_pool(grpc, allocation, address)

    grpc.get_external_ip_pool.assert_called_once_with(pool_id="chosen")
    grpc.list_external_ip_pool_ids.assert_not_called()


@pytest.mark.parametrize("reference", [None, {"name": "configured"}, {"id": 7}, {"id": " "}])
def test_automatic_address_requires_a_valid_pool_id(reference: object) -> None:
    grpc = Mock(spec=GRPCClient)
    with pytest.raises(AssertionError, match=r"no valid spec\.pool\.id"):
        vmaas._assert_auto_external_ip_pool(grpc, {"id": "automatic-ip", "spec": {"pool": reference}}, "203.0.113.34")
    grpc.get_external_ip_pool.assert_not_called()


def _rpc_error(status: str) -> subprocess.CalledProcessError:
    return subprocess.CalledProcessError(1, ["grpcurl"], stderr=f"ERROR:\n  Code: {status}\n  Message: not found")


def test_accounting_uses_count_only_and_retries_a_concurrent_change(monkeypatch: pytest.MonkeyPatch) -> None:
    grpc = GRPCClient(address="example.test:443")
    rpc = Mock(
        side_effect=[
            _rpc_error("NotFound"),
            _rpc_error("NotFound"),
            {"object": {"metadata": {"version": 30}, "status": {"allocated": "201"}}},
            {"total": 201},
            {"object": {"metadata": {"version": 31}, "status": {"allocated": "201"}}},
            {"object": {"metadata": {"version": 31}, "status": {"allocated": "201"}}},
            {"total": 201},
            {"object": {"metadata": {"version": 31}, "status": {"allocated": "201"}}},
        ]
    )
    monkeypatch.setattr(grpc, "call", rpc)

    def poll(
        *, fn: Callable[[], tuple[int, int] | None], until: Callable[[tuple[int, int] | None], bool], **_kw: object
    ) -> None:
        assert not until(fn()), "discard the sample even when the counters match across a change"
        assert until(fn())

    monkeypatch.setattr(vmaas.stack, "poll_or_fail", poll)
    vmaas._assert_pool_accounting({"id": "routed", "suite_eip_ids": {"manual", "auto-from-other-pool"}}, grpc)
    assert rpc.call_args_list[:2] == [
        call(service=f"{PRIVATE_API}.ExternalIPs/Get", data={"id": identity})
        for identity in ("auto-from-other-pool", "manual")
    ]
    list_calls = [entry for entry in rpc.call_args_list if entry.kwargs["service"] == f"{PRIVATE_API}.ExternalIPs/List"]
    assert (
        list_calls
        == [
            call(
                service=f"{PRIVATE_API}.ExternalIPs/List",
                data={"filter": 'this.spec.pool.id == "routed"', "limit": 0},
                emit_defaults=True,
            )
        ]
        * 2
    )


@pytest.mark.parametrize("status", ["OK", "PermissionDenied"])
def test_exact_get_detects_remaining_run_ids_and_propagates_other_errors(
    monkeypatch: pytest.MonkeyPatch, status: str
) -> None:
    grpc = GRPCClient(address="example.test:443")
    rpc = Mock(return_value={"object": {"id": "run-ip", "spec": {"pool": {"id": "another-pool"}}}})
    monkeypatch.setattr(grpc, "call", rpc)
    if status == "PermissionDenied":
        rpc.side_effect = _rpc_error(status)
        with pytest.raises(subprocess.CalledProcessError) as error:
            vmaas._assert_pool_accounting({"id": "routed", "suite_eip_ids": {"run-ip"}}, grpc)
        assert "Code: PermissionDenied" in error.value.stderr
    else:
        with pytest.raises(AssertionError, match="run-ip"):
            vmaas._assert_pool_accounting({"id": "routed", "suite_eip_ids": {"run-ip"}}, grpc)
    rpc.assert_called_once_with(service=f"{PRIVATE_API}.ExternalIPs/Get", data={"id": "run-ip"})


def test_owned_pool_rejects_a_non_default_allocation_created_during_release() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.call.side_effect = [{"total": 0}, {"total": 1}]
    with pytest.raises(AssertionError, match="1 non-default ExternalIPs"):
        vmaas._release_pool({"id": "owned"}, grpc, Mock(spec=K8sClient))
    assert grpc.call.call_args_list == [
        call(
            service=f"{PRIVATE_API}.ExternalIPs/List",
            data={"filter": 'this.spec.pool.id == "owned"', "limit": 0},
            emit_defaults=True,
        ),
        call(
            service=f"{PRIVATE_API}.ExternalIPs/List",
            data={
                "filter": 'this.spec.pool.id == "owned" && this.metadata.labels["osac.openshift.io/default"] != "true"',
                "limit": 0,
            },
            emit_defaults=True,
        ),
    ]
    grpc.delete_external_ip_pool.assert_not_called()


def test_owned_pool_is_retained_while_default_allocations_remain() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.call.side_effect = [{"total": 201}, {"total": 0}]
    assert not vmaas._release_pool({"id": "owned"}, grpc, Mock(spec=K8sClient))
    grpc.delete_external_ip_pool.assert_not_called()


def test_billing_project_is_deleted_when_the_check_fails() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.create_project.return_value = "project"
    with pytest.raises(AssertionError, match="not billed"), vmaas._billing_project(grpc):
        raise AssertionError("not billed")
    grpc.delete_project.assert_called_once_with(project_id="project")
