"""OSAC-6110 catalog-to-VM lifecycle, migrated from the Ansible VMaaS suite."""

from __future__ import annotations

import ipaddress
import json
import re
import subprocess
from collections.abc import Callable, Iterator
from contextlib import ExitStack
from dataclasses import dataclass

import pytest

from tests.e2e.core.failures import Kind
from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    allocate_worker_subnet,
    assert_no_network_attachment,
    assert_no_network_jobs,
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_new_vmi,
    wait_for_provision,
    wait_for_restart,
    wait_for_running,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import run
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack
from tests.e2e.vmaas.compute_instance_helpers import next_restart_timestamp
from tests.e2e.vmaas.conftest import DEFAULT_DISK_IMAGE_SOURCE_REF
from tests.e2e.vmaas.networking_lifecycle_helpers import (
    delete_and_wait_for_security_group,
    delete_and_wait_for_subnet,
    delete_and_wait_for_virtual_network,
)

pytestmark = pytest.mark.regression

_GRPCURL_NOT_FOUND_EXIT_CODE = 64 + 5


@dataclass(frozen=True)
class LifecycleNetwork:
    cidr: str
    subnet_id: str
    security_group_id: str


@dataclass(frozen=True)
class LifecycleVM:
    compute_instance_id: str
    compute_instance_cr: str
    network: LifecycleNetwork
    guest_snapshot: dict[str, str]


def _assert_disabled_network(k8s: K8sClient, resource: str, name: str) -> None:
    condition = k8s.get_condition(resource=resource, name=name, condition_type="Ready")
    assert condition.get("status") == "True" and condition.get("reason") == "ProvisioningDisabled", condition
    assert_no_network_jobs(k8s=k8s, resource=resource, name=name, context=f"{resource}/{name} disabled mode")


def _wait_private_removal(grpc: GRPCClient, service: str, resource_id: str, kind: WaitResourceKind) -> None:
    def absent() -> bool:
        try:
            response = grpc.call(service=f"{PRIVATE_API}.{service}/Get", data={"id": resource_id})
        except subprocess.CalledProcessError as exc:
            if exc.returncode == _GRPCURL_NOT_FOUND_EXIT_CODE:
                return True
            raise
        assert response["object"]["id"] == resource_id
        return False

    stack.poll_or_fail(
        fn=absent,
        until=bool,
        description=f"{kind} {resource_id} removal",
        hint="Check the resource deletion and its references.",
        resource_kind=kind,
        resource_id=resource_id,
        kind=Kind.STUCK_STATE,
        retry_on_error=False,
    )


@pytest.fixture
def lifecycle_instance_type(private_cli: OsacCLI, cli: OsacCLI, private_grpc: GRPCClient) -> Iterator[str]:
    name = unique_name("lifecycle-it")
    instance_type_id = private_cli.create_instance_type(name=name, vcpus=1, memory_gib=2)
    try:
        description = stack.poll_or_fail(
            fn=lambda: cli.describe_instance_type(name=name),
            until=lambda output: re.search(r"(?m)^State:\s+ACTIVE\s*$", output) is not None,
            description=f"InstanceType {name} ACTIVE via CLI",
            hint="Check the public InstanceType state.",
            resource_kind=WaitResourceKind.INSTANCE_TYPE,
            resource_id=instance_type_id,
            kind=Kind.STUCK_STATE,
        )
        assert re.search(r"(?m)^Name:\s+" + re.escape(name) + r"\s*$", description)
        assert re.search(r"(?m)^vCPUs:\s+1\s*$", description)
        assert re.search(r"(?m)^Memory \(GiB\):\s+2\s*$", description)
        yield name
    finally:
        private_cli.delete_instance_type(name=name)
        _wait_private_removal(private_grpc, "InstanceTypes", instance_type_id, WaitResourceKind.INSTANCE_TYPE)


