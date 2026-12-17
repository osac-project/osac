from __future__ import annotations

import json
import subprocess
import uuid

import pytest

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import assert_grpc_rejected, grpc_error_message, wait_for_virtual_network_deletion
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.networking_lifecycle_helpers import (
    create_and_wait_for_virtual_network,
    delete_and_wait_for_virtual_network,
    wait_for_virtual_network_cr,
)

pytestmark = pytest.mark.sanity


class TestVirtualNetworkProjectScopedUniqueness:
    """VirtualNetwork names must be unique within a (tenant, project) scope."""

    def test_duplicate_name_rejected(self, jwt_grpc_tenant1: GRPCClient) -> None:
        vn_name = f"dup-vn-{uuid.uuid4().hex[:8]}"
        vn_id: str | None = None
        try:
            vn_id = jwt_grpc_tenant1.create_virtual_network(name=vn_name, ipv4_cidr="172.16.0.0/16")
            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                jwt_grpc_tenant1.create_virtual_network(name=vn_name, ipv4_cidr="172.17.0.0/16")
            assert_grpc_rejected(exc_info, "AlreadyExists")
            msg = grpc_error_message(exc_info.value)
            assert "virtual network" in msg.lower(), f"Error should mention 'virtual network', got: {msg}"
        finally:
            if vn_id:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id)

    def test_duplicate_name_during_deletion_rejected(
        self, jwt_grpc_tenant1: GRPCClient, k8s_hub_client: K8sClient
    ) -> None:
        vn_name = f"del-dup-{uuid.uuid4().hex[:8]}"
        vn_id, cr_name = create_and_wait_for_virtual_network(jwt_grpc_tenant1, k8s_hub_client, vn_name, "172.23.0.0/16")
        duplicate_vn_id: str | None = None
        deletion_requested = False
        hold_finalizer = "tests.osac.openshift.io/virtual-network-deletion-window"
        hold_added = False

        def patch_finalizer(*, present: bool) -> None:
            # Include resourceVersion so a concurrent controller finalizer update
            # cannot be overwritten by this test's merge patch.
            for _ in range(5):
                if k8s_hub_client.is_absent(resource="virtualnetworks.osac.openshift.io", name=cr_name):
                    return
                current = k8s_hub_client.get_json(resource="virtualnetworks.osac.openshift.io", name=cr_name)
                metadata = current["metadata"]
                finalizers = list(metadata.get("finalizers", []))
                if (hold_finalizer in finalizers) == present:
                    return
                updated = (
                    [*finalizers, hold_finalizer]
                    if present
                    else [item for item in finalizers if item != hold_finalizer]
                )
                output, status = k8s_hub_client.patch(
                    resource="virtualnetworks.osac.openshift.io",
                    name=cr_name,
                    patch=json.dumps(
                        {"metadata": {"resourceVersion": metadata["resourceVersion"], "finalizers": updated}}
                    ),
                )
                if status == 0:
                    return
                if "Conflict" not in output:
                    operation = "add" if present else "remove"
                    raise AssertionError(f"Failed to {operation} deletion-window finalizer: {output}")
            raise AssertionError("VirtualNetwork finalizers kept changing while setting the test hold")

        try:
            # The database keeps a soft-deleted resource's name reserved until
            # its feedback finalizer signals completed cleanup. Hold the CR so
            # a fast provider teardown cannot archive the row before Create.
            poll_until(
                fn=lambda: (
                    "osac.openshift.io/virtualnetwork-feedback"
                    in k8s_hub_client.get_json(resource="virtualnetworks.osac.openshift.io", name=cr_name)
                    .get("metadata", {})
                    .get("finalizers", [])
                ),
                until=lambda present: present,
                retries=30,
                delay=2,
                description=f"{cr_name} feedback finalizer",
                resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
                resource_id=cr_name,
            )
            patch_finalizer(present=True)
            hold_added = True

            with k8s_hub_client.watch_deletion_timestamp(
                resource="virtualnetworks.osac.openshift.io", name=cr_name
            ) as deletion_stamp:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id)
                deletion_requested = True
                vn_id = None
                stamp = poll_until(
                    fn=deletion_stamp,
                    until=lambda value: bool(value),
                    retries=30,
                    delay=2,
                    description=f"{cr_name} deletion timestamp",
                    resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
                    resource_id=cr_name,
                )
            assert stamp, "VirtualNetwork CR must be deleting before checking name reuse"

            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                duplicate_vn_id = jwt_grpc_tenant1.create_virtual_network(name=vn_name, ipv4_cidr="172.28.0.0/16")
            assert_grpc_rejected(exc_info, "AlreadyExists")
        finally:
            if duplicate_vn_id is not None:
                duplicate_cr = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=duplicate_vn_id)
                delete_and_wait_for_virtual_network(jwt_grpc_tenant1, k8s_hub_client, duplicate_vn_id, duplicate_cr)
            if hold_added:
                patch_finalizer(present=False)
            if deletion_requested:
                wait_for_virtual_network_deletion(k8s=k8s_hub_client, name=cr_name)
            if vn_id is not None:
                delete_and_wait_for_virtual_network(jwt_grpc_tenant1, k8s_hub_client, vn_id, cr_name)

    def test_same_name_different_tenants_succeeds(
        self, jwt_grpc_tenant1: GRPCClient, jwt_grpc_tenant2: GRPCClient
    ) -> None:
        vn_name = f"cross-t-{uuid.uuid4().hex[:8]}"
        vn_id_t1: str | None = None
        vn_id_t2: str | None = None
        try:
            vn_id_t1 = jwt_grpc_tenant1.create_virtual_network(name=vn_name, ipv4_cidr="172.29.0.0/16")
            vn_id_t2 = jwt_grpc_tenant2.create_virtual_network(name=vn_name, ipv4_cidr="172.31.0.0/16")
            assert vn_id_t1 != vn_id_t2
        finally:
            if vn_id_t1:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id_t1)
            if vn_id_t2:
                jwt_grpc_tenant2.delete_virtual_network(vn_id=vn_id_t2)

    @pytest.mark.skip(
        reason="Projects feature not yet implemented - projects must exist before resources can reference them"
    )
    def test_same_name_different_projects_succeeds(self, jwt_grpc_tenant1: GRPCClient) -> None:
        vn_name = f"cross-p-{uuid.uuid4().hex[:8]}"
        vn_id_p1: str | None = None
        vn_id_p2: str | None = None
        try:
            vn_id_p1 = jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.VirtualNetworks/Create",
                data={
                    "object": {
                        "metadata": {"name": vn_name, "project": "project-alpha"},
                        "spec": {"ipv4_cidr": "172.24.0.0/16"},
                    }
                },
            )["object"]["id"]
            vn_id_p2 = jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.VirtualNetworks/Create",
                data={
                    "object": {
                        "metadata": {"name": vn_name, "project": "project-beta"},
                        "spec": {"ipv4_cidr": "172.25.0.0/16"},
                    }
                },
            )["object"]["id"]
            assert vn_id_p1 != vn_id_p2
        finally:
            if vn_id_p1:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id_p1)
            if vn_id_p2:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id_p2)


