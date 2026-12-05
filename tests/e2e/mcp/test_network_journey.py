from __future__ import annotations

import ipaddress
import subprocess
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core import failure_report
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    registered_ssh_key_secret,
    wait_for_external_ip_allocated,
    wait_for_external_ip_attachment_cr,
    wait_for_external_ip_attachment_ready,
    wait_for_external_ip_cr,
    wait_for_nat_gateway_cr,
    wait_for_nat_gateway_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, MCPToolError, safe_error_envelope
from tests.e2e.networking import cidrs
from tests.e2e.networking.teardown import (
    nat_gateway_ids,
    teardown_external_ip,
    teardown_external_ip_attachment,
    teardown_nat,
    teardown_sg,
    teardown_subnets,
    teardown_vnet,
    wait_owned_gone,
)
from tests.e2e.networking.vmaas import guest_ssh, stack

_TENANT_ANNOTATION = "osac.openshift.io/tenant"
_HINT = stack.EXTERNAL_PATH_HINT
_PUBLIC_SERVICES = {
    "virtual_network": "VirtualNetworks",
    "subnet": "Subnets",
    "security_group": "SecurityGroups",
    "external_ip": "ExternalIPs",
    "external_ip_attachment": "ExternalIPAttachments",
    "nat_gateway": "NATGateways",
}
_CR_RESOURCES = {
    "virtual_network": "virtualnetwork",
    "subnet": "subnet",
    "security_group": "securitygroup",
    "external_ip": "externalip",
    "external_ip_attachment": "externalipattachment",
    "nat_gateway": "natgateway",
}


def _generate_key(directory: Path) -> tuple[Path, Path]:
    private_key = directory / "id_ed25519"
    subprocess.run(
        ["ssh-keygen", "-t", "ed25519", "-f", str(private_key), "-N", "", "-C", "osac-mcp-network-e2e"],
        check=True,
        capture_output=True,
        text=True,
    )
    return private_key, private_key.with_suffix(".pub")


def _mcp_state(client: MCPClient, resource_type: str, resource_id: str) -> str:
    output = client.call_tool("get_resource", {"resource_type": resource_type, "id": resource_id})
    return str(output.get("resource", {}).get("state", ""))


def _wait_mcp_state(
    client: MCPClient, *, resource_type: str, resource_id: str, expected_state: str, resource_kind: WaitResourceKind
) -> None:
    stack.poll_or_fail(
        hint=_HINT,
        fn=lambda: _mcp_state(client, resource_type, resource_id),
        until=lambda state: state == expected_state,
        description=f"MCP {resource_type} {resource_id} to reach {expected_state}",
        kind=Kind.STUCK_STATE,
        resource_kind=resource_kind,
        resource_id=resource_id,
        retries=60,
        delay=5,
    )


def _public_object(grpc: GRPCClient, resource_type: str, resource_id: str) -> dict[str, Any]:
    service = _PUBLIC_SERVICES[resource_type]
    return grpc.call(service=f"{PUBLIC_API}.{service}/Get", data={"id": resource_id})["object"]


def _assert_resource_contract(
    *,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    resource_type: str,
    resource_id: str,
    cr_name: str,
    parent_resource_id: str | None = None,
) -> None:
    public_object = _public_object(grpc, resource_type, resource_id)
    public_metadata = public_object.get("metadata", {})
    public_tenant = str(public_metadata.get("tenant", ""))
    assert public_tenant, f"{resource_type} {resource_id} has no public tenant identity"
    cr = k8s_hub_client.get_json(resource=_CR_RESOURCES[resource_type], name=cr_name)
    annotations = cr.get("metadata", {}).get("annotations", {})
    assert annotations.get(_TENANT_ANNOTATION) == public_tenant, (
        f"{resource_type} {resource_id} CR tenant annotation does not match its public tenant"
    )
    if parent_resource_id is not None:
        assert public_object.get("spec", {}).get("virtualNetwork", {}).get("id") == parent_resource_id, (
            f"{resource_type} {resource_id} public record has the wrong parent VirtualNetwork"
        )


def _assert_tool_annotations(tools: dict[str, Any]) -> None:
    by_name = {tool["name"]: tool for tool in tools.get("tools", [])}
    for name in ("expose_network_resource", "delete_network_resource", "delete_compute_instance"):
        annotations = by_name[name].get("annotations", {})
        assert annotations.get("readOnlyHint") is False, f"{name} must not be read-only"
        assert annotations.get("destructiveHint") is True, f"{name} must advertise destructive behavior"
    create_annotations = by_name["create_network_resource"].get("annotations", {})
    assert create_annotations.get("destructiveHint") is False
    assert create_annotations.get("idempotentHint") is False


