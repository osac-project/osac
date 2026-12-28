"""VMaaS networking E2E for a CUDN EVPN network class, at parity with the BMaaS suites.

One ordered module, four phases:

- A and B (test_00..08): connectivity, isolation, DNS and SecurityGroup enforcement. No external path.
- C (test_09..13): NATGateway egress and ExternalIP ingress for two tenants. Normal E2E preflights the
  lab-host route to the pool; conformance relies on the actual ExternalIP SSH probes. test_12b..12d bill an
  ExternalIP and a NATGateway on the same VMs, network and pool, and skip without a metering echo adapter. They
  mostly wait for heartbeats, so they run beside other tests (`netris_billing`): 12d and 12b from test_09 on, 12c
  beside 12.
- D (test_14): one teardown test, ordered stages, that must leave nothing behind.

Setup runs the independent resources at the same time (`stack.run_parallel`), but a child never starts
before its own parent is READY: VirtualNetwork, then Subnet and SecurityGroup, then VMs. Teardown is the
reverse. The job stops at the first failed test (`-x`). The suite is ordered and cannot be sliced with -k.

Inter-subnet routing is not covered: every VirtualNetwork here has one Subnet.
"""

from __future__ import annotations

import contextlib
import ipaddress
import json
import logging
import subprocess
import time
from collections.abc import Callable, Iterator, Sequence
from functools import partial
from pathlib import Path
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.core import failure_report
from tests.e2e.core.background import BackgroundJobs
from tests.e2e.core.conformance import child_cleaner, finish, mark_kept, track_automatic
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    wait_for_external_ip_allocated,
    wait_for_external_ip_attachment_cr,
    wait_for_external_ip_attachment_deletion,
    wait_for_external_ip_attachment_ready,
    wait_for_external_ip_cr,
    wait_for_external_ip_deletion,
    wait_for_nat_gateway_ready,
    wait_for_security_group_update,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import StuckState, poll_until
from tests.e2e.core.ssh_probe import false_on_transport_error
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking import cidrs
from tests.e2e.networking.teardown import (
    nat_gateway_ids,
    teardown_external_ip,
    teardown_nat,
    teardown_nat_eip,
    wait_owned_gone,
)
from tests.e2e.networking.vmaas import billing, guest_ssh, stack
from tests.e2e.networking.vmaas.cleanup import _run_cleanup
from tests.e2e.vmaas.conftest import DEFAULT_DISK_IMAGE_SOURCE_REF

pytestmark = [pytest.mark.regression, pytest.mark.conformance_networking, pytest.mark.conformance_vmaas]

_LOG = logging.getLogger(__name__)
_DEFAULT_LABEL = "osac.openshift.io/default"

H = stack.EXTERNAL_PATH_HINT

