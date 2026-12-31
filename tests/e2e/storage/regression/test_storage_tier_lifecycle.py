"""E2E tests for the storage tier lifecycle on CSP- and OSAC-managed backends.

Each test stands for one backend ownership mode and runs the same journey:
- Creates one StorageBackend and two StorageTiers per configured provider
- Onboards a tenant the way the platform does — a Tenants/Create on the private
  API, a Keycloak user provisioned in the tenant's organization, and that
  user's identity for every public-API call.
- Waits for the tenant's StorageReady condition with every tier resolved
- Boots one ComputeInstance per provider as that tenant with a 10 GiB boot
  disk on the provider's first tier and a 1 GiB additional disk on its second.

Providers come from OSAC_STORAGE_PROVIDERS (a space- or comma-separated list,
e.g. "netapp vast"); a test is skipped when it is empty.
Per-provider settings are OSAC_STORAGE_<PROVIDER>_<FIELD> over shared OSAC_STORAGE_<FIELD>
defaults.
Fields: ENDPOINT, USERNAME and PASSWORD (OSAC-managed backends only —
the API requires an endpoint and, except VAST NFS, credentials);
SC_PROVISIONER, SC_FS_TYPE (default ext4) and SC_BACKEND_TYPE (optional pool
selection) apply only to the admin-owned classes of the csp-managed test and
default their provisioner per provider (netapp -> csi.trident.netapp.io).
Those classes must be able to actually bind volumes through real storage.
The vast csp-managed classes additionally need the CSI credential secret the
driver authenticates with: an existing secret is used as-is, otherwise
OSAC_STORAGE_<PROVIDER>_CSI_USERNAME and _CSI_PASSWORD (plus the management
endpoint) create it as vast-csi-<tenant>-csp (name overridable with
OSAC_STORAGE_<PROVIDER>_CSI_SECRET_NAME); with neither the test fails.
A provider whose backend the API rejects for the requested mode is skipped
with the API's message; a test with no provider left skips as well.

OSAC_STORAGE_TENANT_POOL (required; space- or comma-separated names) lists
candidate tenant names: the test creates the first candidate whose
Tenants/Create succeeds, so a name that is taken — a live or wedged tenant,
or a not-yet-released tombstone — disqualifies itself and the next candidate
is tried. Needed because the vast flow requires the osac-<tenant>-vippool
VIP pool to exist on the array before any volume is placed, so candidate
names must be prepared upfront. Using a tenant marks it taken (no
bookkeeping); purging a consumed tenant recycles its name. Any Create error
other than a taken name aborts the test, and exhaustion fails with the
names that blocked each candidate.
"""

from __future__ import annotations

import json
import logging
import math
import re
import shlex
import subprocess
import textwrap
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from functools import partial
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_provision,
    wait_for_security_group_deletion,
    wait_for_tenant_condition,
    wait_for_tenant_deletion,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.keycloak import get_jwt
