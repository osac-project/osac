from __future__ import annotations

import ipaddress
import json
import os
import subprocess
import sys
import time
from collections.abc import Callable, Iterator
from typing import Any

import pytest

from tests.e2e.caas.sanity.test_cluster_create import (
    _assert_cluster_deleted,
    _assert_teardown_gate_closed_before_delete,
    _ClusterOrderTeardownWatch,
    _worker_agent_identities,
    assert_cluster_available,
)
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_order_cr,
    wait_for_external_ip_allocated,
    wait_for_external_ip_cr,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_nat_gateway_ready,
    wait_for_security_group_cr,
    wait_for_subnet_cr,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.teardown import teardown_nat, teardown_nat_eip, teardown_sg, teardown_subnets, teardown_vnet
from tests.e2e.networking.vmaas.stack import wait_for_grpc_external_ip_allocated

pytestmark = [pytest.mark.regression, pytest.mark.requires_caas]


def _external_ip_pool(private_grpc: GRPCClient, name: str) -> dict[str, Any]:
    pools = private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])
    return next((pool for pool in pools if pool.get("metadata", {}).get("name") == name), {})


def _recover_created_id(grpc: GRPCClient, *, service: str, name: str, resource_kind: WaitResourceKind) -> str:
    """Resolve an accepted create whose response did not reach the test."""

    def matching_ids() -> list[str]:
        items = grpc.list_with_filter(
            service=f"{service}/List", filter_expr=f"this.metadata.name == {json.dumps(name)}"
        )
        return [str(item["id"]) for item in items if item.get("id") and item.get("metadata", {}).get("name") == name]

    matches = poll_until(
        fn=matching_ids,
        until=bool,
        retries=10,
        delay=1,
        description=f"recover {resource_kind.value} {name} after create failure",
        retry_on_error=True,
        resource_kind=resource_kind,
        resource_id=name,
    )
    if len(matches) != 1:
        raise RuntimeError(f"Expected one {resource_kind.value} named {name!r}, found {len(matches)}")
    return matches[0]


def _automatic_cluster_security_group_id(grpc: GRPCClient, *, cluster_id: str) -> str:
    name = f"auto-sg-{cluster_id}"
    groups = grpc.list_with_filter(
        service=f"{PUBLIC_API}.SecurityGroups/List", filter_expr=f"this.metadata.name == {json.dumps(name)}"
    )
    assert len(groups) == 1, f"Expected one automatic SecurityGroup named {name!r}, found {len(groups)}"
    return str(groups[0]["id"])


def _create_tracked(
    grpc: GRPCClient,
    identity: dict[str, str],
    *,
    service: str,
    name_key: str,
    id_key: str,
    name: str,
    resource_kind: WaitResourceKind,
    create: Callable[[], str],
) -> None:
    """Retain a unique name before create so an accepted resource remains cleanable."""
    identity[name_key] = name
    try:
        identity[id_key] = create()
    except Exception as create_error:
        try:
            identity[id_key] = _recover_created_id(grpc, service=service, name=name, resource_kind=resource_kind)
        except Exception as recovery_error:
            create_error.add_note(f"Could not recover {resource_kind.value} {name!r} for cleanup: {recovery_error}")
        raise


def _teardown_network(grpc: GRPCClient, k8s: K8sClient, network: dict[str, str]) -> None:
    """Run every network teardown phase, then report all failures together."""
    errors: list[Exception] = []
    phases = (
        ("NAT gateway", teardown_nat),
        ("NAT external IP", teardown_nat_eip),
        ("security group", teardown_sg),
        ("subnets", teardown_subnets),
        ("virtual network", teardown_vnet),
    )
    for label, teardown in phases:
        try:
            teardown(grpc, k8s, network)
        except Exception as exc:  # keep the remaining cleanup phases running
            exc.add_note(f"while tearing down the {label}")
            errors.append(exc)
    if errors:
        raise ExceptionGroup("CaaS Netris network teardown failed", errors)


