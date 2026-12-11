"""Verify the zero-default tenant quota VM journey on an existing deployment.

This test is opt-in and is not intended for CI. Run it alone, without xdist,
because the rest of the E2E suite seeds shared quota defaults. Do not run
other quota-changing tests concurrently::

    export KUBECONFIG=/path/to/kubeconfig
    export OSAC_NAMESPACE=osac  # adjust to the installation
    export OSAC_RUN_TENANT_QUOTA_TEST=true
    # Adjust the Keycloak namespace/secret if your installation differs.
    export OSAC_KEYCLOAK_ADMIN_PASSWORD="$(oc -n keycloak get secret keycloak-admin-credentials \
        -o jsonpath='{.data.admin-password}' | base64 -d)"
    uv run pytest -n 0 -s --log-cli-level=INFO \
        tests/e2e/vmaas/regression/test_tenant_quota.py

Prerequisites: enable quota enforcement on the deployment (Helm value
``global.quota.enabled=true``); all configured default quota limits must be
zero, and missing defaults also mean zero. One existing VM must be Running,
with capacity and installed infrastructure for two more. This test does not
change global defaults or enable quota for the deployment. It requires ``oc``,
``grpcurl``, ``curl``, ``jq`` and the ``osac`` CLI on PATH; the kubeconfig
identity must have provider-admin access. The test creates and removes its own
tenant, identity, networking, catalog assets, and VMs.

The test uses a published shared VM catalog item as a blueprint when one is
available. Set ``OSAC_QUOTA_VM_CATALOG_ID`` if there are several. If none exists,
it selects a shared VM template, shared available disk image, active non-GPU
instance type, and active storage tier. When a choice is ambiguous, set
``OSAC_QUOTA_VM_TEMPLATE_ID``, ``OSAC_QUOTA_DISK_IMAGE_ID``,
``OSAC_QUOTA_INSTANCE_TYPE_ID``, or ``OSAC_QUOTA_STORAGE_TIER_ID`` to the
appropriate resource ID. ``OSAC_QUOTA_BOOT_DISK_GIB`` defaults to 10. The test
creates its own type, image, and catalog item. The tier is reused and its
existing per-tenant storage provisioning applies. Other optional E2E
settings are ``OSAC_CLI_PATH``, ``OSAC_SERVICE_ACCOUNT``,
``OSAC_FULFILLMENT_ADDRESS``, ``OSAC_FULFILLMENT_PRIVATE_ADDRESS``, and
``OSAC_KEYCLOAK_URL``. ``OSAC_KEYCLOAK_ADMIN_USERNAME`` defaults to ``admin``.
See the standard E2E fixtures for their defaults.

If cleanup fails, test-owned catalog items can remain while their tenant or
VMs still exist. The test reports these items and does not reuse them. Remove
them only after confirming that the tenant and its VMs are gone.
"""

from __future__ import annotations

import base64
import ipaddress
import json
import logging
import os
import secrets
import shlex
import subprocess
from collections.abc import Callable
from contextlib import ExitStack
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import allocate_worker_subnet, unique_name, wait_for_tenant_default_networking_ready
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.keycloak_admin import get_admin_token, set_user_password
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, poll_until
from tests.e2e.core.sanitize import sanitize_text
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = [
    pytest.mark.regression,
    pytest.mark.serial,
    pytest.mark.preserve_quota_defaults,
    pytest.mark.skipif(
        os.environ.get("OSAC_RUN_TENANT_QUOTA_TEST") != "true",
        reason="Set OSAC_RUN_TENANT_QUOTA_TEST=true to run this test manually",
    ),
]
logger = logging.getLogger(__name__)
_OWNER_LABEL = "osac-e2e-quota-owner"
_CATALOG_LABEL = "osac-e2e-tenant-quota"


# Only this module overrides suite bootstrap fixtures: those fixtures seed
# cluster-wide quota defaults and create unrelated shared users/resources.
@pytest.fixture(scope="session")
def quota_defaults() -> None:
    pass


@pytest.fixture(scope="session")
def cluster_tenants() -> None:
    pass


@pytest.fixture(scope="session")
def ensure_tenants() -> None:
    pass


@pytest.fixture(scope="session")
def ensure_jwt_users() -> None:
    pass


@pytest.fixture(scope="session")
def setup_organization_memberships() -> None:
    pass


@pytest.fixture(scope="session")
def _wait_for_default_networking_ready() -> None:
    pass


@pytest.fixture(scope="session")
def _wait_for_tenant_storage_ready() -> None:
    pass


@pytest.fixture(scope="session")
def _set_cli_default_instance_type() -> None:
    pass