class TestRoleGlobalUniqueness:
    """Roles are globally unique: same name in different tenants is rejected."""

    @pytest.mark.skip(reason="JWT tokens lack permission to create Roles - requires admin credentials")
    def test_duplicate_role_name_different_tenants_rejected(
        self, jwt_grpc_tenant1: GRPCClient, jwt_grpc_tenant2: GRPCClient
    ) -> None:
        role_name = f"e2e-role-{uuid.uuid4().hex[:8]}"
        role_id: str | None = None
        try:
            response = jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.Roles/Create", data={"object": {"metadata": {"name": role_name}}}
            )
            role_id = response["object"]["id"]

            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                jwt_grpc_tenant2.call(
                    service=f"{PUBLIC_API}.Roles/Create", data={"object": {"metadata": {"name": role_name}}}
                )
            assert_grpc_rejected(exc_info, "AlreadyExists")
        finally:
            if role_id:
                jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Roles/Delete", data={"id": role_id})


class TestUserTenantScopedUniqueness:
    """User names are tenant-scoped: unique within a tenant, allowed across tenants."""

    @pytest.mark.skip(reason="JWT tokens lack permission to create Users - requires admin credentials")
    def test_duplicate_user_name_same_tenant_rejected(self, jwt_grpc_tenant1: GRPCClient) -> None:
        user_name = f"e2e-user-{uuid.uuid4().hex[:8]}"
        user_id: str | None = None
        try:
            response = jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.Users/Create", data={"object": {"metadata": {"name": user_name}}}
            )
            user_id = response["object"]["id"]

            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                jwt_grpc_tenant1.call(
                    service=f"{PUBLIC_API}.Users/Create", data={"object": {"metadata": {"name": user_name}}}
                )
            assert_grpc_rejected(exc_info, "AlreadyExists")
        finally:
            if user_id:
                jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Users/Delete", data={"id": user_id})

    @pytest.mark.skip(reason="JWT tokens lack permission to create Users - requires admin credentials")
    def test_same_user_name_different_tenants_succeeds(
        self, jwt_grpc_tenant1: GRPCClient, jwt_grpc_tenant2: GRPCClient
    ) -> None:
        user_name = f"e2e-user-{uuid.uuid4().hex[:8]}"
        user_id_t1: str | None = None
        user_id_t2: str | None = None
        try:
            response_t1 = jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.Users/Create", data={"object": {"metadata": {"name": user_name}}}
            )
            user_id_t1 = response_t1["object"]["id"]

            response_t2 = jwt_grpc_tenant2.call(
                service=f"{PUBLIC_API}.Users/Create", data={"object": {"metadata": {"name": user_name}}}
            )
            user_id_t2 = response_t2["object"]["id"]

            assert user_id_t1 != user_id_t2
        finally:
            if user_id_t1:
                jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Users/Delete", data={"id": user_id_t1})
            if user_id_t2:
                jwt_grpc_tenant2.call(service=f"{PUBLIC_API}.Users/Delete", data={"id": user_id_t2})