def _delete_cluster(cli: OsacCLI, uuid: str) -> None:
    """Delete a cluster, tolerating a lost response once a retry proves it is gone."""
    for attempt in range(3):
        try:
            cli.delete_cluster(uuid=uuid)
            return
        except subprocess.SubprocessError as exc:
            if _cluster_is_absent(exc):
                if attempt == 0:
                    raise
                return
            if attempt == 2:
                raise
            time.sleep(5)


def _cluster_is_absent(exc: subprocess.SubprocessError) -> bool:
    """Recognize the CLI's not-found response without hiding other delete failures."""
    if not isinstance(exc, subprocess.CalledProcessError):
        return False
    output = f"{exc.stdout or ''}\n{exc.stderr or ''}".lower()
    return "doesn't exist" in output or "not found" in output or "notfound" in output


@pytest.fixture(scope="module")
def netris_external_ip_pool(private_grpc: GRPCClient) -> dict[str, Any]:
    """Adopt the routed pool created by the Netris CaaS setup."""
    name = os.environ.get("OSAC_EXTERNAL_IP_POOL", "netris-lab-public")
    pool = poll_until(
        fn=lambda: _external_ip_pool(private_grpc, name),
        until=lambda candidate: candidate.get("status", {}).get("state") == "EXTERNAL_IP_POOL_STATE_READY",
        retries=30,
        delay=2,
        description=f"ExternalIPPool {name}",
        retry_on_error=True,
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=name,
    )
    assert pool.get("status", {}).get("state") == "EXTERNAL_IP_POOL_STATE_READY", f"ExternalIPPool {name} is not READY"
    return pool


@pytest.fixture
def caas_netris_network(
    grpc: GRPCClient, k8s_hub_client: K8sClient, netris_external_ip_pool: dict[str, Any]
) -> Iterator[dict[str, str]]:
    """Create the tenant network and the READY NATGateway Cluster Create requires."""
    network: dict[str, str] = {}
    try:
        _create_tracked(
            grpc,
            network,
            service=f"{PUBLIC_API}.VirtualNetworks",
            name_key="vnet_name",
            id_key="vnet_id",
            name=unique_name("caas-netris"),
            resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
            create=lambda: grpc.create_virtual_network(name=network["vnet_name"], ipv4_cidr="172.22.0.0/16"),
        )
        network["vnet_cr"] = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=network["vnet_id"])
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=network["vnet_cr"])
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=network["vnet_id"])

        network["subnet_cidr"] = "172.22.1.0/24"
        _create_tracked(
            grpc,
            network,
            service=f"{PUBLIC_API}.Subnets",
            name_key="subnet_name",
            id_key="sub_a_id",
            name=f"{network['vnet_name']}-subnet",
            resource_kind=WaitResourceKind.SUBNET,
            create=lambda: grpc.create_subnet(
                name=network["subnet_name"], virtual_network=network["vnet_id"], ipv4_cidr=network["subnet_cidr"]
            ),
        )
        network["subnet_cr"] = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=network["sub_a_id"])
        wait_for_subnet_ready(k8s=k8s_hub_client, name=network["subnet_cr"])
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=network["sub_a_id"])

        _create_tracked(
            grpc,
            network,
            service=f"{PUBLIC_API}.SecurityGroups",
            name_key="sg_name",
            id_key="sg_id",
            name=f"{network['vnet_name']}-sg",
            resource_kind=WaitResourceKind.SECURITY_GROUP,
            create=lambda: grpc.create_security_group(name=network["sg_name"], virtual_network=network["vnet_id"]),
        )
        network["sg_cr"] = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=network["sg_id"])
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=network["sg_id"])

        _create_tracked(
            grpc,
            network,
            service=f"{PUBLIC_API}.ExternalIPs",
            name_key="nat_eip_name",
            id_key="nat_eip_id",
            name=f"{network['vnet_name']}-nat-eip",
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            create=lambda: grpc.create_external_ip(name=network["nat_eip_name"], pool=netris_external_ip_pool["id"]),
        )
        network["nat_eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=network["nat_eip_id"])
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=network["nat_eip_cr"])
        wait_for_grpc_external_ip_allocated(grpc, network["nat_eip_id"])

        _create_tracked(
            grpc,
            network,
            service=f"{PUBLIC_API}.NATGateways",
            name_key="nat_name",
            id_key="nat_id",
            name=f"{network['vnet_name']}-nat",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            create=lambda: grpc.create_nat_gateway(
                name=network["nat_name"], virtual_network_id=network["vnet_id"], external_ip_id=network["nat_eip_id"]
            ),
        )
        network["nat_cr"] = poll_until(
            fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=network["nat_id"], checked=False),
            until=bool,
            retries=30,
            delay=5,
            description=f"NATGateway CR for {network['nat_id']}",
            retry_on_error=True,
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=network["nat_id"],
        )
        wait_for_nat_gateway_ready(k8s=k8s_hub_client, name=network["nat_cr"])
        poll_until(
            fn=lambda: (
                grpc.call(service=f"{PUBLIC_API}.NATGateways/Get", data={"id": network["nat_id"]})
                .get("object", {})
                .get("status", {})
                .get("state", "")
            ),
            until=lambda state: state in ("NAT_GATEWAY_STATE_READY", "Ready"),
            retries=30,
            delay=5,
            description=f"NATGateway {network['nat_id']} API READY",
            retry_on_error=True,
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=network["nat_id"],
        )
        yield network
    finally:
        _teardown_network(grpc, k8s_hub_client, network)