@pytest.fixture(scope="session")
def _set_cli_default_disk_image() -> None:
    pass


@pytest.fixture(scope="session")
def _set_cli_default_storage_tier() -> None:
    pass


def _list(grpc: GRPCClient, service: str, expression: str = "") -> list[dict[str, Any]]:
    """Read all pages; a partial list must not be mistaken for absence."""
    items: list[dict[str, Any]] = []
    offset = 0
    while True:
        request: dict[str, Any] = {"offset": offset, "limit": 100}
        if expression:
            request["filter"] = expression
        result = grpc.call(service=f"{PRIVATE_API}.{service}/List", data=request, emit_defaults=True)
        page = result.get("items", [])
        items.extend(page)
        if len(items) >= int(result["total"]):
            return items
        assert page, f"Incomplete {service} list at offset {offset}"
        offset += len(page)


def _owned(grpc: GRPCClient, service: str, tenant: str, name: str) -> list[dict[str, Any]]:
    expression = f"this.metadata.tenant == {json.dumps(tenant)} && this.metadata.name == {json.dumps(name)}"
    return _list(grpc, service, expression)


def _owned_id(grpc: GRPCClient, service: str, tenant: str, name: str, kind: WaitResourceKind) -> str:
    def find() -> list[dict[str, Any]]:
        items = _owned(grpc, service, tenant, name)
        assert len(items) <= 1, f"Multiple {service} resources named {name}"
        return items

    items = poll_until(
        fn=find,
        until=bool,
        retries=30,
        delay=2,
        description=f"{kind.value} {name} to appear",
        resource_kind=kind,
        resource_id=name,
    )
    return str(items[0]["id"])


def _get(grpc: GRPCClient, service: str, resource_id: str) -> dict[str, Any]:
    return grpc.call(service=f"{PRIVATE_API}.{service}/Get", data={"id": resource_id})["object"]


def _delete(grpc: GRPCClient, service: str, resource_id: str, kind: WaitResourceKind) -> None:
    grpc.call(service=f"{PRIVATE_API}.{service}/Delete", data={"id": resource_id})

    def absent() -> bool:
        try:
            _get(grpc, service, resource_id)
        except subprocess.CalledProcessError as exc:
            if exc.returncode == 69:  # grpcurl's 64 + gRPC NotFound (5)
                return True
            raise
        return False

    poll_until(
        fn=absent,
        until=bool,
        retries=180,
        delay=5,
        description=f"{service} {resource_id} removal",
        resource_kind=kind,
        resource_id=resource_id,
    )


def _create_test_tenant(grpc: GRPCClient, cleanup: ExitStack, tenant: str) -> str:
    owner = secrets.token_hex(16)

    def remove_owned_tenant() -> None:
        found = grpc.get_tenant_by_name(name=tenant)
        if found is None:
            return
        labels = found.get("metadata", {}).get("labels", {})
        if labels.get(_OWNER_LABEL) != owner:
            raise RuntimeError(f"Retaining tenant {tenant}: test ownership label does not match")
        _delete(grpc, "Tenants", found["id"], WaitResourceKind.TENANT)

    cleanup.callback(remove_owned_tenant)
    logger.info("Test tenant: %s", tenant)
    return grpc.call(
        service=f"{PRIVATE_API}.Tenants/Create",
        data={"object": {"metadata": {"name": tenant, "labels": {_OWNER_LABEL: owner}}}},
    )["object"]["id"]


def _quota_snapshot(grpc: GRPCClient, tenant: str, stage: str) -> dict[str, Any]:
    defaults = _list(grpc, "QuotaDefaultLimits")
    limits = _list(grpc, "QuotaLimits", f"this.metadata.tenant == {json.dumps(tenant)}")
    report = grpc.call(service=f"{PRIVATE_API}.QuotaUsage/Get", data={"tenant": tenant}, emit_defaults=True)["report"]

    def visible(items: list[dict[str, Any]]) -> list[dict[str, Any]]:
        return [
            {
                "id": item.get("id"),
                "name": item.get("metadata", {}).get("name"),
                "project": item.get("metadata", {}).get("project"),
                "spec": item.get("spec"),
                "status": item.get("status"),
            }
            for item in items
        ]

    logger.info(
        "Quota at %s: %s",
        stage,
        json.dumps({"defaults": visible(defaults), "limits": visible(limits), "report": report}),
    )
    return report


def _dimension(report: dict[str, Any], dimension: str) -> tuple[int, int]:
    rows = [row for row in report.get("dimensions", []) if row["dimension"] == dimension]
    assert len(rows) <= 1, f"Duplicate quota dimension {dimension}"
    return (int(rows[0].get("usage", 0)), int(rows[0].get("limit", 0))) if rows else (0, 0)


