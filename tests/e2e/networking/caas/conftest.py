from __future__ import annotations

import os
from collections.abc import Iterator
from typing import Any

import pytest

from tests.e2e.caas import conftest as caas_fixtures
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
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
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.caas.helpers import create_tracked
from tests.e2e.networking.teardown import teardown_nat, teardown_nat_eip, teardown_sg, teardown_subnets, teardown_vnet
from tests.e2e.networking.vmaas.stack import wait_for_grpc_external_ip_allocated

# Reuse the CaaS suite's fixture definitions; pytest discovers these module globals.
caas_failure_snapshot_sources = caas_fixtures.caas_failure_snapshot_sources
pull_secret_path = caas_fixtures.pull_secret_path
ssh_key_secret = caas_fixtures.ssh_key_secret
ssh_public_key_path = caas_fixtures.ssh_public_key_path
test_run_id = caas_fixtures.test_run_id


@pytest.fixture(scope="session")
def cluster_template() -> str:
    """CaaS cluster template name; this one leaves the endpoints to the ClusterOrder controller."""
    return env("OSAC_CLUSTER_TEMPLATE", "ocp-small")


def _external_ip_pool(private_grpc: GRPCClient, name: str) -> dict[str, Any]:
    pools = private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])
    return next((pool for pool in pools if pool.get("metadata", {}).get("name") == name), {})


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
    assert pool.get("status", {}).get("state") == "EXTERNAL_IP_POOL_STATE_READY", (
        f"ExternalIPPool {name} is not READY: {pool.get('status', {})}"
    )
    return pool


@pytest.fixture
def caas_netris_network(
    grpc: GRPCClient, k8s_hub_client: K8sClient, netris_external_ip_pool: dict[str, Any]
) -> Iterator[dict[str, str]]:
    """Create the tenant network and the READY NATGateway Cluster Create requires."""
    network: dict[str, str] = {}
    try:
        create_tracked(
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
        create_tracked(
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

        create_tracked(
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

        create_tracked(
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

        create_tracked(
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
