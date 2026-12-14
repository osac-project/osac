from __future__ import annotations

import importlib
import inspect
import json
import subprocess
from collections.abc import Iterator
from typing import Any
from unittest.mock import Mock, call

import pytest

from tests.e2e.caas.setup import wait_for_cluster_template
from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.networking.setup import (
    NETWORK_CLASS_READY,
    POOL_READY_STATES,
    ensure_bmi_catalog_item,
    ensure_external_ip_pool,
    ensure_shared_bmi_instance_type,
    netris_evpn_install_problems,
    wait_for_bmi_template,
    wait_for_ready_network_class,
)
from tests.e2e.storage.setup import ensure_storage_backend_and_tiers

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


def test_ensure_tenants_depends_on_shared_pool() -> None:
    conftest = importlib.import_module("tests.e2e.conftest")

    parameters = inspect.signature(conftest.ensure_tenants.__wrapped__).parameters
    assert "shared_external_ip_pool" in parameters


def test_pool_create_race_adopts_the_winning_pool() -> None:
    pool = _pool("raced", "other-session", [CIDR])
    lists = iter([[], [pool]])
    grpc = Mock(spec=GRPCClient)
    grpc.call.side_effect = lambda *, service, data=None: {"items": next(lists)}
    grpc.create_external_ip_pool.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", stderr="Code: InvalidArgument\nMessage: CIDR overlaps ExternalIPPool 'other-session'"
    )
    grpc.get_external_ip_pool.return_value = {"object": pool}

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0) == "raced"

    grpc.get_external_ip_pool.assert_called_with(pool_id="raced")


def test_pool_create_race_adopts_a_multi_cidr_pool() -> None:
    pool = _pool("raced", "other-session", ["203.0.113.0/29", CIDR])
    lists = iter([[], [pool]])
    grpc = Mock(spec=GRPCClient)
    grpc.call.side_effect = lambda *, service, data=None: {"items": next(lists)}
    grpc.create_external_ip_pool.side_effect = subprocess.CalledProcessError(1, "grpcurl", stderr="overlaps")
    grpc.get_external_ip_pool.return_value = {"object": pool}

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0) == "raced"


def test_pool_create_failure_without_a_matching_pool_is_raised() -> None:
    grpc = _grpc([])
    grpc.create_external_ip_pool.side_effect = subprocess.CalledProcessError(1, "grpcurl", stderr="boom")

    with pytest.raises(subprocess.CalledProcessError):
        ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0)


def test_bmi_type_fixtures_depend_on_the_shared_creator() -> None:
    modules = (
        "tests.e2e.networking.conftest",
        "tests.e2e.bmaas.conftest",
        "tests.e2e.references.test_cluster_baremetal_references",
    )
    for module in modules:
        fixture = importlib.import_module(module).bmi_instance_type
        assert "shared_bmi_instance_type" in inspect.signature(fixture.__wrapped__).parameters, module


@pytest.mark.parametrize(
    "environ",
    [
        {},
        {"OSAC_BMI_INSTANCE_TYPE": "default"},
        {"OSAC_BMI_INSTANCE_TYPE_HOST_LABEL": "a=b"},
        {"OSAC_BMI_INSTANCE_TYPE": " ", "OSAC_BMI_INSTANCE_TYPE_HOST_LABEL": "a=b"},
    ],
)
def test_shared_bmi_instance_type_is_a_noop_without_both_vars(
    monkeypatch: pytest.MonkeyPatch, environ: dict[str, str]
) -> None:
    conftest = importlib.import_module("tests.e2e.conftest")
    for key in ("OSAC_BMI_INSTANCE_TYPE", "OSAC_BM_HOST_TYPE", "OSAC_BMI_INSTANCE_TYPE_HOST_LABEL"):
        monkeypatch.delenv(key, raising=False)
    for key, value in environ.items():
        monkeypatch.setenv(key, value)
    grpc = Mock(spec=GRPCClient)

    assert conftest.shared_bmi_instance_type.__wrapped__(grpc) is None

    grpc.ensure_bare_metal_instance_type.assert_not_called()