def _mcp_list_ids(client: MCPClient, resource_type: str, *, filter_expr: str) -> list[str]:
    output = client.call_tool(
        "list_resources", {"resource_type": resource_type, "filter": filter_expr, "page_size": 100}
    )
    return [str(item.get("id")) for item in output.get("items", [])]


def _assert_foreign_error(excinfo: pytest.ExceptionInfo[MCPToolError]) -> None:
    envelope = safe_error_envelope(excinfo.value)
    assert envelope.get("category") in {"authorization", "not_found"}
    assert envelope.get("grpc_code") in {"PermissionDenied", "NotFound"}
    assert envelope.get("retryable") is False


def _assert_mcp_not_found(client: MCPClient, resource_type: str, resource_id: str) -> None:
    with pytest.raises(MCPToolError) as excinfo:
        client.call_tool("get_resource", {"resource_type": resource_type, "id": resource_id})
    envelope = safe_error_envelope(excinfo.value)
    assert envelope.get("category") == "not_found"


def _assert_second_tenant_discovery_and_writes(
    *, tenant1: MCPClient, tenant2: MCPClient, network: dict[str, Any], run_id: str
) -> None:
    vnet_id = network["vnet_id"]
    id_filter = f'this.id == "{vnet_id}"'
    assert vnet_id not in _mcp_list_ids(tenant2, "virtual_network", filter_expr=id_filter)
    assert vnet_id in _mcp_list_ids(tenant1, "virtual_network", filter_expr=id_filter)

    with pytest.raises(MCPToolError) as excinfo:
        tenant2.call_tool("get_resource", {"resource_type": "virtual_network", "id": vnet_id})
    _assert_foreign_error(excinfo)

    foreign_subnet_name = f"mcp-foreign-subnet-{run_id}"
    with pytest.raises(MCPToolError) as excinfo:
        foreign_subnet = tenant2.call_tool(
            "create_network_resource",
            {
                "resource_type": "subnet",
                "name": foreign_subnet_name,
                "virtual_network_id": vnet_id,
                "ipv4_cidr": network["replacement_subnet_cidr"],
            },
        )
        network.setdefault("foreign_resources", []).append(("subnet", foreign_subnet["id"]))
    _assert_foreign_error(excinfo)
    name_filter = f'this.metadata.name == "{foreign_subnet_name}"'
    assert not _mcp_list_ids(tenant2, "subnet", filter_expr=name_filter)

    with pytest.raises(MCPToolError) as excinfo:
        tenant2.call_tool("delete_network_resource", {"resource_type": "virtual_network", "id": vnet_id})
    _assert_foreign_error(excinfo)
    assert _mcp_state(tenant1, "virtual_network", vnet_id) == "VIRTUAL_NETWORK_STATE_READY"


def _assert_foreign_exposure_and_delete(*, tenant1: MCPClient, tenant2: MCPClient, network: dict[str, Any]) -> None:
    ingress_eip_id = network["ingress_eip_id"]
    attachment_id = network["attachment_id"]
    with pytest.raises(MCPToolError) as excinfo:
        foreign_attachment = tenant2.call_tool(
            "expose_network_resource",
            {
                "resource_type": "external_ip_attachment",
                "name": "mcp-foreign-attachment",
                "external_ip_id": ingress_eip_id,
                "compute_instance_id": network["vm"]["id"],
            },
        )
        network.setdefault("foreign_resources", []).append(("external_ip_attachment", foreign_attachment["id"]))
    _assert_foreign_error(excinfo)
    with pytest.raises(MCPToolError) as excinfo:
        tenant2.call_tool("delete_network_resource", {"resource_type": "external_ip", "id": ingress_eip_id})
    _assert_foreign_error(excinfo)
    assert _mcp_state(tenant1, "external_ip_attachment", attachment_id) == ("EXTERNAL_IP_ATTACHMENT_STATE_READY")