_ALL = {"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}
_TCP_22 = {"protocol": "PROTOCOL_TCP", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"}
_LISTENER_PORTS = (8080, 8081)

_BILL_EXTERNAL_IP_DELETION = "ExternalIP billing through deletion"
_BILL_EXTERNAL_IP_REATTACH = "ExternalIP attach, detach and reattach billing"
_BILL_NAT_GATEWAY = "NATGateway billing"


def _tcp(port: int, cidr: str = "0.0.0.0/0") -> dict[str, Any]:
    return {"protocol": "PROTOCOL_TCP", "port_from": port, "port_to": port, "ipv4_cidr": cidr}


# The first group allows ssh and all (all includes the ICMP the connectivity checks send). The restricted
# group allows only tcp 22 and 8080.
_OPEN_INGRESS = [_TCP_22, _ALL]
_RESTRICTED_INGRESS = [_TCP_22, _tcp(8080)]


def _raise_cleanup_errors(errors: list[str]) -> None:
    if errors:
        raise RuntimeError("E2E resource cleanup failed: " + "; ".join(errors))


def _generate_key(directory: Path) -> tuple[Path, Path]:
    private_key = directory / "id_ed25519"
    subprocess.run(
        ["ssh-keygen", "-t", "ed25519", "-f", str(private_key), "-N", "", "-C", "osac-vmaas-netris-e2e"],
        check=True,
        capture_output=True,
        text=True,
    )
    return private_key, private_key.with_suffix(".pub")


@contextlib.contextmanager
def _diagnose(description: str) -> Iterator[None]:
    """Turn a timeout of a canned wait into a failure that carries the external-path diagnosis."""
    try:
        yield
    except TimeoutError as exc:
        pytest.fail(f"{description} timed out. {H}\n{exc}")


# Teardown stages. A test runs them without `errors` (the first failure is raised after the stage finished);
# a finalizer passes `errors` and goes on. Either way a stage deletes at the same time only what does not
# depend on each other. Each item leaves its state list right after its own delete succeeded (under a lock), so a
# stage that fails partway has forgotten exactly what it deleted and the finalizer deletes only the rest.


def _delete_instances(
    *,
    targets: Sequence[tuple[GRPCClient, list[dict[str, str]]]],
    k8s_hub_client: K8sClient,
    errors: list[str] | None = None,
) -> None:
    """Delete the ComputeInstances of every (client, instances) target at once."""
    stack.run_stage(
        [
            (
                f"ComputeInstance {instance['id']}",
                partial(stack.delete_vm, client=client, k8s_hub_client=k8s_hub_client, instance=instance),
                partial(instances.remove, instance),
            )
            for client, instances in targets
            for instance in list(instances)
        ],
        errors,
    )


def _delete_networks(
    *,
    targets: Sequence[tuple[GRPCClient, list[dict[str, str]]]],
    k8s_hub_client: K8sClient,
    errors: list[str] | None = None,
    after_delete: Callable[[dict[str, str]], None] | None = None,
) -> None:
    """Delete the networks of every (client, networks) target at once; `after_delete` runs right after each."""

    def delete(client: GRPCClient, network: dict[str, str]) -> None:
        stack.delete_network(client=client, k8s_hub_client=k8s_hub_client, network=network)
        if after_delete is not None:
            after_delete(network)

    stack.run_stage(
        [
            (f"network {network['vnet_name']}", partial(delete, client, network), partial(networks.remove, network))
            for client, networks in targets
            for network in list(networks)
        ],
        errors,
    )


def _delete_secrets_and_images(
    tenants: dict[str, dict[str, Any]], *, cli: OsacCLI, grpc: GRPCClient, errors: list[str] | None = None
) -> None:
    """Delete both Secrets and the tenant2 DiskImage at once."""
    t1, t2 = tenants["t1"], tenants["t2"]

    def secret(state: dict[str, Any], client: OsacCLI, owner: GRPCClient) -> None:
        client.delete_secret(name=state["key_secret"], grpc=owner)

    items: list[tuple[str, Callable[[], object], Callable[[], object]]] = []
    for who, state, client, owner in (("", t1, cli, grpc), ("tenant2 ", t2, t2["cli"], t2["grpc"])):
        if state["secret_live"]:
            items.append(
                (
                    f"{who}SSH key Secret {state['key_secret']}",
                    partial(secret, state, client, owner),
                    partial(state.__setitem__, "secret_live", False),
                )
            )
    if t2["disk_image_id"]:
        items.append(
            (
                f"tenant2 DiskImage {t2['disk_image_id']}",
                partial(t2["grpc"].delete_disk_image, disk_image_id=t2["disk_image_id"]),
                partial(t2.__setitem__, "disk_image_id", ""),
            )
        )
    stack.run_stage(items, errors)


def _tenant_targets(
    tenants: dict[str, dict[str, Any]], grpc: GRPCClient, key: str
) -> list[tuple[GRPCClient, list[dict[str, str]]]]:
    return [(grpc, tenants["t1"][key]), (tenants["t2"]["grpc"], tenants["t2"][key])]


def _cleanup_tenants(
    tenants: dict[str, dict[str, Any]], *, cli: OsacCLI, grpc: GRPCClient, k8s_hub_client: K8sClient, errors: list[str]
) -> None:
    """What a finalizer removes of both tenants: VMs, then Secrets and the DiskImage, then networks."""
    if stack.keep_resources():
        for tenant in tenants.values():
            mark_kept(
                [item["id"] for item in tenant["instances"]]
                + [tenant.get("disk_image_id", "")]
                + [
                    network.get(key, "")
                    for network in tenant["networks"]
                    for key in ("vnet_id", "sub_a_id", "sg_id", "restricted_sg_id")
                ],
                secret_names=[tenant["key_secret"]],
            )
            for network in tenant["networks"]:
                guest_ssh.keep_helpers_for(network["vnet_id"])
        _LOG.warning(
            "%s is true: leaving the tenant resources in place, delete them by hand: VMs %s, networks %s",
            stack.KEEP_RESOURCES_ENV,
            [item["id"] for tenant in tenants.values() for item in tenant.get("instances", [])],
            [item["vnet_id"] for tenant in tenants.values() for item in tenant.get("networks", [])],
        )
        return
    _delete_instances(targets=_tenant_targets(tenants, grpc, "instances"), k8s_hub_client=k8s_hub_client, errors=errors)
    _delete_secrets_and_images(tenants, cli=cli, grpc=grpc, errors=errors)
    _delete_networks(targets=_tenant_targets(tenants, grpc, "networks"), k8s_hub_client=k8s_hub_client, errors=errors)


# Setup. Independent resources are created at the same time; a child starts only after its parent is READY.


def _create_networks(
    *,
    grpc: GRPCClient,
    tenant2_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    run_id: str,
    vn_cidrs: Sequence[str],
    networks: list[dict[str, str]],
    tenant2_networks: list[dict[str, str]],
) -> tuple[dict[str, str], dict[str, str], dict[str, str]]:
    """Create network a, network b and tenant2's network at once; return them as (a, b, t2).

    The three results come from the futures in submit order, never from the order the networks were
    recorded in. The restricted SecurityGroup needs network a READY, so it is part of the call that creates a.
    """

    def create(client: GRPCClient, records: list[dict[str, str]], label: str, vn_cidr: str) -> dict[str, str]:
        return stack.create_network(
            client=client,
            k8s_hub_client=k8s_hub_client,
            networks=records,
            label=label,
            vn_cidr=vn_cidr,
            subnet_cidr=cidrs.subnet_cidr(vn_cidr, 1),
            run_id=run_id,
            ingress=_OPEN_INGRESS,
            egress=[_ALL],
        )

    def create_a() -> dict[str, str]:
        network = create(grpc, networks, "a", vn_cidrs[0])
        stack.create_security_group(
            client=grpc,
            k8s_hub_client=k8s_hub_client,
            network=network,
            key="restricted",
            name=f"netris-sg-restricted-{run_id}",
            ingress=_RESTRICTED_INGRESS,
            egress=[_ALL],
        )
        return network

    network_a, network_b, network_t2 = stack.run_parallel(
        [
            create_a,
            partial(create, grpc, networks, "b", vn_cidrs[1]),
            partial(create, tenant2_grpc, tenant2_networks, "t2", vn_cidrs[2]),
        ]
    )
    return network_a, network_b, network_t2


def _create_tenant_vms(
    *,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    instances: list[dict[str, str]],
    key_secret: str,
    disk_image: str,
    vm_template: str,
    instance_type: str,
    storage_tier: str,
    run_id: str,
    specs: Sequence[tuple[str, dict[str, str], str]],
) -> dict[str, dict[str, str]]:
    """Create the VMs of one tenant one after the other: one OsacCLI instance is not safe across threads."""
    return {
        key: stack.create_vm(
            cli=cli,
            k8s_hub_client=k8s_hub_client,
            instances=instances,
            name=f"netris-vm-{key}-{run_id}",
            network=network,
            sg_id=sg_id,
            key_secret=key_secret,
            vm_template=vm_template,
            instance_type=instance_type,
            disk_image=disk_image,
            storage_tier=storage_tier,
        )
        for key, network, sg_id in specs
    }


def _create_vms(
    *,
    t1: dict[str, Any],
    t2: dict[str, Any],
    network_a: dict[str, str],
    network_b: dict[str, str],
    network_t2: dict[str, str],
) -> tuple[dict[str, dict[str, str]], dict[str, dict[str, str]]]:
    """Create tenant1's four VMs and tenant2's one; each tenant's VMs one after the other, the tenants at once.

    `t1` and `t2` hold the keyword arguments of `_create_tenant_vms` that belong to each tenant.
    """
    specs_t1 = [
        ("a1", network_a, network_a["sg_id"]),
        ("a2", network_a, network_a["sg_id"]),
        ("b1", network_b, network_b["sg_id"]),
        ("r1", network_a, network_a["restricted_sg_id"]),
    ]
    vms_t1, vms_t2 = stack.run_parallel(
        [
            partial(_create_tenant_vms, specs=specs_t1, **t1),
            partial(_create_tenant_vms, specs=[("t2a", network_t2, network_t2["sg_id"])], **t2),
        ]
    )
    return vms_t1, vms_t2


def _wait_for_vms(
    *, k8s_hub_client: K8sClient, k8s_virt_client: K8sClient, instances: Sequence[dict[str, str]], identity_file: str
) -> None:
    """Wait for every VM at once; all of them were created, so the waits do not depend on each other."""
    stack.run_parallel(
        [
            partial(
                stack.wait_for_vm,
                k8s_hub_client=k8s_hub_client,
                k8s_virt_client=k8s_virt_client,
                instance=instance,
                identity_file=identity_file,
            )
            for instance in instances
        ]
    )


def _effective_tenant(client: GRPCClient) -> str:
    """The tenant that one public API client can see.

    Conformance can supply two distinct token files that still resolve to the same tenant. Ask the
    public API before provisioning so the cross-tenant checks cannot be satisfied by two isolated
    networks in one tenant. Tenant users can list their own Tenant, but they need not be able to
    list the tenant's users, so Tenants/List is the least-privilege preflight.
    """
    response = client.call(service=f"{PUBLIC_API}.Tenants/List", emit_defaults=True)
    items = response.get("items", [])
    assert items, "the public client can see no tenants"
    tenants = {
        item.get("metadata", {}).get("name", "") for item in items if item.get("metadata", {}).get("name") != "shared"
    }
    assert len(tenants) == 1, f"Tenants/List returned multiple non-shared tenants: {sorted(tenants)}"
    tenant = next(iter(tenants))
    assert tenant, "Tenants/List returned a tenant without metadata.name"
    return tenant


@pytest.fixture(scope="module")
def netris_tenants(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    grpc: GRPCClient,
    jwt_cli_tenant2_admin: OsacCLI,
    jwt_grpc_tenant2_admin: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    net_test_run_id: str,
    tmp_path_factory: pytest.TempPathFactory,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
) -> Iterator[dict[str, dict[str, Any]]]:
    """Both tenants: t1 has networks a and b and VMs a1, a2, r1, b1; t2 has one network and VM t2a.

    Prerequisites run one after the other, the three networks at once, then the VMs (the tenants at once),
    then the five VM waits at once.
    """
    tenant1 = _effective_tenant(grpc)
    tenant2 = _effective_tenant(jwt_grpc_tenant2_admin)
    assert tenant1 != tenant2, (
        "the tenant-1 and tenant-2 public clients resolve to the same tenant; "
        "the cross-tenant checks need distinct tenants"
    )
    stack.require_host_tools()
    vn_cidrs = stack.network_cidrs()
    private_key, public_key_file = _generate_key(tmp_path_factory.mktemp(f"vmaas-netris-{net_test_run_id}"))
    identity_file = str(private_key)
    secret_name = f"netris-vm-key-{net_test_run_id}"
    secret_name_t2 = f"netris-vm-key-t2-{net_test_run_id}"
    image_name = f"netris-vm-di-t2-{net_test_run_id}"
    t1: dict[str, Any] = {
        "identity_file": identity_file,
        "key_secret": secret_name,
        "secret_live": False,
        "instances": [],
        "networks": [],
    }
    t2: dict[str, Any] = {
        "cli": jwt_cli_tenant2_admin,
        "grpc": jwt_grpc_tenant2_admin,
        "key_secret": secret_name_t2,
        "secret_live": False,
        "disk_image_id": "",
        "networks": [],
        "instances": [],
    }
    tenants = {"t1": t1, "t2": t2}
    started = time.time()
    # Registered before the setup: the sources read the lists as they fill, so a failed setup still has the guests
    # that exist.
    stack.register_guest_snapshot("guests-tenant1", t1["instances"], identity_file)
    stack.register_guest_snapshot("guests-tenant2", t2["instances"], identity_file)

    try:
        cli.create_secret(
            name=secret_name, secret_type="ssh-public-key", from_files={"public_key": str(public_key_file)}
        )
        t1["secret_live"] = True
        jwt_cli_tenant2_admin.create_secret(
            name=secret_name_t2, secret_type="ssh-public-key", from_files={"public_key": str(public_key_file)}
        )
        t2["secret_live"] = True
        t2["disk_image_id"] = jwt_grpc_tenant2_admin.create_disk_image(
            name=image_name,
            source_ref=DEFAULT_DISK_IMAGE_SOURCE_REF,
            guest_os_family="GUEST_OS_FAMILY_LINUX",
            architecture=["ARCHITECTURE_AMD64"],
        )

        network_a, network_b, network_t2 = _create_networks(
            grpc=grpc,
            tenant2_grpc=jwt_grpc_tenant2_admin,
            k8s_hub_client=k8s_hub_client,
            run_id=net_test_run_id,
            vn_cidrs=vn_cidrs,
            networks=t1["networks"],
            tenant2_networks=t2["networks"],
        )

        common = {
            "k8s_hub_client": k8s_hub_client,
            "vm_template": vm_template,
            "instance_type": default_instance_type,
            "storage_tier": default_storage_tier,
            "run_id": net_test_run_id,
        }
        vms_t1, vms_t2 = _create_vms(
            t1={
                "cli": cli,
                "instances": t1["instances"],
                "key_secret": secret_name,
                "disk_image": default_disk_image,
                **common,
            },
            t2={
                "cli": jwt_cli_tenant2_admin,
                "instances": t2["instances"],
                "key_secret": secret_name_t2,
                "disk_image": image_name,
                **common,
            },
            network_a=network_a,
            network_b=network_b,
            network_t2=network_t2,
        )
        _wait_for_vms(
            k8s_hub_client=k8s_hub_client,
            k8s_virt_client=k8s_virt_client,
            instances=[*t1["instances"], *t2["instances"]],
            identity_file=identity_file,
        )

        t1.update(network_a=network_a, network_b=network_b, vm_a1=vms_t1["a1"], vm_a2=vms_t1["a2"], vm_b1=vms_t1["b1"])
        t1["vm_r1"] = vms_t1["r1"]
        t2.update(network=network_t2, vm_t2a=vms_t2["t2a"], disk_image_name=image_name, identity_file=identity_file)
        yield tenants
    except GeneratorExit:
        raise
    except BaseException as exc:
        # Report now, while the stack and the guests are still there; the finally below deletes them.
        failure_report.capture_fixture_failure(request.config, exc, "fixture netris_tenants", started)
        raise
    finally:
        stack.unregister_guest_snapshot("guests-tenant1")
        stack.unregister_guest_snapshot("guests-tenant2")
        errors: list[str] = []
        _cleanup_tenants(tenants, cli=cli, grpc=grpc, k8s_hub_client=k8s_hub_client, errors=errors)
        _raise_cleanup_errors(errors)


@pytest.fixture(scope="module")
def netris_vm_network(netris_tenants: dict[str, dict[str, Any]]) -> dict[str, Any]:
    """Tenant1: networks a and b, VMs a1, a2, r1 and b1."""
    return netris_tenants["t1"]


@pytest.fixture(scope="module")
def netris_tenant2_network(netris_tenants: dict[str, dict[str, Any]]) -> dict[str, Any]:
    """Tenant2: its own Secret, DiskImage, network and VM t2a."""
    return netris_tenants["t2"]


@pytest.fixture(scope="module")
def netris_tcp_listeners(netris_vm_network: dict[str, Any]) -> dict[str, Any]:
    """Python listeners on 8080 and 8081 on a1 and r1. They die with the VM, so nothing needs cleanup."""
    for key in ("vm_a1", "vm_r1"):
        vm = netris_vm_network[key]
        for port in _LISTENER_PORTS:
            guest_ssh.start_tcp_listener(vm["vm_namespace"], vm["cr"], netris_vm_network["identity_file"], port)
    return netris_vm_network


def _teardown_ingress_record(record: dict[str, Any], k8s_hub_client: K8sClient) -> None:
    """Delete one manual ExternalIP and its attachment, attachment first; safe when already gone."""
    client: GRPCClient = record["client"]

    def release_allocation() -> None:
        """Attempt allocation removal even if detach failed, forgetting only successful deletion."""
        if record.get("eip_id"):
            eip_id = record["eip_id"]
            wait_owned_gone(
                grpc=client,
                description=f"{record['label']} ExternalIP gone",
                api_gone=lambda: eip_id not in client.list_external_ip_ids(),
                cr_gone=lambda: k8s_hub_client.is_absent_by_label(
                    resource="externalip", label=f"osac.openshift.io/externalip-uuid={eip_id}"
                ),
                delete=lambda: client.delete_external_ip(external_ip_id=eip_id),
                resource_kind=WaitResourceKind.EXTERNAL_IP,
                resource_id=eip_id,
            )
            record["eip_id"] = ""

    with _selector_row_cleanup([release_allocation]):
        if record.get("attachment_id"):
            attachment_id = record["attachment_id"]
            wait_owned_gone(
                grpc=client,
                description=f"{record['label']} ExternalIPAttachment gone",
                api_gone=lambda: attachment_id not in client.list_external_ip_attachment_ids(),
                cr_gone=lambda: k8s_hub_client.is_absent_by_label(
                    resource="externalipattachment",
                    label=f"osac.openshift.io/externalipattachment-uuid={attachment_id}",
                ),
                delete=lambda: client.delete_external_ip_attachment(attachment_id=attachment_id),
                resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
                resource_id=attachment_id,
            )
            record["attachment_id"] = ""


def _teardown_pool(pool: dict[str, Any], private_grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
    pool_id = pool["id"]
    wait_owned_gone(
        description=f"ExternalIPPool {pool_id} gone",
        api_gone=lambda: private_grpc.resource_absent("ExternalIPPool", pool_id, api=PRIVATE_API),
        cr_gone=lambda: k8s_hub_client.is_absent_by_label(
            resource="externalippool", label=f"osac.openshift.io/externalippool-uuid={pool_id}"
        ),
        delete=lambda: private_grpc.delete_external_ip_pool(pool_id=pool_id),
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool_id,
    )


# The most ExternalIPs the tests hold at once, in test_12: the tenant1 NAT address of test_09, the automatic one, and
# one of each of the three billing checks beside it. Tenant default ExternalIPs share the pool, so it must have more
# addresses than this: a /29 (six) is too small.
_EXTERNAL_IP_PEAK = 5


def _delete_ingress_records(external: dict[str, Any], k8s_hub_client: K8sClient, errors: list[str] | None) -> None:
    """Detach and release every manual or automatic ExternalIP at once: they do not depend on each other."""
    ingress = external["ingress"]
    stack.run_stage(
        [
            (
                f"ExternalIP {record['label']}",
                partial(_teardown_ingress_record, record, k8s_hub_client),
                partial(ingress.remove, record),
            )
            for record in list(ingress)
        ],
        errors,
    )


def _nat_targets(external: dict[str, Any], grpc: GRPCClient, tenant2_grpc: GRPCClient) -> list[tuple[Any, ...]]:
    return [(external["t1"], grpc), (external["t2"], tenant2_grpc)]


def _delete_nat_gateways(
    external: dict[str, Any],
    grpc: GRPCClient,
    tenant2_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    errors: list[str] | None,
) -> None:
    stack.run_stage(
        [
            (f"NATGateway {network['vnet_name']}", partial(_drop_nat, client, k8s_hub_client, network))
            for network, client in _nat_targets(external, grpc, tenant2_grpc)
        ],
        errors,
    )


def _delete_nat_external_ips(
    external: dict[str, Any],
    grpc: GRPCClient,
    tenant2_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    errors: list[str] | None,
) -> None:
    """The NAT ExternalIPs go after the NATGateways that use them."""
    stack.run_stage(
        [
            (f"NAT ExternalIP {network['vnet_name']}", partial(_drop_nat_eip, client, k8s_hub_client, network))
            for network, client in _nat_targets(external, grpc, tenant2_grpc)
        ],
        errors,
    )


def _cleanup_external_path(
    external: dict[str, Any],
    *,
    grpc: GRPCClient,
    tenant2_grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    errors: list[str],
) -> None:
    """What the finalizer removes: ExternalIPs, then NATGateways, then their ExternalIPs, then an owned pool."""
    if stack.keep_resources():
        mark_kept(
            [record.get(key, "") for record in external["ingress"] for key in ("attachment_id", "eip_id")]
            + [
                network.get(key, "")
                for network, _ in _nat_targets(external, grpc, tenant2_grpc)
                for key in ("nat_id", "nat_eip_id")
            ]
        )
        _LOG.warning(
            "%s is true: leaving the ExternalIPs, NATGateways and any owned pool in place, delete them by hand",
            stack.KEEP_RESOURCES_ENV,
        )
        return
    _delete_ingress_records(external, k8s_hub_client, errors)
    _delete_nat_gateways(external, grpc, tenant2_grpc, k8s_hub_client, errors)
    _delete_nat_external_ips(external, grpc, tenant2_grpc, k8s_hub_client, errors)
    pool = external["pool"]
    if pool is not None and pool.get("owned"):
        stack.run_stage(
            [(f"ExternalIPPool {pool['id']}", partial(_release_pool, pool, private_grpc, k8s_hub_client))], errors
        )


@pytest.fixture(scope="module")
def netris_external_path(
    request: pytest.FixtureRequest,
    netris_tenants: dict[str, dict[str, Any]],
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    external_ip_pool_cidr: str,
    net_test_run_id: str,
) -> Iterator[dict[str, Any]]:
    """The routed ExternalIPPool, checked once, plus every NAT gateway and manual ExternalIP of both tenants.

    A pool that is not READY or has fewer free addresses than the suite's peak errors every phase C test here.
    Normal E2E also requires a route distinct from the default route; conformance instead relies on the actual
    ExternalIP SSH probes. The finalizer still removes what was created.
    """
    pool: dict[str, Any] = {}
    external: dict[str, Any] = {
        "pool": pool,
        "ingress": [],
        "t1": netris_tenants["t1"]["network_a"],
        "t2": netris_tenants["t2"]["network"],
    }
    started = time.time()
    try:
        stack.resolve_external_ip_pool(
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            name=f"netris-vm-pool-{net_test_run_id}",
            cidr=external_ip_pool_cidr,
            record=pool,
            require_existing=stack.is_conformance_target(),
        )
        pool["name"] = private_grpc.get_external_ip_pool(pool_id=pool["id"])["object"]["metadata"]["name"]
        if not stack.is_conformance_target():
            stack.assert_pool_routed(external_ip_pool_cidr)
        stack.check_pool_ready(private_grpc, pool, cidr=external_ip_pool_cidr, needed=_EXTERNAL_IP_PEAK)
        yield external
    except GeneratorExit:
        raise
    except BaseException as exc:
        failure_report.capture_fixture_failure(request.config, exc, "fixture netris_external_path", started)
        raise
    finally:
        errors: list[str] = []
        _cleanup_external_path(
            external,
            grpc=grpc,
            tenant2_grpc=netris_tenants["t2"]["grpc"],
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            errors=errors,
        )
        _raise_cleanup_errors(errors)


@contextlib.contextmanager
def _billing_project(grpc: GRPCClient) -> Iterator[str]:
    """A project the billed ExternalIP is attributed to, so the project dimension is a real attribution check."""
    name = f"netris-vm-billing-{uuid4().hex[:8]}"
    project_id = grpc.create_project(name=name)
    try:
        yield name
    finally:
        with contextlib.suppress(Exception):
            grpc.delete_project(project_id=project_id)


@contextlib.contextmanager
def _billing_external_ip(
    grpc: GRPCClient, k8s_hub_client: K8sClient, pool: dict[str, Any], project: str
) -> Iterator[tuple[str, str]]:
    """An ALLOCATED ExternalIP in `project`, as (id, CR name). It is removed even when the check fails."""
    ip_id = grpc.create_external_ip(name=f"netris-vm-billing-{uuid4().hex[:8]}", pool=pool["id"], project=project)
    pool.setdefault("suite_eip_ids", set()).add(ip_id)
    try:
        cr_name = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=ip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=cr_name)
        # Attachments and NATGateways are accepted only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, ip_id)
        yield ip_id, cr_name
    finally:
        # Also when a wait above failed. Re-issues the delete until the API record and the CR are gone; a kubectl
        # error is retried, not read as gone.
        teardown_external_ip(grpc, k8s_hub_client, ip_id, "billing")


@contextlib.contextmanager
def _billing_attachments(grpc: GRPCClient, k8s_hub_client: K8sClient) -> Iterator[list[str]]:
    """Attachments of the billed ExternalIP. One left by a failed check blocks the ExternalIP and the VM deletion."""
    attachments: list[str] = []
    try:
        yield attachments
    finally:
        for attachment_id in attachments:
            _teardown_ingress_record(
                {"label": "billing", "client": grpc, "attachment_id": attachment_id}, k8s_hub_client
            )


@pytest.fixture(scope="module")
def netris_billing(
    billing_collector: Callable[[], contextlib.AbstractContextManager[MeteringCollector]] | str,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    netris_vm_network: dict[str, Any],
    netris_external_path: dict[str, Any],
) -> Iterator[BackgroundJobs]:
    """The billing checks, each with a collector of its own, to run beside other tests.

    Its finalizer runs before those of the networks and the external path, so no check outlives what it uses.
    """
    if isinstance(billing_collector, str):
        with BackgroundJobs({}, skip_reason=billing_collector) as jobs:
            yield jobs
        return
    pool = netris_external_path["pool"]

    def external_ip_deletion() -> None:
        with billing_collector() as metering:
            billing.external_ip_bills_allocation_through_deletion(
                metering=metering, grpc=grpc, private_grpc=private_grpc, k8s_hub_client=k8s_hub_client, pool=pool
            )

    def external_ip_reattach() -> None:
        with (
            billing_collector() as metering,
            _billing_project(grpc) as project,
            _billing_external_ip(grpc, k8s_hub_client, pool, project) as external_ip,
            _billing_attachments(grpc, k8s_hub_client) as attachments,
        ):
            billing.external_ip_attach_detach_reattach(
                metering=metering,
                pool_id=pool["id"],
                external_ip=external_ip,
                ci1_uuid=netris_vm_network["vm_a1"]["id"],
                ci2_uuid=netris_vm_network["vm_a2"]["id"],
                attachments=attachments,
                grpc=grpc,
                private_grpc=private_grpc,
                k8s_hub_client=k8s_hub_client,
                ip_project=project,
            )

    def nat_gateway() -> None:
        # Network b: test_09 and test_13 hold the NATGateways of network a and of tenant2.
        with billing_collector() as metering:
            billing.nat_gateway_bills_allocation(
                metering=metering,
                grpc=grpc,
                k8s_hub_client=k8s_hub_client,
                virtual_network=netris_vm_network["network_b"]["vnet_name"],
                virtual_network_id=netris_vm_network["network_b"]["vnet_id"],
                pool=pool,
            )

    with BackgroundJobs(
        {
            _BILL_EXTERNAL_IP_DELETION: external_ip_deletion,
            _BILL_EXTERNAL_IP_REATTACH: external_ip_reattach,
            _BILL_NAT_GATEWAY: nat_gateway,
        }
    ) as jobs:
        yield jobs


def _drop_nat(client: GRPCClient, k8s_hub_client: K8sClient, network: dict[str, str]) -> None:
    """Delete the NATGateway of `network` and forget it, so the finalizer has nothing left to do."""
    teardown_nat(client, k8s_hub_client, network)
    network.pop("nat_id", None)


def _drop_nat_eip(client: GRPCClient, k8s_hub_client: K8sClient, network: dict[str, str]) -> None:
    """Release a recorded NAT allocation and forget its ID only after API and CR removal."""
    teardown_nat_eip(client, k8s_hub_client, network)
    network.pop("nat_eip_id", None)


@contextlib.contextmanager
def _selector_row_cleanup(actions: Sequence[Callable[[], None]]) -> Iterator[None]:
    """Attempt every ordered cleanup action, preserving body and cleanup errors together."""
    failures: list[BaseException] = []
    try:
        yield
    except BaseException as error:
        failures.append(error)
    for action in actions:
        try:
            action()
        except Exception as error:
            failures.append(error)
    if len(failures) == 1:
        raise failures[0]
    if failures:
        raise BaseExceptionGroup("Selector row and resource cleanup failures", failures)


def _identity(state: dict[str, Any]) -> str:
    return str(state["identity_file"])


def _ping(state: dict[str, Any], source: dict[str, str], target_ip: str) -> bool:
    return guest_ssh.ping(source["vm_namespace"], source["cr"], _identity(state), target_ip)


def _arping(state: dict[str, Any], source: dict[str, str], target_ip: str) -> bool:
    return guest_ssh.arping(source["vm_namespace"], source["cr"], _identity(state), target_ip)


def _tcp_state(state: dict[str, Any], source: dict[str, str], host: str, port: int) -> str:
    return guest_ssh.tcp_state(source["vm_namespace"], source["cr"], _identity(state), host, port)


def _tcp_state_once(state: dict[str, Any], source: dict[str, str], host: str, port: int) -> str:
    """One-shot probe: a transport error is a failure of the test setup, not a TCP result."""
    result = _tcp_state(state, source, host, port)
    if result == guest_ssh.TRANSPORT_ERROR:
        raise E2EFailure(
            Kind.TEST_SSH_FAILED,
            f"SSH from {source['name']} to run the TCP probe for {host}:{port} failed; this says nothing about TCP",
            ids={"ci_id": source["id"], "address": host},
        )
    return result


def _wait_tcp(
    state: dict[str, Any], source: dict[str, str], host: str, port: int, *, want_open: bool, retries: int, delay: int
) -> str:
    try:
        return poll_until(
            fn=lambda: _tcp_state(state, source, host, port),
            # A transport error is neither open nor closed: only refused or blocked proves a closed port.
            until=lambda value: value == "open" if want_open else value in ("refused", "blocked"),
            retries=retries,
            delay=delay,
            description=f"TCP {host}:{port} from {source['ip']} {'open' if want_open else 'not open'}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=source["id"],
        )
    except StuckState as exc:
        ids = {"ci_id": source["id"], "address": host}
        # A last value of transport-error means our own SSH kept failing, so the wait says nothing on the rules,
        # whichever direction it waited for.
        if guest_ssh.TRANSPORT_ERROR in exc.last_value:
            raise E2EFailure(Kind.TEST_SSH_FAILED, str(exc), ids=ids) from exc
        if not want_open:
            # Only refused or blocked ends this wait, so any other timeout means the traffic was still allowed.
            raise E2EFailure(Kind.ASSERTION, f"{exc} (the traffic was still allowed)", ids=ids) from exc
        kind, note = stack.traffic_kind_for_guest(source["vm_namespace"], source["cr"], _identity(state))(
            Kind.TRAFFIC_BLOCKED
        )
        raise E2EFailure(kind, str(exc) + note, ids=ids) from exc


def _assert_listener_alive(state: dict[str, Any], vm: dict[str, str], port: int) -> None:
    assert _tcp_state_once(state, vm, "127.0.0.1", port) == "open", (
        f"the listener on {vm['name']}:{port} is not running, so a closed result proves nothing"
    )


def _cluster_ips(k8s_virt_client: K8sClient) -> tuple[str, str]:
    """ClusterIPs of the cluster DNS and the kubernetes API service."""

    def cluster_ip(namespace: str, name: str) -> str:
        items = k8s_virt_client.list_json(resource="services", namespace=namespace).get("items", [])
        found = next((i["spec"]["clusterIP"] for i in items if i["metadata"]["name"] == name), "")
        if not found:
            pytest.fail(f"Service {namespace}/{name} was not found on the VM cluster, so cluster DNS cannot be checked")
        return found

    return cluster_ip("openshift-dns", "dns-default"), cluster_ip("default", "kubernetes")


def _assert_cluster_dns(state: dict[str, Any], vm: dict[str, str], dns_ip: str, api_ip: str) -> None:
    fail = "DHCP on the primary UDN did not hand out the cluster DNS, or the path to it failed; no NAT is involved."
    stack.poll_or_fail(
        hint=f"{vm['name']} was not given {dns_ip}. {fail}",
        fn=lambda: guest_ssh.dhcp_nameservers(vm["vm_namespace"], vm["cr"], _identity(state)),
        until=lambda servers: dns_ip in servers,
        retries=6,
        delay=10,
        description=f"cluster DNS {dns_ip} in the DHCP nameservers of {vm['name']}",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )
    stack.poll_or_fail(
        hint=f"{vm['name']} could not resolve kubernetes.default.svc.cluster.local at {dns_ip}. {fail}",
        fn=lambda: guest_ssh.dns_a_record(
            vm["vm_namespace"], vm["cr"], _identity(state), "kubernetes.default.svc.cluster.local", dns_ip
        ),
        until=lambda address: address == api_ip,
        retries=6,
        delay=10,
        description=f"cluster DNS answer from {vm['name']}",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _assert_reference_id(spec: dict[str, Any], field: str, expected_id: str) -> None:
    """Require canonical stored IDs under either supported protobuf JSON field spelling."""
    words = field.split("_")
    json_field = words[0] + "".join(word.title() for word in words[1:])
    reference = spec.get(field, spec.get(json_field, {}))
    assert reference.get("id") == expected_id, f"{field} did not resolve to {expected_id}"


def _create_nat(
    *,
    client: GRPCClient,
    k8s_hub_client: K8sClient,
    network: dict[str, str],
    pool: dict[str, Any],
    run_id: str,
    key: str,
) -> None:
    """Allocate an ExternalIP and bind a NATGateway to the VirtualNetwork; records every ID first."""
    assert not network.get("nat_id") and not network.get("nat_eip_id"), "Previous NAT resources still need cleanup"
    eip_name = f"netris-vm-nat-eip-{key}-{run_id}"
    eip_id = client.create_resource(
        "ExternalIP", data={"object": {"metadata": {"name": eip_name}, "spec": {"pool": {"id": pool["id"]}}}}
    )
    pool.setdefault("suite_eip_ids", set()).add(eip_id)
    network.update(nat_eip_id=eip_id, nat_eip_name=eip_name)
    with _diagnose(f"ExternalIP {eip_name} allocation"):
        network["nat_eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=network["nat_eip_cr"])
    # The NATGateway needs its ExternalIP ALLOCATED in the API too, not only in the CR.
    address = stack.wait_for_grpc_external_ip_allocated(client, eip_id)
    _assert_reference_id(client.get_external_ip(external_ip_id=eip_id)["object"]["spec"], "pool", pool["id"])
    assert ipaddress.IPv4Address(address) in ipaddress.IPv4Network(pool["cidr"]), (
        f"NAT ExternalIP {address} is outside the pool {pool['cidr']}"
    )

    nat_id = client.create_resource(
        "NATGateway",
        data={
            "object": {
                "metadata": {"name": f"netris-vm-nat-{key}-{run_id}"},
                "spec": {"virtual_network": {"id": network["vnet_id"]}, "external_ip": {"id": eip_id}},
            }
        },
    )
    network["nat_id"] = nat_id
    nat_cr = stack.poll_or_fail(
        hint=H,
        fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=nat_id, checked=False),
        until=bool,
        retries=30,
        delay=5,
        description=f"NATGateway CR for {network['vnet_name']} to appear",
        resource_kind=WaitResourceKind.NAT_GATEWAY,
        resource_id=nat_id,
    )
    spec = client.call(service=f"{PUBLIC_API}.NATGateways/Get", data={"id": nat_id})["object"]["spec"]
    _assert_reference_id(spec, "virtual_network", network["vnet_id"])
    _assert_reference_id(spec, "external_ip", eip_id)
    with _diagnose(f"NATGateway {nat_cr} readiness"):
        wait_for_nat_gateway_ready(k8s=k8s_hub_client, name=nat_cr)
    stack.poll_or_fail(
        hint=H,
        fn=lambda: (
            client.call(service=f"{PUBLIC_API}.NATGateways/Get", data={"id": nat_id})
            .get("object", {})
            .get("status", {})
            .get("state", "")
        ),
        until=lambda state: state in ("NAT_GATEWAY_STATE_READY", "Ready"),
        retries=30,
        delay=5,
        description=f"NATGateway {nat_id} API state READY",
        resource_kind=WaitResourceKind.NAT_GATEWAY,
        resource_id=nat_id,
    )


def _assert_no_egress_without_nat(state: dict[str, Any], vm: dict[str, str], who: str) -> None:
    """Without a NATGateway the VM must not reach the internet, or a later 200 proves nothing about NAT.

    A NATGateway deleted by the previous selector row leaves the API before the softgates stop translating, so
    this waits for two blocked attempts in a row instead of checking once. A transport failure is not counted as
    blocked: it resets the count, so a dead SSH path can never pass as blocked egress.
    """
    blocked_in_a_row = [0]
    last_status: list[int] = []
    # The latest attempt's transport error, or None when it returned an HTTP status.
    last_error: list[str | None] = [None]

    def probe() -> int:
        try:
            status = guest_ssh.curl_status_checked(vm["vm_namespace"], vm["cr"], _identity(state))
        except RuntimeError as exc:
            _LOG.warning("egress probe from %s VM %s did not run, retrying: %s", who, vm["ip"], exc)
            last_error[0] = str(exc)
            blocked_in_a_row[0] = 0
            return 0
        last_status[:] = [status]
        last_error[0] = None
        blocked_in_a_row[0] = blocked_in_a_row[0] + 1 if status != 200 else 0
        return blocked_in_a_row[0]

    description = f"{who} VM {vm['ip']} to have no egress to https://quay.io without a NATGateway"
    try:
        poll_until(
            fn=probe,
            until=lambda in_a_row: in_a_row >= 2,
            retries=12,
            delay=10,
            description=description,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm["id"],
        )
    except TimeoutError as exc:
        if last_error[0] is not None or not last_status:
            # No probe showed egress at the end: guest access, not traffic, kept this from being verified.
            raise E2EFailure(
                Kind.TEST_SSH_FAILED,
                f"{description} could not be verified: the latest egress probe did not run ({last_error[0]}). "
                f"Last HTTP result: {f'HTTP {last_status[0]}' if last_status else 'none'}.\n{exc}",
                ids={"ci_id": vm["id"], "address": vm["ip"]},
            ) from exc
        last = f"HTTP {last_status[0]}"
        raise E2EFailure(
            Kind.ASSERTION,
            f"{description} timed out (last result: {last}). Egress exists without NAT, so the NAT egress check "
            "would prove nothing. If the previous row deleted a NATGateway, the softgates still translate for it "
            f"after the API and CR are gone.\n{exc}",
            ids={"ci_id": vm["id"], "address": vm["ip"]},
        ) from exc


def _assert_nat_egress(state: dict[str, Any], vm: dict[str, str], who: str) -> None:
    stack.poll_or_fail(
        hint=(f"NATGateway READY only means Netris accepted the rule, not that traffic flows. {H}"),
        fn=lambda: guest_ssh.curl_status(vm["vm_namespace"], vm["cr"], _identity(state)),
        until=lambda status: status == 200,
        retries=12,
        delay=15,
        description=f"NAT egress from {who} VM {vm['ip']} to quay.io",
        kind=Kind.TRAFFIC_BLOCKED,
        ids={"ci_id": vm["id"], "address": vm["ip"]},
        refine_kind=stack.traffic_kind_for_guest(vm["vm_namespace"], vm["cr"], _identity(state)),
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _wait_external_ssh_stopped(
    *,
    state: dict[str, Any],
    vm: dict[str, str],
    address: str,
    description: str,
    ids: dict[str, str],
    host_key: str | None = None,
) -> None:
    """Wait until SSH to `vm` through `address` fails three times in a row.

    A removed DNAT keeps answering on the softgates for a while after the API and CR are gone, and one failed
    attempt can be a dropped packet on a path that still works, so a single failure does not prove the path closed.
    """
    identity_file = _identity(state)
    if host_key is None:
        host_key = guest_ssh.guest_host_key(vm["vm_namespace"], vm["cr"], identity_file)
    failed_in_a_row = [0]

    def attempt() -> int:
        try:
            guest_ssh.ssh_via_external_ip(address, identity_file, expected_host_key=host_key, timeout=10)
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired, OSError) as exc:
            reason, kind = guest_ssh.external_ssh_error(exc)
            if kind is not Kind.TRAFFIC_BLOCKED:
                # A rejected key or host key, or ssh failing to start, says nothing about the path: only a
                # network failure counts toward "stopped".
                raise E2EFailure(
                    kind, f"{description}: SSH through {address} could not test the path ({reason})", ids=ids
                ) from exc
            failed_in_a_row[0] += 1
            _LOG.info("SSH through %s failed (%s), %d in a row", address, reason, failed_in_a_row[0])
            return failed_in_a_row[0]
        failed_in_a_row[0] = 0
        return 0

    stack.poll_or_fail(
        hint="the traffic was still allowed: SSH through the ExternalIP still reached the VM.",
        fn=attempt,
        until=lambda in_a_row: in_a_row >= 3,
        retries=18,
        delay=10,
        description=description,
        # The wait ends when ssh keeps failing, so a timeout means the traffic was still allowed.
        kind=Kind.ASSERTION,
        ids=ids,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _attach_external_ip(
    *,
    client: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    external: dict[str, Any],
    vm: dict[str, str],
    label: str,
    run_id: str,
) -> dict[str, Any]:
    """Create an ExternalIP and attach it to `vm`; the record joins `external['ingress']` before any wait."""
    pool = external["pool"]
    eip_name = f"netris-vm-{label}-eip-{run_id}"
    eip_id = client.create_resource(
        "ExternalIP", data={"object": {"metadata": {"name": eip_name}, "spec": {"pool": {"id": pool["id"]}}}}
    )
    record: dict[str, Any] = {"label": label, "client": client, "eip_id": eip_id, "vm": vm}
    external["ingress"].append(record)
    pool.setdefault("suite_eip_ids", set()).add(eip_id)
    with _diagnose(f"ExternalIP {label} allocation"):
        record["eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=record["eip_cr"])
    # The attachment needs its ExternalIP ALLOCATED in the API too, not only in the CR.
    stack.wait_for_grpc_external_ip_allocated(client, eip_id)
    _assert_reference_id(client.get_external_ip(external_ip_id=eip_id)["object"]["spec"], "pool", pool["id"])
    attachment_id = client.create_resource(
        "ExternalIPAttachment",
        data={
            "object": {
                "metadata": {"name": f"netris-vm-{label}-attachment-{run_id}"},
                "spec": {"external_ip": {"id": eip_id}, "compute_instance": {"id": vm["id"]}},
            }
        },
    )
    record["attachment_id"] = attachment_id
    with _diagnose(f"ExternalIPAttachment {label} readiness"):
        record["attachment_cr"] = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=attachment_id)
        wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=record["attachment_cr"])
    stack.poll_or_fail(
        hint=H,
        fn=lambda: client.get_external_ip_attachment(attachment_id=attachment_id)["object"]["status"]["state"],
        until=lambda state: state == "EXTERNAL_IP_ATTACHMENT_STATE_READY",
        retries=30,
        delay=5,
        description=f"ExternalIPAttachment {attachment_id} API READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
        resource_id=attachment_id,
    )
    spec = client.get_external_ip_attachment(attachment_id=attachment_id)["object"]["spec"]
    _assert_reference_id(spec, "external_ip", eip_id)
    _assert_reference_id(spec, "compute_instance", vm["id"])
    record["address"] = stack.external_ip_address(client, eip_id)
    assert ipaddress.IPv4Address(record["address"]) in ipaddress.IPv4Network(pool["cidr"]), (
        f"ExternalIP {record['address']} is outside the pool {pool['cidr']}"
    )
    _wait_for_compute_instance_external_ip(
        client=client, vm=vm, expected_address=record["address"], external_ip=record["address"]
    )
    stack.wait_for_attribution(private_grpc=private_grpc, eip_id=eip_id, ci_id=vm["id"])
    return record


def _wait_for_compute_instance_external_ip(
    *, client: GRPCClient, vm: dict[str, str], expected_address: str, external_ip: str
) -> None:
    """Wait for the public ComputeInstance status to reflect its ExternalIP attachment state."""
    stack.poll_or_fail(
        hint=H,
        fn=lambda: (client.get_compute_instance(ci_id=vm["id"]).get("object", {}).get("status") or {}).get(
            "externalIpAddress", ""
        ),
        until=lambda address: address == expected_address,
        retries=30,
        delay=5,
        description=f"ComputeInstance {vm['id']} external IP status to become {expected_address or 'empty'}",
        kind=Kind.STUCK_STATE,
        ids={"ci_id": vm["id"], "external_ip": external_ip},
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _assert_external_ip_ssh(*, state: dict[str, Any], vm: dict[str, str], external_ip: str, description: str) -> None:
    """SSH to the ExternalIP with the host key read through the helper Pod: it proves the address reaches this VM."""
    identity_file = _identity(state)
    expected_host_key = guest_ssh.guest_host_key(vm["vm_namespace"], vm["cr"], identity_file)
    last_error: list[tuple[str, Kind]] = []

    def try_ssh() -> str:
        try:
            return guest_ssh.ssh_via_external_ip(
                external_ip, identity_file, expected_host_key=expected_host_key, timeout=10
            )
        except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired) as exc:
            last_error[:] = [guest_ssh.external_ssh_error(exc)]
            return ""

    try:
        poll_until(
            fn=try_ssh,
            until=bool,
            retries=12,
            delay=20,
            description=description,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm["id"],
        )
    except TimeoutError as exc:
        # The guest answered through the helper Pod above, so a timeout or refusal here is the path under test.
        detail, kind = last_error[0] if last_error else ("none", Kind.TRAFFIC_BLOCKED)
        note = ""
        if kind is Kind.TRAFFIC_BLOCKED:
            kind, note = stack.traffic_kind_for_guest(vm["vm_namespace"], vm["cr"], identity_file)(kind)
        raise E2EFailure(
            kind,
            f"{description} timed out (last error: {detail}). {H}{note}",
            ids={"ci_id": vm["id"], "address": external_ip},
        ) from exc


def _wait_gone(
    description: str,
    check: Callable[[], bool],
    *,
    client: GRPCClient,
    resource_kind: WaitResourceKind,
    resource_id: str,
    retries: int = 30,
    delay: int = 5,
) -> None:
    conformance = child_cleaner() is not None
    poll_until(
        fn=lambda: client.resource_absent(resource_kind, resource_id) if conformance else check(),
        until=bool,
        retries=retries,
        delay=delay,
        description=description,
        resource_kind=resource_kind,
        resource_id=resource_id,
    )
    finish(resource_kind, resource_id)


def _assert_auto_external_ip_lifecycle(
    *,
    tenant: dict[str, Any],
    network: dict[str, str],
    external: dict[str, Any],
    private_grpc: GRPCClient,
    cli: OsacCLI,
    client: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    run_id: str,
    label: str,
    instance_type: str,
    disk_image: str,
    storage_tier: str,
) -> None:
    """An auto-ExternalIP VM gets a pooled address with working ingress; deleting the VM collects all of it."""
    instances: list[dict[str, str]] = tenant["instances"]
    pool = external["pool"]
    vm_name = f"netris-vm-auto-{label}-{run_id}"
    try:
        vm = stack.create_vm(
            cli=cli,
            k8s_hub_client=k8s_hub_client,
            instances=instances,
            name=vm_name,
            network=network,
            sg_id=network["sg_id"],
            key_secret=tenant["key_secret"],
            vm_template=vm_template,
            instance_type=instance_type,
            disk_image=disk_image,
            storage_tier=storage_tier,
            external_ip_attachment=True,
        )
        stack.wait_for_vm(
            k8s_hub_client=k8s_hub_client, k8s_virt_client=k8s_virt_client, instance=vm, identity_file=_identity(tenant)
        )
        attachment = stack.poll_or_fail(
            hint=f"The pool must be READY before the VM is created. {H}",
            fn=lambda: stack.find_auto_attachment(client, vm["id"]),
            until=lambda value: value is not None,
            retries=60,
            delay=5,
            description=f"auto-created ExternalIPAttachment for {vm_name}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm["id"],
        )
        attachment_id = attachment["id"]
        eip_id = attachment.get("spec", {}).get("externalIp", {}).get("id", "")
        # Record before asserting, so broken garbage collection cannot leak these into the pool finalizer.
        assert track_automatic("ExternalIPAttachment", attachment, workload_id=vm["id"]), (
            "expected an ExternalIPAttachment owned by the workload controller"
        )
        record = {"label": f"auto-{label}", "client": client, "attachment_id": attachment_id}
        external["ingress"].append(record)
        assert eip_id, "Auto-created ExternalIPAttachment has no ExternalIP reference"
        auto_eip = None
        if child_cleaner() is not None:
            auto_eip = private_grpc.get_private_external_ip(external_ip_id=eip_id)["object"]
            assert track_automatic("ExternalIP", auto_eip, workload_id=vm["id"]), (
                "expected an ExternalIP owned by the workload controller"
            )
        record["eip_id"] = eip_id
        pool.setdefault("suite_eip_ids", set()).add(eip_id)
        with _diagnose(f"auto ExternalIPAttachment {attachment_id} readiness"):
            attachment_cr = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=attachment_id)
            wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=attachment_cr)
            eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
            wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr)
        address = stack.external_ip_address(client, eip_id)
        # The pool reference is immutable and is set when the allocation is reserved.
        if auto_eip is None:
            auto_eip = private_grpc.get_private_external_ip(external_ip_id=eip_id)["object"]
        _assert_auto_external_ip_pool(private_grpc, auto_eip, address)
        stack.wait_for_attribution(private_grpc=private_grpc, eip_id=eip_id, ci_id=vm["id"])
        _assert_external_ip_ssh(
            state=tenant, vm=vm, external_ip=address, description=f"SSH ingress through auto ExternalIP {address}"
        )

        stack.delete_vm(client=client, k8s_hub_client=k8s_hub_client, instance=vm)
        instances.remove(vm)
        wait_for_external_ip_attachment_deletion(k8s=k8s_hub_client, name=attachment_cr)
        _wait_gone(
            f"auto ExternalIPAttachment {attachment_id} garbage collection",
            lambda: attachment_id not in client.list_external_ip_attachment_ids(),
            client=client,
            resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
            resource_id=attachment_id,
        )
        wait_for_external_ip_deletion(k8s=k8s_hub_client, name=eip_cr)
        _wait_gone(
            f"auto ExternalIP {eip_id} garbage collection",
            lambda: eip_id not in client.list_external_ip_ids(),
            client=client,
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=eip_id,
        )
        external["ingress"].remove(record)
    finally:
        # create_vm records the instance before it waits, so find it even when create_vm raised.
        leftover = next((i for i in instances if i["name"] == vm_name), None)
        if leftover is not None:
            errors: list[str] = []

            def delete() -> None:
                stack.delete_vm(client=client, k8s_hub_client=k8s_hub_client, instance=leftover)
                instances.remove(leftover)

            _run_cleanup(errors, f"ComputeInstance {leftover['id']}", delete)
            _raise_cleanup_errors(errors)