def test_shared_bmi_instance_type_creates_the_type(monkeypatch: pytest.MonkeyPatch) -> None:
    conftest = importlib.import_module("tests.e2e.conftest")
    monkeypatch.delenv("OSAC_BM_HOST_TYPE", raising=False)
    monkeypatch.setenv("OSAC_BMI_INSTANCE_TYPE", "default")
    monkeypatch.setenv("OSAC_BMI_INSTANCE_TYPE_HOST_LABEL", "lab=bm")
    monkeypatch.setenv("OSAC_BMI_NETWORK_INTERFACE", "eno1")
    grpc = Mock(spec=GRPCClient)

    assert conftest.shared_bmi_instance_type.__wrapped__(grpc) == "default"

    kwargs = grpc.ensure_bare_metal_instance_type.call_args.kwargs
    assert kwargs["name"] == "default"
    assert kwargs["host_label_selector"] == {"lab": "bm"}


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

    ensure_shared_bmi_instance_type(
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
        ensure_shared_bmi_instance_type(
            Mock(spec=GRPCClient), name="default", host_label="nokey", cores=4, memory_gb=8, network_interface="eth9"
        )


TEST_PASSWORD = "s3cr3t"
BACKEND = {
    "backend_name": "vast-lab",
    "provider": "vast",
    "endpoint": "192.168.16.60",
    "username": "admin",
    "password": TEST_PASSWORD,
}


def _storage_grpc(backends: list[dict[str, Any]], existing_tiers: set[str] | None = None) -> Mock:
    grpc = Mock(spec=GRPCClient)
    grpc.list_storage_backends.return_value = backends
    grpc.create_storage_backend.return_value = "backend-new"

    def get_tier(*, name: str) -> dict[str, Any]:
        if name in (existing_tiers or set()):
            return {"id": f"tier-{name}"}
        raise ValueError(f"StorageTier '{name}' not found")

    grpc.get_storage_tier.side_effect = get_tier
    return grpc


def test_storage_backend_created_once() -> None:
    grpc = _storage_grpc([])

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier=None, block_tier=None)

    grpc.create_storage_backend.assert_called_once_with(
        name="vast-lab", provider="vast", endpoint="192.168.16.60", username="admin", password=TEST_PASSWORD
    )


def test_storage_backend_reused() -> None:
    grpc = _storage_grpc([{"id": "b1", "metadata": {"name": "vast-lab"}}])

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier=None)

    grpc.create_storage_backend.assert_not_called()
    grpc.create_storage_tier.assert_called_once_with(name="vast-nfs", backend_id="b1", protocol="STORAGE_PROTOCOL_NFS")


def test_tiers_created_with_protocols() -> None:
    grpc = _storage_grpc([])

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier="vast-block")

    assert grpc.create_storage_tier.call_args_list == [
        call(name="vast-nfs", backend_id="backend-new", protocol="STORAGE_PROTOCOL_NFS"),
        call(name="vast-block", backend_id="backend-new", protocol="STORAGE_PROTOCOL_BLOCK"),
    ]


def test_existing_tier_skipped() -> None:
    grpc = _storage_grpc([], existing_tiers={"vast-nfs", "vast-block"})

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier="vast-block")

    grpc.create_storage_tier.assert_not_called()


def test_reused_tier_without_quota_default_gets_one() -> None:
    grpc = _storage_grpc([], existing_tiers={"vast-block"})
    grpc.get_quota_default.return_value = None

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier=None, block_tier="vast-block")

    grpc.get_quota_default.assert_called_once_with(dimension="storage.vast-block.gib")
    grpc.set_quota_default.assert_called_once_with(dimension="storage.vast-block.gib")


def test_reused_tier_with_quota_default_is_left_alone() -> None:
    grpc = _storage_grpc([], existing_tiers={"vast-block"})
    grpc.get_quota_default.return_value = {"id": "q1"}

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier=None, block_tier="vast-block")

    grpc.set_quota_default.assert_not_called()


def test_created_tier_does_not_reseed_its_quota_default() -> None:
    grpc = _storage_grpc([])

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier=None)

    grpc.get_quota_default.assert_not_called()