def _assert_no_egress(network: dict[str, Any], description: str) -> None:
    vm = network["vm"]
    blocked_in_a_row = [0]
    last_status: list[int] = []
    last_error: list[str | None] = [None]

    def probe() -> int:
        try:
            status = guest_ssh.curl_status_checked(vm["vm_namespace"], vm["cr"], network["identity_file"])
        except RuntimeError as exc:
            last_error[0] = str(exc)
            blocked_in_a_row[0] = 0
            return 0
        last_status[:] = [status]
        last_error[0] = None
        blocked_in_a_row[0] = blocked_in_a_row[0] + 1 if status == 0 else 0
        return blocked_in_a_row[0]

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
            raise E2EFailure(
                Kind.TEST_SSH_FAILED,
                f"{description} could not be verified: {last_error[0] or 'no HTTP result'}",
                ids={"ci_id": vm["id"]},
            ) from exc
        raise E2EFailure(
            Kind.ASSERTION, f"{description}; last result was HTTP {last_status[0]}", ids={"ci_id": vm["id"]}
        ) from exc


def _assert_nat_egress(network: dict[str, Any]) -> None:
    vm = network["vm"]
    stack.poll_or_fail(
        hint=_HINT,
        fn=lambda: guest_ssh.curl_status(vm["vm_namespace"], vm["cr"], network["identity_file"]),
        until=lambda status: status == 200,
        retries=12,
        delay=15,
        description=f"NAT egress from VM {vm['ip']} to quay.io",
        kind=Kind.TRAFFIC_BLOCKED,
        ids={"ci_id": vm["id"]},
        refine_kind=stack.traffic_kind_for_guest(vm["vm_namespace"], vm["cr"], network["identity_file"]),
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _assert_external_ip_ssh(network: dict[str, Any], external_ip: str) -> None:
    vm = network["vm"]
    identity_file = network["identity_file"]
    expected_host_key = guest_ssh.guest_host_key(vm["vm_namespace"], vm["cr"], identity_file)
    last_error: list[tuple[str, Kind]] = []

    def attempt() -> str:
        try:
            return guest_ssh.ssh_via_external_ip(
                external_ip, identity_file, expected_host_key=expected_host_key, timeout=10
            )
        except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired) as exc:
            last_error[:] = [guest_ssh.external_ssh_error(exc)]
            return ""

    try:
        poll_until(
            fn=attempt,
            until=bool,
            retries=12,
            delay=20,
            description=f"SSH ingress through ExternalIP {external_ip}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm["id"],
        )
    except TimeoutError as exc:
        detail, kind = last_error[0] if last_error else ("none", Kind.TRAFFIC_BLOCKED)
        raise E2EFailure(
            kind,
            f"SSH ingress through ExternalIP {external_ip} timed out (last error: {detail}). {_HINT}",
            ids={"ci_id": vm["id"], "address": external_ip},
        ) from exc


def _wait_external_ssh_stopped(network: dict[str, Any], external_ip: str) -> None:
    vm = network["vm"]
    identity_file = network["identity_file"]
    host_key = guest_ssh.guest_host_key(vm["vm_namespace"], vm["cr"], identity_file)
    failed_in_a_row = [0]

    def attempt() -> int:
        try:
            guest_ssh.ssh_via_external_ip(external_ip, identity_file, expected_host_key=host_key, timeout=10)
        except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired) as exc:
            reason, kind = guest_ssh.external_ssh_error(exc)
            if kind is not Kind.TRAFFIC_BLOCKED:
                raise E2EFailure(
                    kind,
                    f"SSH through {external_ip} could not test removal ({reason})",
                    ids={"ci_id": vm["id"], "address": external_ip},
                ) from exc
            failed_in_a_row[0] += 1
            return failed_in_a_row[0]
        failed_in_a_row[0] = 0
        return 0

    try:
        poll_until(
            fn=attempt,
            until=lambda count: count >= 3,
            retries=12,
            delay=10,
            description=f"SSH through removed ExternalIPAttachment {external_ip} to stop",
            resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
            resource_id=network["attachment_id"],
        )
    except TimeoutError as exc:
        raise E2EFailure(
            Kind.ASSERTION,
            f"SSH through {external_ip} remained reachable after attachment removal",
            ids={"ci_id": vm["id"], "address": external_ip},
        ) from exc


def _wait_compute_instance_external_ip(grpc: GRPCClient, network: dict[str, Any], expected_address: str) -> None:
    vm = network["vm"]
    goal = "clear" if expected_address == "" else f"become {expected_address}"
    stack.poll_or_fail(
        hint=_HINT,
        fn=lambda: (grpc.get_compute_instance(ci_id=vm["id"]).get("object", {}).get("status") or {}).get(
            "externalIpAddress", ""
        ),
        until=lambda address: address == expected_address,
        description=f"ComputeInstance {vm['id']} public ExternalIP status to {goal}",
        kind=Kind.STUCK_STATE,
        ids={"ci_id": vm["id"]},
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm["id"],
    )


