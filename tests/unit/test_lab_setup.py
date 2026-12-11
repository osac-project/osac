from __future__ import annotations

import importlib
import inspect
import subprocess
from typing import Any
from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.lab_setup import (
    POOL_READY_STATES,
    ensure_bmi_catalog_item,
    ensure_external_ip_pool,
    ensure_lab_bmi_instance_type,
    wait_for_bmi_template,
)

NAME = "netris-lab-public"
CIDR = "198.51.100.24/29"
LIST_SERVICE = f"{PRIVATE_API}.ExternalIPPools/List"


def _pool(pool_id: str, name: str, cidrs: list[str], state: str = "EXTERNAL_IP_POOL_STATE_READY") -> dict[str, Any]:
    return {"id": pool_id, "metadata": {"name": name}, "spec": {"cidrs": cidrs}, "status": {"state": state}}


def _grpc(items: list[dict[str, Any]]) -> Mock:
    grpc = Mock(spec=GRPCClient)

    def call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        assert service == LIST_SERVICE
        return {"items": items}

    grpc.call.side_effect = call
    return grpc


def test_ready_states_is_only_ready() -> None:
    assert frozenset({"EXTERNAL_IP_POOL_STATE_READY"}) == POOL_READY_STATES


def test_pool_created_when_absent() -> None:
    grpc = _grpc([])
    grpc.create_external_ip_pool.return_value = "new-id"
    grpc.get_external_ip_pool.side_effect = [
        {"object": _pool("new-id", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")},
        {"object": _pool("new-id", NAME, [CIDR])},
    ]

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=5, delay=0) == "new-id"

    grpc.create_external_ip_pool.assert_called_once_with(name=NAME, cidrs=[CIDR])
    assert grpc.get_external_ip_pool.call_count == 2
    grpc.get_external_ip_pool.assert_called_with(pool_id="new-id")


def test_pool_adopted_by_cidr() -> None:
    grpc = _grpc([_pool("p1", "other", [CIDR])])
    grpc.get_external_ip_pool.return_value = {"object": _pool("p1", "other", [CIDR])}

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0) == "p1"

    grpc.create_external_ip_pool.assert_not_called()


def test_pool_name_conflict_fails() -> None:
    grpc = _grpc([_pool("p2", NAME, ["10.0.0.0/29"])])

    with pytest.raises(RuntimeError) as exc_info:
        ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0)

    assert "10.0.0.0/29" in str(exc_info.value)
    assert CIDR in str(exc_info.value)
    grpc.create_external_ip_pool.assert_not_called()


def test_pool_never_ready_times_out() -> None:
    grpc = _grpc([_pool("p3", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")])
    grpc.get_external_ip_pool.return_value = {"object": _pool("p3", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")}

    with pytest.raises(Exception, match="p3"):
        ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0)

    assert grpc.get_external_ip_pool.call_count == 2


def test_ensure_tenants_depends_on_lab_pool() -> None:
    conftest = importlib.import_module("tests.e2e.conftest")

    parameters = inspect.signature(conftest.ensure_tenants.__wrapped__).parameters
    assert "lab_external_ip_pool" in parameters


TEMPLATE = "bm-host-provisioning"
TEMPLATE_LIST_SERVICE = f"{PRIVATE_API}.BareMetalInstanceTemplates/List"
BASE_FIELDS = {"ssh_key", "instance_type", "disk_image", "network_attachments"}


def _template_grpc(responses: list[list[dict[str, Any]]]) -> Mock:
    grpc = Mock(spec=GRPCClient)
    pending = list(responses)

    def call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        assert service == TEMPLATE_LIST_SERVICE
        return {"items": pending.pop(0) if len(pending) > 1 else pending[0]}

    grpc.call.side_effect = call
    return grpc


def test_template_wait_polls_until_listed() -> None:
    grpc = _template_grpc([[], [], [{"id": "t1", "metadata": {"name": TEMPLATE}}]])

    wait_for_bmi_template(grpc, template=TEMPLATE, retries=5, delay=0)

    assert grpc.call.call_count == 3


def test_template_wait_times_out_naming_template() -> None:
    grpc = _template_grpc([[{"id": "x", "metadata": {"name": "other"}}]])

    with pytest.raises(Exception, match=TEMPLATE):
        wait_for_bmi_template(grpc, template=TEMPLATE, retries=2, delay=0)


@pytest.mark.parametrize(
    ("name", "auto_eip", "extra"),
    [("ci-bm-default", False, set()), ("ci-bm-auto-eip", True, {"auto_external_ip_attachment"})],
)
def test_catalog_item_fields(name: str, auto_eip: bool, extra: set[str]) -> None:
    grpc = Mock(spec=GRPCClient)

    ensure_bmi_catalog_item(grpc, name=name, template=TEMPLATE, auto_external_ip=auto_eip)

    grpc.create_baremetal_instance_catalog_item.assert_called_once()
    kwargs = grpc.create_baremetal_instance_catalog_item.call_args.kwargs
    assert kwargs["name"] == name
    assert kwargs["template"] == TEMPLATE
    assert kwargs["api"] == PRIVATE_API
    assert set(kwargs["fields"]) == BASE_FIELDS | extra
    assert all(value == {"editable": {}} for value in kwargs["fields"].values())


def test_catalog_item_already_exists_ok() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.create_baremetal_instance_catalog_item.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", output="", stderr="Code: AlreadyExists\nMessage: exists"
    )

    ensure_bmi_catalog_item(grpc, name="ci-bm-default", template=TEMPLATE, auto_external_ip=False)


def test_catalog_item_other_failure_raises() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.create_baremetal_instance_catalog_item.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", output="", stderr="Code: PermissionDenied"
    )

    with pytest.raises(RuntimeError, match="ci-bm-default"):
        ensure_bmi_catalog_item(grpc, name="ci-bm-default", template=TEMPLATE, auto_external_ip=False)


def test_bmi_type_args() -> None:
    grpc = Mock(spec=GRPCClient)

    ensure_lab_bmi_instance_type(
        grpc,
        name="default",
        host_label="osac.openshift.io/host-type=default",
        cores=4,
        memory_gb=8,
        network_interface="eth9",
    )

    grpc.ensure_bare_metal_instance_type.assert_called_once_with(
        name="default",
        cores=4,
        memory_gb=8,
        network_ports=[{"name": "eth9", "role": "fabric", "type": "Ethernet", "speed": "100Gbps"}],
        host_label_selector={"osac.openshift.io/host-type": "default"},
    )


def test_bmi_type_rejects_malformed_label() -> None:
    with pytest.raises(ValueError, match="key=value"):
        ensure_lab_bmi_instance_type(
            Mock(spec=GRPCClient), name="default", host_label="nokey", cores=4, memory_gb=8, network_interface="eth9"
        )