from tests.e2e.core.keycloak_admin import (
    delete_user_by_username,
    get_admin_token,
    provision_organization_password_user,
    wait_for_organization,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import StuckState, env, poll_until, run_unchecked
from tests.e2e.core.sanitize import sanitize_text
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import guest_ssh, stack
from tests.e2e.vmaas.conftest import DEFAULT_DISK_IMAGE_SOURCE_REF

logger = logging.getLogger(__name__)

pytestmark = pytest.mark.regression

# The storage controller resolves csp-managed tiers to StorageClasses labeled
# osac.openshift.io/tenant=csp-managed and osac.openshift.io/storage-tier=<tier>
_SC_MANIFEST = textwrap.dedent("""\
    apiVersion: storage.k8s.io/v1
    kind: StorageClass
    metadata:
      name: {name}
      labels:
        osac.openshift.io/tenant: csp-managed
        osac.openshift.io/storage-tier: {tier}
    provisioner: {provisioner}
    parameters:
{parameters}
    reclaimPolicy: Delete
    volumeBindingMode: Immediate
""")

_DEFAULT_SC_PROVISIONERS: dict[str, str] = {"netapp": "csi.trident.netapp.io", "vast": "block.csi.vastdata.com"}

# All polls budget several catalog-sync cycles: the operator refreshes its
# StorageTier catalog at StatusPollInterval (30s by default) before the Tenant
# is reconciled again. Tenant onboarding, AAP provisioning and default
# networking are retried on the same cadence.
_POLL_RETRIES = 60
_POLL_DELAY = 5
_PROVISION_RETRIES = 240

_BOOT_DISK_GIB = 10
_ADDITIONAL_DISK_GIB = 1
_GIB = 1024**3
_GUEST_CMD_TIMEOUT = 60


@dataclass(frozen=True)
class StorageProviderConfig:
    """One entry of OSAC_STORAGE_PROVIDERS with its effective settings.

    Each field is OSAC_STORAGE_<PROVIDER>_<FIELD> when set, else the shared
    OSAC_STORAGE_<FIELD>. Credentials are passed to the backend create call
    only; they are never logged.
    """

    name: str
    endpoint: str
    username: str
    password: str
    sc_provisioner: str
    sc_fs_type: str
    sc_backend_type: str
    sc_subsystem: str
    sc_subsystem_prefix: str


def _storage_providers() -> list[str]:
    """Provider names from OSAC_STORAGE_PROVIDERS; the tests skip when it is empty."""
    raw = env("OSAC_STORAGE_PROVIDERS", "")
    return list(dict.fromkeys(part for part in re.split(r"[\s,]+", raw.strip()) if part))


def _configured_providers(csp_managed: bool) -> tuple[list[StorageProviderConfig], list[str]]:
    """Provider settings plus the reasons providers were dropped before any create.

    The tenant-owned classes of the csp-managed test need a real provisioner
    and an OSAC-managed backend needs a management endpoint; a provider
    without them is skipped rather than created half-configured.
    """
    configs: list[StorageProviderConfig] = []
    skipped: list[str] = []
    for name in _storage_providers():
        upper = name.upper()
        config = StorageProviderConfig(
            name=name,
            endpoint=env(f"OSAC_STORAGE_{upper}_ENDPOINT", "") or env("OSAC_STORAGE_ENDPOINT", ""),
            username=env(f"OSAC_STORAGE_{upper}_USERNAME", "") or env("OSAC_STORAGE_USERNAME", ""),
            password=env(f"OSAC_STORAGE_{upper}_PASSWORD", "") or env("OSAC_STORAGE_PASSWORD", ""),
            sc_provisioner=(
                env(f"OSAC_STORAGE_{upper}_SC_PROVISIONER", "")
                or env("OSAC_STORAGE_SC_PROVISIONER", "")
                or _DEFAULT_SC_PROVISIONERS.get(name, "")
            ),
            sc_fs_type=env(f"OSAC_STORAGE_{upper}_SC_FS_TYPE", "") or env("OSAC_STORAGE_SC_FS_TYPE", "ext4"),
            sc_backend_type=env(f"OSAC_STORAGE_{upper}_SC_BACKEND_TYPE", "") or env("OSAC_STORAGE_SC_BACKEND_TYPE", ""),
            sc_subsystem=(env(f"OSAC_STORAGE_{upper}_SC_SUBSYSTEM", "") or env("OSAC_STORAGE_SC_SUBSYSTEM", "")),
            sc_subsystem_prefix=(
                env(f"OSAC_STORAGE_{upper}_SC_SUBSYSTEM_PREFIX", "")
                or env("OSAC_STORAGE_SC_SUBSYSTEM_PREFIX", "")
            ),
        )
        if csp_managed and not config.sc_provisioner:
            skipped.append(f"{name}: no StorageClass provisioner configured or known for csp-managed classes")
            continue
        if csp_managed and name == "vast" and not (config.sc_subsystem or config.sc_subsystem_prefix):
            skipped.append(
                f"{name}: vast classes need a subsystem (view) — set OSAC_STORAGE_{upper}_SC_SUBSYSTEM "
                "or _SC_SUBSYSTEM_PREFIX (composed with the claimed tenant name)"
            )
            continue
        if not csp_managed and not config.endpoint:
            skipped.append(f"{name}: OSAC-managed backends require a management endpoint (OSAC_STORAGE_ENDPOINT)")
            continue
        configs.append(config)
    return configs, skipped


_CSI_SECRET_STAGES = (
    "provisioner",
    "controller-publish",
    "controller-expand",
    "node-publish",
    "node-stage",
    "node-expand",
)


def _sc_manifest(config: StorageProviderConfig, tenant_name: str, csi_secret: tuple[str, str] | None = None) -> str:
    """The admin-owned StorageClass manifest with the provider's settings filled in.

    The filesystem type uses the Kubernetes parameter csi.storage.k8s.io/fstype:
    it is what populates PV.spec.csi.fsType, so the driver's fsGroup policy
    applies and the non-root CDI importer can write to a fresh volume. The
    netapp contract accepts it too, and having it together with a Trident-style
    fsType parameter makes Trident provisioning fail.

    The vast parameters mirror the classes the AAP osac-managed flow creates:
    vip_pool_name follows the osac-<tenant>-vippool convention, so the pool must
    exist on the array before volumes bind (OSAC_STORAGE_TENANT_POOL candidates
    are prepared upfront); subsystem is the view the
    volumes are created in (OSAC_STORAGE_<PROVIDER>_SC_SUBSYSTEM, one view per
    tenant suffices); and the csi_secret tuple wires the credential secret the
    driver authenticates with.
    """
    parameters = [f"      csi.storage.k8s.io/fstype: {config.sc_fs_type}"]
    if config.sc_backend_type:
        parameters.append(f"      backendType: {config.sc_backend_type}")
    if config.name == "vast":
        parameters.append(f"      vip_pool_name: osac-{tenant_name}-vippool")
        parameters.append(f"      tenant_name: {tenant_name}")
        parameters.append(f"      subsystem: {config.sc_subsystem or f'{config.sc_subsystem_prefix}{tenant_name}'}")
        if csi_secret is not None:
            secret_name, secret_namespace = csi_secret
            for stage in _CSI_SECRET_STAGES:
                parameters.append(f"      csi.storage.k8s.io/{stage}-secret-name: {secret_name}")
                parameters.append(f"      csi.storage.k8s.io/{stage}-secret-namespace: {secret_namespace}")
    return _SC_MANIFEST.replace("{parameters}", "\n".join(parameters)).replace("{provisioner}", config.sc_provisioner)


def _ensure_vast_csi_secret(k8s: K8sClient, config: StorageProviderConfig, tenant_name: str) -> tuple[str, str, bool]:
    """The vast CSI credential secret (name, namespace, created-by-the-test).

    An existing secret wins: the CSP prepared it, and its data is used as-is.
    Without one, the per-tenant manager credentials from
    OSAC_STORAGE_<PROVIDER>_CSI_USERNAME and _CSI_PASSWORD (plus the
    management endpoint) create it in the hub namespace, mirroring the
    osac-managed flow's secret: endpoint, username, password and the tenant
    the TENANT_ADMIN login requires. Without either, the test fails: the
    driver cannot authenticate and provisioning stops with
    "Could not find username". The secret name defaults to
    vast-csi-<tenant>-csp (OSAC_STORAGE_<PROVIDER>_CSI_SECRET_NAME overrides).
    """
    upper = config.name.upper()
    name = env(f"OSAC_STORAGE_{upper}_CSI_SECRET_NAME", "") or f"vast-csi-{tenant_name}-csp"
    if k8s.is_present(resource="secret", name=name):
        logger.info("Using existing CSI secret %s in %s", name, k8s.namespace)
        return name, k8s.namespace, False
    username = env(f"OSAC_STORAGE_{upper}_CSI_USERNAME", "") or (
        env(f"OSAC_STORAGE_{upper}_CSI_USERNAME_PREFIX", "") + tenant_name
    )
    password = env(f"OSAC_STORAGE_{upper}_CSI_PASSWORD", "")
    endpoint = config.endpoint
    if not username or not password or not endpoint:
        pytest.fail(
            f"CSI secret {name!r} does not exist in namespace {k8s.namespace!r} and the "
            + f"OSAC_STORAGE_{upper}_CSI_USERNAME (or _CSI_USERNAME_PREFIX, combined with the "
            + "claimed tenant name), OSAC_STORAGE_{upper}_CSI_PASSWORD and "
            + "OSAC_STORAGE_VAST_ENDPOINT variables are not all set to create it"
        )
    manifest = textwrap.dedent(f"""\
        apiVersion: v1
        kind: Secret
        metadata:
          name: {json.dumps(name)}
          namespace: {json.dumps(k8s.namespace)}
          labels:
            osac.openshift.io/tenant: {json.dumps(tenant_name)}
        type: Opaque
        stringData:
          endpoint: {json.dumps(endpoint)}
          username: {json.dumps(username)}
          password: {json.dumps(password)}
          tenant: {json.dumps(tenant_name)}
    """)
    k8s.apply(manifest=manifest)
    logger.info("Created CSI secret %s in %s", name, k8s.namespace)
    return name, k8s.namespace, True


@dataclass(frozen=True)
class TenantPersona:
    """A freshly onboarded tenant and the identity the test acts as.

    The tenant is created on the private API, its Keycloak organization user
    is provisioned the same way the tenant-onboarding regression test does,
    and both the public-API client and the CLI authenticate as that user. The
    DiskImage is tenant-scoped, so it is created by the tenant's own identity.
    """

    name: str
    tenant_id: str
    user: str
    cli: OsacCLI
    grpc: GRPCClient
    disk_image_name: str
    disk_image_id: str


def _jwt_token_script(*, keycloak_url: str, realm: str, client_id: str, username: str, password: str) -> str:
    """Get the user's JWT token from Keycloak."""
    return (
        f"curl -sk -X POST {keycloak_url}/realms/{realm}/protocol/openid-connect/token"
        f" -d grant_type=password -d client_id={client_id}"
        f" -d username={username} -d password={password} -d 'scope=openid organization'"
        " | python3 -c \"import sys,json;print(json.load(sys.stdin)['access_token'])\""
    )


def _tenant_status(private_grpc: GRPCClient, tenant_id: str) -> dict[str, Any]:
    response = private_grpc.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": tenant_id})
    status = response.get("object", {}).get("status", {})
    return status if isinstance(status, dict) else {}


def _default_networking_ready(private_grpc: GRPCClient, tenant_id: str) -> bool:
    """Whether the tenant's DEFAULT_NETWORKING_READY condition is True."""
    for condition in _tenant_status(private_grpc, tenant_id).get("conditions", []):
        if str(condition.get("type", "")).endswith("DEFAULT_NETWORKING_READY"):
            return condition.get("status") == "CONDITION_STATUS_TRUE"
    return False


@pytest.fixture()
def storage_mode(request: pytest.FixtureRequest) -> bool:
    """The csp_managed flag the test requests through indirect parametrization."""
    return bool(request.param)


@pytest.fixture()
def storage_providers(storage_mode: bool) -> list[StorageProviderConfig]:
    """Validated provider settings for the requesting test's ownership mode.

    Runs before storage_vm_tenant onboards anything, so a lab without the
    mode's providers skips in seconds instead of running a full tenant
    lifecycle first. Providers whose settings are incomplete for the mode are
    skipped with a reason; a test with no provider left skips as well.
    """
    configs, skipped = _configured_providers(csp_managed=storage_mode)
    for reason in skipped:
        logger.info("Skipping provider: %s", reason)
    if not configs:
        reasons = "; ".join(skipped) if skipped else "OSAC_STORAGE_PROVIDERS is empty"
        pytest.skip(f"no storage provider configured ({reasons})")
    return configs


def _tenant_pool() -> list[str]:
    """Candidate tenant names from the required OSAC_STORAGE_TENANT_POOL (space/comma separated)."""
    pool = [name for name in re.split(r"[,\s]+", env("OSAC_STORAGE_TENANT_POOL", "")) if name]
    if not pool:
        pytest.fail(
            "OSAC_STORAGE_TENANT_POOL must list candidate storage tenant names "
            "(space- or comma-separated), e.g. 'tenant4 tenant5 tenant6'"
        )
    return pool


def _tenant_name_taken(create_output: str) -> bool:
    """Whether Tenants/Create rejected the name because it is in use or tombstone-reserved.

    Covered refusals: a live tenant ("already exist"), a not-yet-released
    tombstone ("is reserved"), and the hub's permanent retention of deleted
    tenant identities (TENANT_IDENTITY_RETAINED, "cannot be reused").
    """
    lowered = create_output.lower()
    return (
        "already exist" in lowered
        or "is reserved" in lowered
        or "cannot be reused" in lowered
        or "tenant_identity_retained" in lowered
    )


def _claim_pool_tenant(private_grpc: GRPCClient, pool: list[str]) -> tuple[str, str]:
    """Create the first free tenant from the pool; taken names disqualify themselves.

    A taken name — a live or wedged tenant, a not-yet-released tombstone, or a
    deleted tenant whose identity the hub retains — advances to the next
    candidate. Any other Create error is raised as-is: a
    transient API failure must not silently consume the pool. Exhaustion fails
    with the blocking candidates so the operator knows what to purge or extend.
    """
    taken: list[str] = []
    for candidate in pool:
        try:
            create_response = private_grpc.call(
                service=f"{PRIVATE_API}.Tenants/Create", data={"object": {"metadata": {"name": candidate}}}
            )
            print(f"\nTenant {candidate} created (claimed from OSAC_STORAGE_TENANT_POOL)")
            return candidate, create_response["object"]["id"]
        except subprocess.CalledProcessError as exc:
            output = ((exc.stderr or "") + (exc.stdout or "")).strip()
            if not _tenant_name_taken(output):
                raise
            taken.append(candidate)
            print(f"\nPool tenant {candidate} is taken or reserved; trying the next candidate")
    pytest.fail(
        f"storage tenant pool exhausted: all {len(pool)} candidates are taken or reserved "
        f"({', '.join(taken)}). Purge consumed tenants or extend OSAC_STORAGE_TENANT_POOL."
    )


@pytest.fixture()
def storage_vm_tenant(
    storage_providers: list[StorageProviderConfig],
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    fulfillment_address: str,
    keycloak_url: str,
    keycloak_realm: str,
    keycloak_client_id: str,
    keycloak_admin_password: str,
    jwt_password: str,
) -> Iterator[TenantPersona]:
    """Onboard a fresh tenant and act as it: the same flow as tenant onboarding.

    Depends on storage_providers only for ordering: its validation (and the
    skip it raises) happens before any tenant is onboarded.

    Tenants/Create on the private API, wait for TENANT_STATE_SYNCED, provision
    a password user in the tenant's Keycloak organization, then wait for the
    platform-ensured default networking. Every resource the test creates afterwards
    — SSH key Secret, DiskImage, ComputeInstances — goes through public-API clients
    that authenticate as that user, so the VMs belong to the new tenant and run in
    its own namespace on its default networking.

    OSAC_STORAGE_TENANT_POOL (required; space- or comma-separated) lists
    candidate tenant names: the first candidate whose Tenants/Create
    succeeds is claimed, so a taken name — a live or wedged tenant, or a
    not-yet-released tombstone — disqualifies itself and the next candidate
    is tried. Needed because the vast flow needs the tenant's
    osac-<tenant>-vippool VIP pool to exist on the array before any volume
    is placed, so candidate names must be prepared upfront. Using a tenant
    marks it taken; purging a consumed tenant recycles its name.

    Teardown removes the DiskImage, deletes a created tenant on the private
    API — the platform's tenant deletion removes the projected Tenant CR, the
    tenant namespace, the Keycloak organization and its users — and only then
    removes the provisioned Keycloak user as a leak fallback.
    """
    tenant_name, tenant_id = _claim_pool_tenant(private_grpc, _tenant_pool())
    user = unique_name("e2e-storage-user")

    tenant_cli: OsacCLI | None = None
    tenant_grpc: GRPCClient | None = None
    disk_image_id: str | None = None
    user_provisioned = False
    try:
        poll_until(
            fn=lambda: _tenant_status(private_grpc, tenant_id).get("state", ""),
            until=lambda state: state == "TENANT_STATE_SYNCED",
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"tenant {tenant_name} SYNCED",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )

        keycloak_admin_token = get_admin_token(
            keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password
        )
        org_id = wait_for_organization(
            keycloak_url=keycloak_url, admin_token=keycloak_admin_token, org_name=tenant_name, timeout_seconds=120
        )
        provision_organization_password_user(
            keycloak_url=keycloak_url,
            admin_token=keycloak_admin_token,
            org_id=org_id,
            org_name=tenant_name,
            username=user,
            password=jwt_password,
        )
        user_provisioned = True

        tenant_cli = OsacCLI(
            binary=env("OSAC_CLI_PATH", "osac"),
            address=f"https://{fulfillment_address.rsplit(':', 1)[0]}",
            token_script=_jwt_token_script(
                keycloak_url=keycloak_url,
                realm=keycloak_realm,
                client_id=keycloak_client_id,
                username=user,
                password=jwt_password,
            ),
            namespace=k8s_hub_client.namespace,
        )
        tenant_grpc = GRPCClient(
            address=fulfillment_address,
            token_factory=lambda: get_jwt(
                keycloak_url=keycloak_url,
                realm=keycloak_realm,
                client_id=keycloak_client_id,
                username=user,
                password=jwt_password,
            ),
        )

        poll_until(
            fn=lambda: _default_networking_ready(private_grpc, tenant_id),
            until=lambda ready: ready is True,
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"tenant {tenant_name} DEFAULT_NETWORKING_READY",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )

        disk_image_name = unique_name("e2e-storage-di")
        disk_image_id = tenant_grpc.create_disk_image(source_ref=DEFAULT_DISK_IMAGE_SOURCE_REF, name=disk_image_name)

        yield TenantPersona(
            name=tenant_name,
            tenant_id=tenant_id,
            user=user,
            cli=tenant_cli,
            grpc=tenant_grpc,
            disk_image_name=disk_image_name,
            disk_image_id=disk_image_id,
        )
    finally:
        if tenant_cli is not None:
            tenant_cli.close()
        if disk_image_id is not None and tenant_grpc is not None:
            try:
                tenant_grpc.delete_disk_image(disk_image_id=disk_image_id)
            except Exception:
                logger.warning("DiskImage %s cleanup failed", disk_image_id, exc_info=True)
        # The tenant deletion runs BEFORE the Keycloak user deletion: the
        # platform's delete cascade removes the tenant's IDP users itself, and
        # its user reconciler wedges when the Keycloak user is already gone.
        try:
            private_grpc.call(service=f"{PRIVATE_API}.Tenants/Delete", data={"id": tenant_id})
        except Exception:
            logger.warning("Tenant %s deletion failed", tenant_name, exc_info=True)
        try:
            wait_for_tenant_deletion(k8s=k8s_hub_client, name=tenant_name)
        except Exception:
            logger.warning("Tenant CR %s still present after tenant deletion", tenant_name, exc_info=True)
        # Class cleanup runs as Stage 1 of the tenant-deletion storage
        # teardown, before the backend teardown that can wedge on its
        # finalizer, so the classes are gone even while the Tenant CR still
        # is. Admin-owned classes (csp-managed) carry a different tenant
        # label and are not counted.
        poll_until(
            fn=lambda: k8s_hub_client.count_storage_classes_by_tenant(tenant_name=tenant_name),
            until=lambda count: count == 0,
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"StorageClasses labeled for tenant {tenant_name} removed by the tenant teardown",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )
        # Leak fallback only; delete_user_by_username is a no-op when it is gone.
        if user_provisioned:
            try:
                keycloak_admin_token = get_admin_token(
                    keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password
                )
                delete_user_by_username(keycloak_url=keycloak_url, admin_token=keycloak_admin_token, username=user)
            except Exception:
                logger.warning("Keycloak user %s cleanup failed", user, exc_info=True)


@dataclass
class ProviderJourney:
    """Everything one provider contributed to a journey, for the test body and cleanup.

    One mutable record per configured provider. Fields fill in as the journey
    progresses and reset to None or empty when their resource is deleted
    mid-test, so _cleanup only ever touches what still exists.

    - config: the provider's effective settings, from OSAC_STORAGE_<PROVIDER>_<FIELD>
    - backend_id: set once the backend is created; the journey is dropped when the
      API rejects the backend for the ownership mode
    - tier_ids / tier_names: the provider's two tiers; ids for catalog deletion,
      names for resolution assertions
    - sc_names: the classes the csp-managed test applied; empty for osac-managed
      (AAP owns the classes — cleanup must never delete them)
    - ci_uuid / ci_name / vm_namespace: the provider's ComputeInstance; None when
      it was already deleted or never created
    - csi_secret_name / csi_secret_created: the vast CSI credential secret the
      classes reference; deleted at cleanup only when the test created it
    """

    config: StorageProviderConfig
    backend_id: str | None = None
    tier_ids: list[str] = field(default_factory=list)
    tier_names: list[str] = field(default_factory=list)
    sc_names: list[str] = field(default_factory=list)
    ci_uuid: str | None = None
    ci_name: str | None = None
    vm_namespace: str | None = None
    csi_secret_name: str | None = None
    csi_secret_created: bool = False


def _create_backend(private_grpc: GRPCClient, config: StorageProviderConfig, *, csp_managed: bool) -> str:
    """Create the provider's backend; an API rejection for the mode raises with its message."""
    return private_grpc.create_storage_backend(
        name=unique_name(f"e2e-{'csp' if csp_managed else 'osac'}-backend"),
        provider=config.name,
        csp_managed=csp_managed,
        endpoint=config.endpoint,
        username=config.username,
        password=config.password,
    )


def _verify_volumes(*, grpc: GRPCClient, k8s: K8sClient, name: str, tier_names: list[str]) -> None:
    """Each disk's Volume record exists, reaches AVAILABLE, and matches its requested tier and size.

    The data-path checks prove the volumes work; this proves the platform's
    Volume objects track them: the ComputeInstance CR's diskVolumeIDs entries
    resolve through the volumes service with the requested tier and size.
    """
    disks = [
        ("boot", tier_names[0], _BOOT_DISK_GIB),
        ("disk-1", tier_names[1], _ADDITIONAL_DISK_GIB),
    ]
    volume_ids = k8s.get_compute_instance_disk_volume_ids(name=name)
    for disk_key, tier, size_gib in disks:
        volume_id = volume_ids.get(disk_key, "")
        assert volume_id, f"ComputeInstance {name} carries no volume id for disk {disk_key!r}"

        def volume(volume_id: str = volume_id) -> dict[str, Any]:
            return grpc.call(service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id}).get("object", {})

        poll_until(
            fn=lambda: volume().get("status", {}).get("state", ""),
            until=lambda state: state == "VOLUME_STATE_AVAILABLE",
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"Volume {volume_id} (disk {disk_key} of {name}) AVAILABLE",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=volume_id,
        )
        spec = volume().get("spec", {})
        # gRPC JSON emits camelCase (storageTier/sizeGib); accept the
        # snake_case spellings too in case the encoding changes.
        actual_tier = spec.get("storageTier") or spec.get("storage_tier") or ""
        # proto3 JSON serializes int64 as a string ("10", not 10).
        actual_size = int(spec.get("sizeGib", spec.get("size_gib", 0)) or 0)
        assert actual_tier == tier, (
            f"Volume {volume_id} (disk {disk_key} of {name}) sits on tier {actual_tier!r}, expected {tier!r}"
        )
        assert actual_size == size_gib, (
            f"Volume {volume_id} (disk {disk_key} of {name}) is {actual_size} GiB, expected {size_gib}"
        )
        logger.info("Volume %s (disk %s) AVAILABLE on tier %s (%d GiB)", volume_id, disk_key, tier, size_gib)