def _mcp_delete(client: MCPClient, tool: str, arguments: dict[str, Any], expected_id: str) -> None:
    output = client.call_tool(tool, arguments)
    assert output.get("id") == expected_id


_MCP_REMOVAL_SPECS = {
    "external_ip_attachment": (
        "list_external_ip_attachment_ids",
        "externalipattachment",
        "externalipattachment",
        WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
    ),
    "nat_gateway": ("", "natgateway", "natgateway", WaitResourceKind.NAT_GATEWAY),
    "external_ip": ("list_external_ip_ids", "externalip", "externalip", WaitResourceKind.EXTERNAL_IP),
    "subnet": ("list_subnet_ids", "subnets.osac.openshift.io", "subnet", WaitResourceKind.SUBNET),
    "security_group": (
        "list_security_group_ids",
        "securitygroups.osac.openshift.io",
        "securitygroup",
        WaitResourceKind.SECURITY_GROUP,
    ),
    "virtual_network": (
        "list_virtual_network_ids",
        "virtualnetwork",
        "virtualnetwork",
        WaitResourceKind.VIRTUAL_NETWORK,
    ),
}


def _wait_mcp_network_removal(
    *, grpc: GRPCClient, k8s_hub_client: K8sClient, resource_type: str, resource_id: str
) -> None:
    list_method, cr_resource, label_kind, resource_kind = _MCP_REMOVAL_SPECS[resource_type]

    def api_ids() -> list[str]:
        if resource_type == "nat_gateway":
            return nat_gateway_ids(grpc)
        return getattr(grpc, list_method)()

    wait_owned_gone(
        description=f"MCP-deleted {resource_type} {resource_id} gone",
        api_gone=lambda: resource_id not in api_ids(),
        cr_gone=lambda: k8s_hub_client.is_absent_by_label(
            resource=cr_resource, label=f"osac.openshift.io/{label_kind}-uuid={resource_id}"
        ),
        resource_kind=resource_kind,
        resource_id=resource_id,
    )


def _wait_mcp_compute_instance_removal(
    *, grpc: GRPCClient, k8s_hub_client: K8sClient, instance: dict[str, str]
) -> None:
    instance_filter = f'this.id == "{instance["id"]}"'

    def api_gone() -> bool:
        return not grpc.list_with_filter(service=f"{PUBLIC_API}.ComputeInstances/List", filter_expr=instance_filter)

    wait_owned_gone(
        description=f"MCP-deleted ComputeInstance {instance['id']} gone",
        api_gone=api_gone,
        cr_gone=lambda: k8s_hub_client.is_absent_by_label(
            resource="computeinstance", label=f"osac.openshift.io/computeinstance-uuid={instance['id']}"
        ),
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=instance["id"],
    )


def _wait_mcp_foreign_removal(client: MCPClient, resource_type: str, resource_id: str) -> None:
    resource_kind = _MCP_REMOVAL_SPECS[resource_type][3]
    id_filter = f'this.id == "{resource_id}"'
    stack.poll_or_fail(
        hint=_HINT,
        fn=lambda: resource_id not in _mcp_list_ids(client, resource_type, filter_expr=id_filter),
        until=lambda is_gone: is_gone,
        description=f"MCP foreign {resource_type} {resource_id} gone",
        kind=Kind.ASSERTION,
        resource_kind=resource_kind,
        resource_id=resource_id,
        retries=60,
        delay=5,
    )


def _cleanup_foreign_resource(client: MCPClient, resource_type: str, resource_id: str) -> None:
    _mcp_delete(client, "delete_network_resource", {"resource_type": resource_type, "id": resource_id}, resource_id)
    _wait_mcp_foreign_removal(client, resource_type, resource_id)