def test_backend_listing_retries_while_the_route_converges(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr("tests.e2e.core.grpc_client.time.sleep", lambda _s: None)
    grpc = _storage_grpc([])
    grpc.list_storage_backends.side_effect = [
        subprocess.CalledProcessError(1, "grpcurl", stderr="code = Unavailable desc = connection refused"),
        [{"id": "b1", "metadata": {"name": "vast-lab"}}],
    ]

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier=None, block_tier=None)

    grpc.create_storage_backend.assert_not_called()


def test_tier_already_exists_ok() -> None:
    grpc = _storage_grpc([])
    grpc.create_storage_tier.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", output="", stderr="Code: AlreadyExists"
    )

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier=None)


def test_backend_already_exists_is_reused() -> None:
    grpc = _storage_grpc([])
    grpc.create_storage_backend.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", output="", stderr="Code: AlreadyExists"
    )
    grpc.list_storage_backends.side_effect = [[], [{"id": "b9", "metadata": {"name": "vast-lab"}}]]

    ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier="vast-nfs", block_tier=None)

    grpc.create_storage_tier.assert_called_once_with(name="vast-nfs", backend_id="b9", protocol="STORAGE_PROTOCOL_NFS")


def test_password_not_in_errors() -> None:
    grpc = _storage_grpc([])
    request = json.dumps({"object": {"spec": {"credentials": {"username": "admin", "password": TEST_PASSWORD}}}})
    grpc.create_storage_backend.side_effect = subprocess.CalledProcessError(
        1,
        ["grpcurl", "-d", request, "host", "svc/Create"],
        output=f"echo {request}",
        stderr=f"Code: Internal\nrequest: {request}",
    )

    with pytest.raises(RuntimeError) as exc_info:
        ensure_storage_backend_and_tiers(grpc, **BACKEND, nfs_tier=None, block_tier=None)

    assert TEST_PASSWORD not in str(exc_info.value)
    assert TEST_PASSWORD not in repr(exc_info.value)
    assert exc_info.value.__cause__ is None
    assert exc_info.value.__suppress_context__


@pytest.mark.parametrize("password", ['pa"ss\\w0rd', "pässwörd"])
def test_json_escaped_password_not_in_errors(password: str) -> None:
    grpc = _storage_grpc([])
    request = json.dumps({"object": {"spec": {"credentials": {"username": "admin", "password": password}}}})
    escaped = json.dumps(password)[1:-1]
    assert escaped != password
    grpc.create_storage_backend.side_effect = subprocess.CalledProcessError(
        1, ["grpcurl"], output="", stderr=f"Code: Internal\nrequest: {request}"
    )

    with pytest.raises(RuntimeError) as exc_info:
        ensure_storage_backend_and_tiers(grpc, **{**BACKEND, "password": password}, nfs_tier=None, block_tier=None)

    assert escaped not in str(exc_info.value)
    assert password not in str(exc_info.value)
    assert "Code: Internal" in str(exc_info.value)


def test_create_storage_backend_body_uses_proto_fields() -> None:
    grpc = GRPCClient(address="h:1", token="t")
    sent: dict[str, Any] = {}

    def fake_call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        sent.update(service=service, data=data)
        return {"object": {"id": "b1"}}

    grpc.call = fake_call  # type: ignore[method-assign]

    assert (
        grpc.create_storage_backend(name="vast-lab", provider="vast", endpoint="e", username="u", password="p") == "b1"
    )
    assert sent["service"] == f"{PRIVATE_API}.StorageBackends/Create"
    assert sent["data"] == {
        "object": {
            "metadata": {"name": "vast-lab"},
            "spec": {"provider": "vast", "endpoint": "e", "credentials": {"username": "u", "password": "p"}},
        }
    }


def test_create_storage_backend_omits_empty_credentials() -> None:
    grpc = GRPCClient(address="h:1", token="t")
    sent: dict[str, Any] = {}

    def fake_call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        sent.update(data=data)
        return {"object": {"id": "b1"}}

    grpc.call = fake_call  # type: ignore[method-assign]

    grpc.create_storage_backend(name="vast-lab", provider="vast", endpoint="e", username="", password="")
    assert "credentials" not in sent["data"]["object"]["spec"]