@pytest.fixture
def lifecycle_image(private_grpc: GRPCClient) -> Iterator[tuple[str, str]]:
    """Create a shared image for the catalog and remove it after use."""
    with ExitStack() as cleanup:
        image_name = unique_name("lifecycle-image")
        image_id = private_grpc.create_disk_image(
            name=image_name, source_ref=DEFAULT_DISK_IMAGE_SOURCE_REF, api=PRIVATE_API
        )

        def delete_image() -> None:
            private_grpc.delete_disk_image(disk_image_id=image_id, api=PRIVATE_API)
            _wait_private_removal(private_grpc, "DiskImages", image_id, WaitResourceKind.DISK_IMAGE)

        cleanup.callback(delete_image)
        stack.poll_or_fail(
            fn=lambda: (
                private_grpc.call(service=f"{PRIVATE_API}.DiskImages/Get", data={"id": image_id})["object"]
                .get("spec", {})
                .get("lifecycle", "")
            ),
            until=lambda state: state == "DISK_IMAGE_LIFECYCLE_AVAILABLE",
            description=f"DiskImage {image_name} AVAILABLE",
            hint="Check the test DiskImage lifecycle.",
            resource_kind=WaitResourceKind.DISK_IMAGE,
            resource_id=image_id,
            kind=Kind.STUCK_STATE,
        )
        image = private_grpc.call(service=f"{PRIVATE_API}.DiskImages/Get", data={"id": image_id})["object"]
        assert image["spec"]["guestOsFamily"] == "GUEST_OS_FAMILY_LINUX"
        yield image_name, image_id


@pytest.fixture
def lifecycle_network(
    grpc: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient, networking_provisioning_enabled: bool
) -> Iterator[LifecycleNetwork]:
    """Create the VM's network dependencies and remove them in reverse order."""
    if networking_provisioning_enabled:
        pytest.fail("OSAC-6110 requires provider networking to be disabled")
    existing_networks = []
    offset = 0
    while True:
        page = private_grpc.call(service=f"{PRIVATE_API}.VirtualNetworks/List", data={"offset": offset, "limit": 100})
        items = page.get("items", [])
        existing_networks.extend(
            ipaddress.ip_network(item["spec"]["ipv4Cidr"]) for item in items if item.get("spec", {}).get("ipv4Cidr")
        )
        offset += len(items)
        if not items or offset >= int(page.get("total", len(items))):
            break
    while True:
        network = allocate_worker_subnet()
        if not any(network.overlaps(existing) for existing in existing_networks if existing.version == 4):
            break
    with ExitStack() as cleanup:
        vn_id = grpc.create_virtual_network(name=unique_name("lifecycle-vn"), ipv4_cidr=str(network))
        vn_cr: str | None = None
        cleanup.callback(lambda: delete_and_wait_for_virtual_network(grpc, k8s_hub_client, vn_id, vn_cr))
        vn_cr = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=vn_id)
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=vn_cr)
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=vn_id)
        _assert_disabled_network(k8s_hub_client, "virtualnetwork", vn_cr)
        assert grpc.get_virtual_network(vn_id=vn_id)["object"]["spec"]["ipv4Cidr"] == str(network)

        subnet_id = grpc.create_subnet(
            name=unique_name("lifecycle-subnet"), virtual_network=vn_id, ipv4_cidr=str(network)
        )
        subnet_cr: str | None = None
        cleanup.callback(lambda: delete_and_wait_for_subnet(grpc, k8s_hub_client, subnet_id, subnet_cr))
        subnet_cr = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_id)
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_cr)
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)
        _assert_disabled_network(k8s_hub_client, "subnets.osac.openshift.io", subnet_cr)
        subnet_spec = grpc.get_subnet(subnet_id=subnet_id)["object"]["spec"]
        assert subnet_spec["virtualNetwork"]["id"] == vn_id
        assert subnet_spec["ipv4Cidr"] == str(network)

        sg_id = grpc.create_security_group_with_rules(
            name=unique_name("lifecycle-sg"),
            virtual_network=vn_id,
            ingress=[
                {"protocol": "PROTOCOL_TCP", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"},
                {"protocol": "PROTOCOL_ICMP", "ipv4_cidr": "0.0.0.0/0"},
            ],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
        )
        sg_cr: str | None = None
        cleanup.callback(lambda: delete_and_wait_for_security_group(grpc, k8s_hub_client, sg_id, sg_cr))
        sg_cr = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=sg_id)
        wait_for_security_group_ready(k8s=k8s_hub_client, name=sg_cr)
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=sg_id)
        _assert_disabled_network(k8s_hub_client, "securitygroups.osac.openshift.io", sg_cr)
        sg_spec = grpc.get_security_group(sg_id=sg_id)["object"]["spec"]
        assert sg_spec["virtualNetwork"]["id"] == vn_id
        assert sg_spec["ingress"] == [
            {"protocol": "PROTOCOL_TCP", "portFrom": 22, "portTo": 22, "ipv4Cidr": "0.0.0.0/0"},
            {"protocol": "PROTOCOL_ICMP", "ipv4Cidr": "0.0.0.0/0"},
        ]
        assert sg_spec["egress"] == [{"protocol": "PROTOCOL_ALL", "ipv4Cidr": "0.0.0.0/0"}]
        yield LifecycleNetwork(cidr=str(network), subnet_id=subnet_id, security_group_id=sg_id)