def _cleanup_stack(
    *, grpc: GRPCClient, k8s_hub_client: K8sClient, mcp_tenant2: MCPClient, network: dict[str, Any]
) -> None:
    errors: list[str] = []
    cleanup_steps: list[tuple[str, Callable[[], object]]] = []
    for resource_type, resource_id in reversed(network.get("foreign_resources", [])):
        cleanup_steps.append(
            (
                f"foreign {resource_type}",
                lambda resource_type=resource_type, resource_id=resource_id: _cleanup_foreign_resource(
                    mcp_tenant2, resource_type, resource_id
                ),
            )
        )
    if network.get("attachment_id"):
        cleanup_steps.append(
            (
                "ExternalIPAttachment",
                lambda: teardown_external_ip_attachment(grpc, k8s_hub_client, network["attachment_id"], "MCP journey"),
            )
        )
    if network.get("nat_id"):
        cleanup_steps.append(("NATGateway", lambda: teardown_nat(grpc, k8s_hub_client, network)))
    for key, label in (("ingress_eip_id", "ingress"), ("nat_eip_id", "NAT")):
        if network.get(key):
            cleanup_steps.append(
                (
                    f"{label} ExternalIP",
                    lambda key=key, label=label: teardown_external_ip(
                        grpc, k8s_hub_client, network[key], f"MCP journey {label}"
                    ),
                )
            )
    for index, instance in enumerate(network.get("instances", [])):
        cleanup_steps.append(
            (
                f"ComputeInstance {index + 1}",
                lambda instance=instance: stack.delete_vm(
                    client=grpc, k8s_hub_client=k8s_hub_client, instance=instance
                ),
            )
        )
    if network.get("vnet_id"):
        cleanup_steps.append(("SSH helpers", lambda: guest_ssh.remove_helpers_for(network["vnet_id"])))
    cleanup_steps.extend(
        [
            ("Subnets", lambda: teardown_subnets(grpc, k8s_hub_client, network)),
            ("SecurityGroup", lambda: teardown_sg(grpc, k8s_hub_client, network)),
            ("VirtualNetwork", lambda: teardown_vnet(grpc, k8s_hub_client, network)),
        ]
    )
    for label, cleanup in cleanup_steps:
        try:
            cleanup()
        except Exception as exc:
            errors.append(f"{label}: {type(exc).__name__}")
    if errors:
        raise RuntimeError("MCP network journey cleanup failed: " + "; ".join(errors))