def _assert_auto_external_ip_pool(private_grpc: GRPCClient, external_ip: dict[str, Any], address: str) -> None:
    reference = external_ip.get("spec", {}).get("pool")
    pool_id = reference.get("id") if isinstance(reference, dict) else None
    assert isinstance(pool_id, str) and pool_id and pool_id == pool_id.strip(), (
        f"auto ExternalIP {external_ip['id']} has no valid spec.pool.id"
    )
    pool = private_grpc.get_external_ip_pool(pool_id=pool_id)["object"]
    cidrs = pool.get("spec", {}).get("cidrs")
    assert isinstance(cidrs, list) and cidrs, f"ExternalIPPool {pool_id} has no CIDRs"
    networks = [ipaddress.IPv4Network(cidr) for cidr in cidrs]
    ip = ipaddress.IPv4Address(address)
    assert any(ip in network for network in networks), (
        f"auto ExternalIP {address} is outside its selected pool {pool_id} CIDRs {cidrs}"
    )


def _pool_external_ip_count(private_grpc: GRPCClient, pool_id: str, *, non_default: bool = False) -> int:
    filter_expr = f"this.spec.pool.id == {json.dumps(pool_id)}"
    if non_default:
        filter_expr += f' && this.metadata.labels["{_DEFAULT_LABEL}"] != "true"'
    return private_grpc.call(
        service=f"{PRIVATE_API}.ExternalIPs/List", data={"limit": 0, "filter": filter_expr}, emit_defaults=True
    )["total"]