def _assert_workers_use_tenant_subnet(
    *, grpc: GRPCClient, cluster_order_status: dict[str, Any], subnet_cidr: str, subnet_ref: str
) -> None:
    """Verify every Ready BMaaS-backed worker received its primary address in the tenant subnet."""
    workers = [
        worker for worker in cluster_order_status.get("workers", []) if worker.get("kind") == "BareMetalInstance"
    ]
    assert workers, "Ready ClusterOrder has no BareMetalInstance workers"

    subnet = ipaddress.ip_network(subnet_cidr)
    for worker in workers:
        assert worker.get("phase") == "Ready", f"CaaS worker {worker.get('name')} is not Ready"
        bmi_id = worker.get("instance", {}).get("id", "")
        assert bmi_id, f"CaaS worker {worker.get('name')} has no BareMetalInstance resource ID"

        statuses = poll_until(
            fn=lambda bmi_id=bmi_id: (
                grpc.get_baremetal_instance(bmi_id=bmi_id)
                .get("object", {})
                .get("status", {})
                .get("networkAttachmentStatuses", [])
            ),
            until=lambda items: any(item.get("primary") and item.get("ipAddress") for item in items),
            retries=60,
            delay=5,
            description=f"tenant-network IP feedback for CaaS worker {bmi_id}",
            retry_on_error=True,
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi_id,
        )
        primary = [item for item in statuses if item.get("primary")]
        assert len(primary) == 1, f"CaaS worker {bmi_id} should have exactly one primary network"
        assert primary[0].get("subnetRef") == subnet_ref, (
            f"CaaS worker {bmi_id} primary network does not use the expected tenant subnet"
        )
        address = ipaddress.ip_address(primary[0]["ipAddress"])
        assert address in subnet, f"CaaS worker {bmi_id} address is outside the tenant subnet"