@pytest.fixture(scope="module")
def mcp_network_stack(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    grpc: GRPCClient,
    jwt_tenant: str,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    mcp_tenant1: MCPClient,
    mcp_tenant2: MCPClient,
    mcp_external_pool: dict[str, object],
    vm_template: str,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
    test_run_id: str,
    tmp_path_factory: pytest.TempPathFactory,
) -> Iterator[dict[str, Any]]:
    if jwt_tenant != "tenant1":
        pytest.fail("Set OSAC_JWT_USERNAME to a tenant1 user for the MCP network journey")
    stack.require_host_tools()
    vn_cidr = stack.network_cidrs()[0]
    subnet_cidr = cidrs.subnet_cidr(vn_cidr, 1)
    replacement_cidr = cidrs.subnet_cidr(vn_cidr, 2)
    private_key, public_key_file = _generate_key(tmp_path_factory.mktemp(f"mcp-network-{test_run_id}"))
    identity_file = str(private_key)
    secret_name = f"mcp-network-key-{test_run_id}"
    instances: list[dict[str, str]] = []
    network: dict[str, Any] = {
        "identity_file": identity_file,
        "instances": instances,
        "pool": mcp_external_pool,
        "label": "mcp",
        "vn_cidr": vn_cidr,
        "subnet_cidr": subnet_cidr,
        "replacement_subnet_cidr": replacement_cidr,
    }
    started = time.time()
    setup_failure: BaseException | None = None
    stack.register_guest_snapshot("mcp-network-journey", instances, identity_file)
    try:
        with registered_ssh_key_secret(cli, public_key_file.read_text().strip(), secret_name) as key_secret:
            try:
                vnet = mcp_tenant1.call_tool(
                    "create_network_resource",
                    {"resource_type": "virtual_network", "name": f"mcp-vn-{test_run_id}", "ipv4_cidr": vn_cidr},
                )
                network.update(vnet_id=vnet["id"], vnet_name=f"mcp-vn-{test_run_id}")
                network["vnet_cr"] = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=vnet["id"])
                wait_for_virtual_network_ready(k8s=k8s_hub_client, name=network["vnet_cr"])
                _wait_mcp_state(
                    mcp_tenant1,
                    resource_type="virtual_network",
                    resource_id=vnet["id"],
                    expected_state="VIRTUAL_NETWORK_STATE_READY",
                    resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
                )

                subnet = mcp_tenant1.call_tool(
                    "create_network_resource",
                    {
                        "resource_type": "subnet",
                        "name": f"mcp-subnet-{test_run_id}",
                        "virtual_network_id": vnet["id"],
                        "ipv4_cidr": subnet_cidr,
                    },
                )
                network.update(sub_a_id=subnet["id"])
                network["sub_a_cr"] = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet["id"])
                wait_for_subnet_ready(k8s=k8s_hub_client, name=network["sub_a_cr"])
                _wait_mcp_state(
                    mcp_tenant1,
                    resource_type="subnet",
                    resource_id=subnet["id"],
                    expected_state="SUBNET_STATE_READY",
                    resource_kind=WaitResourceKind.SUBNET,
                )
                original_subnet = _public_object(grpc, "subnet", subnet["id"])
                network.update(
                    original_subnet_cidr=original_subnet["spec"]["ipv4Cidr"],
                    original_subnet_vnet_id=original_subnet["spec"]["virtualNetwork"]["id"],
                )

                security_group = mcp_tenant1.call_tool(
                    "create_network_resource",
                    {
                        "resource_type": "security_group",
                        "name": f"mcp-sg-{test_run_id}",
                        "virtual_network_id": vnet["id"],
                        "ingress_rules": [
                            {"protocol": "tcp", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"},
                            {"protocol": "all", "ipv4_cidr": "0.0.0.0/0"},
                        ],
                        "egress_rules": [{"protocol": "all", "ipv4_cidr": "0.0.0.0/0"}],
                    },
                )
                network.update(sg_id=security_group["id"])
                network["sg_cr"] = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=security_group["id"])
                wait_for_security_group_ready(k8s=k8s_hub_client, name=network["sg_cr"])
                _wait_mcp_state(
                    mcp_tenant1,
                    resource_type="security_group",
                    resource_id=security_group["id"],
                    expected_state="SECURITY_GROUP_STATE_READY",
                    resource_kind=WaitResourceKind.SECURITY_GROUP,
                )

                replacement = mcp_tenant1.call_tool(
                    "create_network_resource",
                    {
                        "resource_type": "subnet",
                        "name": f"mcp-replacement-subnet-{test_run_id}",
                        "virtual_network_id": vnet["id"],
                        "ipv4_cidr": replacement_cidr,
                    },
                )
                network.update(sub_b_id=replacement["id"])
                network["sub_b_cr"] = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=replacement["id"])
                wait_for_subnet_ready(k8s=k8s_hub_client, name=network["sub_b_cr"])
                _wait_mcp_state(
                    mcp_tenant1,
                    resource_type="subnet",
                    resource_id=replacement["id"],
                    expected_state="SUBNET_STATE_READY",
                    resource_kind=WaitResourceKind.SUBNET,
                )
                replacement_public = _public_object(grpc, "subnet", replacement["id"])
                assert replacement_public["spec"]["ipv4Cidr"] == replacement_cidr
                assert replacement_public["spec"]["virtualNetwork"]["id"] == vnet["id"]

                vm = stack.create_vm(
                    cli=cli,
                    k8s_hub_client=k8s_hub_client,
                    instances=instances,
                    name=f"mcp-network-vm-{test_run_id}",
                    network=network,
                    sg_id=security_group["id"],
                    key_secret=key_secret,
                    vm_template=vm_template,
                    instance_type=default_instance_type,
                    disk_image=default_disk_image,
                    storage_tier=default_storage_tier,
                )
                network["vm"] = vm
                stack.wait_for_vm(
                    k8s_hub_client=k8s_hub_client,
                    k8s_virt_client=k8s_virt_client,
                    instance=vm,
                    identity_file=identity_file,
                )
                yield network
            except GeneratorExit:
                raise
            except BaseException as exc:
                failure_report.capture_fixture_failure(request.config, exc, "fixture mcp_network_stack", started)
                setup_failure = exc
                raise
            finally:
                try:
                    _cleanup_stack(grpc=grpc, k8s_hub_client=k8s_hub_client, mcp_tenant2=mcp_tenant2, network=network)
                except Exception as cleanup_exc:
                    if setup_failure is None:
                        raise
                    failure_report.capture_fixture_failure(
                        request.config, cleanup_exc, "fixture mcp_network_stack cleanup", started
                    )
    except GeneratorExit:
        raise
    except BaseException as exc:
        if setup_failure is None:
            failure_report.capture_fixture_failure(request.config, exc, "fixture mcp_network_stack", started)
        raise
    finally:
        stack.unregister_guest_snapshot("mcp-network-journey")