def _assert_pool_accounting(pool: dict[str, Any], private_grpc: GRPCClient) -> None:
    """None of the suite's ExternalIPs is left, and the pool's `allocated` equals the live ExternalIPs on it.

    Check IDs even when an automatic allocation used another pool. The live
    count includes pending and deleting rows, which hold capacity until
    archival. Retry samples that straddle a capacity change on the shared pool.
    """
    left = [
        identity
        for identity in sorted(pool.get("suite_eip_ids", ()))
        if not private_grpc.resource_absent("ExternalIP", identity, api=PRIVATE_API)
    ]
    assert not left, f"ExternalIPs created by this suite still exist after deletion: {left}"
    pool_id = pool["id"]

    def sample() -> tuple[int, int] | None:
        before = private_grpc.get_external_ip_pool(pool_id=pool_id)["object"]
        live = _pool_external_ip_count(private_grpc, pool_id)
        after = private_grpc.get_external_ip_pool(pool_id=pool_id)["object"]
        if before["metadata"]["version"] != after["metadata"]["version"]:
            return None
        return int(after["status"].get("allocated", 0)), live

    stack.poll_or_fail(
        hint="The pool changed during sampling or its allocated capacity differs from its live ExternalIPs.",
        fn=sample,
        until=lambda counts: counts is not None and counts[0] == counts[1],
        retries=12,
        delay=5,
        description=f"ExternalIPPool {pool['id']} allocated equals its live ExternalIPs",
        kind=Kind.ASSERTION,
        ids={"pool_id": pool["id"]},
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool["id"],
    )