@pytest.mark.parametrize(("username", "password"), [("admin", ""), ("", TEST_PASSWORD)])
def test_only_one_credential_is_refused(username: str, password: str) -> None:
    grpc = _storage_grpc([])

    with pytest.raises(ValueError, match="both username and password") as exc_info:
        ensure_storage_backend_and_tiers(
            grpc, **{**BACKEND, "username": username, "password": password}, nfs_tier=None, block_tier=None
        )

    assert TEST_PASSWORD not in str(exc_info.value)
    grpc.create_storage_backend.assert_not_called()


def test_empty_password_error_not_garbled() -> None:
    grpc = _storage_grpc([])
    grpc.create_storage_backend.side_effect = subprocess.CalledProcessError(
        1, "grpcurl", output="", stderr="Code: Internal"
    )

    with pytest.raises(RuntimeError) as exc_info:
        ensure_storage_backend_and_tiers(
            grpc, **{**BACKEND, "username": "", "password": ""}, nfs_tier=None, block_tier=None
        )

    assert str(exc_info.value).endswith("Code: Internal")
    assert "***" not in str(exc_info.value)


def _fabric_cm(**overrides: object) -> dict[str, Any]:
    cm: dict[str, Any] = {
        "metadata": {"labels": {"osac.openshift.io/network-fabric-manager": "true"}},
        "immutable": True,
        "data": {
            "name": "netris",
            "ansible_role": "osac.templates.netris",
            "network_types": "evpn",
            "capabilities": "eastWestEthernet,security_group_icmp",
        },
    }
    for key, value in overrides.items():
        if key.startswith("data_"):
            cm["data"][key.removeprefix("data_")] = value
        else:
            cm[key] = value
    return cm


def _k8s_cm(**overrides: object) -> dict[str, Any]:
    cm: dict[str, Any] = {
        "metadata": {"labels": {"osac.openshift.io/network-k8s-manager": "true"}},
        "immutable": True,
        "data": {"name": "cudn_evpn"},
    }
    cm.update(overrides)
    return cm


def test_netris_install_ok() -> None:
    assert netris_evpn_install_problems(fabric_cm=_fabric_cm(), k8s_cm=_k8s_cm()) == []


def test_netris_install_network_types_list_with_spaces_ok() -> None:
    fabric = _fabric_cm(data_network_types="vlan, evpn")
    assert netris_evpn_install_problems(fabric_cm=fabric, k8s_cm=_k8s_cm()) == []


@pytest.mark.parametrize(
    ("fabric", "k8s", "field"),
    [
        (_fabric_cm(metadata={"labels": {}}), _k8s_cm(), "network-fabric-manager"),
        (_fabric_cm(data_name="other"), _k8s_cm(), "data.name"),
        (_fabric_cm(immutable=False), _k8s_cm(), "immutable"),
        (_fabric_cm(data_ansible_role="x"), _k8s_cm(), "ansible_role"),
        (_fabric_cm(data_network_types="vlan"), _k8s_cm(), "network_types"),
        (_fabric_cm(data_capabilities="eastWestEthernet"), _k8s_cm(), "capabilities"),
        (_fabric_cm(), _k8s_cm(metadata={"labels": {}}), "network-k8s-manager"),
        (_fabric_cm(), _k8s_cm(data={"name": "other"}), "data.name"),
        (_fabric_cm(), _k8s_cm(immutable=False), "immutable"),
        (_fabric_cm(), _k8s_cm(data={"name": "cudn_evpn", "capabilities": "x"}), "capabilities"),
    ],
)
def test_netris_install_each_deviation_is_named(fabric: dict[str, Any], k8s: dict[str, Any], field: str) -> None:
    problems = netris_evpn_install_problems(fabric_cm=fabric, k8s_cm=k8s)

    assert len(problems) == 1
    assert field in problems[0]


def test_netris_install_missing_configmaps() -> None:
    problems = netris_evpn_install_problems(fabric_cm=None, k8s_cm=None)

    assert len(problems) == 2
    assert all("missing" in problem for problem in problems)
    assert "osac-network-fabric-manager-netris" in problems[0]
    assert "osac-network-k8s-manager-cudn-evpn" in problems[1]