def _usage(report: dict[str, Any]) -> dict[str, int]:
    return {
        row["dimension"]: int(row.get("usage", 0)) for row in report.get("dimensions", []) if int(row.get("usage", 0))
    }


def _wait_quota(grpc: GRPCClient, tenant: str, expected: dict[str, tuple[int, int]]) -> None:
    def matches() -> bool:
        report = grpc.call(service=f"{PRIVATE_API}.QuotaUsage/Get", data={"tenant": tenant}, emit_defaults=True)[
            "report"
        ]
        return all(_dimension(report, dimension) == values for dimension, values in expected.items())

    poll_until(
        fn=matches,
        until=bool,
        retries=30,
        delay=3,
        description=f"quota limits and usage for tenant {tenant}",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant,
    )


def _expect_quota_error(cli: OsacCLI, args: list[str], tenant: str, dimensions: set[str]) -> None:
    output, rc = cli._run_unchecked(*args)
    output = sanitize_text(output)
    logger.info("Actual CLI error (exit %s):\n%s", rc, output)
    assert rc != 0, f"CLI unexpectedly accepted {' '.join(args)}"
    assert "quota exceeded" in output.lower(), output
    assert tenant in output, output
    assert any(dimension in output for dimension in dimensions), output


def _wait_running(grpc: GRPCClient, instance_id: str) -> None:
    def state() -> str:
        value = _get(grpc, "ComputeInstances", instance_id).get("status", {}).get("state", "")
        assert value not in {"COMPUTE_INSTANCE_STATE_FAILED", "COMPUTE_INSTANCE_STATE_ERROR"}, value
        return value

    poll_until(
        fn=state,
        until=lambda value: value == "COMPUTE_INSTANCE_STATE_RUNNING",
        retries=180,
        delay=5,
        description=f"ComputeInstance {instance_id} running",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=instance_id,
    )


def _field_value(field: dict[str, Any]) -> Any:  # noqa: ANN401
    return field.get("locked", field.get("editable", {}).get("defaultValue"))


def _select_blueprint_resource(
    grpc: GRPCClient, service: str, env_name: str, eligible: Callable[[dict[str, Any]], bool]
) -> dict[str, Any]:
    items = [item for item in _list(grpc, service) if eligible(item)]
    selected = os.environ.get(env_name)
    if selected:
        items = [item for item in items if item.get("id") == selected]
        assert len(items) == 1, f"{env_name} does not identify a unique eligible {service} resource"
    else:
        assert items, f"No eligible {service} resources found; provision one before running this test"
        assert len(items) == 1, f"Found {len(items)} eligible {service} resources; set {env_name} to select one"
    return items[0]


def _blueprint_from_resources(
    grpc: GRPCClient,
) -> tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int]:
    template = _select_blueprint_resource(
        grpc,
        "ComputeInstanceTemplates",
        "OSAC_QUOTA_VM_TEMPLATE_ID",
        lambda item: item.get("metadata", {}).get("tenant") == "shared",
    )
    assert not any(parameter.get("required") for parameter in template.get("parameters", [])), (
        "The selected VM template requires parameters; use a published shared catalog item "
        "with configured template parameters"
    )
    image = _select_blueprint_resource(
        grpc,
        "DiskImages",
        "OSAC_QUOTA_DISK_IMAGE_ID",
        lambda item: (
            item.get("metadata", {}).get("tenant") == "shared"
            and item.get("spec", {}).get("lifecycle") == "DISK_IMAGE_LIFECYCLE_AVAILABLE"
        ),
    )
    instance_type = _select_blueprint_resource(
        grpc,
        "InstanceTypes",
        "OSAC_QUOTA_INSTANCE_TYPE_ID",
        lambda item: (
            item.get("spec", {}).get("state") == "INSTANCE_TYPE_STATE_ACTIVE" and not item.get("spec", {}).get("gpu")
        ),
    )
    tier = _select_blueprint_resource(
        grpc,
        "StorageTiers",
        "OSAC_QUOTA_STORAGE_TIER_ID",
        lambda item: (
            item.get("status", {}).get("state") == "STORAGE_TIER_STATE_ACTIVE"
            and bool(item.get("spec", {}).get("backends"))
        ),
    )
    size = int(os.environ.get("OSAC_QUOTA_BOOT_DISK_GIB", "10"))
    assert size > 0, "OSAC_QUOTA_BOOT_DISK_GIB must be positive"
    spec = instance_type["spec"]
    assert int(spec["vcpus"]) > 0 and int(spec["memoryGib"]) > 0
    catalog = {"template": {"id": template["id"]}, "fields": {"bootDisk": {"sizeGib": {"locked": size}}}}
    return catalog, spec, image["spec"], tier, size