def _release_pool(pool: dict[str, Any], private_grpc: GRPCClient, k8s_hub_client: K8sClient) -> bool:
    """Delete an owned pool; return False when tenant default ExternalIPs hold it, so it cannot be deleted.

    Defaults are created by the platform for every tenant and belong to no test. Any other holder is a failure.
    """
    holders = _pool_external_ip_count(private_grpc, pool["id"])
    others = _pool_external_ip_count(private_grpc, pool["id"], non_default=True)
    assert not others, f"ExternalIPPool {pool['id']} is still held by {others} non-default ExternalIPs"
    if holders:
        _LOG.warning("ExternalIPPool %s is not deleted: it is still held by %d ExternalIPs", pool["id"], holders)
        return False
    _teardown_pool(pool, private_grpc, k8s_hub_client)
    return True


def _teardown_leaves_nothing(
    *,
    tenants: dict[str, dict[str, Any]],
    external: dict[str, Any],
    cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
) -> None:
    """Delete everything in dependency order; inside a stage the independent deletes run at the same time.

    A manual attachment blocks ComputeInstance deletion, so attachments and ExternalIPs go first. Each item leaves
    its state list as soon as its own delete succeeded, so a failure leaves exactly the undeleted rest to the
    fixture finalizers.
    """
    if stack.keep_resources():
        pytest.skip(f"{stack.KEEP_RESOURCES_ENV} is true: the resources stay for debugging")
    t1, t2 = tenants["t1"], tenants["t2"]
    tenant2_grpc = t2["grpc"]

    # 1. Attachments and manual ExternalIPs, across records.
    _delete_ingress_records(external, k8s_hub_client, None)

    # 2. VMs of both tenants.
    listed = [(client, list(instances)) for client, instances in _tenant_targets(tenants, grpc, "instances")]
    _delete_instances(targets=_tenant_targets(tenants, grpc, "instances"), k8s_hub_client=k8s_hub_client)
    for client, deleted in listed:
        remaining = [i["name"] for i in deleted if i["id"] in client.list_compute_instance_ids()]
        assert not remaining, f"ComputeInstances still listed after deletion: {remaining}"

    # 3. NATGateways, then the ExternalIPs they used.
    nat_ids = [(network.get("nat_id"), client) for network, client in _nat_targets(external, grpc, tenant2_grpc)]
    _delete_nat_gateways(external, grpc, tenant2_grpc, k8s_hub_client, None)
    _delete_nat_external_ips(external, grpc, tenant2_grpc, k8s_hub_client, None)
    for nat_id, client in nat_ids:
        assert nat_id not in nat_gateway_ids(client), f"NATGateway {nat_id} is still listed after deletion"

    # 4. Networks, each followed by the removal of its VM namespace on the VM cluster.
    namespaces = {
        network["vnet_id"]: vm["vm_namespace"]
        for network, vm in (
            (t1["network_a"], t1["vm_a1"]),
            (t1["network_b"], t1["vm_b1"]),
            (t2["network"], t2["vm_t2a"]),
        )
    }

    def namespace_gone(network: dict[str, str]) -> None:
        namespace = namespaces[network["vnet_id"]]
        poll_until(
            fn=lambda: k8s_virt_client.is_absent(resource="namespace", name=namespace),
            until=bool,
            retries=60,
            delay=5,
            description=f"VM namespace {namespace} removed with {network['vnet_name']}",
            resource_kind=WaitResourceKind.NAMESPACE,
            resource_id=namespace,
        )

    _delete_networks(
        targets=_tenant_targets(tenants, grpc, "networks"), k8s_hub_client=k8s_hub_client, after_delete=namespace_gone
    )

    # 5. Secrets and the DiskImage.
    _delete_secrets_and_images(tenants, cli=cli, grpc=grpc)

    # 6. The pool: the suite's addresses are back. An owned pool goes unless tenant default ExternalIPs hold it;
    # an adopted one stays.
    pool = external["pool"]
    _assert_pool_accounting(pool, private_grpc)
    if not pool.get("owned"):
        return
    _release_pool(pool, private_grpc, k8s_hub_client)
    external["pool"] = None