def test_cluster_lifecycle_on_netris(
    grpc: GRPCClient,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    caas_cluster_version: dict[str, str],
    pull_secret_name: str,
    ssh_key_secret: str,
    shared_bmi_instance_type: str | None,
    caas_netris_network: dict[str, str],
    networking_provisioning_enabled: bool,
) -> None:
    """Provision a BMaaS-backed CaaS cluster on an explicit Netris tenant network."""
    assert shared_bmi_instance_type, (
        "CaaS Netris setup must export OSAC_BMI_INSTANCE_TYPE and "
        "OSAC_BMI_INSTANCE_TYPE_HOST_LABEL so the shared BareMetalInstanceType exists"
    )
    assert networking_provisioning_enabled, "CaaS Netris lifecycle validation requires provider networking"
    cluster_identity: dict[str, str] = {}
    cluster_order_name = ""
    cluster_deleted = False
    teardown_watch: _ClusterOrderTeardownWatch | None = None
    try:
        cluster_name = unique_name("caas-netris-cluster")
        cluster_object = {
            "metadata": {"name": cluster_name},
            "spec": {
                "template": {"name": cluster_template, "tenant": "shared"},
                "version": {"name": caas_cluster_version["name"]},
                "node_sets": {
                    "workers": {"size": 1, "bare_metal": {"instance_type": {"name": shared_bmi_instance_type}}}
                },
                "pull_secret_secret": {"name": pull_secret_name},
                "ssh_key": {"name": ssh_key_secret},
                "network_attachment": {
                    "subnet": {"id": caas_netris_network["sub_a_id"]},
                    "security_groups": [{"id": caas_netris_network["sg_id"]}],
                },
            },
        }

        def create_cluster() -> str:
            response = grpc.call(service=f"{PUBLIC_API}.Clusters/Create", data={"object": cluster_object})
            return str(response["object"]["id"])

        _create_tracked(
            grpc,
            cluster_identity,
            service=f"{PUBLIC_API}.Clusters",
            name_key="name",
            id_key="id",
            name=cluster_name,
            resource_kind=WaitResourceKind.CLUSTER,
            create=create_cluster,
        )
        cluster_id = cluster_identity["id"]
        cluster_order_name = wait_for_cluster_order_cr(k8s=k8s_hub_client, uuid=cluster_id)

        order_spec = k8s_hub_client.get_cluster_order_spec(name=cluster_order_name)
        attachment = order_spec.get("networkAttachment", {})
        assert attachment.get("subnetRef") == caas_netris_network["sub_a_id"]
        automatic_security_group_id = _automatic_cluster_security_group_id(grpc, cluster_id=cluster_id)
        assert attachment.get("securityGroupRefs") == [caas_netris_network["sg_id"], automatic_security_group_id]

        cluster = assert_cluster_available(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=None,
            uuid=cluster_id,
            version_name=caas_cluster_version["name"],
            networking_provisioning_enabled=networking_provisioning_enabled,
            cluster_template=cluster_template,
            expected_worker_instance_type=shared_bmi_instance_type,
        )
        assert cluster.automatic_endpoints, (
            "CaaS Netris must exercise automatic endpoint provisioning for OSAC-6654 coverage"
        )
        order_status = k8s_hub_client.get_cluster_order_status(name=cluster_order_name)
        _assert_workers_use_tenant_subnet(
            grpc=grpc,
            cluster_order_status=order_status,
            subnet_cidr=caas_netris_network["subnet_cidr"],
            subnet_ref=caas_netris_network["sub_a_id"],
        )
        teardown_agents = _worker_agent_identities(k8s=k8s_hub_client, co_name=cluster.co_name)
        assert len(teardown_agents) == cluster.original_size, (
            f"expected {cluster.original_size} bound worker Agents before deletion, found {len(teardown_agents)}"
        )
        _assert_teardown_gate_closed_before_delete(
            k8s=k8s_hub_client, co_name=cluster.co_name, bmi_ids=cluster.owned_bmi_ids, expected_agents=teardown_agents
        )
        teardown_watch = _ClusterOrderTeardownWatch(k8s=k8s_hub_client, co_name=cluster.co_name)
        _delete_cluster(cli, cluster_id)
        _assert_cluster_deleted(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=None,
            uuid=cluster_id,
            cluster=cluster,
            require_teardown_gate=True,
            teardown_watch=teardown_watch,
            expected_worker_agents=teardown_agents,
            # Fulfillment tears down the automatic workload networking before
            # it deletes the hub ClusterOrder, so the Deleting phase can lag
            # the API delete by several minutes on this path.
            deleting_retries=120,
        )
        cluster_deleted = True
    finally:
        if teardown_watch is not None:
            teardown_watch.close()
        cluster_id = cluster_identity.get("id", "")
        if cluster_id and not cluster_deleted:
            primary_error = sys.exc_info()[1]
            try:
                _delete_cluster(cli, cluster_id)
                if cluster_order_name:
                    wait_for_cluster_deletion_without_cleanup(k8s=k8s_hub_client, name=cluster_order_name)
                wait_for_cluster_grpc_removal(grpc=grpc, uuid=cluster_id)
            except Exception as cleanup_error:
                if primary_error is None:
                    raise
                primary_error.add_note(f"fallback cleanup also failed: {cleanup_error}")
