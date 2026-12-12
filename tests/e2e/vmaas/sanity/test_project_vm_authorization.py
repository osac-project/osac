"""VM creation after destination-project access is revoked (OSAC-8682)."""

from __future__ import annotations

import json
import re
import subprocess
from uuid import uuid4

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name, wait_for_cr, wait_for_provision, wait_for_running
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = pytest.mark.sanity

_NOT_FOUND = 69  # grpcurl exits with 64 + gRPC status 5.


def _rpc_code(exc: subprocess.CalledProcessError) -> str:
    detail = f"{exc.stdout or ''} {exc.stderr or ''}"
    match = re.search(r"(?im)^\s*code:\s*(\w+)\b|rpc error:\s*code\s*=\s*(\w+)\b", detail)
    return (match.group(1) or match.group(2)).lower() if match else ""


def _get_or_none(client: GRPCClient, api: str, kind: str, resource_id: str) -> dict | None:
    try:
        return client.call(service=f"{api}.{kind}/Get", data={"id": resource_id})["object"]
    except subprocess.CalledProcessError as exc:
        if exc.returncode == _NOT_FOUND:
            return None
        raise


def _create_owned(
    client: GRPCClient, api: str, kind: str, obj: dict, pending: set[tuple[str, str]], owned: set[tuple[str, str]]
) -> None:
    resource_id = obj["id"]
    marker = (kind, resource_id)
    pending.add(marker)
    result = client.call(service=f"{api}.{kind}/Create", data={"object": obj})["object"]
    if result.get("id") != resource_id:
        raise AssertionError(f"{kind} Create did not return the requested ID")
    owned.add(marker)
    pending.remove(marker)


def _wait_absent(client: GRPCClient, api: str, kind: str, resource_id: str, wait_kind: WaitResourceKind) -> None:
    poll_until(
        fn=lambda: _get_or_none(client, api, kind, resource_id) is None,
        until=bool,
        retries=120,
        delay=5,
        description=f"{kind} removal",
        resource_kind=wait_kind,
        resource_id=resource_id,
    )