def _dump_vm_storage_state(*, k8s: K8sClient, name: str) -> None:
    """Log the VM namespace's volumes and events when provisioning stalls.

    A Provisioned timeout hides the storage underneath: a DataVolume whose
    CSI provisioning or CDI import is stuck leaves the VM unbootable, and the
    ComputeInstance carries no volume-side signal. The cleanup deletes the
    VM namespace before the failure snapshot runs, so this dump — taken at
    the moment of the timeout — is the only record of why volumes stalled.
    """
    try:
        namespace = k8s.get_compute_instance_vm_namespace(name=name)
    except Exception as exc:  # diagnostics must never mask the original failure
        logger.error("Provisioning of %s stalled; VM namespace is unreadable: %s", name, exc)
        return
    if not namespace:
        logger.error("Provisioning of %s stalled; ComputeInstance records no VM namespace", name)
        return
    for args in (
        ("get", "dv,pvc,pods", "-n", namespace, "-o", "wide"),
        ("describe", "dv", "-n", namespace),
        ("describe", "pvc", "-n", namespace),
        ("get", "events", "-n", namespace, "--sort-by", ".lastTimestamp"),
    ):
        output, rc = run_unchecked(*k8s.base_args(), *args, timeout=120, include_stderr=True)
        logger.error(
            "Provisioning of %s stalled; $ kubectl %s (rc=%s):\n%s", name, " ".join(args), rc, sanitize_text(output)
        )


