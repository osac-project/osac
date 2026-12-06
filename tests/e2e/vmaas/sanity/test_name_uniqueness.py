from __future__ import annotations

import re
import subprocess
import uuid

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import assert_grpc_rejected, grpc_error_message, wait_for_virtual_network_deletion
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.networking_lifecycle_helpers import create_and_wait_for_virtual_network

pytestmark = pytest.mark.sanity

# A finalizer the tests own, like the ComputeInstances deletion test's hold. The
# database keeps a deleted record (and with it the project-scoped name) until
# its finalizers are gone, so this pins the record in DELETING on demand.
DELETION_TEST_FINALIZER = "osac-e2e-deletion-hold"


def _set_deletion_test_finalizer(private_grpc: GRPCClient, vn_id: str, *, present: bool) -> None:
    """Hold or release the virtual network, rereading after concurrent controller updates."""

    def update_finalizers() -> bool:
        object_ = private_grpc.call(service=f"{PRIVATE_API}.VirtualNetworks/Get", data={"id": vn_id})["object"]
        metadata = object_["metadata"]
        finalizers = metadata.get("finalizers", [])
        if (DELETION_TEST_FINALIZER in finalizers) == present:
            return True
        if present:
            finalizers = [*finalizers, DELETION_TEST_FINALIZER]
        else:
            finalizers = [value for value in finalizers if value != DELETION_TEST_FINALIZER]
        try:
            private_grpc.call(
                service=f"{PRIVATE_API}.VirtualNetworks/Update",
                data={
                    "object": {
                        "id": vn_id,
                        "metadata": {"finalizers": finalizers, "version": metadata.get("version", 0)},
                    },
                    "updateMask": {"paths": ["metadata.finalizers"]},
                    "lock": True,
                },
            )
        except subprocess.CalledProcessError as exc:
            if re.search(r"(?m)^\s*Code:\s*Aborted\s*$", (exc.stderr or "") + "\n" + (exc.stdout or "")):
                return False
            raise
        return True

    poll_until(
        fn=update_finalizers,
        until=bool,
        retries=10,
        delay=1,
        description=f"VirtualNetwork {vn_id} deletion-test finalizer {'present' if present else 'absent'}",
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        resource_id=vn_id,
    )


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
        self, jwt_grpc_tenant1: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient
    ) -> None:
        vn_name = f"del-dup-{uuid.uuid4().hex[:8]}"
        vn_id, cr_name = create_and_wait_for_virtual_network(jwt_grpc_tenant1, k8s_hub_client, vn_name, "172.23.0.0/16")
        duplicate_vn_id: str | None = None
        deleted = False
        held = False
        try:
            # Hold the record in DELETING: a bare VirtualNetwork is archived
            # faster than a duplicate Create reaches the database, so without
            # the hold the deleting window this test targets is already gone.
            held = True
            _set_deletion_test_finalizer(private_grpc, vn_id, present=True)
            # The duplicate Create must land while the record is genuinely
            # DELETING, not merely after the Delete RPC returned: the API
            # accepts the delete before the record's DELETING state is
            # projected anywhere observable, and a Create that wins that race
            # finds the name free and the test fails with DID NOT RAISE.
            # The CR's deletionTimestamp is that projection: it is stamped
            # only once the record is deleting and the controller has issued
            # the Kubernetes delete. The watch is established before the
            # delete so a fast CR teardown cannot hide the timestamp from a
            # polling get.
            with k8s_hub_client.watch_deletion_timestamp(resource="virtualnetwork", name=cr_name) as deletion_stamp:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id)
                deleted = True
                poll_until(
                    fn=deletion_stamp,
                    until=lambda stamp: stamp != "",
                    retries=30,
                    delay=1,
                    description=f"{cr_name} VirtualNetwork CR reporting DELETING",
                    resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
                    resource_id=cr_name,
                )

            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                duplicate_vn_id = jwt_grpc_tenant1.create_virtual_network(name=vn_name, ipv4_cidr="172.28.0.0/16")
            assert_grpc_rejected(exc_info, "AlreadyExists")

            # Removing the last finalizer archives the record and frees the name.
            _set_deletion_test_finalizer(private_grpc, vn_id, present=False)
            held = False
            wait_for_virtual_network_deletion(k8s=k8s_hub_client, name=cr_name)
        finally:
            if duplicate_vn_id is not None:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=duplicate_vn_id)
            if held:
                # The delete was accepted (or never sent): release the hold so
                # the record can archive instead of leaking in DELETING. An
                # already-archived record answers Get with NotFound: nothing
                # is held then, and the release must not mask the failure
                # that brought the test here.
                try:
                    _set_deletion_test_finalizer(private_grpc, vn_id, present=False)
                except subprocess.CalledProcessError as exc:
                    combined = (exc.stderr or "") + (exc.stdout or "")
                    if not re.search(r"Code:\s*NotFound", combined):
                        raise
            if not deleted:
                jwt_grpc_tenant1.delete_virtual_network(vn_id=vn_id)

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
