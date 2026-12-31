from __future__ import annotations

import contextlib
from ipaddress import IPv4Address

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name, wait_for_cr, wait_for_deletion, wait_for_grpc_removal, wait_for_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = pytest.mark.sanity


def test_compute_instance_interfaces_match_vmi(
    cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
    networking_provisioning_enabled: bool,
) -> None:
    ci_id = cli.create_compute_instance(
        name=unique_name("e2e-ci-nic"), template=vm_template, network_attachments=[default_network_attachment]
    )
    ci_name: str | None = None

    def cleanup() -> None:
        cli.delete_compute_instance(uuid=ci_id)
        if ci_name is not None:
            wait_for_deletion(k8s=k8s_hub_client, name=ci_name)
        wait_for_grpc_removal(grpc=grpc, uuid=ci_id)

    try:
        ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
        wait_for_running(k8s=k8s_hub_client, name=ci_name)
        vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=ci_name)
        interface_name = "primary" if networking_provisioning_enabled else "default"

        def interfaces_match() -> bool:
            vmi = k8s_virt_client.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=ci_name)
            nic = next((i for i in vmi.get("status", {}).get("interfaces", []) if i.get("name") == interface_name), {})
            mac = nic.get("mac", "").lower()
            if not mac:
                return False
            vmi_ips = [*nic.get("ipAddresses", []), nic.get("ipAddress")]
            for client, api in ((private_grpc, PRIVATE_API), (grpc, PUBLIC_API)):
                response = client.call(service=f"{api}.ComputeInstances/Get", data={"id": ci_id}, timeout=10)
                entries = response["object"].get("status", {}).get("interfaces", [])
                if len(entries) != 1:
                    return False
                entry = entries[0]
                ip = entry.get("ipAddress")
                if entry.get("name") != interface_name or entry.get("macAddress") != mac or not ip or ip not in vmi_ips:
                    return False
                IPv4Address(ip)
            return True

        # The API reads above verify feedback persistence, not just the hub CR status.
        poll_until(
            fn=interfaces_match,
            until=bool,
            description=f"{ci_name} interface IP and MAC to match the VMI in private and public Fulfillment",
            retries=36,
            delay=5,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=ci_id,
        )
    except BaseException:
        with contextlib.suppress(Exception):
            cleanup()
        raise
    else:
        cleanup()