@pytest.fixture
def lifecycle_catalog(
    grpc: GRPCClient,
    cli: OsacCLI,
    private_grpc: GRPCClient,
    vm_template: str,
    lifecycle_instance_type: str,
    default_storage_tier: str,
    lifecycle_image: tuple[str, str],
) -> Iterator[str]:
    """Publish the catalog item and remove it before its image is deleted."""
    image_name, image_id = lifecycle_image
    fields = {
        "boot_disk": {
            "storage_tier": {"editable": {"default_value": {"name": default_storage_tier}}},
            "size_gib": {"editable": {"default_value": 10}},
        },
        "disk_image": {"editable": {"default_value": {"name": image_name, "tenant": "shared"}}},
        "instance_type": {"editable": {"default_value": {"name": lifecycle_instance_type, "tenant": "shared"}}},
        "network_attachments": {"editable": {}},
        "run_strategy": {"editable": {}},
    }
    catalog_id = private_grpc.create_compute_instance_catalog_item(
        name=unique_name("lifecycle-catalog"), template=vm_template, published=True, fields=fields, api=PRIVATE_API
    )
    try:
        catalog = grpc.get_compute_instance_catalog_item(catalog_item_id=catalog_id)["object"]
        assert catalog["published"] is True
        assert catalog["fields"]["bootDisk"]["sizeGib"]["editable"]["defaultValue"] == 10
        image_ref = catalog["fields"]["diskImage"]["editable"]["defaultValue"]
        assert image_ref.get("id") == image_id or image_ref.get("name") == image_name
        listed = json.loads(cli._run("get", "computeinstancecatalogitem", catalog_id, "-o", "json"))
        if isinstance(listed, dict):
            listed = [listed]
        assert any(item["id"] == catalog_id and item.get("published") is True for item in listed)
        yield catalog_id
    finally:
        private_grpc.delete_compute_instance_catalog_item(catalog_item_id=catalog_id, api=PRIVATE_API)
        _wait_private_removal(
            private_grpc, "ComputeInstanceCatalogItems", catalog_id, WaitResourceKind.COMPUTE_INSTANCE_CATALOG_ITEM
        )


@pytest.fixture
def lifecycle_vm(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    lifecycle_network: LifecycleNetwork,
    lifecycle_catalog: str,
) -> Iterator[LifecycleVM]:
    """Create the VM and register its snapshot and teardown."""
    guests: list[dict[str, str]] = []
    snapshot_name = unique_name("lifecycle-guest")
    stack.register_guest_snapshot(snapshot_name, guests, identity_file=None)

    with ExitStack() as cleanup:
        cleanup.callback(stack.unregister_guest_snapshot, snapshot_name)
        ci_id = cli.create_compute_instance_with_catalog_item(
            catalog_item=lifecycle_catalog,
            name=unique_name("lifecycle-vm"),
            subnet=lifecycle_network.subnet_id,
            security_groups=[lifecycle_network.security_group_id],
        )
        ci_cr: str | None = None

        def delete_vm() -> None:
            cli.delete_compute_instance(uuid=ci_id)
            if ci_cr is not None:
                wait_for_deletion(k8s=k8s_hub_client, name=ci_cr)
            wait_for_grpc_removal(grpc=grpc, uuid=ci_id)

        cleanup.callback(delete_vm)
        ci_cr = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
        guest_snapshot = {"name": ci_id, "cr": ci_cr, "vm_namespace": ""}
        guests.append(guest_snapshot)
        yield LifecycleVM(
            compute_instance_id=ci_id,
            compute_instance_cr=ci_cr,
            network=lifecycle_network,
            guest_snapshot=guest_snapshot,
        )