def test_vm_creation_requires_destination_project_access(
    cli: OsacCLI,
    jwt_cli_user: OsacCLI,
    jwt_grpc_tenant1: GRPCClient,
    jwt_grpc_tenant1_admin: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    default_disk_image: str,
    default_instance_type: str,
    default_storage_tier: str,
    vm_template: str,
) -> None:
    """Use the same valid VM spec before and after removing the user's membership."""
    identity = jwt_cli_user._run("whoami")
    roles = next(
        (line.partition(":")[2].strip().split(",") for line in identity.splitlines() if line.startswith("Roles:")), []
    )
    if "Logged in as: tenant1_user" not in identity or "Tenant: tenant1" not in identity:
        raise AssertionError("This test requires the tenant1 user in tenant1")
    if "tenant-admin" in {role.strip() for role in roles}:
        raise AssertionError("This test requires a non-admin tenant user")
    if "Tenant: tenant1" not in cli._run("whoami"):
        pytest.skip("The shared VM fixtures must belong to tenant1")
    if jwt_grpc_tenant1._token_factory is None:
        raise AssertionError("This test requires refreshable tenant-user credentials")

    image_matches = jwt_grpc_tenant1_admin.call(
        service=f"{PUBLIC_API}.DiskImages/List",
        data={"filter": f"this.metadata.name == {json.dumps(default_disk_image)}"},
    ).get("items", [])
    images = [item for item in image_matches if item.get("metadata", {}).get("name") == default_disk_image]
    if len(images) != 1:
        raise AssertionError("The tenant admin must see exactly one shared test DiskImage")
    image_id = images[0]["id"]
    if _get_or_none(jwt_grpc_tenant1, PUBLIC_API, "DiskImages", image_id) is None:
        raise AssertionError("The tenant user must be able to access the test DiskImage")

    project = unique_name("e2e-vm-auth-project")
    owner = unique_name("e2e-vm-auth-owner")
    project_id, membership_id, control_id, denied_id = (str(uuid4()) for _ in range(4))
    control_name, denied_name = unique_name("e2e-vm-auth-control"), unique_name("e2e-vm-auth-denied")
    pending: set[tuple[str, str]] = set()
    owned: set[tuple[str, str]] = set()
    vm_spec = {
        "template": {"name": vm_template, "shared": True},
        "instance_type": {"name": default_instance_type},
        "disk_image": {"id": image_id},
        "boot_disk": {"size_gib": 20, "storage_tier": {"name": default_storage_tier}},
        "run_strategy": "Always",
    }

    try:
        _create_owned(
            jwt_grpc_tenant1_admin,
            PUBLIC_API,
            "Projects",
            {"id": project_id, "metadata": {"name": project, "labels": {"e2e-owner": owner}}},
            pending,
            owned,
        )
        _create_owned(
            private_grpc,
            PRIVATE_API,
            "ProjectMemberships",
            {
                "id": membership_id,
                "metadata": {
                    "name": unique_name("e2e-vm-auth-member"),
                    "tenant": "tenant1",
                    "project": project,
                    "labels": {"e2e-owner": owner},
                },
                "spec": {"role": "PROJECT_MEMBERSHIP_ROLE_MANAGER", "users": [{"name": "tenant1-user"}]},
            },
            pending,
            owned,
        )
        poll_until(
            fn=lambda: (
                private_grpc.call(service=f"{PRIVATE_API}.ProjectMemberships/Get", data={"id": membership_id})["object"]
                .get("status", {})
                .get("state")
            ),
            until=lambda state: state == "PROJECT_MEMBERSHIP_STATE_READY",
            retries=60,
            delay=2,
            description="project membership ready",
            resource_kind=WaitResourceKind.PROJECT_MEMBERSHIP,
            resource_id=membership_id,
        )

        def membership_visible() -> bool:
            jwt_cli_user.relogin()
            fresh_user = GRPCClient(address=jwt_grpc_tenant1.address, token_factory=jwt_grpc_tenant1._token_factory)
            try:
                return _get_or_none(fresh_user, PUBLIC_API, "Projects", project_id) is not None
            except subprocess.CalledProcessError as exc:
                if exc.returncode == 71:
                    return False
                raise

        poll_until(
            fn=membership_visible,
            until=bool,
            retries=30,
            delay=2,
            description="project membership visible to tenant user",
            resource_kind=WaitResourceKind.PROJECT,
            resource_id=project_id,
        )
        user = GRPCClient(address=jwt_grpc_tenant1.address, token_factory=jwt_grpc_tenant1._token_factory)
        _create_owned(
            user,
            PUBLIC_API,
            "ComputeInstances",
            {
                "id": control_id,
                "metadata": {"name": control_name, "project": project, "labels": {"e2e-owner": owner}},
                "spec": vm_spec,
            },
            pending,
            owned,
        )
        if _get_or_none(user, PUBLIC_API, "ComputeInstances", control_id) is None:
            raise AssertionError("The user cannot see the control VM before membership removal")
        cr_name = wait_for_cr(k8s=k8s_hub_client, uuid=control_id)
        wait_for_provision(k8s=k8s_hub_client, name=cr_name)
        wait_for_running(k8s=k8s_hub_client, name=cr_name)

        private_grpc.call(service=f"{PRIVATE_API}.ProjectMemberships/Delete", data={"id": membership_id})
        _wait_absent(
            private_grpc, PRIVATE_API, "ProjectMemberships", membership_id, WaitResourceKind.PROJECT_MEMBERSHIP
        )
        owned.remove(("ProjectMemberships", membership_id))

        def access_revoked() -> bool:
            jwt_cli_user.relogin()
            try:
                visible = json.loads(
                    jwt_cli_user._run(
                        "--project",
                        project,
                        "get",
                        "computeinstances",
                        "--filter",
                        f"this.metadata.name == {json.dumps(control_name)} "
                        f"&& this.metadata.project == {json.dumps(project)}",
                        "-o",
                        "json",
                    )
                )
            except subprocess.CalledProcessError as exc:
                if _rpc_code(exc) in {"notfound", "permissiondenied"}:
                    return True
                raise
            return not any(
                item.get("id") == control_id for item in (visible if isinstance(visible, list) else [visible])
            )

        poll_until(
            fn=access_revoked,
            until=bool,
            retries=30,
            delay=2,
            description="destination-project access revocation",
            resource_kind=WaitResourceKind.PROJECT,
            resource_id=project_id,
        )
        if _get_or_none(jwt_grpc_tenant1_admin, PUBLIC_API, "ComputeInstances", control_id) is None:
            raise AssertionError("The control VM disappeared instead of becoming inaccessible")
        user = GRPCClient(address=jwt_grpc_tenant1.address, token_factory=jwt_grpc_tenant1._token_factory)
        if _get_or_none(user, PUBLIC_API, "DiskImages", image_id) is None:
            raise AssertionError("The user lost access to the test DiskImage")

        try:
            _create_owned(
                user,
                PUBLIC_API,
                "ComputeInstances",
                {
                    "id": denied_id,
                    "metadata": {"name": denied_name, "project": project, "labels": {"e2e-owner": owner}},
                    "spec": vm_spec,
                },
                pending,
                owned,
            )
        except subprocess.CalledProcessError as exc:
            code = _rpc_code(exc)
            if code in {"alreadyexists", "invalidargument", "notfound", "permissiondenied", "unauthenticated"}:
                if _get_or_none(jwt_grpc_tenant1_admin, PUBLIC_API, "ComputeInstances", denied_id) is not None:
                    raise AssertionError("Rejected VM creation left an API object") from exc
                if not k8s_hub_client.is_absent_by_label(
                    resource="computeinstances.osac.openshift.io",
                    label=f"osac.openshift.io/computeinstance-uuid={denied_id}",
                ):
                    raise AssertionError("Rejected VM creation left a ComputeInstance CR") from exc
                pending.remove(("ComputeInstances", denied_id))
            if exc.returncode != 71 or code != "permissiondenied":
                raise AssertionError("VM creation did not return a destination-project authorization denial") from exc
        else:
            raise AssertionError("VM creation in an inaccessible destination project was accepted")
    finally:
        clients = {
            "Projects": (jwt_grpc_tenant1_admin, PUBLIC_API, WaitResourceKind.PROJECT),
            "ProjectMemberships": (private_grpc, PRIVATE_API, WaitResourceKind.PROJECT_MEMBERSHIP),
            "ComputeInstances": (jwt_grpc_tenant1_admin, PUBLIC_API, WaitResourceKind.COMPUTE_INSTANCE),
        }
        errors: list[Exception] = []
        for kind, resource_id in list(pending):
            client, api, _ = clients[kind]
            try:
                obj = _get_or_none(client, api, kind, resource_id)
                if obj is None:
                    raise RuntimeError(f"{kind} creation outcome is uncertain for {resource_id}")
                if obj.get("metadata", {}).get("labels", {}).get("e2e-owner") != owner:
                    raise RuntimeError(f"{kind} ownership does not match for {resource_id}")
                owned.add((kind, resource_id))
                pending.remove((kind, resource_id))
            except Exception as exc:
                errors.append(exc)
        for kind in ("ComputeInstances", "ProjectMemberships", "Projects"):
            for item_kind, resource_id in list(owned):
                if item_kind != kind or (kind == "Projects" and errors):
                    continue
                client, api, wait_kind = clients[kind]
                try:
                    obj = _get_or_none(client, api, kind, resource_id)
                    if obj is not None:
                        if obj.get("metadata", {}).get("labels", {}).get("e2e-owner") != owner:
                            raise RuntimeError(f"{kind} ownership does not match for {resource_id}")
                        client.call(service=f"{api}.{kind}/Delete", data={"id": resource_id})
                    _wait_absent(client, api, kind, resource_id, wait_kind)
                    if kind == "ComputeInstances":
                        poll_until(
                            fn=lambda resource_id=resource_id: k8s_hub_client.is_absent_by_label(
                                resource="computeinstances.osac.openshift.io",
                                label=f"osac.openshift.io/computeinstance-uuid={resource_id}",
                            ),
                            until=bool,
                            retries=120,
                            delay=5,
                            description="owned VM CR removal",
                            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                            resource_id=resource_id,
                        )
                except Exception as exc:
                    errors.append(exc)
        if errors:
            raise ExceptionGroup("Test resource cleanup incomplete; preserve the project for inspection", errors)