def _default_networking_ssh_attachments(
    *, grpc: GRPCClient, k8s: K8sClient, network: dict[str, str]
) -> list[dict[str, str]]:
    """Network attachments that admit tcp/22 to a VM on the tenant's default networking.

    The default SecurityGroup of the platform-ensured networking denies ingress,
    and enforcing fabrics drop the helper Pod's SSH to the guest, so the
    data-path checks need their own group like every other VM suite. The group
    lands in the caller-owned `network` dict as `ssh_sg_id`/`ssh_sg_cr` — the
    record must outlive this helper so the cleanup can delete the group: a
    non-default SecurityGroup keeps Tenants/Delete failing closed, and a leaked
    group wedges the whole tenant teardown.
    """
    subnet_ids = grpc.list_subnet_ids()
    assert len(subnet_ids) == 1, f"expected exactly the default subnet, got {subnet_ids}"
    subnet = grpc.get_subnet(subnet_id=subnet_ids[0])
    virtual_network = subnet.get("object", {}).get("spec", {}).get("virtualNetwork", {}).get("id", "")
    assert virtual_network, f"subnet {subnet_ids[0]} has no virtual network"
    network["vnet_id"] = virtual_network
    stack.create_security_group(
        client=grpc,
        k8s_hub_client=k8s,
        network=network,
        key="ssh",
        name=unique_name("e2e-storage-sg"),
        ingress=[{"protocol": "PROTOCOL_TCP", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"}],
        egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
    )
    return [{"subnet": subnet_ids[0], "security_groups": [network["ssh_sg_id"]]}]


def _tier_vm_journey(
    *,
    csp_managed: bool,
    providers: list[StorageProviderConfig],
    tenant: TenantPersona,
    k8s_hub_client: K8sClient,
    private_grpc: GRPCClient,
    vm_template: str,
    default_instance_type: str,
    tmp_path: Path,
) -> None:
    """The shared body of both ownership tests.

    Providers arrive pre-validated from the storage_providers fixture; ones
    whose backend the API rejects for the mode are skipped here with a
    reason, and the test skips when none survive. Everything created is
    removed by _cleanup or the tenant fixture, never by the happy path alone.
    """
    skipped: list[str] = []
    journeys: list[ProviderJourney] = [ProviderJourney(config=config) for config in providers]
    key_secret: str | None = None
    identity_file: str | None = None
    ssh_network: dict[str, str] = {}
    try:
        for journey in journeys:
            try:
                journey.backend_id = _create_backend(private_grpc, journey.config, csp_managed=csp_managed)
            except subprocess.CalledProcessError as exc:
                message = ((exc.stderr or "") + (exc.stdout or "")).strip()
                if "not supported" not in message.lower():
                    raise
                skipped.append(f"{journey.config.name}: backend rejected: {message}")
                logger.info("Skipping provider %s: %s", journey.config.name, message)
        journeys = [journey for journey in journeys if journey.backend_id is not None]
        if not journeys:
            reasons = "; ".join(skipped) if skipped else "OSAC_STORAGE_PROVIDERS is empty"
            pytest.skip(f"no storage provider left to test ({reasons})")

        # Catalog side: two tiers per provider; the helper also makes each
        # tier's storage.<name>.gib quota dimension quotable.
        for journey in journeys:
            journey.tier_names = [
                unique_name(f"e2e-tier-{journey.config.name}-gold"),
                unique_name(f"e2e-tier-{journey.config.name}-silver"),
            ]
            backend_id = journey.backend_id
            assert backend_id is not None  # journeys without a backend were dropped above
            journey.tier_ids = [
                private_grpc.create_storage_tier(name=tier, backend_id=backend_id) for tier in journey.tier_names
            ]

        # Cluster side: the admin-owned StorageClasses the csp-managed tiers
        # resolve to. OSAC-managed tiers resolve to classes OSAC creates for
        # the tenant through AAP, so there is nothing to apply.
        if csp_managed:
            for journey in journeys:
                if journey.config.name == "vast":
                    name, namespace, created = _ensure_vast_csi_secret(k8s_hub_client, journey.config, tenant.name)
                    journey.csi_secret_name = name
                    journey.csi_secret_created = created
                    csi_secret = (name, namespace)
                else:
                    csi_secret = None
                journey.sc_names = [f"{tier}-sc" for tier in journey.tier_names]
                for sc_name, tier in zip(journey.sc_names, journey.tier_names, strict=True):
                    k8s_hub_client.apply(
                        manifest=_sc_manifest(journey.config, tenant.name, csi_secret).format(name=sc_name, tier=tier)
                    )

        # The tenant fixture's private-API tenant projects to a hub Tenant CR
        # with the same name; wait for it before polling conditions.
        poll_until(
            fn=lambda: k8s_hub_client.is_absent(resource="tenant", name=tenant.name),
            until=lambda absent: absent is False,
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"Tenant CR {tenant.name} projected to the hub",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant.name,
        )

        # Which readiness conditions to wait for depends on the ownership mode
        # (docs/storage/concepts/readiness.md): the latched StorageReady
        # milestone for csp-managed tiers; the backend credentials and
        # installed classes for osac-managed ones. The snapshot lags tier
        # creation, and pre-existing tiers can flip a condition early, so the
        # conditions alone prove nothing: also poll the resolved mapping.
        condition_types = ["StorageReady"] if csp_managed else ["StorageBackendReady", "ClusterStorageReady"]
        for condition_type in condition_types:
            wait_for_tenant_condition(k8s=k8s_hub_client, name=tenant.name, condition_type=condition_type)

        def _all_tiers_resolved(resolved: dict[str, str]) -> bool:
            for journey in journeys:
                # OSAC-managed journeys have no classes to expect: pad with None
                # so every tier is still checked for any resolved class name.
                classes = journey.sc_names or [None] * len(journey.tier_names)
                for tier, sc_name in zip(journey.tier_names, classes, strict=True):
                    if sc_name is None:
                        if not resolved.get(tier):
                            return False
                    elif resolved.get(tier) != sc_name:
                        return False
            return True

        poll_until(
            fn=lambda: {
                sc.get("tier", ""): sc.get("name", "")
                for sc in k8s_hub_client.get_tenant_storage_classes(name=tenant.name, checked=False)
            },
            until=_all_tiers_resolved,
            retries=_POLL_RETRIES,
            delay=_POLL_DELAY,
            description=f"Tenant {tenant.name} resolves every tier to a StorageClass",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant.name,
        )

        # One ComputeInstance per provider proves the tiers carry real
        # workloads, created by the tenant's own identity on its default
        # networking: a 10 GiB boot disk on the provider's first tier and a
        # 1 GiB additional disk on its second.
        key_dir = tmp_path / "ssh-key"
        key_dir.mkdir()
        identity_file = str(key_dir / "id_ed25519")
        subprocess.run(
            ["ssh-keygen", "-t", "ed25519", "-f", identity_file, "-N", "", "-C", "osac-storage-tier-test"],
            check=True,
            capture_output=True,
        )
        key_secret = unique_name("e2e-vm-key")
        tenant.cli.create_secret(
            name=key_secret, secret_type="ssh-public-key", from_files={"public_key": f"{identity_file}.pub"}
        )
        ssh_attachments = _default_networking_ssh_attachments(
            grpc=tenant.grpc, k8s=k8s_hub_client, network=ssh_network
        )

        # Create every ComputeInstance up front so their boots overlap: the
        # later providers' VMs provision while the first ones are verified.
        for journey in journeys:
            journey.ci_uuid = tenant.cli.create_compute_instance(
                name=unique_name(f"e2e-vm-{journey.config.name}"),
                template=vm_template,
                instance_type=default_instance_type,
                disk_image=tenant.disk_image_name,
                boot_disk_size=_BOOT_DISK_GIB,
                boot_disk_storage_tier=journey.tier_names[0],
                additional_disks=[{"size_gib": _ADDITIONAL_DISK_GIB, "storage_tier": {"name": journey.tier_names[1]}}],
                network_attachments=ssh_attachments,
                ssh_key=key_secret,
            )

        for journey in journeys:
            assert journey.ci_uuid is not None  # set by the create loop above
            journey.ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=journey.ci_uuid)
            try:
                wait_for_provision(k8s=k8s_hub_client, name=journey.ci_name, retries=_PROVISION_RETRIES)
            except StuckState:
                _dump_vm_storage_state(k8s=k8s_hub_client, name=journey.ci_name)
                raise
            _verify_volumes(
                grpc=tenant.grpc, k8s=k8s_hub_client, name=journey.ci_name, tier_names=journey.tier_names
            )
            journey.vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=journey.ci_name)

            guest_ssh.wait_for_guest_ssh(
                vm_namespace=journey.vm_namespace, vm_name=journey.ci_name, identity_file=identity_file
            )
            logger.info(
                "Guest SSH is up on %s/%s; looking for the additional disk device",
                journey.vm_namespace,
                journey.ci_name,
            )
            device = _find_disk_device(
                vm_namespace=journey.vm_namespace,
                vm_name=journey.ci_name,
                identity_file=identity_file,
                size_gib=_ADDITIONAL_DISK_GIB,
            )
            logger.info("Additional disk device is %s (%d GiB); formatting it", device, _ADDITIONAL_DISK_GIB)
            guest = partial(
                _guest_run, vm_namespace=journey.vm_namespace, vm_name=journey.ci_name, identity_file=identity_file
            )
            guest(f"sudo mkfs.ext4 -F -E nodiscard {shlex.quote(device)}")
            logger.info("Formatted %s; mounting at /data and writing the data files", device)
            guest(f"sudo mkdir -p /data && sudo mount {shlex.quote(device)} /data")
            guest("sudo sh -c 'printf hello1 > /home/hello1.txt'")
            guest("sudo sh -c 'printf hello2 > /data/hello2.txt'")
            logger.info("Reading both files back to verify the data path")
            hello1 = guest("cat /home/hello1.txt")
            hello2 = guest("cat /data/hello2.txt")
            assert hello1.strip() == "hello1", f"/home/hello1.txt holds {hello1!r}, expected 'hello1'"
            assert hello2.strip() == "hello2", f"/data/hello2.txt holds {hello2!r}, expected 'hello2'"
            logger.info(
                "Data-path assertions passed on %s (hello1 on the root disk, hello2 on %s)",
                journey.ci_name,
                device,
            )

        # The instances and their volumes go before the tiers do.
        for journey in journeys:
            assert journey.ci_uuid is not None and journey.ci_name is not None
            assert journey.vm_namespace is not None  # both set by the verify loop above
            volume_ids = list(k8s_hub_client.get_compute_instance_disk_volume_ids(name=journey.ci_name).values())
            logger.info("Deleting ComputeInstance %s (uuid %s)", journey.ci_name, journey.ci_uuid)
            tenant.cli.delete_compute_instance(uuid=journey.ci_uuid)
            wait_for_deletion(k8s=k8s_hub_client, name=journey.ci_name)
            # Ownership confers GC parenthood: the volumes go with the instance.
            for volume_id in volume_ids:
                poll_until(
                    fn=lambda volume_id=volume_id: tenant.grpc.call_unchecked(
                        service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id}
                    ),
                    until=lambda result: result[1] != 0 and "NotFound" in result[0],
                    retries=_POLL_RETRIES,
                    delay=_POLL_DELAY,
                    description=f"Volume {volume_id} removed with ComputeInstance {journey.ci_name}",
                    resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                    resource_id=volume_id,
                )
            guest_ssh.remove_helper(vm_namespace=journey.vm_namespace)
            journey.ci_uuid = None
            journey.ci_name = None
            journey.vm_namespace = None

        tenant.grpc.delete_security_group(sg_id=ssh_network["ssh_sg_id"])
        wait_for_security_group_deletion(k8s=k8s_hub_client, name=ssh_network["ssh_sg_cr"])
        ssh_network.clear()

        tenant.cli.delete_secret(name=key_secret)
        key_secret = None

        # Delete every tier from the catalog; the tenant stays onboarded.
        for journey in journeys:
            for tier_id in journey.tier_ids:
                private_grpc.delete_storage_tier(tier_id=tier_id)
            journey.tier_ids = []

        for tier in [t for journey in journeys for t in journey.tier_names]:
            poll_until(
                fn=lambda tier=tier: private_grpc.call(
                    service=f"{PRIVATE_API}.StorageTiers/List", data={"filter": f'this.metadata.name == "{tier}"'}
                ).get("items"),
                until=lambda items: not items,
                retries=_POLL_RETRIES,
                delay=_POLL_DELAY,
                description=f"StorageTier {tier} removed from the catalog",
                resource_kind=WaitResourceKind.STORAGE_TIER,
                resource_id=tier,
            )

        # Deleting a catalog tier does not propagate to a live tenant: a
        # catalog deletion triggers no Tenant reconcile, and even a forced
        # reconcile re-affirms the existing classes instead of pruning the
        # removed tiers' (the status is observed from the cluster and only
        # tenant deletion ever removes classes). The classes are therefore
        # asserted after the tenant teardown instead — see the post-deletion
        # check in storage_vm_tenant.

        # What the deletion means for the classes depends on the ownership
        # mode: the csp-managed classes are admin-owned and must survive; the
        # OSAC-managed classes are platform-owned and their lifecycle is
        # owned by the tenant/deletion flow, not asserted here.
        if csp_managed:
            for journey in journeys:
                for sc_name in journey.sc_names:
                    assert k8s_hub_client.is_present(resource="storageclass", name=sc_name), (
                        f"StorageClass {sc_name} was deleted together with its storage tier"
                    )
    finally:
        _cleanup(
            k8s=k8s_hub_client,
            cli=tenant.cli,
            private_grpc=private_grpc,
            journeys=journeys,
            key_secret=key_secret,
            tenant_grpc=tenant.grpc,
            ssh_network=ssh_network,
        )