def _wait_for_api_state(grpc: GRPCClient, ci_id: str, state: str) -> None:
    stack.poll_or_fail(
        fn=lambda: grpc.get_compute_instance(ci_id=ci_id)["object"].get("status", {}).get("state", ""),
        until=lambda actual: actual == state,
        description=f"ComputeInstance {ci_id} to reach {state}",
        hint="Check the ComputeInstance and its VM reconciliation.",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=ci_id,
        kind=Kind.STUCK_STATE,
    )


def _wait_for_cli_state(cli: OsacCLI, ci_id: str, state: str) -> None:
    stack.poll_or_fail(
        fn=lambda: json.loads(cli._run("get", "computeinstance", ci_id, "-o", "json"))["status"].get("state", ""),
        until=lambda actual: actual == state,
        description=f"ComputeInstance {ci_id} CLI state {state}",
        hint="Check the ComputeInstance status shown by the CLI.",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=ci_id,
        kind=Kind.STUCK_STATE,
    )


def test_catalog_vm_stop_start_restart_and_delete(
    lifecycle_vm: LifecycleVM,
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    compute_instance_spec_editor: Callable[[dict[str, object]], None],
) -> None:
    ci_id, cr = lifecycle_vm.compute_instance_id, lifecycle_vm.compute_instance_cr
    wait_for_provision(k8s=k8s_hub_client, name=cr)
    wait_for_running(k8s=k8s_hub_client, name=cr)
    _wait_for_api_state(grpc, ci_id, "COMPUTE_INSTANCE_STATE_RUNNING")
    _wait_for_cli_state(cli, ci_id, "COMPUTE_INSTANCE_STATE_RUNNING")
    vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=cr)
    assert vm_namespace
    lifecycle_vm.guest_snapshot["vm_namespace"] = vm_namespace

    obj = grpc.get_compute_instance(ci_id=ci_id)["object"]
    attachments = obj["spec"]["networkAttachments"]
    assert len(attachments) == 1
    attachment = attachments[0]
    assert attachment["subnet"]["id"] == lifecycle_vm.network.subnet_id
    assert [item["id"] for item in attachment["securityGroups"]] == [lifecycle_vm.network.security_group_id]
    network_ready = k8s_hub_client.get_condition(resource="computeinstance", name=cr, condition_type="NetworkReady")
    assert network_ready.get("status") == "True" and network_ready.get("reason") == "ProvisioningDisabled"
    assert_no_network_attachment(k8s=k8s_hub_client, target_kind="ComputeInstance", target_id=ci_id)

    def compute_instance_default_ip() -> str:
        compute_instance = grpc.get_compute_instance(ci_id=ci_id)["object"]
        interfaces = compute_instance.get("status", {}).get("interfaces", [])
        return next((item.get("ipAddress") for item in interfaces if item.get("name") == "default"), None) or ""

    guest_ip = stack.poll_or_fail(
        fn=compute_instance_default_ip,
        until=bool,
        description=f"ComputeInstance {ci_id} internal IP",
        hint="Check the VM guest agent and OSAC status feedback.",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=ci_id,
        kind=Kind.STUCK_STATE,
    )
    kubectl = k8s_virt_client.base_args()
    network_resources = run(*kubectl, "api-resources", "--api-group=config.openshift.io", "-o", "name")
    if any(resource == "networks.config.openshift.io" for resource in network_resources.splitlines()):
        network_config = json.loads(run(*kubectl, "get", "network.config/cluster", "-o", "json"))
        pod_cidrs = [item["cidr"] for item in network_config["status"]["clusterNetwork"]]
    else:
        nodes = json.loads(run(*kubectl, "get", "nodes", "-o", "json"))
        pod_cidrs = [cidr for node in nodes["items"] for cidr in node["spec"].get("podCIDRs", [])]
    networks = [ipaddress.ip_network(cidr) for cidr in pod_cidrs]
    assert any(ipaddress.ip_address(guest_ip) in network for network in networks)

    def default_interface_ip() -> str:
        vmi = k8s_virt_client.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=cr)
        interfaces = vmi.get("status", {}).get("interfaces", [])
        return next((item.get("ipAddress", "") for item in interfaces if item.get("name") == "default"), "")

    assert ipaddress.ip_address(guest_ip).version == 4
    stack.poll_or_fail(
        fn=default_interface_ip,
        until=lambda address: address == guest_ip,
        description=f"{cr} default VMI interface IP matches the API",
        hint="Check the VMI default interface and ComputeInstance IP reporting.",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=cr,
        kind=Kind.STUCK_STATE,
    )

    for strategy, expected in (("Halted", "STOPPED"), ("Always", "RUNNING")):
        compute_instance_spec_editor({"run_strategy": strategy})
        cli.edit_compute_instance(uuid=ci_id)
        _wait_for_api_state(grpc, ci_id, f"COMPUTE_INSTANCE_STATE_{expected}")
        _wait_for_cli_state(cli, ci_id, f"COMPUTE_INSTANCE_STATE_{expected}")
        if strategy == "Halted":
            stack.poll_or_fail(
                fn=lambda: k8s_virt_client.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=cr),
                until=lambda vmi: not vmi,
                description=f"{cr} VMI removal after stop",
                hint="Check the halted VM and its VMI.",
                resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
                resource_id=cr,
                kind=Kind.STUCK_STATE,
            )

            compute_instance_spec_editor({"restart_requested_at": next_restart_timestamp("")})
            with pytest.raises(subprocess.CalledProcessError) as rejected_restart:
                cli.edit_compute_instance(uuid=ci_id)
            assert rejected_restart.value.returncode == 1
            assert (
                "cannot request a restart when the stored or requested run strategy is HALTED"
                in rejected_restart.value.stderr
            )

            stopped_instance = grpc.get_compute_instance(ci_id=ci_id)["object"]
            stopped_status = stopped_instance["status"]
            assert stopped_status["state"] == "COMPUTE_INSTANCE_STATE_STOPPED"
            assert stopped_instance["spec"].get("restartRequestedAt") is None
            assert stopped_status.get("lastRestartedAt") is None
            for condition in stopped_status.get("conditions", []):
                if condition["type"] == "COMPUTE_INSTANCE_CONDITION_TYPE_RESTART_IN_PROGRESS":
                    assert condition["status"] == "CONDITION_STATUS_FALSE"

    previous_vmi = k8s_virt_client.get_vmi_creation_timestamp(vmi_namespace=vm_namespace, compute_instance_name=cr)
    assert previous_vmi
    previous_restart = k8s_hub_client.get_compute_instance_last_restarted_at(name=cr)
    restart_at = next_restart_timestamp(previous_restart)
    compute_instance_spec_editor({"restart_requested_at": restart_at})
    cli.edit_compute_instance(uuid=ci_id)
    wait_for_restart(k8s=k8s_hub_client, name=cr, initial=previous_restart, restart_ts=restart_at)
    new_vmi = wait_for_new_vmi(
        k8s=k8s_virt_client, vmi_namespace=vm_namespace, compute_instance_name=cr, initial_timestamp=previous_vmi
    )
    assert new_vmi > previous_vmi
    stack.poll_or_fail(
        fn=lambda: k8s_virt_client.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=cr),
        until=lambda vmi: (
            vmi.get("metadata", {}).get("creationTimestamp") == new_vmi
            and vmi.get("status", {}).get("phase") == "Running"
        ),
        description=f"{cr} replacement VMI Running",
        hint="Check the replacement VMI and its pod.",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=cr,
        kind=Kind.STUCK_STATE,
    )
    _wait_for_api_state(grpc, ci_id, "COMPUTE_INSTANCE_STATE_RUNNING")
    _wait_for_cli_state(cli, ci_id, "COMPUTE_INSTANCE_STATE_RUNNING")
