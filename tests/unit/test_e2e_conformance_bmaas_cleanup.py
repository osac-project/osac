from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed
from tests.e2e.networking.bmaas import test_bmaas_networking as bmaas


def _not_found() -> CommandFailed:
    return CommandFailed(5, ["grpcurl"], stderr="Code: NotFound")


def test_direct_suite_allocation_check_ignores_list_pagination() -> None:
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.get_private_external_ip.side_effect = [
        {"object": {"id": "eip-one"}},
        _not_found(),
        {"object": {"id": "eip-three"}},
    ]

    remaining = bmaas._remaining_suite_external_ips(private_grpc, {"eip-three", "eip-one", "eip-two"})

    assert [item["id"] for item in remaining] == ["eip-one", "eip-three"]
    private_grpc.list_private_external_ips.assert_not_called()


def test_direct_suite_allocation_check_propagates_other_errors() -> None:
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.get_private_external_ip.side_effect = CommandFailed(7, ["grpcurl"], stderr="Code: PermissionDenied")

    with pytest.raises(CommandFailed, match="PermissionDenied"):
        bmaas._remaining_suite_external_ips(private_grpc, {"eip-one"})


def test_nat_teardown_releases_eip_without_gateway(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state["nat_eip_id"] = "eip-id"
    grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)
    teardown = Mock()
    monkeypatch.setattr(bmaas, "teardown_external_ip", teardown)

    instance.test_15_delete_nat_gateway(grpc, k8s_hub_client)

    grpc.delete_nat_gateway.assert_not_called()
    teardown.assert_called_once_with(grpc, k8s_hub_client, "eip-id", "NAT")


def test_nat_teardown_deletes_gateway_then_eip(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state.update(nat_eip_id="eip-id", nat_id="nat-id", nat_name="nat-name")
    grpc = Mock(spec=GRPCClient)
    grpc.call.return_value = {"items": []}
    k8s_hub_client = Mock(spec=K8sClient)
    teardown = Mock()
    monkeypatch.setattr(bmaas, "teardown_external_ip", teardown)
    monkeypatch.setattr(bmaas, "poll_until", lambda **kwargs: True)

    instance.test_15_delete_nat_gateway(grpc, k8s_hub_client)

    grpc.delete_nat_gateway.assert_called_once_with(nat_gateway_id="nat-id")
    teardown.assert_called_once_with(grpc, k8s_hub_client, "eip-id", "NAT")


def test_ingress_teardown_releases_eip_without_attachment(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state["ingress_eip_id"] = "eip-id"
    grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)
    teardown_attachment = Mock()
    teardown_eip = Mock()
    monkeypatch.setattr(bmaas, "teardown_external_ip_attachment", teardown_attachment)
    monkeypatch.setattr(bmaas, "teardown_external_ip", teardown_eip)

    instance.test_13_delete_external_ip_attachment(grpc, k8s_hub_client)

    teardown_attachment.assert_not_called()
    teardown_eip.assert_called_once_with(grpc, k8s_hub_client, "eip-id", "ingress")


def test_ingress_teardown_releases_attachment_and_eip(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state.update(ingress_attach_id="attach-id", ingress_eip_id="eip-id")
    grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)
    teardown_attachment = Mock()
    teardown_eip = Mock()
    monkeypatch.setattr(bmaas, "teardown_external_ip_attachment", teardown_attachment)
    monkeypatch.setattr(bmaas, "teardown_external_ip", teardown_eip)

    instance.test_13_delete_external_ip_attachment(grpc, k8s_hub_client)

    teardown_attachment.assert_called_once_with(grpc, k8s_hub_client, "attach-id", "ingress")
    teardown_eip.assert_called_once_with(grpc, k8s_hub_client, "eip-id", "ingress")


def test_ingress_eip_id_is_recorded_before_allocation_waits(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state.update(bmi1={"id": "bmi-id"}, pool_id="pool-id")
    grpc = Mock(spec=GRPCClient)
    grpc.create_external_ip.return_value = "eip-id"
    private_grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)

    def fail_before_allocation(**kwargs: object) -> str:
        raise RuntimeError("allocation wait failed")

    monkeypatch.setattr(bmaas, "wait_for_external_ip_cr", fail_before_allocation)

    with pytest.raises(RuntimeError, match="allocation wait failed"):
        instance.test_12_external_ip_ingress(grpc, private_grpc, k8s_hub_client, "run-id")

    assert instance.state["ingress_eip_id"] == "eip-id"


def test_ingress_attachment_id_is_recorded_before_readiness_waits(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state.update(bmi1={"id": "bmi-id"}, pool_id="pool-id")
    grpc = Mock(spec=GRPCClient)
    grpc.create_external_ip.return_value = "eip-id"
    grpc.create_external_ip_attachment_bmi.return_value = "attach-id"
    private_grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)

    def fail_before_attachment_ready(**kwargs: object) -> str:
        raise RuntimeError("attachment wait failed")

    monkeypatch.setattr(bmaas, "wait_for_external_ip_cr", lambda **kwargs: "eip-cr")
    monkeypatch.setattr(bmaas, "wait_for_external_ip_allocated", lambda **kwargs: None)
    monkeypatch.setattr(bmaas.stack, "wait_for_grpc_external_ip_allocated", lambda *args, **kwargs: "")
    monkeypatch.setattr(bmaas, "wait_for_external_ip_attachment_cr", fail_before_attachment_ready)

    with pytest.raises(RuntimeError, match="attachment wait failed"):
        instance.test_12_external_ip_ingress(grpc, private_grpc, k8s_hub_client, "run-id")

    assert instance.state["ingress_eip_id"] == "eip-id"
    assert instance.state["ingress_attach_id"] == "attach-id"


def test_adopted_pool_teardown_returns_before_paged_count_poll(monkeypatch: pytest.MonkeyPatch) -> None:
    instance = bmaas.TestBmaasNetworking()
    instance.state.clear()
    instance.state.update(pool_id="pool-id", pool_cr="pool-cr", pool_owned=False, nat_eip_id="eip-id")
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.list_external_ip_pool_ids.return_value = ["pool-id"]
    k8s_hub_client = Mock(spec=K8sClient)
    monkeypatch.setattr(bmaas, "_remaining_suite_external_ips", lambda *_args, **_kwargs: [])

    instance.test_19_delete_external_ip_pool(private_grpc, k8s_hub_client)

    private_grpc.get_external_ip_pool.assert_not_called()
    private_grpc.list_private_external_ips.assert_not_called()