@pytest.mark.parametrize("storage_mode", [True], indirect=True)
def test_csp_managed_tiers_boot_vm(
    storage_mode: bool,
    storage_providers: list[StorageProviderConfig],
    storage_vm_tenant: TenantPersona,
    k8s_hub_client: K8sClient,
    private_grpc: GRPCClient,
    vm_template: str,
    default_instance_type: str,
    tmp_path: Path,
) -> None:
    """CSP-managed tiers boot one VM per provider as a new tenant; tier deletion keeps the classes."""
    _tier_vm_journey(
        csp_managed=storage_mode,
        providers=storage_providers,
        tenant=storage_vm_tenant,
        k8s_hub_client=k8s_hub_client,
        private_grpc=private_grpc,
        vm_template=vm_template,
        default_instance_type=default_instance_type,
        tmp_path=tmp_path,
    )


@pytest.mark.parametrize("storage_mode", [False], indirect=True)
def test_osac_managed_tiers_boot_vm(
    storage_mode: bool,
    storage_providers: list[StorageProviderConfig],
    storage_vm_tenant: TenantPersona,
    k8s_hub_client: K8sClient,
    private_grpc: GRPCClient,
    vm_template: str,
    default_instance_type: str,
    tmp_path: Path,
) -> None:
    """OSAC-managed tiers boot one VM per provider as a new tenant; OSAC creates the classes via AAP."""
    _tier_vm_journey(
        csp_managed=storage_mode,
        providers=storage_providers,
        tenant=storage_vm_tenant,
        k8s_hub_client=k8s_hub_client,
        private_grpc=private_grpc,
        vm_template=vm_template,
        default_instance_type=default_instance_type,
        tmp_path=tmp_path,
    )


