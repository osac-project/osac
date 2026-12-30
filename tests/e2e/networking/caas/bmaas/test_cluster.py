from __future__ import annotations

import ipaddress
import json
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_order_cr,
    wait_for_cluster_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.caas.helpers import create_tracked, delete_cluster

pytestmark = [pytest.mark.regression, pytest.mark.requires_caas]


def _automatic_cluster_security_group_id(grpc: GRPCClient, *, cluster_id: str) -> str:
    name = f"auto-sg-{cluster_id}"
    groups = grpc.list_with_filter(
        service=f"{PUBLIC_API}.SecurityGroups/List", filter_expr=f"this.metadata.name == {json.dumps(name)}"
    )
    assert len(groups) == 1, f"Expected one automatic SecurityGroup named {name!r}, found {len(groups)}"
    return str(groups[0]["id"])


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
        assert len(primary) == 1, f"CaaS worker {bmi_id} should have exactly one primary network: {statuses}"
        assert primary[0].get("subnetRef") == subnet_ref, (
            f"CaaS worker {bmi_id} primary network uses subnet {primary[0].get('subnetRef')!r}, "
            f"expected tenant subnet {subnet_ref!r}"
        )
        address = ipaddress.ip_address(primary[0]["ipAddress"])
        assert address in subnet, f"CaaS worker {bmi_id} address {address} is outside tenant subnet {subnet}"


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
) -> None:
    """Provision a BMaaS-backed CaaS cluster on an explicit Netris tenant network."""
    assert shared_bmi_instance_type, (
        "CaaS Netris setup must export OSAC_BMI_INSTANCE_TYPE and "
        "OSAC_BMI_INSTANCE_TYPE_HOST_LABEL so the shared BareMetalInstanceType exists"
    )
    cluster_identity: dict[str, str] = {}
    cluster_order_name = ""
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

        create_tracked(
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

        wait_for_cluster_ready(k8s=k8s_hub_client, name=cluster_order_name)
        order_status = k8s_hub_client.get_cluster_order_status(name=cluster_order_name)
        _assert_workers_use_tenant_subnet(
            grpc=grpc,
            cluster_order_status=order_status,
            subnet_cidr=caas_netris_network["subnet_cidr"],
            subnet_ref=caas_netris_network["sub_a_id"],
        )
    finally:
        cluster_id = cluster_identity.get("id", "")
        if cluster_id:
            delete_cluster(cli, cluster_id)
            if cluster_order_name:
                wait_for_cluster_deletion_without_cleanup(k8s=k8s_hub_client, name=cluster_order_name)
            wait_for_cluster_grpc_removal(grpc=grpc, uuid=cluster_id)
