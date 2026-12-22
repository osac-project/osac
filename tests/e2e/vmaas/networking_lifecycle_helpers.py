from __future__ import annotations

import subprocess
from collections.abc import Callable
from uuid import uuid4

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    _is_grpcurl_not_found,
    wait_for_grpc_absence,
    wait_for_grpc_virtual_network_ready,
    wait_for_security_group_deletion,
    wait_for_subnet_cr,
    wait_for_subnet_deletion,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_deletion,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.wait_kinds import WaitResourceKind


class SubnetCreationError(RuntimeError):
    def __init__(self, subnet_id: str, subnet_cr_name: str | None, rollback_confirmed: bool, cause: Exception) -> None:
        rollback = "succeeded" if rollback_confirmed else "failed"
        super().__init__(f"Subnet creation failed and rollback {rollback}: {cause}")
        self.subnet_id = subnet_id
        self.subnet_cr_name = subnet_cr_name
        self.rollback_confirmed = rollback_confirmed


class VirtualNetworkCreationError(RuntimeError):
    def __init__(
        self,
        virtual_network_id: str,
        virtual_network_cr_name: str | None,
        rollback_confirmed: bool,
        cause: Exception,
        cleanup_error: Exception | None,
    ) -> None:
        rollback = "succeeded" if rollback_confirmed else "failed"
        message = f"VirtualNetwork creation failed and rollback {rollback}: {cause}"
        if cleanup_error is not None:
            message = f"{message}; cleanup error: {cleanup_error}"
        super().__init__(message)
        self.virtual_network_id = virtual_network_id
        self.virtual_network_cr_name = virtual_network_cr_name
        self.rollback_confirmed = rollback_confirmed
        self.cleanup_error = cleanup_error


def create_and_wait_for_virtual_network(
    grpc: GRPCClient, k8s_hub_client: K8sClient, name: str, ipv4_cidr: str, project: str | None = None
) -> tuple[str, str]:
    virtual_network_id = grpc.create_virtual_network(name=name, ipv4_cidr=ipv4_cidr, project=project)
    virtual_network_cr_name: str | None = None
    try:
        virtual_network_cr_name = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=virtual_network_id)
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=virtual_network_cr_name)
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=virtual_network_id)
        return virtual_network_id, virtual_network_cr_name
    except Exception as setup_error:
        cleanup_error: Exception | None = None
        try:
            delete_and_wait_for_virtual_network(grpc, k8s_hub_client, virtual_network_id, virtual_network_cr_name)
        except Exception as exc:
            cleanup_error = exc
        raise VirtualNetworkCreationError(
            virtual_network_id, virtual_network_cr_name, cleanup_error is None, setup_error, cleanup_error
        ) from setup_error


def create_and_wait_for_subnet(
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    virtual_network_id: str,
    ipv4_cidr: str,
    name_prefix: str = "test-subnet",
    project: str | None = None,
) -> tuple[str, str]:
    subnet_name = f"{name_prefix}-{uuid4().hex[:8]}"
    subnet_id = grpc.create_subnet(
        name=subnet_name, virtual_network=virtual_network_id, ipv4_cidr=ipv4_cidr, project=project
    )
    subnet_cr_name: str | None = None
    try:
        subnet_cr_name = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_id)
        assert subnet_id in grpc.list_subnet_ids()
        subnet: dict = grpc.get_subnet(subnet_id=subnet_id)
        assert subnet["object"]["metadata"]["name"] == subnet_name
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_cr_name)
        return subnet_id, subnet_cr_name
    except Exception as exc:
        rollback_confirmed = True
        try:
            delete_and_wait_for_subnet(grpc, k8s_hub_client, subnet_id, subnet_cr_name)
        except Exception:
            rollback_confirmed = False
        raise SubnetCreationError(subnet_id, subnet_cr_name, rollback_confirmed, exc) from exc


def delete_and_wait_for_subnet(
    grpc: GRPCClient, k8s_hub_client: K8sClient, subnet_id: str, subnet_cr_name: str | None
) -> None:
    wait_for_cr_deletion: Callable[[], None] | None = None
    if subnet_cr_name is not None:

        def wait_for_subnet_cr_deletion() -> None:
            wait_for_subnet_deletion(k8s=k8s_hub_client, name=subnet_cr_name)

        wait_for_cr_deletion = wait_for_subnet_cr_deletion
    _delete_and_wait_for_network_resource(
        resource_id=subnet_id,
        resource_kind=WaitResourceKind.SUBNET,
        delete=lambda: grpc.delete_subnet(subnet_id=subnet_id),
        wait_for_cr_deletion=wait_for_cr_deletion,
        get_resource=lambda: grpc.get_subnet(subnet_id=subnet_id),
    )


def delete_and_wait_for_virtual_network(
    grpc: GRPCClient, k8s_hub_client: K8sClient, virtual_network_id: str, virtual_network_cr_name: str | None
) -> None:
    wait_for_cr_deletion: Callable[[], None] | None = None
    if virtual_network_cr_name is not None:

        def wait_for_virtual_network_cr_deletion() -> None:
            wait_for_virtual_network_deletion(k8s=k8s_hub_client, name=virtual_network_cr_name)

        wait_for_cr_deletion = wait_for_virtual_network_cr_deletion
    _delete_and_wait_for_network_resource(
        resource_id=virtual_network_id,
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        delete=lambda: grpc.delete_virtual_network(vn_id=virtual_network_id),
        wait_for_cr_deletion=wait_for_cr_deletion,
        get_resource=lambda: grpc.get_virtual_network(vn_id=virtual_network_id),
    )


def delete_and_wait_for_security_group(
    grpc: GRPCClient, k8s_hub_client: K8sClient, security_group_id: str, security_group_cr_name: str | None
) -> None:
    wait_for_cr_deletion: Callable[[], None] | None = None
    if security_group_cr_name is not None:

        def wait_for_security_group_cr_deletion() -> None:
            wait_for_security_group_deletion(k8s=k8s_hub_client, name=security_group_cr_name)

        wait_for_cr_deletion = wait_for_security_group_cr_deletion
    _delete_and_wait_for_network_resource(
        resource_id=security_group_id,
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        delete=lambda: grpc.delete_security_group(sg_id=security_group_id),
        wait_for_cr_deletion=wait_for_cr_deletion,
        get_resource=lambda: grpc.get_security_group(sg_id=security_group_id),
    )


def _delete_and_wait_for_network_resource(
    resource_id: str,
    resource_kind: WaitResourceKind,
    delete: Callable[[], None],
    wait_for_cr_deletion: Callable[[], None] | None,
    get_resource: Callable[[], object],
) -> None:
    try:
        delete()
    except subprocess.CalledProcessError as exc:
        if not _is_grpcurl_not_found(exc):
            raise
    if wait_for_cr_deletion is not None:
        wait_for_cr_deletion()
    wait_for_grpc_absence(
        get_resource=get_resource,
        description=f"{resource_kind} {resource_id} removal from API",
        resource_kind=resource_kind,
        resource_id=resource_id,
        retries=30,
        delay=5,
    )
