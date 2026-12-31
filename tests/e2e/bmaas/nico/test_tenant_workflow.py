"""OSAC-8779. Two OSAC tenants share one NICo tenant and prepared Flat VPC."""

from __future__ import annotations

import os
import subprocess
from collections.abc import Callable, Iterator
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.bmaas.nico.guest import user_data, verify_guest
from tests.e2e.bmaas.nico.provider import Allocation, Provider, check_launch
from tests.e2e.bmaas.nico.setup import Offering, Site, field, requires_nico
from tests.e2e.core.conformance import grpc_status
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    registered_ssh_key_secret,
    unique_name,
    wait_for_bmi_cr,
    wait_for_bmi_deletion,
    wait_for_bmi_grpc_removal,
    wait_for_bmi_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.bmaas.bmi_ssh import get_ssh_host, parse_ssh_hosts
from tests.e2e.networking.bmaas.guest_ssh import register_guest_snapshot, unregister_guest_snapshot

pytestmark = [
    requires_nico,
    pytest.mark.skipif(os.getenv("OSAC_NICO_DISPOSABLE") != "true", reason="requires two disposable hosts"),
]


@dataclass(frozen=True)
class Request:
    api: GRPCClient
    marker: str
    key: str
    identity_file: Path


@dataclass(frozen=True)
class Host:
    request: Request
    bmi_id: str
    allocation: Allocation
    ssh_host: str


def _wait(bmi_id: str, description: str, check: Callable[[], bool]) -> None:
    poll_until(
        fn=check,
        until=bool,
        retries=180,
        delay=5,
        description=description,
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=bmi_id,
    )


def _request(tenant: Request, offering: Offering, override: bool) -> str:
    spec: dict[str, Any] = {
        "catalog_item": {"id": offering.item_id},
        "ssh_key": {"name": tenant.key},
        "user_data_source": {"inline": user_data(tenant.marker)},
        "run_strategy": "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS",
    }
    if override:
        spec["template_parameters"] = {
            name: {"@type": "type.googleapis.com/google.protobuf.StringValue", "value": value}
            for name, value in {"imageURL": "https://override.invalid/image", "imageChecksum": "0" * 64}.items()
        }
    return tenant.api.create_resource(
        "BareMetalInstance", data={"object": {"metadata": {"name": tenant.marker}, "spec": spec}}
    )


def _create(tenant: Request, offering: Offering) -> str:
    try:
        return _request(tenant, offering, override=True)
    except subprocess.CalledProcessError as exc:
        # A catalog may reject undeclared parameters before projection.
        detail = str(exc.stderr or exc.stdout)
        if not grpc_status(exc, "InvalidArgument") or not any(
            k in detail for k in ("imageURL", "imageChecksum", "template_parameter")
        ):
            raise
        assert not tenant.api.list_baremetal_instance_ids(filter_expr=f'this.metadata.name == "{tenant.marker}"')
        return _request(tenant, offering, override=False)


def _status(api: GRPCClient, identity: str) -> dict[str, Any]:
    return api.get_baremetal_instance(bmi_id=identity)["object"].get("status", {})


def _check_ready(api: GRPCClient, identity: str) -> None:
    wait_for_bmi_running(grpc=api, bmi_id=identity)
    status = _status(api, identity)
    assert not field(status, "network_attachment_statuses")
    conditions = {condition["type"]: condition for condition in status["conditions"]}
    for expected in ("READY", "PROVISIONED"):
        condition = conditions[f"BARE_METAL_INSTANCE_CONDITION_TYPE_{expected}"]
        assert condition["status"] == "CONDITION_STATUS_TRUE" and condition["reason"] == expected.title()


def _claimed_host(k8s: K8sClient, provider: Provider, cr: str, identity: str) -> tuple[str, str]:
    def current() -> dict[str, Any]:
        return k8s.get_json(resource="baremetalinstance", name=cr)

    _wait(identity, "saved NICo claim", lambda: bool(current()["spec"].get("externalHostID")))
    obj = current()
    host, uid = obj["spec"]["externalHostID"], obj["metadata"]["uid"]
    provider.check_claim(host, uid)
    _wait(identity, "NICo provisioning job", lambda: bool(current().get("status", {}).get("provisioningJobs")))
    [first, *_] = current()["status"]["provisioningJobs"]
    assert first["type"] == "provision"
    check_launch(first["jobID"], uid, host)
    return host, uid