NETWORK_CLASS_SERVICE = f"{PRIVATE_API}.NetworkClasses/List"


def _network_class(
    state: str = "NETWORK_CLASS_STATE_READY",
    fabric: str = "netris",
    k8s: str = "cudn_evpn",
    network_type: str | None = "evpn",
) -> dict[str, Any]:
    status: dict[str, Any] = {"state": state}
    if network_type is not None:
        status["networkType"] = network_type
    # grpcurl output: proto JSON with lowerCamelCase keys.
    return {"id": "nc", "fabricManager": fabric, "k8sManager": k8s, "status": status}


def _nc_grpc(items: list[dict[str, Any]]) -> Mock:
    grpc = Mock(spec=GRPCClient)
    grpc.list_network_classes.return_value = items
    return grpc


def test_network_class_wait_returns_the_ready_class() -> None:
    item = _network_class()

    assert wait_for_ready_network_class(_nc_grpc([item]), retries=2, delay=0) == item


def test_network_class_wait_polls_until_ready() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.list_network_classes.side_effect = [
        [_network_class("NETWORK_CLASS_STATE_PENDING")],
        [_network_class()],
        [_network_class()],
    ]

    wait_for_ready_network_class(grpc, retries=3, delay=0)

    assert grpc.list_network_classes.call_count == 2


def test_network_class_wait_validates_the_listing_it_accepted() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.list_network_classes.side_effect = [[_network_class()], [_network_class("NETWORK_CLASS_STATE_FAILED")]]

    item = wait_for_ready_network_class(grpc, retries=2, delay=0)

    assert item["status"]["state"] == "NETWORK_CLASS_STATE_READY"
    assert grpc.list_network_classes.call_count == 1


def test_network_class_wait_two_ready_fails_naming_states() -> None:
    grpc = _nc_grpc([_network_class(), _network_class()])

    with pytest.raises(Exception, match="NETWORK_CLASS_STATE_READY"):
        wait_for_ready_network_class(grpc, retries=2, delay=0)


def test_network_class_wait_none_ready_fails_naming_states() -> None:
    grpc = _nc_grpc([_network_class("NETWORK_CLASS_STATE_PENDING")])

    with pytest.raises(Exception, match="NETWORK_CLASS_STATE_PENDING"):
        wait_for_ready_network_class(grpc, retries=2, delay=0)


@pytest.mark.parametrize(
    ("item", "field"),
    [
        (_network_class(fabric="other"), "fabricManager"),
        (_network_class(k8s="other"), "k8sManager"),
        (_network_class(network_type="vlan"), "networkType"),
    ],
)
def test_network_class_wait_rejects_wrong_managers(item: dict[str, Any], field: str) -> None:
    with pytest.raises(AssertionError, match=field):
        wait_for_ready_network_class(_nc_grpc([item]), retries=2, delay=0)


def test_network_class_wait_accepts_the_grpcurl_listing() -> None:
    # The shape a VMaaS Netris lab returned: top-level manager names, camelCase keys.
    item = {
        "id": "nc",
        "fabricManager": "netris",
        "k8sManager": "cudn_evpn",
        "status": {
            "state": "NETWORK_CLASS_STATE_READY",
            "hub": "hub",
            "networkManagers": {
                "fabric": {"name": "netris", "ansibleRole": "osac.templates.netris"},
                "kubernetes": {"name": "cudn_evpn", "ansibleRole": "osac.templates.cudn_evpn"},
            },
            "networkType": "evpn",
        },
    }

    assert wait_for_ready_network_class(_nc_grpc([item]), retries=2, delay=0) == item


def test_network_class_wait_rejects_snake_case_only_listing() -> None:
    item = {
        "id": "nc",
        "fabric_manager": "netris",
        "k8s_manager": "cudn_evpn",
        "status": {"state": NETWORK_CLASS_READY},
    }

    with pytest.raises(AssertionError, match="fabricManager"):
        wait_for_ready_network_class(_nc_grpc([item]), retries=2, delay=0)