def test_network_journey(
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    mcp_tenant1: MCPClient,
    mcp_tenant2: MCPClient,
    mcp_token_source_tenant1: Callable[[], str],
    mcp_url: str,
    mcp_ca_certificate: str,
    mcp_network_stack: dict[str, Any],
    test_run_id: str,
) -> None:
    network = mcp_network_stack
    _assert_tool_annotations(mcp_tenant1.list_tools())
    for resource_type, key, cr_key, parent_resource_id in (
        ("virtual_network", "vnet_id", "vnet_cr", None),
        ("subnet", "sub_a_id", "sub_a_cr", network["vnet_id"]),
        ("security_group", "sg_id", "sg_cr", network["vnet_id"]),
        ("subnet", "sub_b_id", "sub_b_cr", network["vnet_id"]),
    ):
        _assert_resource_contract(
            grpc=grpc,
            k8s_hub_client=k8s_hub_client,
            resource_type=resource_type,
            resource_id=network[key],
            cr_name=network[cr_key],
            parent_resource_id=parent_resource_id,
        )

    _assert_second_tenant_discovery_and_writes(
        tenant1=mcp_tenant1, tenant2=mcp_tenant2, network=network, run_id=test_run_id
    )
    old_subnet_id = network["sub_a_id"]
    replacement_subnet_id = network["sub_b_id"]
    assert _mcp_state(mcp_tenant1, "subnet", old_subnet_id) == "SUBNET_STATE_READY"
    assert _mcp_state(mcp_tenant1, "subnet", replacement_subnet_id) == "SUBNET_STATE_READY"

    ingress_eip = mcp_tenant1.call_tool(
        "expose_network_resource",
        {
            "resource_type": "external_ip",
            "name": f"mcp-ingress-eip-{test_run_id}",
            "external_ip_pool_id": network["pool"]["id"],
        },
    )
    network.update(ingress_eip_id=ingress_eip["id"])
    network["ingress_eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=ingress_eip["id"])
    wait_for_external_ip_allocated(k8s=k8s_hub_client, name=network["ingress_eip_cr"])
    _wait_mcp_state(
        mcp_tenant1,
        resource_type="external_ip",
        resource_id=ingress_eip["id"],
        expected_state="EXTERNAL_IP_STATE_ALLOCATED",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
    )

    attachment = mcp_tenant1.call_tool(
        "expose_network_resource",
        {
            "resource_type": "external_ip_attachment",
            "name": f"mcp-attachment-{test_run_id}",
            "external_ip_id": ingress_eip["id"],
            "compute_instance_id": network["vm"]["id"],
        },
    )
    network.update(attachment_id=attachment["id"])
    network["attachment_cr"] = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=attachment["id"])
    wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=network["attachment_cr"])
    _wait_mcp_state(
        mcp_tenant1,
        resource_type="external_ip_attachment",
        resource_id=attachment["id"],
        expected_state="EXTERNAL_IP_ATTACHMENT_STATE_READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
    )
    external_address = stack.external_ip_address(grpc, ingress_eip["id"])
    assert ipaddress.IPv4Address(external_address) in ipaddress.IPv4Network(network["pool"]["cidr"])
    _wait_compute_instance_external_ip(grpc, network, external_address)
    _assert_external_ip_ssh(network, external_address)
    _assert_foreign_exposure_and_delete(tenant1=mcp_tenant1, tenant2=mcp_tenant2, network=network)

    _assert_no_egress(network, f"VM {network['vm']['ip']} to have no egress before NATGateway")
    nat_eip = mcp_tenant1.call_tool(
        "expose_network_resource",
        {
            "resource_type": "external_ip",
            "name": f"mcp-nat-eip-{test_run_id}",
            "external_ip_pool_id": network["pool"]["id"],
        },
    )
    network.update(nat_eip_id=nat_eip["id"])
    network["nat_eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=nat_eip["id"])
    wait_for_external_ip_allocated(k8s=k8s_hub_client, name=network["nat_eip_cr"])
    _wait_mcp_state(
        mcp_tenant1,
        resource_type="external_ip",
        resource_id=nat_eip["id"],
        expected_state="EXTERNAL_IP_STATE_ALLOCATED",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
    )

    nat_gateway = mcp_tenant1.call_tool(
        "expose_network_resource",
        {
            "resource_type": "nat_gateway",
            "name": f"mcp-nat-{test_run_id}",
            "external_ip_id": nat_eip["id"],
            "virtual_network_id": network["vnet_id"],
        },
    )
    network.update(nat_id=nat_gateway["id"])
    network["nat_cr"] = wait_for_nat_gateway_cr(k8s=k8s_hub_client, uuid=nat_gateway["id"])
    wait_for_nat_gateway_ready(k8s=k8s_hub_client, name=network["nat_cr"])
    _wait_mcp_state(
        mcp_tenant1,
        resource_type="nat_gateway",
        resource_id=nat_gateway["id"],
        expected_state="NAT_GATEWAY_STATE_READY",
        resource_kind=WaitResourceKind.NAT_GATEWAY,
    )
    _assert_nat_egress(network)

    with MCPClient(
        endpoint=mcp_url,
        token_provider=mcp_token_source_tenant1,
        ca_certificate=mcp_ca_certificate,
        client_name="osac-e2e-mcp-later-session",
    ) as later_session:
        for resource_type, resource_id, expected_state in (
            ("virtual_network", network["vnet_id"], "VIRTUAL_NETWORK_STATE_READY"),
            ("subnet", old_subnet_id, "SUBNET_STATE_READY"),
            ("subnet", replacement_subnet_id, "SUBNET_STATE_READY"),
            ("security_group", network["sg_id"], "SECURITY_GROUP_STATE_READY"),
            ("external_ip", ingress_eip["id"], "EXTERNAL_IP_STATE_ALLOCATED"),
            ("external_ip_attachment", attachment["id"], "EXTERNAL_IP_ATTACHMENT_STATE_READY"),
            ("nat_gateway", nat_gateway["id"], "NAT_GATEWAY_STATE_READY"),
        ):
            assert _mcp_state(later_session, resource_type, resource_id) == expected_state

    _mcp_delete(
        mcp_tenant1,
        "delete_network_resource",
        {"resource_type": "external_ip_attachment", "id": attachment["id"]},
        attachment["id"],
    )
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="external_ip_attachment", resource_id=attachment["id"]
    )
    _assert_mcp_not_found(mcp_tenant1, "external_ip_attachment", attachment["id"])
    _wait_external_ssh_stopped(network, external_address)
    _wait_compute_instance_external_ip(grpc, network, "")

    _mcp_delete(
        mcp_tenant1,
        "delete_network_resource",
        {"resource_type": "nat_gateway", "id": nat_gateway["id"]},
        nat_gateway["id"],
    )
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="nat_gateway", resource_id=nat_gateway["id"]
    )
    _assert_mcp_not_found(mcp_tenant1, "nat_gateway", nat_gateway["id"])
    _assert_no_egress(network, f"VM {network['vm']['ip']} to lose egress after NATGateway removal")

    for key in ("ingress_eip_id", "nat_eip_id"):
        _mcp_delete(
            mcp_tenant1, "delete_network_resource", {"resource_type": "external_ip", "id": network[key]}, network[key]
        )
        _wait_mcp_network_removal(
            grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="external_ip", resource_id=network[key]
        )
        _assert_mcp_not_found(mcp_tenant1, "external_ip", network[key])

    _mcp_delete(mcp_tenant1, "delete_compute_instance", {"id": network["vm"]["id"]}, network["vm"]["id"])
    _wait_mcp_compute_instance_removal(grpc=grpc, k8s_hub_client=k8s_hub_client, instance=network["vm"])
    guest_ssh.remove_helpers_for(network["vnet_id"])

    original_subnet = _public_object(grpc, "subnet", old_subnet_id)
    assert original_subnet["spec"]["ipv4Cidr"] == network["original_subnet_cidr"]
    assert original_subnet["spec"]["virtualNetwork"]["id"] == network["original_subnet_vnet_id"]
    _mcp_delete(mcp_tenant1, "delete_network_resource", {"resource_type": "subnet", "id": old_subnet_id}, old_subnet_id)
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="subnet", resource_id=old_subnet_id
    )
    _assert_mcp_not_found(mcp_tenant1, "subnet", old_subnet_id)
    assert _mcp_state(mcp_tenant1, "subnet", replacement_subnet_id) == "SUBNET_STATE_READY"

    _mcp_delete(
        mcp_tenant1,
        "delete_network_resource",
        {"resource_type": "subnet", "id": replacement_subnet_id},
        replacement_subnet_id,
    )
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="subnet", resource_id=replacement_subnet_id
    )
    _assert_mcp_not_found(mcp_tenant1, "subnet", replacement_subnet_id)

    _mcp_delete(
        mcp_tenant1,
        "delete_network_resource",
        {"resource_type": "security_group", "id": network["sg_id"]},
        network["sg_id"],
    )
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="security_group", resource_id=network["sg_id"]
    )
    _assert_mcp_not_found(mcp_tenant1, "security_group", network["sg_id"])

    _mcp_delete(
        mcp_tenant1,
        "delete_network_resource",
        {"resource_type": "virtual_network", "id": network["vnet_id"]},
        network["vnet_id"],
    )
    _wait_mcp_network_removal(
        grpc=grpc, k8s_hub_client=k8s_hub_client, resource_type="virtual_network", resource_id=network["vnet_id"]
    )
    _assert_mcp_not_found(mcp_tenant1, "virtual_network", network["vnet_id"])