def _guest_run(command: str, *, vm_namespace: str, vm_name: str, identity_file: str) -> str:
    """Run one command in the guest and return its output; a non-zero exit fails the test."""
    output, status = guest_ssh.ssh_guest_unchecked(
        vm_namespace=vm_namespace,
        vm_name=vm_name,
        identity_file=identity_file,
        command=command,
        timeout=_GUEST_CMD_TIMEOUT,
    )
    assert status == 0, f"guest command {command!r} failed with rc={status}: {output!r}"
    return output


def _find_disk_device(*, vm_namespace: str, vm_name: str, identity_file: str, size_gib: int) -> str:
    """Return the /dev path of the guest's only block device of about size_gib GiB."""
    output = _guest_run(
        vm_namespace=vm_namespace, vm_name=vm_name, identity_file=identity_file, command="lsblk -bdn -o NAME,SIZE,TYPE"
    )
    print(f"\nlsblk on {vm_namespace}/{vm_name}:\n{output}")
    matches: list[str] = []
    for line in output.splitlines():
        parts = line.split()
        if len(parts) != 3 or parts[2] != "disk":
            continue
        gib = int(parts[1]) / _GIB
        if math.ceil(gib) == size_gib and gib > size_gib / 2:
            matches.append(f"/dev/{parts[0]}")
    assert len(matches) == 1, f"expected exactly one ~{size_gib} GiB disk, found {matches} in:\n{output}"
    return matches[0]