@contextmanager
def provision(
    tenant: Request, offering: Offering, provider: Provider, k8s: K8sClient, guests: list[dict[str, str]]
) -> Iterator[Host]:
    identity = _create(tenant, offering)
    cr = ""
    try:
        cr = wait_for_bmi_cr(k8s=k8s, uuid=identity)
        _wait(
            identity,
            "public provisioning progress",
            lambda: (
                tenant.api.get_baremetal_instance_state(bmi_id=identity) == "BARE_METAL_INSTANCE_STATE_PROVISIONING"
            ),
        )
        host, uid = _claimed_host(k8s, provider, cr, identity)
        _check_ready(tenant.api, identity)
        assert k8s.get_bmi_hardware_nics(name=cr)
        assert not k8s.get_baremetal_instance_tenant_ip(name=cr)
        allocation = provider.allocation(host, uid, offering)
        # A fresh BMI in this workflow should use a tenant-owned definition.
        assert allocation.os_ownership == "tenant"
        address = get_ssh_host(host, parse_ssh_hosts(env("OSAC_BMH_SSH_HOSTS")))
        guests.append({"name": cr, "ssh_host": address})
        with pytest.MonkeyPatch.context() as login:
            login.setenv("OSAC_BMI_SSH_IDENTITY", str(tenant.identity_file))
            verify_guest(address, identity, tenant.marker)
            yield Host(tenant, identity, allocation, address)
    finally:
        tenant.api.delete_baremetal_instance(bmi_id=identity)
        if cr:
            wait_for_bmi_deletion(k8s=k8s, name=cr)
        wait_for_bmi_grpc_removal(grpc=tenant.api, uuid=identity)
        guests[:] = [guest for guest in guests if guest["name"] != cr]
    _wait(identity, "sanitized Machine and removed NICo objects", lambda: provider.released(allocation))
    provider.check_network(allocation.vpc)


def _isolation(tenant: Request, other: Host, offering: Offering) -> None:
    api = tenant.api
    assert other.bmi_id not in api.list_baremetal_instance_ids()
    for action in (
        lambda: api.get_baremetal_instance(bmi_id=other.bmi_id),
        lambda: api.update_baremetal_instance_run_strategy(
            bmi_id=other.bmi_id, run_strategy="BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED"
        ),
    ):
        with pytest.raises(subprocess.CalledProcessError) as denied:
            action()
        assert any(grpc_status(denied.value, code) for code in ("NotFound", "PermissionDenied"))
    foreign = Request(api, unique_name("foreign-key"), other.request.key, other.request.identity_file)
    try:
        unexpected = _request(foreign, offering, override=False)
    except subprocess.CalledProcessError as exc:
        assert (
            grpc_status(exc, "NotFound")
            or grpc_status(exc, "PermissionDenied")
            or (grpc_status(exc, "InvalidArgument") and "ssh" in str(exc.stderr or exc.stdout).lower())
        )
    else:
        api.delete_baremetal_instance(bmi_id=unexpected)
        wait_for_bmi_grpc_removal(grpc=api, uuid=unexpected)
        pytest.fail("another tenant's private SSH key was accepted")


def _power(host: Host, provider: Provider) -> None:
    api, identity = host.request.api, host.bmi_id
    for strategy, state, power in (("HALTED", "STOPPED", "Off"), ("ALWAYS", "RUNNING", "On")):
        api.update_baremetal_instance_run_strategy(
            bmi_id=identity, run_strategy=f"BARE_METAL_INSTANCE_RUN_STRATEGY_{strategy}"
        )
        _wait(
            identity,
            f"OSAC {state} and Tray {power}",
            lambda state=state, power=power: (
                api.get_baremetal_instance_state(bmi_id=identity) == f"BARE_METAL_INSTANCE_STATE_{state}"
                and provider.power(host.allocation) == power
            ),
        )
    boot = verify_guest(host.ssh_host, identity, host.request.marker)
    trigger = int(field(_status(api, identity), "restart_trigger") or 0) + 1
    api.update_baremetal_instance_restart_trigger(bmi_id=identity, restart_trigger=trigger)
    _wait(identity, "completed restart", lambda: int(field(_status(api, identity), "restart_trigger") or 0) == trigger)
    verify_guest(host.ssh_host, identity, host.request.marker, previous_boot=boot)
    assert provider.power(host.allocation) == "On"


def test_nico_tenant_workflow(
    nico_site: Site,
    offering: Offering,
    k8s_hub_client: K8sClient,
    jwt_grpc_tenant1: GRPCClient,
    jwt_grpc_tenant2_admin: GRPCClient,
    jwt_cli_user: OsacCLI,
    jwt_cli_tenant2_admin: OsacCLI,
    guest_keys: tuple[Path, Path],
) -> None:
    provider = Provider(nico_site)
    guests: list[dict[str, str]] = []
    with ExitStack() as cleanup:
        register_guest_snapshot("nico", lambda: guests)
        cleanup.callback(unregister_guest_snapshot, "nico")
        tenants = []
        clients = ((jwt_grpc_tenant1, jwt_cli_user), (jwt_grpc_tenant2_admin, jwt_cli_tenant2_admin))
        for (api, cli), identity_file in zip(clients, guest_keys, strict=True):
            public_key = identity_file.with_suffix(".pub").read_text().strip()
            key = cleanup.enter_context(registered_ssh_key_secret(cli, public_key, unique_name("nico-key"), grpc=api))
            tenants.append(Request(api, unique_name("nico-host"), key, identity_file))
        first, second = tenants
        with provision(second, offering, provider, k8s_hub_client, guests) as survivor:
            with provision(first, offering, provider, k8s_hub_client, guests) as subject:
                assert subject.allocation.machine != survivor.allocation.machine
                assert subject.allocation.vpc == survivor.allocation.vpc
                _isolation(first, survivor, offering)
                _isolation(second, subject, offering)
                _power(subject, provider)
            _check_ready(second.api, survivor.bmi_id)
            remaining = provider.allocation(survivor.allocation.machine, survivor.allocation.uid, offering)
            assert remaining == survivor.allocation
            verify_guest(survivor.ssh_host, survivor.bmi_id, second.marker)