def _blueprint(grpc: GRPCClient) -> tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int]:
    __tracebackhide__ = True  # Catalog parameter policies may contain sensitive values.
    catalog_id = os.environ.get("OSAC_QUOTA_VM_CATALOG_ID")
    if not catalog_id:
        items = [
            item
            for item in _list(grpc, "ComputeInstanceCatalogItems")
            if item.get("published") and item.get("metadata", {}).get("tenant") == "shared"
        ]
        retained = [item for item in items if item.get("metadata", {}).get("labels", {}).get(_CATALOG_LABEL) == "true"]
        if retained:
            logger.warning(
                "Ignoring retained quota test catalog items: %s; remove them only after their tenants and VMs are gone",
                [(item.get("metadata", {}).get("name"), item.get("id")) for item in retained],
            )
        items = [item for item in items if item not in retained]
        if not items:
            return _blueprint_from_resources(grpc)
        assert len(items) == 1, (
            "Set OSAC_QUOTA_VM_CATALOG_ID to a published shared VM catalog item; candidates: "
            + str([(item.get("metadata", {}).get("name"), item.get("id")) for item in items])
        )
        catalog_id = items[0]["id"]
    catalog = _get(grpc, "ComputeInstanceCatalogItems", catalog_id)
    assert catalog.get("published") and catalog.get("metadata", {}).get("tenant") == "shared", (
        "VM catalog blueprint must be published and shared"
    )
    assert catalog.get("metadata", {}).get("labels", {}).get(_CATALOG_LABEL) != "true", (
        "A retained quota test catalog item cannot be used as a blueprint"
    )
    fields = catalog["fields"]
    instance_type = _get(grpc, "InstanceTypes", _field_value(fields["instanceType"])["id"])["spec"]
    image = _get(grpc, "DiskImages", _field_value(fields["diskImage"])["id"])["spec"]
    boot = fields["bootDisk"]
    tier = _get(grpc, "StorageTiers", _field_value(boot["storageTier"])["id"])
    size = int(_field_value(boot["sizeGib"]))
    assert size > 0 and int(instance_type["vcpus"]) > 0 and int(instance_type["memoryGib"]) > 0
    assert not instance_type.get("gpu") and tier.get("spec", {}).get("backends")
    assert tier.get("status", {}).get("state") == "STORAGE_TIER_STATE_ACTIVE", "Storage tier must be active"
    assert not (_field_value(fields.get("additionalDisks", {})) or {}).get("items")
    assert not _field_value(fields.get("autoExternalIpAttachment", {}))
    return catalog, instance_type, image, tier, size


def _vm_quota_amounts(
    blueprint: tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int],
) -> dict[str, int]:
    _, instance_type, _, tier, size = blueprint
    return {
        "compute.vcpus": int(instance_type["vcpus"]),
        "compute.memory_gib": int(instance_type["memoryGib"]),
        "storage.volumes": 1,
        f"storage.{tier['metadata']['name']}.gib": size,
    }