class TestVmaasNetworking:
    """Ordered connectivity, enforcement and ExternalIP flows for a CUDN EVPN VMaaS network class."""

    # Phase A: connectivity and isolation

    def test_00_l2_arping_same_subnet(self, netris_vm_network: dict[str, Any]) -> None:
        first = netris_vm_network["vm_a1"]
        second = netris_vm_network["vm_a2"]

        # Every guest check goes through the helper Pod: prove for each VM that it can log in, and say
        # which of Pod, TCP 22 and key failed if not.
        for key in ("vm_a1", "vm_a2", "vm_b1", "vm_r1"):
            vm = netris_vm_network[key]
            guest_ssh.assert_guest_login(vm["vm_namespace"], vm["cr"], _identity(netris_vm_network))

        for source, target in ((first, second), (second, first)):
            assert poll_until(
                fn=false_on_transport_error(partial(_arping, netris_vm_network, source, target["ip"]), _LOG.warning),
                until=bool,
                retries=5,
                delay=10,
                description=f"same-Subnet VMaaS ARP {source['ip']} to {target['ip']}",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=source["id"],
            )

    def test_01_l3_ping_same_subnet(self, netris_vm_network: dict[str, Any]) -> None:
        first = netris_vm_network["vm_a1"]
        second = netris_vm_network["vm_a2"]

        for source, target in ((first, second), (second, first)):
            assert poll_until(
                fn=false_on_transport_error(partial(_ping, netris_vm_network, source, target["ip"]), _LOG.warning),
                until=bool,
                retries=5,
                delay=10,
                description=f"same-Subnet VMaaS ICMP {source['ip']} to {target['ip']}",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=source["id"],
            )

    def test_02_l2_arping_cross_virtual_network_fails(self, netris_vm_network: dict[str, Any]) -> None:
        first = netris_vm_network["vm_a1"]
        other_network = netris_vm_network["vm_b1"]

        for source, target in ((first, other_network), (other_network, first)):
            assert not _arping(netris_vm_network, source, target["ip"]), (
                f"ARP from VM {source['ip']} to {target['ip']} in another VirtualNetwork succeeded unexpectedly"
            )

    def test_03_l3_ping_cross_virtual_network_fails(self, netris_vm_network: dict[str, Any]) -> None:
        first = netris_vm_network["vm_a1"]
        other_network = netris_vm_network["vm_b1"]

        for source, target in ((first, other_network), (other_network, first)):
            assert not _ping(netris_vm_network, source, target["ip"]), (
                f"ICMP from VM {source['ip']} to {target['ip']} in another VirtualNetwork succeeded unexpectedly"
            )

    # Phase B: DNS, SecurityGroup enforcement, tenant isolation

    def test_04_cluster_dns_from_ovn_dhcp(self, k8s_virt_client: K8sClient, netris_vm_network: dict[str, Any]) -> None:
        vm = netris_vm_network["vm_a1"]
        dns_ip, api_ip = _cluster_ips(k8s_virt_client)
        _assert_cluster_dns(netris_vm_network, vm, dns_ip, api_ip)
        stack.poll_or_fail(
            hint=f"{vm['name']} cannot resolve a public name through its system resolver; test_09 needs that.",
            fn=lambda: guest_ssh.resolves(vm["vm_namespace"], vm["cr"], _identity(netris_vm_network), "quay.io"),
            until=bool,
            retries=6,
            delay=10,
            description=f"system resolver of {vm['name']} resolving quay.io",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm["id"],
        )

    def test_05_security_group_tcp_ingress_allow_and_deny(self, netris_tcp_listeners: dict[str, Any]) -> None:
        state = netris_tcp_listeners
        a1, a2, r1 = state["vm_a1"], state["vm_a2"], state["vm_r1"]

        _wait_tcp(state, a1, r1["ip"], 8080, want_open=True, retries=12, delay=10)
        assert _tcp_state_once(state, a1, r1["ip"], 8081) in ("refused", "blocked"), (
            f"TCP 8081 from {a1['ip']} to {r1['ip']} succeeded although the restricted group allows only 22 and 8080"
        )
        _assert_listener_alive(state, r1, 8081)
        assert not _ping(state, a1, r1["ip"]), (
            f"ICMP from {a1['ip']} to {r1['ip']} succeeded although the restricted group has no all rule"
        )
        assert poll_until(
            fn=false_on_transport_error(partial(_ping, state, a1, a2["ip"]), _LOG.warning),
            until=bool,
            retries=5,
            delay=10,
            description=f"positive ICMP control from {a1['ip']} to {a2['ip']}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=a1["id"],
        )

    def test_06_security_group_rule_update_swaps_ingress(
        self, grpc: GRPCClient, netris_tcp_listeners: dict[str, Any]
    ) -> None:
        state = netris_tcp_listeners
        a1, r1 = state["vm_a1"], state["vm_r1"]
        restricted_id = state["network_a"]["restricted_sg_id"]

        grpc.update_security_group_rules(sg_id=restricted_id, ingress=[_TCP_22, _tcp(8081)], egress=[_ALL])
        wait_for_security_group_update(grpc=grpc, sg_id=restricted_id)

        _wait_tcp(state, a1, r1["ip"], 8081, want_open=True, retries=12, delay=5)
        _wait_tcp(state, a1, r1["ip"], 8080, want_open=False, retries=24, delay=5)
        _assert_listener_alive(state, r1, 8080)

    def test_07_security_group_tcp_egress_allow_and_deny(
        self, grpc: GRPCClient, netris_tcp_listeners: dict[str, Any]
    ) -> None:
        state = netris_tcp_listeners
        a1, r1 = state["vm_a1"], state["vm_r1"]
        network_a = state["network_a"]
        restricted_id = network_a["restricted_sg_id"]
        ingress = [_TCP_22, _tcp(8081)]

        def restore() -> None:
            grpc.update_security_group_rules(sg_id=restricted_id, ingress=ingress, egress=[_ALL])
            wait_for_security_group_update(grpc=grpc, sg_id=restricted_id)

        try:
            grpc.update_security_group_rules(
                sg_id=restricted_id, ingress=ingress, egress=[_tcp(8080, network_a["subnet_cidr"])]
            )
            wait_for_security_group_update(grpc=grpc, sg_id=restricted_id)
            _wait_tcp(state, r1, a1["ip"], 8080, want_open=True, retries=12, delay=5)
            _wait_tcp(state, r1, a1["ip"], 8081, want_open=False, retries=24, delay=5)
            _assert_listener_alive(state, a1, 8081)
        except BaseException:
            # A failed restore must not mask the failure that got us here.
            with contextlib.suppress(Exception):
                restore()
            raise
        restore()
        _wait_tcp(state, r1, a1["ip"], 8081, want_open=True, retries=12, delay=5)

    def test_08_cross_tenant_isolation(
        self, k8s_virt_client: K8sClient, netris_vm_network: dict[str, Any], netris_tenant2_network: dict[str, Any]
    ) -> None:
        a1, a2 = netris_vm_network["vm_a1"], netris_vm_network["vm_a2"]
        t2a = netris_tenant2_network["vm_t2a"]
        dns_ip, api_ip = _cluster_ips(k8s_virt_client)
        guest_ssh.assert_guest_login(t2a["vm_namespace"], t2a["cr"], _identity(netris_tenant2_network))

        # Controls first: tenant2's NIC works (cluster DNS answers) and tenant1's path works.
        stack.poll_or_fail(
            hint=f"tenant2 VM {t2a['name']} cannot reach the cluster DNS at {dns_ip}, so a block proves nothing.",
            fn=lambda: guest_ssh.dns_a_record(
                t2a["vm_namespace"],
                t2a["cr"],
                _identity(netris_tenant2_network),
                "kubernetes.default.svc.cluster.local",
                dns_ip,
            ),
            until=lambda address: address == api_ip,
            retries=6,
            delay=10,
            description=f"positive DNS control from tenant2 VM {t2a['ip']}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=t2a["id"],
        )
        assert poll_until(
            fn=false_on_transport_error(partial(_ping, netris_vm_network, a1, a2["ip"]), _LOG.warning),
            until=bool,
            retries=5,
            delay=10,
            description=f"positive ICMP control inside tenant1 from {a1['ip']} to {a2['ip']}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=a1["id"],
        )

        for source_state, source, target, direction in (
            (netris_vm_network, a1, t2a, "tenant1 to tenant2"),
            (netris_tenant2_network, t2a, a1, "tenant2 to tenant1"),
        ):
            assert not guest_ssh.arping(source["vm_namespace"], source["cr"], _identity(source_state), target["ip"]), (
                f"ARP {direction} ({source['ip']} to {target['ip']}) succeeded unexpectedly"
            )
            assert not guest_ssh.ping(source["vm_namespace"], source["cr"], _identity(source_state), target["ip"]), (
                f"ICMP {direction} ({source['ip']} to {target['ip']}) succeeded unexpectedly"
            )

    # Phase C: the external path. The routed pool is checked by the netris_external_path fixture.

    def test_09_nat_gateway_egress(
        self,
        grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        net_test_run_id: str,
        netris_vm_network: dict[str, Any],
        netris_external_path: dict[str, Any],
        netris_billing: BackgroundJobs,
    ) -> None:
        """A NATGateway on the tenant1 VirtualNetwork gives its VM internet egress, and none exists without it."""
        # These two use none of the VMs the next tests check; test_12d and test_12b read the results.
        netris_billing.start(_BILL_NAT_GATEWAY)
        netris_billing.start(_BILL_EXTERNAL_IP_DELETION)
        _assert_no_egress_without_nat(netris_vm_network, netris_vm_network["vm_a1"], "tenant1")
        _create_nat(
            client=grpc,
            k8s_hub_client=k8s_hub_client,
            network=netris_external_path["t1"],
            pool=netris_external_path["pool"],
            run_id=net_test_run_id,
            key="t1",
        )
        _assert_nat_egress(netris_vm_network, netris_vm_network["vm_a1"], "tenant1")

    def test_10_manual_external_ip_ingress(
        self,
        grpc: GRPCClient,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        net_test_run_id: str,
        netris_vm_network: dict[str, Any],
        netris_external_path: dict[str, Any],
    ) -> None:
        """SSH through a manually attached ExternalIP reaches the intended guest; the attachment stays for test_11."""
        vm = netris_vm_network["vm_a1"]
        record = _attach_external_ip(
            client=grpc,
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            external=netris_external_path,
            vm=vm,
            label="t1-a1",
            run_id=net_test_run_id,
        )
        _assert_external_ip_ssh(
            state=netris_vm_network,
            vm=vm,
            external_ip=record["address"],
            description=f"SSH ingress through manually attached ExternalIP {record['address']}",
        )
        record["ingress_proven"] = True

    def test_11_external_ip_attachment_delete_stops_ingress(
        self,
        grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        netris_vm_network: dict[str, Any],
        netris_external_path: dict[str, Any],
    ) -> None:
        vm = netris_vm_network["vm_a1"]
        record = next((r for r in netris_external_path["ingress"] if r["label"] == "t1-a1"), None)
        if record is None or not record.get("ingress_proven") or not record.get("attachment_cr"):
            pytest.fail(
                "test_10 did not prove SSH ingress through an attached ExternalIP on the first tenant1 VM, "
                "so there is no working path whose removal could be shown"
            )
        identity_file = _identity(netris_vm_network)
        # Positive control one step before the deny, on the same path.
        _assert_external_ip_ssh(
            state=netris_vm_network,
            vm=vm,
            external_ip=record["address"],
            description=f"SSH ingress through ExternalIP {record['address']} before the attachment is deleted",
        )
        host_key = guest_ssh.guest_host_key(vm["vm_namespace"], vm["cr"], identity_file)
        attachment_id = record["attachment_id"]

        grpc.delete_external_ip_attachment(attachment_id=attachment_id)
        wait_for_external_ip_attachment_deletion(k8s=k8s_hub_client, name=record["attachment_cr"])
        _wait_gone(
            f"ExternalIPAttachment {attachment_id} API deletion",
            lambda: attachment_id not in grpc.list_external_ip_attachment_ids(),
            client=grpc,
            resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
            resource_id=attachment_id,
        )
        record["attachment_id"] = ""
        _wait_for_compute_instance_external_ip(client=grpc, vm=vm, expected_address="", external_ip=record["address"])

        _wait_external_ssh_stopped(
            state=netris_vm_network,
            vm=vm,
            address=record["address"],
            host_key=host_key,
            description=f"SSH through ExternalIP {record['address']} stops after the attachment is deleted",
            ids={
                "ci_id": vm["id"],
                "attachment_id": attachment_id,
                "eip_id": record["eip_id"],
                "address": record["address"],
            },
        )

        eip_id = record["eip_id"]
        grpc.delete_external_ip(external_ip_id=eip_id)
        wait_for_external_ip_deletion(k8s=k8s_hub_client, name=record["eip_cr"])
        _wait_gone(
            f"ExternalIP {eip_id} API deletion",
            lambda: eip_id not in grpc.list_external_ip_ids(),
            client=grpc,
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=eip_id,
        )
        record["eip_id"] = ""
        netris_external_path["ingress"].remove(record)

    def test_12_automatic_external_ip_ingress_and_garbage_collection(
        self,
        cli: OsacCLI,
        grpc: GRPCClient,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        k8s_virt_client: K8sClient,
        vm_template: str,
        net_test_run_id: str,
        netris_vm_network: dict[str, Any],
        netris_external_path: dict[str, Any],
        netris_billing: BackgroundJobs,
        default_instance_type: str,
        default_disk_image: str,
        default_storage_tier: str,
    ) -> None:
        # Attaches to vm_a1 and vm_a2, so only after test_11 is done with them; test_12c reads the result.
        netris_billing.start(_BILL_EXTERNAL_IP_REATTACH)
        _assert_auto_external_ip_lifecycle(
            tenant=netris_vm_network,
            network=netris_vm_network["network_a"],
            external=netris_external_path,
            private_grpc=private_grpc,
            cli=cli,
            client=grpc,
            k8s_hub_client=k8s_hub_client,
            k8s_virt_client=k8s_virt_client,
            vm_template=vm_template,
            run_id=net_test_run_id,
            label="t1",
            instance_type=default_instance_type,
            disk_image=default_disk_image,
            storage_tier=default_storage_tier,
        )

    @pytest.mark.conformance_non_blocking
    def test_12d_nat_gateway_billing(self, netris_billing: BackgroundJobs) -> None:
        netris_billing.result(_BILL_NAT_GATEWAY)

    @pytest.mark.conformance_non_blocking
    def test_12b_external_ip_bills_allocation_through_deletion(self, netris_billing: BackgroundJobs) -> None:
        netris_billing.result(_BILL_EXTERNAL_IP_DELETION)

    @pytest.mark.conformance_non_blocking
    def test_12c_external_ip_attach_detach_reattach_billing(self, netris_billing: BackgroundJobs) -> None:
        netris_billing.result(_BILL_EXTERNAL_IP_REATTACH)

    def test_13_tenant2_nat_egress_and_ingress(
        self,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        net_test_run_id: str,
        netris_vm_network: dict[str, Any],
        netris_tenant2_network: dict[str, Any],
        netris_external_path: dict[str, Any],
    ) -> None:
        client = netris_tenant2_network["grpc"]
        vm = netris_tenant2_network["vm_t2a"]
        _assert_no_egress_without_nat(netris_tenant2_network, vm, "tenant2")
        _create_nat(
            client=client,
            k8s_hub_client=k8s_hub_client,
            network=netris_external_path["t2"],
            pool=netris_external_path["pool"],
            run_id=net_test_run_id,
            key="t2",
        )
        _assert_nat_egress(netris_tenant2_network, vm, "tenant2")
        record = _attach_external_ip(
            client=client,
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            external=netris_external_path,
            vm=vm,
            label="t2-t2a",
            run_id=net_test_run_id,
        )
        _assert_external_ip_ssh(
            state=netris_tenant2_network,
            vm=vm,
            external_ip=record["address"],
            description=f"SSH ingress through tenant2 ExternalIP {record['address']}",
        )
        record["ingress_proven"] = True

        # t2a now answers on its ExternalIP, so these negatives follow proof that the target is reachable.
        a1 = netris_vm_network["vm_a1"]
        assert not _ping(netris_vm_network, a1, vm["ip"]), (
            f"ICMP from tenant1 {a1['ip']} to tenant2 {vm['ip']} succeeded after NAT and ExternalIP were configured"
        )
        assert not _ping(netris_tenant2_network, vm, a1["ip"]), (
            f"ICMP from tenant2 {vm['ip']} to tenant1 {a1['ip']} succeeded after NAT and ExternalIP were configured"
        )

    # Phase D: one teardown test. It stays a test, so an assertion fails the job; a stopped run (-x) never
    # reaches it, and the fixture finalizers then clean what is left.

    def test_14_teardown_leaves_nothing(
        self,
        cli: OsacCLI,
        grpc: GRPCClient,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        k8s_virt_client: K8sClient,
        netris_tenants: dict[str, dict[str, Any]],
        netris_external_path: dict[str, Any],
        netris_billing: BackgroundJobs,
    ) -> None:
        netris_billing.wait()  # a run of selected tests can skip test_12c, whose job attaches to the VMs
        _teardown_leaves_nothing(
            tenants=netris_tenants,
            external=netris_external_path,
            cli=cli,
            grpc=grpc,
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            k8s_virt_client=k8s_virt_client,
        )