def _cleanup(
    *,
    k8s: K8sClient,
    cli: OsacCLI,
    private_grpc: GRPCClient,
    journeys: list[ProviderJourney],
    key_secret: str | None,
    tenant_grpc: GRPCClient,
    ssh_network: dict[str, str],
) -> None:
    """Remove everything the test created; failures log a warning and never mask the test result.

    The tenant itself is torn down by the storage_vm_tenant fixture. The
    OSAC-managed classes are platform-owned and deliberately untouched: only
    the admin-owned csp-managed classes (non-empty sc_names) are deleted.
    """
    for journey in journeys:
        steps: list[tuple[str, Callable[[], None]]] = []
        ci_uuid = journey.ci_uuid
        ci_name = journey.ci_name
        vm_namespace = journey.vm_namespace
        if ci_uuid is not None:
            steps.append((f"ComputeInstance {ci_uuid}", partial(cli.delete_compute_instance, uuid=ci_uuid)))
        if ci_name is not None:
            steps.append((f"ComputeInstance {ci_name} wait", partial(wait_for_deletion, k8s=k8s, name=ci_name)))
        if vm_namespace is not None:
            steps.append((f"SSH helper in {vm_namespace}", partial(guest_ssh.remove_helper, vm_namespace=vm_namespace)))
        for description, step in steps:
            try:
                step()
            except Exception:
                logger.warning("%s cleanup failed", description, exc_info=True)
    ssh_sg_id = ssh_network.get("ssh_sg_id")
    ssh_sg_cr = ssh_network.get("ssh_sg_cr")
    if ssh_sg_id is not None:
        try:
            tenant_grpc.delete_security_group(sg_id=ssh_sg_id)
        except Exception:
            logger.warning("SecurityGroup %s cleanup failed", ssh_sg_id, exc_info=True)
    if ssh_sg_cr is not None:
        try:
            wait_for_security_group_deletion(k8s=k8s, name=ssh_sg_cr)
        except Exception:
            logger.warning("SecurityGroup CR %s cleanup wait failed", ssh_sg_cr, exc_info=True)
    if key_secret is not None:
        try:
            cli.delete_secret(name=key_secret)
        except Exception:
            logger.warning("SSH key Secret %s cleanup failed", key_secret, exc_info=True)
    for journey in journeys:
        for sc_name in journey.sc_names:
            if not sc_name:
                continue
            try:
                k8s.delete(resource="storageclass", name=sc_name, wait=False)
            except Exception:
                logger.warning("StorageClass cleanup failed for %s", sc_name, exc_info=True)
        if journey.csi_secret_name is not None and journey.csi_secret_created:
            try:
                k8s.delete(resource="secret", name=journey.csi_secret_name, wait=False)
            except Exception:
                logger.warning("CSI secret cleanup failed for %s", journey.csi_secret_name, exc_info=True)
        for tier_id in journey.tier_ids:
            try:
                private_grpc.delete_storage_tier(tier_id=tier_id)
            except subprocess.CalledProcessError as exc:
                output = ((exc.stdout or "") + (exc.stderr or "")).lower()
                if "not found" not in output:
                    logger.warning("StorageTier cleanup failed for %s", tier_id, exc_info=True)
            except Exception:
                logger.warning("StorageTier cleanup failed for %s", tier_id, exc_info=True)
        if journey.backend_id is not None:
            try:
                private_grpc.delete_storage_backend(backend_id=journey.backend_id)
            except Exception:
                logger.warning("StorageBackend cleanup failed for %s", journey.backend_id, exc_info=True)