def _tenant_cli(
    grpc: GRPCClient,
    cleanup: ExitStack,
    tenant: str,
    tenant_id: str,
    tmp_path: Path,
    namespace: str,
    fulfillment_address: str,
    keycloak_url: str,
    keycloak_admin_password: str,
) -> OsacCLI:
    __tracebackhide__ = True  # This frame holds the temporary tenant password.

    def ready() -> dict[str, Any]:
        obj = _get(grpc, "Tenants", tenant_id)
        assert obj.get("status", {}).get("state") != "TENANT_STATE_FAILED", "Tenant onboarding failed"
        return obj

    obj = poll_until(
        fn=ready,
        until=lambda item: (
            item.get("status", {}).get("state") == "TENANT_STATE_SYNCED"
            and bool(item.get("status", {}).get("breakGlassUserId"))
            and bool(item.get("spec", {}).get("breakGlassCredentialsSecret", {}).get("id"))
        ),
        retries=120,
        delay=5,
        description=f"tenant {tenant} identity onboarding",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_id,
    )
    credential = _get(grpc, "Secrets", obj["spec"]["breakGlassCredentialsSecret"]["id"])
    username = base64.b64decode(credential["data"]["username"]).decode()
    assert username == f"{tenant}-osac-break-glass"
    password = "Aa1" + secrets.token_hex(24)
    admin_token = get_admin_token(
        keycloak_url=keycloak_url,
        username=os.environ.get("OSAC_KEYCLOAK_ADMIN_USERNAME", "admin"),
        password=keycloak_admin_password,
    )
    set_user_password(
        keycloak_url=keycloak_url, admin_token=admin_token, user_id=obj["status"]["breakGlassUserId"], password=password
    )
    users = _list(grpc, "Users", f"this.spec.username == {json.dumps(username)}")
    users = [user for user in users if user.get("metadata", {}).get("tenant") == tenant]
    assert len(users) <= 1, "Multiple OSAC users for the new tenant identity"
    user_id = (
        users[0]["id"]
        if users
        else grpc.call(
            service=f"{PRIVATE_API}.Users/Create",
            data={
                "object": {
                    "metadata": {"name": username, "tenant": tenant},
                    "spec": {"username": username, "email": f"break-glass@{tenant}.osac.local", "enabled": True},
                }
            },
        )["object"]["id"]
    )
    role_id = grpc.call(
        service=f"{PRIVATE_API}.RoleBindings/Create",
        data={
            "object": {
                "metadata": {"name": f"{tenant}-admin", "tenant": tenant},
                "spec": {"role": {"name": "tenant-admin", "tenant": "shared"}, "users": [{"id": user_id}]},
            }
        },
    )["object"]["id"]
    cleanup.callback(_delete, grpc, "RoleBindings", role_id, WaitResourceKind.ROLE_BINDING)
    poll_until(
        fn=lambda: _get(grpc, "RoleBindings", role_id).get("status", {}).get("state", ""),
        until=lambda state: state == "ROLE_BINDING_STATE_READY",
        retries=60,
        delay=3,
        description=f"tenant {tenant} administrator role",
        resource_kind=WaitResourceKind.ROLE_BINDING,
        resource_id=role_id,
    )
    password_file = tmp_path / "password"
    cleanup.callback(password_file.unlink, missing_ok=True)
    password_file.write_text(password)
    password_file.chmod(0o600)
    token_script = tmp_path / "token.sh"
    cleanup.callback(token_script.unlink, missing_ok=True)
    token_script.write_text(
        "#!/bin/sh\nset -eu\n"
        f"curl -skf {shlex.quote(keycloak_url + '/realms/osac/protocol/openid-connect/token')} "
        "--data-urlencode grant_type=password --data-urlencode client_id=osac-cli "
        "--data-urlencode 'scope=openid organization' "
        f"--data-urlencode {shlex.quote('username=' + username)} "
        f"--data-urlencode {shlex.quote('password@' + str(password_file))} | jq -er .access_token\n"
    )
    token_script.chmod(0o700)
    cli = OsacCLI(
        binary=os.environ.get("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address.rsplit(':', 1)[0]}",
        token_script=f"sh {shlex.quote(str(token_script))}",
        namespace=namespace,
    )
    cleanup.callback(cli.close)
    return cli


def _create_catalog(
    grpc: GRPCClient,
    cleanup: ExitStack,
    name: str,
    tenant_id: str,
    blueprint: tuple[dict[str, Any], dict[str, Any], dict[str, Any], dict[str, Any], int],
) -> str:
    __tracebackhide__ = True  # The blueprint can contain template parameter values.
    catalog, instance_type, image, tier, _ = blueprint

    def remove_after_tenant(service: str, resource_id: str, kind: WaitResourceKind) -> None:
        try:
            _get(grpc, "Tenants", tenant_id)
        except subprocess.CalledProcessError as exc:
            if exc.returncode == 69:
                _delete(grpc, service, resource_id, kind)
                return
            raise
        raise RuntimeError(f"Retaining {service} {resource_id}: tenant {tenant_id} is not yet removed")

    type_id = grpc.create_instance_type(
        name=name, vcpus=int(instance_type["vcpus"]), memory_gib=int(instance_type["memoryGib"])
    )
    cleanup.callback(remove_after_tenant, "InstanceTypes", type_id, WaitResourceKind.INSTANCE_TYPE)
    image_spec = {
        key: image[key] for key in ("sourceType", "sourceRef", "guestOsFamily", "architecture") if key in image
    }
    image_id = grpc.call(
        service=f"{PRIVATE_API}.DiskImages/Create", data={"object": {"metadata": {"name": name}, "spec": image_spec}}
    )["object"]["id"]
    cleanup.callback(remove_after_tenant, "DiskImages", image_id, WaitResourceKind.DISK_IMAGE)
    tier_id = tier["id"]
    catalog_object: dict[str, Any] = {
        "metadata": {"name": name, "labels": {_CATALOG_LABEL: "true"}},
        "title": name,
        "published": True,
        "template": {"id": catalog["template"]["id"], "tenant": "shared"},
        "fields": {
            "instanceType": {"editable": {"defaultValue": {"id": type_id, "shared": True}}},
            "diskImage": {"editable": {"defaultValue": {"id": image_id, "shared": True}}},
            "bootDisk": {
                "sizeGib": catalog["fields"]["bootDisk"]["sizeGib"],
                "storageTier": {"editable": {"defaultValue": {"id": tier_id}}},
            },
        },
    }
    if "templateParameters" in catalog:
        catalog_object["templateParameters"] = catalog["templateParameters"]
    catalog_id = grpc.call(
        service=f"{PRIVATE_API}.ComputeInstanceCatalogItems/Create", data={"object": catalog_object}
    )["object"]["id"]
    cleanup.callback(
        remove_after_tenant, "ComputeInstanceCatalogItems", catalog_id, WaitResourceKind.COMPUTE_INSTANCE_CATALOG_ITEM
    )
    for service, resource_id, kind, section, field, expected in (
        ("InstanceTypes", type_id, WaitResourceKind.INSTANCE_TYPE, "spec", "state", "INSTANCE_TYPE_STATE_ACTIVE"),
        ("DiskImages", image_id, WaitResourceKind.DISK_IMAGE, "spec", "lifecycle", "DISK_IMAGE_LIFECYCLE_AVAILABLE"),
        (
            "ComputeInstanceCatalogItems",
            catalog_id,
            WaitResourceKind.COMPUTE_INSTANCE_CATALOG_ITEM,
            None,
            "published",
            True,
        ),
    ):
        poll_until(
            fn=lambda service=service, resource_id=resource_id: _get(grpc, service, resource_id),
            until=lambda obj, section=section, field=field, expected=expected: (
                (obj.get(section, {}) if section else obj).get(field) == expected
            ),
            retries=60,
            delay=2,
            description=f"{kind.value} {resource_id} available",
            resource_kind=kind,
            resource_id=resource_id,
        )
    logger.info(
        "Test catalog assets: type=%s image=%s existing-tier=%s catalog=%s", type_id, image_id, tier_id, catalog_id
    )
    return catalog_id


def _delete_owned(grpc: GRPCClient, service: str, tenant: str, names: list[str], kind: WaitResourceKind) -> None:
    """Also clean up a resource unexpectedly accepted by a negative test."""
    errors: list[Exception] = []
    for name in names:
        try:
            for item in _owned(grpc, service, tenant, name):
                _delete(grpc, service, item["id"], kind)
        except Exception as exc:
            errors.append(exc)
    if errors:
        raise ExceptionGroup(f"Failed to remove test-owned {service}", errors)


def _unused_network(grpc: GRPCClient) -> str:
    existing = [
        ipaddress.ip_network(item["spec"]["ipv4Cidr"])
        for item in _list(grpc, "VirtualNetworks")
        if item.get("spec", {}).get("ipv4Cidr")
    ]
    for _ in range(32):
        candidate = allocate_worker_subnet()
        if not any(net.version == 4 and candidate.overlaps(net) for net in existing):
            return str(candidate)
    pytest.fail("No unused test network CIDR is available")


def _wait_ready(grpc: GRPCClient, service: str, resource_id: str, kind: WaitResourceKind, state: str) -> None:
    poll_until(
        fn=lambda: _get(grpc, service, resource_id).get("status", {}).get("state", ""),
        until=lambda value: value == state,
        retries=120,
        delay=5,
        description=f"{kind.value} {resource_id} ready",
        resource_kind=kind,
        resource_id=resource_id,
    )


def _wait_tenant_storage(grpc: GRPCClient, k8s: K8sClient, tenant: str, tier: dict[str, Any]) -> None:
    __tracebackhide__ = True  # The private storage backend can contain credentials.
    tier_name = tier["metadata"]["name"]
    # The storage controller classifies a tier from its first backend association.
    backend_id = tier["spec"]["backends"][0]["backendId"]
    csp_managed = _get(grpc, "StorageBackends", backend_id).get("spec", {}).get("cspManaged", False)
    assert isinstance(csp_managed, bool), "Storage backend cspManaged must be a boolean"
    condition_type = "StorageReady" if csp_managed else "ClusterStorageReady"
    tenant_observed = False

    def ready() -> bool:
        nonlocal tenant_observed
        try:
            status = k8s.get_json(resource="tenants", name=tenant).get("status", {})
        except CommandFailed as exc:
            output = exc.stderr or exc.stdout or ""
            if isinstance(output, bytes):
                output = output.decode(errors="replace")
            if not tenant_observed and k8s._is_not_found(output=output, resource="tenant", name=tenant):
                return False
            raise
        tenant_observed = True
        condition_ready = any(
            condition.get("type") == condition_type and condition.get("status") == "True"
            for condition in status.get("conditions", [])
        )
        # StorageReady can stay true after a CSP tier disappears; the resolved
        # storage class list is refreshed on every reconciliation.
        return condition_ready and any(
            item.get("tier") == tier_name and item.get("name") for item in status.get("storageClasses", [])
        )

    poll_until(
        fn=ready,
        until=bool,
        retries=180,
        delay=5,
        description=f"tenant {tenant} storage tier {tier_name} ready",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant,
    )


def _run_quota_journey(
    grpc: GRPCClient,
    k8s: K8sClient,
    tmp_path: Path,
    namespace: str,
    fulfillment_address: str,
    keycloak_url: str,
    keycloak_admin_password: str,
    networking_provisioning_enabled: bool,
) -> None:
    __tracebackhide__ = True  # This frame receives the Keycloak administrator password.
    instances = _list(grpc, "ComputeInstances")
    assert any(item.get("status", {}).get("state") == "COMPUTE_INSTANCE_STATE_RUNNING" for item in instances), (
        "The deployment must already have a running VM"
    )
    blueprint = _blueprint(grpc)
    defaults = _list(grpc, "QuotaDefaultLimits")
    assert all(int(item.get("spec", {}).get("value", 0)) == 0 for item in defaults), (
        "All configured quota defaults must be zero; run this test alone on a deployment with zero defaults"
    )
    logger.info("Quota defaults before creating the tenant: %s", json.dumps([item.get("spec") for item in defaults]))
    cidr = _unused_network(grpc)
    name = unique_name("quota")
    tenant = unique_name("quota-tenant")
    network = f"{name}-net"
    subnet = f"{name}-subnet"
    security_group = f"{name}-sg"
    first, second = f"{name}-vm1", f"{name}-vm2"
    network_dimension = "network.virtual_networks"
    vm_amounts = _vm_quota_amounts(blueprint)
    # Keep catalog assets until the test tenant and its VMs are removed.
    with ExitStack() as catalog_cleanup, ExitStack() as cleanup:
        tenant_id = _create_test_tenant(grpc, cleanup, tenant)
        assert not _list(grpc, "QuotaLimits", f"this.metadata.tenant == {json.dumps(tenant)}"), (
            "New test tenant unexpectedly has quota overrides"
        )
        cli = _tenant_cli(
            grpc,
            cleanup,
            tenant,
            tenant_id,
            tmp_path,
            namespace,
            fulfillment_address,
            keycloak_url,
            keycloak_admin_password,
        )
        cleanup.callback(_delete_owned, grpc, "VirtualNetworks", tenant, [network], WaitResourceKind.VIRTUAL_NETWORK)
        report = _quota_snapshot(grpc, tenant, "before zero-quota rejection")
        before_usage = _usage(report)
        network_usage, network_limit = _dimension(report, network_dimension)
        assert (network_usage, network_limit) == (0, 0), "Expected zero starting network usage and default quota"
        _expect_quota_error(
            cli, ["create", "virtualnetwork", "--name", network, "--ipv4-cidr", cidr], tenant, {network_dimension}
        )
        assert not _owned(grpc, "VirtualNetworks", tenant, network), "Rejected network was persisted"
        report = _quota_snapshot(grpc, tenant, "after zero-quota rejection")
        assert _dimension(report, network_dimension) == (network_usage, 0)
        assert _usage(report) == before_usage, "Rejected network changed quota usage"

        # Onboarding creates one default network; the VM gets a second,
        # isolated network and a subnet owned by this test.
        one_vm = {network_dimension: 2, **vm_amounts}
        if networking_provisioning_enabled:
            one_vm.update({"network.external_ips": 1, "network.nat_gateways": 1})
        for dimension, value in one_vm.items():
            grpc.upsert_quota_limit(tenant=tenant, dimension=dimension, value=value)
        grpc.call(service=f"{PRIVATE_API}.Tenants/Signal", data={"id": tenant_id})
        wait_for_tenant_default_networking_ready(grpc=grpc, tenant_name=tenant)
        _wait_quota(grpc, tenant, {dimension: (0, value) for dimension, value in vm_amounts.items()})
        _quota_snapshot(grpc, tenant, "after granting one-VM quota")
        catalog_id = _create_catalog(grpc, catalog_cleanup, name, tenant_id, blueprint)
        _wait_tenant_storage(grpc, k8s, tenant, blueprint[3])
        cli._run("create", "virtualnetwork", "--name", network, "--ipv4-cidr", cidr)
        vn_id = _owned_id(grpc, "VirtualNetworks", tenant, network, WaitResourceKind.VIRTUAL_NETWORK)
        _wait_ready(grpc, "VirtualNetworks", vn_id, WaitResourceKind.VIRTUAL_NETWORK, "VIRTUAL_NETWORK_STATE_READY")
        cleanup.callback(_delete_owned, grpc, "Subnets", tenant, [subnet], WaitResourceKind.SUBNET)
        cli._run("create", "subnet", "--name", subnet, "--virtual-network", vn_id, "--ipv4-cidr", cidr)
        subnet_id = _owned_id(grpc, "Subnets", tenant, subnet, WaitResourceKind.SUBNET)
        _wait_ready(grpc, "Subnets", subnet_id, WaitResourceKind.SUBNET, "SUBNET_STATE_READY")
        cleanup.callback(
            _delete_owned, grpc, "SecurityGroups", tenant, [security_group], WaitResourceKind.SECURITY_GROUP
        )
        cli._run("create", "securitygroup", "--name", security_group, "--virtual-network", vn_id)
        security_group_id = _owned_id(grpc, "SecurityGroups", tenant, security_group, WaitResourceKind.SECURITY_GROUP)
        _wait_ready(
            grpc, "SecurityGroups", security_group_id, WaitResourceKind.SECURITY_GROUP, "SECURITY_GROUP_STATE_READY"
        )
        _wait_quota(grpc, tenant, {network_dimension: (2, 2)})
        cleanup.callback(
            _delete_owned, grpc, "ComputeInstances", tenant, [first, second], WaitResourceKind.COMPUTE_INSTANCE
        )
        _quota_snapshot(grpc, tenant, "after creating the test catalog")

        first_id = cli.create_compute_instance_with_catalog_item(
            catalog_item=catalog_id, name=first, subnet=subnet_id, security_groups=[security_group_id]
        )
        _wait_running(grpc, first_id)
        assert [item["id"] for item in _owned(grpc, "ComputeInstances", tenant, first)] == [first_id]
        _wait_quota(grpc, tenant, {dimension: (value, value) for dimension, value in vm_amounts.items()})
        report = _quota_snapshot(grpc, tenant, "first VM running")
        before_usage = _usage(report)

        second_command = [
            "create",
            "computeinstance",
            "--catalog-item",
            catalog_id,
            "--name",
            second,
            "--network-attachment",
            f"subnet={subnet_id},security-groups={security_group_id}",
        ]
        _expect_quota_error(cli, second_command, tenant, set(vm_amounts))
        assert not _owned(grpc, "ComputeInstances", tenant, second), "Rejected VM was persisted"
        report = _quota_snapshot(grpc, tenant, "second VM rejected")
        assert all(_dimension(report, dimension) == (value, value) for dimension, value in vm_amounts.items())
        assert _usage(report) == before_usage, "Rejected VM changed quota usage"

        for dimension, value in vm_amounts.items():
            grpc.upsert_quota_limit(tenant=tenant, dimension=dimension, value=2 * value)
        _wait_quota(grpc, tenant, {dimension: (value, 2 * value) for dimension, value in vm_amounts.items()})
        _quota_snapshot(grpc, tenant, "after raising quota for two VMs")
        second_id = cli.create_compute_instance_with_catalog_item(
            catalog_item=catalog_id, name=second, subnet=subnet_id, security_groups=[security_group_id]
        )
        _wait_running(grpc, second_id)
        assert [item["id"] for item in _owned(grpc, "ComputeInstances", tenant, second)] == [second_id]
        _wait_quota(grpc, tenant, {dimension: (2 * value, 2 * value) for dimension, value in vm_amounts.items()})
        _quota_snapshot(grpc, tenant, "second VM running")


def test_tenant_quota_vm_creation(
    request: pytest.FixtureRequest,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    tmp_path: Path,
    namespace: str,
    fulfillment_address: str,
    keycloak_url: str,
    keycloak_admin_password: str,
    networking_provisioning_enabled: bool,
) -> None:
    """A tenant's quota rejects CLI creates until enough capacity is granted."""
    __tracebackhide__ = True
    if len(request.session.items) != 1 or os.environ.get("PYTEST_XDIST_WORKER"):
        pytest.skip("Run this zero-default quota test alone with -n 0; other E2E tests change shared defaults")
    _run_quota_journey(
        private_grpc,
        k8s_hub_client,
        tmp_path,
        namespace,
        fulfillment_address,
        keycloak_url,
        keycloak_admin_password,
        networking_provisioning_enabled,
    )