def test_network_class_wait_missing_network_type_is_evpn() -> None:
    wait_for_ready_network_class(_nc_grpc([_network_class(network_type=None)]), retries=2, delay=0)


def test_network_class_wait_rejects_extra_non_ready_class() -> None:
    grpc = _nc_grpc([_network_class(), _network_class("NETWORK_CLASS_STATE_PENDING")])

    with pytest.raises(AssertionError, match="exactly one"):
        wait_for_ready_network_class(grpc, retries=2, delay=0)


CLUSTER_TEMPLATE = "ocp-ci-small"
CLUSTER_TEMPLATE_SERVICE = f"{PRIVATE_API}.ClusterTemplates/List"


def _cluster_template_grpc(responses: list[list[dict[str, Any]]]) -> Mock:
    grpc = Mock(spec=GRPCClient)
    pending = list(responses)

    def call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        assert service == CLUSTER_TEMPLATE_SERVICE
        return {"items": pending.pop(0) if len(pending) > 1 else pending[0]}

    grpc.call.side_effect = call
    return grpc


def test_cluster_template_wait_polls_until_listed() -> None:
    grpc = _cluster_template_grpc([[], [{"id": "t", "metadata": {"name": CLUSTER_TEMPLATE}}]])

    wait_for_cluster_template(grpc, name=CLUSTER_TEMPLATE, retries=5, delay=0)

    assert grpc.call.call_count == 2


def test_cluster_template_wait_retries_a_failed_listing() -> None:
    grpc = Mock(spec=GRPCClient)
    grpc.call.side_effect = [
        subprocess.CalledProcessError(1, "grpcurl", stderr="Code: Unavailable"),
        {"items": [{"id": "t", "metadata": {"name": CLUSTER_TEMPLATE}}]},
    ]

    wait_for_cluster_template(grpc, name=CLUSTER_TEMPLATE, retries=3, delay=0)

    assert grpc.call.call_count == 2


def test_cluster_template_wait_times_out_naming_template() -> None:
    grpc = _cluster_template_grpc([[{"id": "x", "metadata": {"name": "other"}}]])

    with pytest.raises(Exception, match=CLUSTER_TEMPLATE):
        wait_for_cluster_template(grpc, name=CLUSTER_TEMPLATE, retries=2, delay=0)


@pytest.mark.parametrize("value", [None, "", "  "])
def test_cluster_template_empty_means_default(monkeypatch: pytest.MonkeyPatch, value: str | None) -> None:
    if value is None:
        monkeypatch.delenv("OSAC_CLUSTER_TEMPLATE", raising=False)
    else:
        monkeypatch.setenv("OSAC_CLUSTER_TEMPLATE", value)
    conftest = importlib.import_module("tests.e2e.caas.conftest")

    assert conftest.cluster_template.__wrapped__() == "ocp-ci-small"


def test_cluster_template_wait_uses_the_cluster_template_fixture() -> None:
    conftest = importlib.import_module("tests.e2e.caas.conftest")

    assert "cluster_template" in inspect.signature(conftest._cluster_template_published.__wrapped__).parameters


@pytest.mark.parametrize(
    "module", ["tests.e2e.bmaas.conftest", "tests.e2e.references.test_cluster_baremetal_references"]
)
def test_bmi_type_fixtures_use_the_shared_type(monkeypatch: pytest.MonkeyPatch, module: str) -> None:
    monkeypatch.delenv("OSAC_BMI_INSTANCE_TYPE", raising=False)
    mod = importlib.import_module(module)
    seen: dict[str, Any] = {}

    def fake(*_args: object, configured: str, **_kwargs: object) -> Iterator[str]:
        seen["configured"] = configured
        yield configured

    monkeypatch.setattr(mod, "bmi_instance_type_for_tests", fake)
    params = inspect.signature(mod.bmi_instance_type.__wrapped__).parameters
    kwargs: dict[str, Any] = {name: Mock() for name in params}
    kwargs["shared_bmi_instance_type"] = "lab-bm"

    assert next(mod.bmi_instance_type.__wrapped__(**kwargs)) == "lab-bm"
    assert seen["configured"] == "lab-bm"
