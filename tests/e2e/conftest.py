from __future__ import annotations

import contextlib
import os
import shlex
import shutil
import subprocess
import time
import warnings
from collections.abc import Callable, Iterator
from pathlib import Path

import pytest

from tests.e2e.core import failure_report, failure_snapshot, quarantine, telemetry
from tests.e2e.core.caas_versions import ensure_caas_cluster_version
from tests.e2e.core.grpc_client import PRIVATE_API, QUOTA_DEFAULT_VALUE, GRPCClient, _retry_transport
from tests.e2e.core.helpers import (
    assert_no_default_external_access,
    read_installed_networking_mode,
    unique_name,
    wait_for_grpc_subnet_ready,
    wait_for_tenant_condition,
    wait_for_tenant_default_networking_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.keycloak import get_jwt
from tests.e2e.core.keycloak_admin import (
    add_user_to_organization,
    add_user_to_organization_group,
    ensure_organization_group,
    get_admin_token,
    get_user_id,
    wait_for_organization,
)
from tests.e2e.core.metering import MeteringCollector, metering_collector
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until, run, run_unchecked
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.setup import ensure_external_ip_pool, ensure_shared_bmi_instance_type
from tests.e2e.storage.setup import ensure_storage_backend_and_tiers


@pytest.fixture(scope="session")
def default_storage_tier() -> str:
    """Reference installer-provided storage tier.

    Defaults to "local" tier created by osac-installer when lvms.enabled=true.
    Available to all suites that create ComputeInstances (VMaaS and references).
    """
    return env("OSAC_STORAGE_TIER", "local")


@pytest.fixture(scope="session")
def default_storage_block_tier() -> str:
    """Second installer-provided storage tier, the block one, when the lab has it.

    Empty when the deployment registers only the reference tier (``OSAC_STORAGE_TIER``);
    tests that need a block tier skip on it.
    """
    return env("OSAC_STORAGE_BLOCK_TIER", "")


def _requires_serial_xdist(args: list[str]) -> bool:
    """True when CLI targets a suite that must run sequentially.

    CaaS, BMaaS regression/full, enablement and VM storage suites require ``-n 0``.
    Broader invocations like ``pytest tests/`` are not detected.
    """
    normalized = [str(a).replace("\\", "/").rstrip("/") for a in args]
    if not normalized:
        return False
    return any(
        a.endswith("e2e/bmaas/regression")
        or "/e2e/bmaas/regression/" in (a + "/")
        or a.endswith("tests/e2e/bmaas")
        or a.endswith("/e2e/bmaas")
        or a == "e2e/bmaas"
        or a.endswith("e2e/caas")
        or "/e2e/caas/" in (a + "/")
        or a.endswith("e2e/networking")
        or "/e2e/networking/" in (a + "/")
        or a.endswith("e2e/enablement")
        or "/e2e/enablement/" in (a + "/")
        or "/e2e/storage/vmaas/" in (a + "/")
        for a in normalized
    )


@pytest.hookimpl(tryfirst=True)
def pytest_cmdline_main(config: pytest.Config) -> None:
    """Force serial xdist before xdist's cmdline hook creates worker specs.

    pyproject ``addopts -n 4`` is already parsed; setting ``numprocesses`` in
    ``pytest_configure`` is too late because xdist's ``tryfirst`` cmdline hook
    has already populated ``config.option.tx``. Must return None (cmdline_main
    is firstresult).
    """
    if not _requires_serial_xdist(list(config.args or [])):
        return None
    config.option.numprocesses = 0
    if hasattr(config.option, "dist"):
        config.option.dist = "no"
    if hasattr(config.option, "tx"):
        config.option.tx = []
    return None


def pytest_collection_modifyitems(config: pytest.Config, items: list[pytest.Item]) -> None:
    """Run the quarantined tests of the osac-test-infra list as expected failures (see tests/e2e/core/quarantine.py)."""
    quarantine.apply(items)


def pytest_configure(config: pytest.Config) -> None:
    """Give each xdist worker its own log_file so records stay chronologically ordered.

    A shared log_file is interleaved across workers as they report at their own
    pace; gather-osac-logs.sh merges the per-worker files back into one sorted
    e2e.log artifact.
    """
    config.addinivalue_line("markers", "metering: test verifies metering events via the test adapter HTTP API")
    config.addinivalue_line("markers", "caas_cluster_create_focus: temporarily isolate the primary CaaS PR E2E")
    config.addinivalue_line("markers", "requires_caas: test requires the CaaS service to be enabled")
    config.addinivalue_line("markers", "requires_bmaas: test requires the BMaaS service to be enabled")
    config.addinivalue_line("markers", "requires_vmaas: test requires the VMaaS service to be enabled")
    config.addinivalue_line("markers", "reference_common: reference test shared by all service profiles")
    config.addinivalue_line("markers", "reference_networking: shared networking reference test")
    config.addinivalue_line("markers", "sanity: fast, low-risk smoke test suitable for every PR")
    config.addinivalue_line("markers", "regression: broader/slower coverage, run on a schedule or on demand")
    config.addinivalue_line(
        "markers", "serial: must run alone, not in parallel with other tests (e.g. exhausts a shared resource)"
    )
    failure_report.register(config)
    # Worker attribution and fixture-reuse spans; inert without OpenTelemetry.
    telemetry.register(config)
    if config.option.tbstyle == "auto":
        # The long style prints every frame's arguments: tokens, passwords and kubeconfig values. An explicit
        # --tb on the command line is left alone.
        config.option.tbstyle = "short"
    worker_id = os.environ.get("PYTEST_XDIST_WORKER")
    if worker_id is not None:
        log_dir = Path(config.getini("log_file")).parent
        log_dir.mkdir(parents=True, exist_ok=True)
        config.option.log_file = str(log_dir / f"e2e_{worker_id}.log")


def _conformance_token_file() -> str | None:
    path = os.environ.get("OSAC_CONFORMANCE_TOKEN_FILE")
    return path or None


def _file_token_factory(path: str) -> Callable[[], str]:
    """Reread a conformance token file every time the gRPC client refreshes."""
    return lambda: Path(path).read_text().strip()


def _conformance_public_token_file() -> str | None:
    path = os.environ.get("OSAC_CONFORMANCE_PUBLIC_TOKEN_FILE")
    return path or None


def _conformance_tenant2_token_file() -> str | None:
    path = os.environ.get("OSAC_CONFORMANCE_TENANT2_TOKEN_FILE")
    return path or None


def _conformance_target() -> bool:
    """True when the pytest session runs inside the conformance suite.

    A conformance run receives the operator's least-privilege kubeconfig, not a
    cluster-admin one: it must not create or modify hub objects, and kubectl
    must use the kubeconfig's own identity instead of impersonating.
    """
    return os.environ.get("OSAC_CONFORMANCE_TARGET") == "1"


def _make_file_token_script(path: str) -> str:
    # Resolve first so a leading dash is never parsed as a cat option, and pass
    # the absolute path after -- so the script is independent of its cwd.
    return f"cat -- {shlex.quote(str(Path(path).resolve()))}"


def _cluster_domain() -> str:
    configured = os.environ.get("OSAC_CLUSTER_DOMAIN")
    if configured:
        return configured
    return run("kubectl", "get", "ingress.config.openshift.io", "cluster", "-o", "jsonpath={.spec.domain}")


def _keycloak_url() -> str:
    configured = os.environ.get("OSAC_KEYCLOAK_URL")
    if configured:
        return configured
    return f"https://keycloak-keycloak.{_cluster_domain()}"


@pytest.fixture(scope="session")
def namespace() -> str:
    return env("OSAC_NAMESPACE", "osac-devel")


@pytest.fixture(scope="session", autouse=True)
def failure_snapshot_sources(private_grpc: GRPCClient, k8s_hub_client: K8sClient, namespace: str) -> Iterator[None]:
    """Register the generic snapshot sources (API, Kubernetes, logs, fabric) for the failure reporter."""
    names = failure_snapshot.register_generic_sources(
        failure_snapshot.SOURCES, private_grpc=private_grpc, k8s=k8s_hub_client, namespace=namespace
    )
    yield
    for name in names:
        failure_snapshot.SOURCES.unregister(name)


def _apply_manifest(manifest: str, *, attempts: int = 3) -> None:
    """Apply a manifest that parallel workers apply at the same moment.

    `oc apply` reads the object and then creates it, so when several workers find it missing, all but one fail
    because it exists by then. Applying again finds the object.
    """
    for attempt in range(1, attempts + 1):
        try:
            subprocess.run(
                ["oc", "apply", "-f", "-"], input=manifest, text=True, capture_output=True, check=True, timeout=120
            )
            return
        except subprocess.CalledProcessError as exc:
            if attempt == attempts:
                raise RuntimeError(f"oc apply failed {attempts} times: {exc.stderr.strip()}") from exc
            time.sleep(2)


def _set_quota_default(grpc: GRPCClient, dimension: str, *, value: int = QUOTA_DEFAULT_VALUE) -> str:
    """Set one dimension's default, retrying transient transport failures.

    The seeding is the session's first private-API call, and the route may not
    have converged yet after `helm --wait`, so it retries the way ensure_tenant
    does. Returns the default's id.
    """
    return _retry_transport(
        lambda: grpc.set_quota_default(dimension=dimension, value=value), f"set quota default for '{dimension}'"
    )


def _quota_default_dimensions(default_storage_tier: str, default_storage_block_tier: str = "") -> tuple[str, ...]:
    """The dimensions the session seeds, including this installation's storage tiers."""
    tiers = [f"storage.{default_storage_tier}.gib"]
    if default_storage_block_tier and default_storage_block_tier != default_storage_tier:
        tiers.append(f"storage.{default_storage_block_tier}.gib")
    return (
        # The fixed dimensions every suite's creates add to.
        "compute.vcpus",
        "compute.memory_gib",
        "storage.volumes",
        "network.external_ips",
        "network.nat_gateways",
        "network.virtual_networks",
        "images.count",
        "caas.control_planes",
        # The bare-metal worker types the CaaS and storage suites create.
        "bare_metal.instances.ci-worker-bm",
        "bare_metal.instances.ci-worker-bm-gpu",
        # The installer-provided storage tiers the VM suites place volumes on. Without a
        # default a dimension has limit 0, so a create that asks for the other tier is refused
        # before any provisioning happens.
        *tiers,
        # The GPU resource the VMaaS GPU tests attach to their VMs.
        "compute.gpu.nvidia.com/gpu",
    )


@pytest.fixture(scope="session")
def shared_storage(private_grpc: GRPCClient) -> None:
    """Register the storage backend and tiers; a no-op unless OSAC_STORAGE_BACKEND_ENDPOINT is set."""
    __tracebackhide__ = True  # the frame's locals hold the password
    if _conformance_target():
        return
    endpoint = os.environ.get("OSAC_STORAGE_BACKEND_ENDPOINT", "").strip()
    if not endpoint:
        return

    def tier(var: str) -> str | None:
        value = os.environ.get(var, "").strip()
        return None if value in ("", "local") else value

    ensure_storage_backend_and_tiers(
        private_grpc,
        backend_name=env("OSAC_STORAGE_BACKEND_NAME", "vast-lab"),
        provider=env("OSAC_STORAGE_BACKEND_PROVIDER", "vast"),
        endpoint=endpoint,
        username=env("OSAC_STORAGE_BACKEND_USERNAME", ""),
        password=env("OSAC_STORAGE_BACKEND_PASSWORD", ""),
        nfs_tier=tier("OSAC_STORAGE_TIER"),
        block_tier=tier("OSAC_STORAGE_BLOCK_TIER"),
    )


@pytest.fixture(scope="session", autouse=True)
def quota_defaults(
    private_grpc: GRPCClient, default_storage_tier: str, default_storage_block_tier: str, shared_storage: None
) -> None:
    """Set generous default quota limits before the suite creates anything.

    Quota is enforced in the request path when the deployment enables it: a
    dimension with no default has limit 0, so every create would be refused,
    and a fresh tenant could not even provision its default networking. The defaults are generous on
    purpose; journeys that prove refusals set their own tighter limits. Types,
    tiers and GPU resources created with random names set their dimension's
    default where they are created (the GRPCClient creation helpers,
    bmi_instance_type_for_tests, the networking suite's bmi_instance_type).

    The defaults are installation configuration on a lab the run shares, not
    resources a test owns, so the run puts the lab back the way it found it:
    the controller's session hooks delete every default this fixture creates
    and restore every value it changes (see _restore_quota_defaults). A
    fixture teardown cannot do that, because pytest-xdist finalizes a worker's
    fixtures when that worker runs its last test, while other workers may
    still create resources that need the defaults.

    A conformance run validates the installation as configured. It never seeds
    or restores these installation-wide defaults; an installation that lacks
    sufficient quota limits fails the relevant create operations.
    """
    if _conformance_target():
        return
    for dimension in _quota_default_dimensions(default_storage_tier, default_storage_block_tier):
        _set_quota_default(private_grpc, dimension)


# The seeded dimensions' defaults as the controller found them, keyed by dimension: (id, value).
# None means the snapshot failed, in which case the run leaves the lab alone rather than guess
# which defaults it added.
_quota_defaults_before: dict[str, tuple[str, int]] | None = None


def _private_grpc_for_hooks() -> GRPCClient:
    """A private-API client for the session hooks, which run outside the fixture graph."""
    namespace = env("OSAC_NAMESPACE", "osac-devel")
    address = _fulfillment_address(namespace, _cluster_domain, private=True)
    token_file = _conformance_token_file()
    if token_file is None:
        service_account = env("OSAC_SERVICE_ACCOUNT", "admin")
        token = run(
            "oc", "create", "token", service_account, "-n", namespace, "--duration", "4h", "--as", "system:admin"
        )
        return GRPCClient(address=address, token=token)
    return GRPCClient(address=address, token_factory=_file_token_factory(token_file), token_ttl=0.0)


def _quota_dimensions_from_env() -> tuple[str, ...]:
    """The seeded dimensions, read from the same variables the fixture reads.

    The session hooks run outside the fixture graph, so they cannot ask for
    ``default_storage_tier``/``default_storage_block_tier``. They must still see
    the same list: otherwise a dimension the fixture seeds is missing from the
    snapshot, so a lab value for it is overwritten and never restored, and the
    default this run created for it is never deleted.
    """
    return _quota_default_dimensions(env("OSAC_STORAGE_TIER", "local"), env("OSAC_STORAGE_BLOCK_TIER", ""))


def _quota_default_values(grpc: GRPCClient) -> dict[str, tuple[str, int]]:
    """The id and value of every seeded dimension's default that exists."""
    values: dict[str, tuple[str, int]] = {}
    for dimension in _quota_dimensions_from_env():
        existing = grpc.get_quota_default(dimension=dimension)
        if existing is not None:
            values[dimension] = (str(existing["id"]), int((existing.get("spec") or {}).get("value") or 0))
    return values


def _restore_quota_defaults(grpc: GRPCClient, before: dict[str, tuple[str, int]]) -> None:
    """Delete the defaults the run created and put back the values it changed."""
    for dimension in _quota_dimensions_from_env():
        current = grpc.get_quota_default(dimension=dimension)
        if dimension in before:
            value = before[dimension][1]
            if current is None or int((current.get("spec") or {}).get("value") or 0) != value:
                _set_quota_default(grpc, dimension, value=value)
        elif current is not None:
            grpc.delete_quota_default(default_id=str(current["id"]))


@pytest.hookimpl(tryfirst=True)
def pytest_sessionstart(session: pytest.Session) -> None:
    """Remember the lab's quota defaults before any worker seeds them.

    Only the controller can restore the lab: the workers run the seeding
    fixtures and xdist finalizes each worker's fixtures as soon as it runs its
    last test, while other workers may still be running. This hook runs before
    xdist starts the workers, so the snapshot is the state the run found.
    Conformance never seeds the defaults, so it also skips the snapshot.
    """
    global _quota_defaults_before
    if (
        _conformance_target()
        or hasattr(session.config, "workerinput")
        or session.config.getoption("collectonly", False)
        or session.config.getoption("setupplan", False)
    ):
        return
    try:
        _quota_defaults_before = _quota_default_values(_private_grpc_for_hooks())
    except Exception as exc:
        warnings.warn(f"cannot read the lab's quota defaults; leaving them as this run finds them: {exc}", stacklevel=2)


@pytest.hookimpl(trylast=True)
def pytest_sessionfinish(session: pytest.Session, exitstatus: int) -> None:
    """Restore the seeded quota defaults after the last worker exits."""
    if (
        _conformance_target()
        or hasattr(session.config, "workerinput")
        or session.config.getoption("collectonly", False)
        or session.config.getoption("setupplan", False)
    ):
        return
    if _quota_defaults_before is None:
        return
    try:
        _restore_quota_defaults(_private_grpc_for_hooks(), _quota_defaults_before)
    except Exception as exc:
        warnings.warn(f"failed to restore the lab's quota defaults: {exc}", stacklevel=2)


@pytest.fixture(scope="session", autouse=True)
def cluster_tenants(quota_defaults: None, namespace: str, k8s_hub_client: K8sClient) -> None:
    """Ensure the install namespace's Tenant and the shared Tenant exist.

    The E2E workflows apply these two CRs between install and test; doing it
    here keeps a bare pytest run against a deployed install self-sufficient.
    Applying is idempotent, so parallel workers and repeated runs converge on
    the same objects.

    A conformance run gets a read-only kubeconfig, so it validates that the
    installation already provides both Tenants instead of applying them. The
    suite must not write to the hub it is verifying; the storage-readiness
    wait below is read-only and still runs.
    """
    tenants = sorted({namespace, "shared"})
    if _conformance_target():
        missing = [name for name in tenants if k8s_hub_client.get_json_optional(resource="tenant", name=name) is None]
        assert not missing, (
            "the conformance kubeconfig is read-only, so the installation must already provide the Tenant CRs "
            f"{missing} in namespace {namespace!r}; create them with an administrator kubeconfig before the run"
        )
    else:
        for name in tenants:
            _apply_manifest(
                "apiVersion: osac.openshift.io/v1alpha1\n"
                "kind: Tenant\n"
                "metadata:\n"
                f"  name: {name}\n"
                f"  namespace: {namespace}\n"
                "spec: {}\n"
            )
    # Per-tenant StorageClasses come from an AAP job; wait for the test
    # tenant's classes so provisioning jobs do not queue behind storage jobs.
    # When the condition never appears the environment has no storage
    # configured and the wait is skipped.
    condition = ""
    for _ in range(6):
        condition = k8s_hub_client.get_tenant_condition_status(
            name=namespace, condition_type="ClusterStorageReady", checked=False
        )
        if condition:
            break
        time.sleep(5)
    if condition and condition != "True":
        wait_for_tenant_condition(k8s=k8s_hub_client, name=namespace, condition_type="ClusterStorageReady")


@pytest.fixture(scope="session")
def cluster_domain() -> str:
    return _cluster_domain()


def _in_cluster_gatewayapi(namespace: str) -> str | None:
    """The CIO-managed Gateway's Service DNS, or None.

    In gatewayapi mode the release-namespace fulfillment Services have no
    Envoy selector and the Routes off-cluster remain the browser path, so an
    in-cluster runner (KUBERNETES_SERVICE_HOST set) dials the Gateway's own
    Service instead — the same address the deployed callers use, exercising
    the direct path the E2E harness runs on. Off-cluster runners keep the
    Route hostname defaults; an explicit OSAC_FULFILLMENT_*_ADDRESS wins in
    both cases.
    """
    if env("OSAC_INGRESS_DRIVER", "envoy") != "gatewayapi":
        return None
    if not os.environ.get("KUBERNETES_SERVICE_HOST"):
        return None
    gateway_name = env("OSAC_GATEWAY_NAME", f"osac-gateway-{namespace}")
    class_name = env("OSAC_GATEWAY_CLASS_NAME", "openshift-default")
    gateway_namespace = env("OSAC_GATEWAY_NAMESPACE", "openshift-ingress")
    return f"{gateway_name}-{class_name}.{gateway_namespace}.svc:443"


def _fulfillment_address(namespace: str, get_domain: Callable[[], str], *, private: bool = False) -> str:
    configured = os.environ.get("OSAC_FULFILLMENT_PRIVATE_ADDRESS" if private else "OSAC_FULFILLMENT_ADDRESS")
    if configured is not None:
        return configured
    route = "fulfillment-internal-api" if private else "fulfillment-api"
    return _in_cluster_gatewayapi(namespace) or f"{route}-{namespace}.{get_domain()}:443"


@pytest.fixture(scope="session")
def fulfillment_address(namespace: str, request: pytest.FixtureRequest) -> str:
    return _fulfillment_address(namespace, lambda: request.getfixturevalue("cluster_domain"))


@pytest.fixture(scope="session")
def fulfillment_private_address(namespace: str, request: pytest.FixtureRequest) -> str:
    return _fulfillment_address(namespace, lambda: request.getfixturevalue("cluster_domain"), private=True)


@pytest.fixture(scope="session")
def service_account() -> str:
    return env("OSAC_SERVICE_ACCOUNT", "admin")


@pytest.fixture(scope="session")
def keycloak_realm() -> str:
    return env("OSAC_KEYCLOAK_REALM", "osac")


@pytest.fixture(scope="session")
def keycloak_client_id() -> str:
    return env("OSAC_KEYCLOAK_CLIENT_ID", "osac-cli")


@pytest.fixture(scope="session")
def jwt_username() -> str:
    return env("OSAC_JWT_USERNAME", "tenant1_admin")


@pytest.fixture(scope="session")
def jwt_tenant(jwt_username: str) -> str:
    """The fulfillment tenant the JWT user belongs to.

    The mapping mirrors ensure_jwt_users: every fixture user of tenant1 maps
    to the tenant1 tenant, and tenant2's users to tenant2.
    """
    return _tenant_for_jwt_username(jwt_username)


def _tenant_for_jwt_username(username: str) -> str:
    return f"tenant{username.removeprefix('tenant').split('_')[0]}"


@pytest.fixture(scope="session")
def grpc(fulfillment_address: str) -> GRPCClient:
    token_file = _conformance_public_token_file()
    if token_file is not None:
        return GRPCClient(address=fulfillment_address, token_factory=_file_token_factory(token_file), token_ttl=0.0)
    # Resolve the token endpoint once per session: GRPCClient re-invokes the
    # factory whenever its 60-second token cache expires.
    keycloak_url = _keycloak_url()
    realm = env("OSAC_KEYCLOAK_REALM", "osac")
    client_id = env("OSAC_KEYCLOAK_CLIENT_ID", "osac-cli")
    username = env("OSAC_JWT_USERNAME", "tenant1_admin")
    password = env("OSAC_JWT_PASSWORD", "foobar")
    return GRPCClient(
        address=fulfillment_address,
        token_factory=lambda: get_jwt(
            keycloak_url=keycloak_url, realm=realm, client_id=client_id, username=username, password=password
        ),
    )


@pytest.fixture(scope="session")
def private_grpc(fulfillment_private_address: str, namespace: str) -> GRPCClient:
    token_file = _conformance_token_file()
    if token_file is None:
        service_account = env("OSAC_SERVICE_ACCOUNT", "admin")
        # OSAC-9416: long-running suites can outlive a token minted at fixture setup.
        return GRPCClient(
            address=fulfillment_private_address,
            token_factory=lambda: run(
                "oc", "create", "token", service_account, "-n", namespace, "--duration", "10m", "--as", "system:admin"
            ),
        )
    return GRPCClient(address=fulfillment_private_address, token_factory=_file_token_factory(token_file), token_ttl=0.0)


@pytest.fixture(scope="session")
def networking_provisioning_enabled(private_grpc: GRPCClient) -> bool:
    """The provider networking mode the installation stored at its first start."""
    return read_installed_networking_mode(private_grpc=private_grpc)


@pytest.fixture
def provider_networking_disabled(networking_provisioning_enabled: bool) -> None:
    """Skip a test that only exercises the provider networking disabled contract."""
    if networking_provisioning_enabled:
        pytest.skip("Provider networking is enabled on this deployment")


@pytest.fixture(scope="session")
def caas_cluster_version(private_grpc: GRPCClient) -> dict[str, str]:
    """Cluster version with a worker disk image for CaaS tests."""
    return ensure_caas_cluster_version(private_grpc)


@pytest.fixture(scope="session")
def shared_external_ip_pool(private_grpc: GRPCClient) -> str | None:
    """Ensure the shared routed ExternalIPPool is READY; a no-op unless OSAC_EXTERNAL_IP_POOL_CIDR is set."""
    cidr = os.environ.get("OSAC_EXTERNAL_IP_POOL_CIDR", "").strip()
    if not cidr:
        return None
    return ensure_external_ip_pool(
        private_grpc,
        name=env("OSAC_EXTERNAL_IP_POOL", "tenant-external-pool"),
        cidr=cidr,
        require_existing=_conformance_target(),
    )


@pytest.fixture(scope="session")
def shared_bmi_instance_type(private_grpc: GRPCClient) -> str | None:
    """Ensure the shared BareMetalInstanceType; a no-op unless the type name and its host label are both set.

    The one creator of that type, so every suite that resolves it (bmaas, references, networking)
    sees it whatever order the session runs them in.
    """
    name = os.environ.get("OSAC_BMI_INSTANCE_TYPE", "").strip() or os.environ.get("OSAC_BM_HOST_TYPE", "").strip()
    host_label = os.environ.get("OSAC_BMI_INSTANCE_TYPE_HOST_LABEL", "").strip()
    if not name or not host_label:
        return None
    if _conformance_target():
        return None  # The networking fixture resolves configured types read-only.
    ensure_shared_bmi_instance_type(
        private_grpc,
        name=name,
        host_label=host_label,
        cores=int(env("OSAC_BMI_INSTANCE_TYPE_CORES", "4")),
        memory_gb=int(env("OSAC_BMI_INSTANCE_TYPE_MEMORY_GB", "8")),
        network_interface=env("OSAC_BMI_NETWORK_INTERFACE"),
    )
    return name


def _require_existing_test_tenants(private_grpc: GRPCClient) -> None:
    """Fail unless the two shared test tenants already exist."""
    missing = [name for name in ("tenant1", "tenant2") if private_grpc.get_tenant_by_name(name=name) is None]
    assert not missing, (
        "conformance requires pre-created Tenants tenant1 and tenant2; "
        f"missing {missing}. Create them with an administrator kubeconfig before the run"
    )


def _create_missing_test_tenants(private_grpc: GRPCClient) -> None:
    """Create the two shared test tenants when they are absent."""
    for name in ("tenant1", "tenant2"):
        private_grpc.ensure_tenant(name=name)


@pytest.fixture(scope="session")
def tenant_setup() -> Callable[[GRPCClient], None]:
    """Select the tenant setup policy for the current run."""
    return _require_existing_test_tenants if _conformance_target() else _create_missing_test_tenants


@pytest.fixture(scope="session", autouse=True)
def ensure_tenants(
    quota_defaults: None,
    private_grpc: GRPCClient,
    shared_external_ip_pool: str | None,
    tenant_setup: Callable[[GRPCClient], None],
) -> None:
    # The pool must be READY before a tenant onboards: default NAT needs it.
    tenant_setup(private_grpc)


@pytest.fixture(scope="session", autouse=True)
def _wait_for_default_networking_ready(
    ensure_jwt_users: None,
    setup_organization_memberships: None,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    jwt_tenant: str,
    networking_provisioning_enabled: bool,
) -> None:
    """Wait for tenant defaults, including the default SecurityGroup, to be READY.

    Tenant creation triggers the DefaultNetworkingProvisioner which creates a
    default VirtualNetwork, Subnet, and SecurityGroup. The tenant's
    DefaultNetworkingReady reaches AllResourcesReady or ProvisioningDisabled
    after the configured defaults are READY. OSAC-5564 exposed a race where
    the subnet became READY before its default SecurityGroup, causing Cluster
    Create to reject requests that rely on defaults. Keep the subnet feedback
    check as well because tests also resolve default subnets directly.

    With provider networking disabled the accepted reason is narrowed to
    ProvisioningDisabled, and onboarding must not have created a default
    ExternalIP or NATGateway: disabled defaults are logical only and claim no
    outbound NAT.

    Depends on ``ensure_jwt_users`` (which itself depends on ``ensure_tenants``)
    so that the ``grpc`` client's first call does not trigger JIT user
    provisioning before ``ensure_jwt_users`` creates the RoleBinding.

    Depends on ``setup_organization_memberships`` so that the Keycloak
    organization membership is in place before the first JWT is obtained;
    without it the token may lack the tenant claim and
    ``list_subnet_ids()`` returns an empty list (``WHERE tenant = $1``
    receives an empty string).
    """
    # OSAC-5564: subnet readiness alone does not guarantee the matching default
    # SecurityGroup is READY, which Cluster Create now requires for defaulting.
    wait_for_tenant_default_networking_ready(
        grpc=private_grpc,
        tenant_name=jwt_tenant,
        expected_reasons=None if networking_provisioning_enabled else {"ProvisioningDisabled"},
    )
    if not networking_provisioning_enabled:
        assert_no_default_external_access(private_grpc=private_grpc, tenant=jwt_tenant)

    # Timeout must exceed 2x the operator's statusPollInterval (30s) to
    # accommodate two sequential polling cycles (VirtualNetwork -> Subnet).
    subnet_ids: list[str] = poll_until(
        fn=lambda: grpc.list_subnet_ids(),
        until=lambda ids: len(ids) > 0,
        retries=60,
        delay=2,
        description="at least one subnet to appear in gRPC",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=jwt_tenant,
    )
    for subnet_id in subnet_ids:
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)


@pytest.fixture(scope="session", autouse=True)
def ensure_jwt_users(setup_organization_memberships: None, private_grpc: GRPCClient) -> None:
    """Provision JWT fixtures and bind the sample tenant administrators before tests log in."""
    if _conformance_target():
        return
    for username, tenant in [
        ("tenant1_admin", "tenant1"),
        ("tenant1_user", "tenant1"),
        ("tenant2_user", "tenant2"),
        ("tenant2_admin", "tenant2"),
    ]:
        with contextlib.suppress(subprocess.CalledProcessError):
            private_grpc.call(
                service=f"{PRIVATE_API}.Users/Create",
                data={
                    "object": {
                        "metadata": {"name": username.replace("_", "-"), "tenant": tenant},
                        "spec": {"username": username, "enabled": True},
                    }
                },
            )

        if username.endswith("_admin"):
            name = username.replace("_", "-")
            binding_name = f"e2e-{name}"
            user_filter = (
                f'this.spec.username == "{username}" && this.metadata.tenant == "{tenant}"'
                " && this.metadata.deletion_timestamp == null"
            )
            users = poll_until(
                fn=lambda user_filter=user_filter: private_grpc.call(
                    service=f"{PRIVATE_API}.Users/List", data={"filter": user_filter}
                ),
                until=lambda response: any(
                    user.get("status", {}).get("keycloak_user_id") or user.get("status", {}).get("keycloakUserId")
                    for user in response.get("items", [])
                ),
                retries=30,
                delay=2,
                description=f"Keycloak identity for {username}",
                resource_kind=WaitResourceKind.USER,
                resource_id=username,
            )
            user_id = next(
                user["id"]
                for user in users["items"]
                if user.get("status", {}).get("keycloak_user_id") or user.get("status", {}).get("keycloakUserId")
            )
            payload = {
                "object": {
                    "metadata": {"name": binding_name, "tenant": tenant},
                    "spec": {"role": {"name": "tenant-admin", "tenant": "shared"}, "users": [{"id": user_id}]},
                }
            }
            try:
                private_grpc.call(service=f"{PRIVATE_API}.RoleBindings/Create", data=payload)
            except subprocess.CalledProcessError:
                existing = private_grpc.call(
                    service=f"{PRIVATE_API}.RoleBindings/List",
                    data={"filter": f'this.metadata.name == "{binding_name}" && this.metadata.tenant == "{tenant}"'},
                )
                items = existing.get("items", [])
                if len(items) != 1:
                    raise
                spec = items[0].get("spec", {})
                role = spec.get("role", {})
                if (
                    role.get("name") != "tenant-admin"
                    or role.get("tenant") != "shared"
                    or [user.get("id") for user in spec.get("users", [])] != [user_id]
                ):
                    raise


@pytest.fixture(scope="session")
def keycloak_admin_password() -> str:
    return env("OSAC_KEYCLOAK_ADMIN_PASSWORD", "admin")


@pytest.fixture(scope="session", autouse=True)
def setup_organization_memberships(ensure_tenants: None) -> None:
    """
    Add test users to their corresponding Keycloak organizations.
    This runs after ensure_tenants creates the Tenant resources, which the
    tenant controller syncs to Keycloak as organizations.

    Conformance uses identities and organization memberships provisioned on
    the target. These shared records can also be used by another run.
    """
    if _conformance_target() or (
        _conformance_public_token_file() is not None and _conformance_tenant2_token_file() is not None
    ):
        return
    keycloak_url = _keycloak_url()
    keycloak_admin_password = env("OSAC_KEYCLOAK_ADMIN_PASSWORD", "admin")
    # Get admin token for Keycloak admin API
    admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)

    # Map of organization name -> list of usernames
    org_users = {"tenant1": ["tenant1_user", "tenant1_admin"], "tenant2": ["tenant2_user", "tenant2_admin"]}

    for org_name, usernames in org_users.items():
        admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
        # Wait for the organization to be synced to Keycloak by the tenant controller
        org_id = wait_for_organization(keycloak_url=keycloak_url, admin_token=admin_token, org_name=org_name)
        admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)

        # Add each user to the organization
        for username in usernames:
            user_id = get_user_id(keycloak_url=keycloak_url, admin_token=admin_token, username=username)
            add_user_to_organization(
                keycloak_url=keycloak_url,
                admin_token=admin_token,
                org_id=org_id,
                user_id=user_id,
                username=username,
                org_name=org_name,
            )

        # Create /members group in the organization and add all users to it
        # This is required for the organization scope to include the organization in the JWT token
        group_id = ensure_organization_group(
            keycloak_url=keycloak_url, admin_token=admin_token, org_id=org_id, org_name=org_name
        )

        for username in usernames:
            user_id = get_user_id(keycloak_url=keycloak_url, admin_token=admin_token, username=username)
            add_user_to_organization_group(
                keycloak_url=keycloak_url,
                admin_token=admin_token,
                org_id=org_id,
                group_id=group_id,
                user_id=user_id,
                username=username,
                org_name=org_name,
            )


@pytest.fixture(scope="session")
def k8s_hub_client(namespace: str) -> K8sClient:
    client = K8sClient(namespace=namespace)
    # Fail on broken initial hub access before entering retrying polls. Listing
    # pods is a read the least-privilege conformance role grants; reading the
    # Namespace object itself is cluster-scoped and is not granted there.
    client.list_json(resource="pods", namespace=namespace)
    return client


@pytest.fixture(scope="session")
def cli(namespace: str, fulfillment_address: str) -> Iterator[OsacCLI]:
    token_file = _conformance_public_token_file()
    if token_file is not None:
        token_script = _make_file_token_script(token_file)
    else:
        token_script = _make_jwt_token_script(
            _keycloak_url(), env("OSAC_JWT_USERNAME", "tenant1_admin"), env("OSAC_JWT_PASSWORD", "foobar")
        )
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address}",
        token_script=token_script,
        namespace=namespace,
    )
    yield instance
    instance.close()


@pytest.fixture
def pull_secret_name(cli: OsacCLI, pull_secret_path: str) -> Iterator[str]:
    """Create a tenant-scoped pull Secret for a CaaS cluster, then remove it."""
    name = unique_name("e2e-pull-secret")
    cli.create_secret(name=name, from_files={".dockerconfigjson": pull_secret_path}, secret_type="pull-secret")
    try:
        yield name
    finally:
        cli.delete_secret(name=name)


@pytest.fixture(scope="session")
def private_cli(namespace: str, fulfillment_private_address: str) -> Iterator[OsacCLI]:
    token_file = _conformance_token_file()
    if token_file is not None:
        token_script = _make_file_token_script(token_file)
    else:
        service_account = env("OSAC_SERVICE_ACCOUNT", "admin")
        token_script = f"oc create token -n {namespace} {service_account} --as system:admin"
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_private_address}",
        token_script=token_script,
        namespace=namespace,
        private=True,
    )
    yield instance
    instance.close()


@pytest.fixture(scope="session")
def keycloak_url() -> str:
    return _keycloak_url()


@pytest.fixture(scope="session")
def jwt_password() -> str:
    return env("OSAC_JWT_PASSWORD", "foobar")


def _make_jwt_token_script(keycloak_url: str, username: str, password: str) -> str:
    url = shlex.quote(f"{keycloak_url}/realms/osac/protocol/openid-connect/token")
    form = {
        "grant_type": "password",
        "client_id": "osac-cli",
        "username": username,
        "password": password,
        "scope": "openid organization",
    }
    data = " ".join(f"--data-urlencode {shlex.quote(f'{key}={value}')}" for key, value in form.items())
    return f"curl -sk -X POST {url} {data} | python3 -c \"import sys,json;print(json.load(sys.stdin)['access_token'])\""


@pytest.fixture(scope="session")
def jwt_cli_user(namespace: str, fulfillment_address: str, keycloak_url: str, jwt_password: str) -> Iterator[OsacCLI]:
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address}",
        token_script=_make_jwt_token_script(keycloak_url, "tenant1_user", jwt_password),
        namespace=namespace,
    )
    yield instance
    instance.close()


@pytest.fixture(scope="session")
def jwt_cli_admin(namespace: str, fulfillment_address: str, keycloak_url: str, jwt_password: str) -> Iterator[OsacCLI]:
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address}",
        token_script=_make_jwt_token_script(keycloak_url, "tenant1_admin", jwt_password),
        namespace=namespace,
    )
    yield instance
    instance.close()


@pytest.fixture(scope="session")
def jwt_cli_tenant2_admin(namespace: str, fulfillment_address: str) -> Iterator[OsacCLI]:
    # Deliberately a separate identity from the tenant-1 public client: the
    # cross-tenant isolation checks are meaningless if both sides share one
    # identity. A conformance run can supply that identity as a token file
    # instead of Keycloak credentials.
    token_file = _conformance_tenant2_token_file()
    if token_file is not None:
        token_script = _make_file_token_script(token_file)
    else:
        token_script = _make_jwt_token_script(_keycloak_url(), "tenant2_admin", env("OSAC_JWT_PASSWORD", "foobar"))
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address}",
        token_script=token_script,
        namespace=namespace,
    )
    yield instance
    instance.close()


@pytest.fixture(scope="session")
def jwt_grpc_tenant2_admin(fulfillment_address: str) -> GRPCClient:
    token_file = _conformance_tenant2_token_file()
    if token_file is not None:
        return GRPCClient(address=fulfillment_address, token_factory=_file_token_factory(token_file), token_ttl=0.0)
    # Resolve the token endpoint once per session: GRPCClient re-invokes the
    # factory whenever its 60-second token cache expires.
    keycloak_url = _keycloak_url()
    password = env("OSAC_JWT_PASSWORD", "foobar")
    return GRPCClient(
        address=fulfillment_address,
        token_factory=lambda: get_jwt(
            keycloak_url=keycloak_url, realm="osac", client_id="osac-cli", username="tenant2_admin", password=password
        ),
    )


@pytest.fixture(scope="session")
def jwt_grpc_tenant1_admin(fulfillment_address: str, keycloak_url: str, jwt_password: str) -> GRPCClient:
    return GRPCClient(
        address=fulfillment_address,
        token_factory=lambda: get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username="tenant1_admin",
            password=jwt_password,
        ),
    )


@pytest.fixture(scope="session")
def jwt_grpc_tenant1(fulfillment_address: str, keycloak_url: str, jwt_password: str) -> GRPCClient:
    return GRPCClient(
        address=fulfillment_address,
        token_factory=lambda: get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username="tenant1_user",
            password=jwt_password,
        ),
    )


@pytest.fixture(scope="session")
def jwt_grpc_tenant2(fulfillment_address: str, keycloak_url: str, jwt_password: str) -> GRPCClient:
    return GRPCClient(
        address=fulfillment_address,
        token_factory=lambda: get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username="tenant2_user",
            password=jwt_password,
        ),
    )


# --- Cross-cutting concern: Metering ---


def _expose_metering_adapter_route(namespace: str) -> str:
    """Expose the echo adapter Service and return its HTTP route URL."""
    service, rc = run_unchecked(
        "oc",
        "get",
        "svc",
        "-n",
        namespace,
        "-l",
        "app.kubernetes.io/component=echo-adapter",
        "-o",
        "jsonpath={.items[0].metadata.name}",
    )
    if rc != 0 or not service:
        raise RuntimeError(f"no echo-adapter Service found in namespace {namespace}")
    if not _conformance_target():
        # Exposing an existing route fails; the route itself is what matters.
        run_unchecked("oc", "expose", "svc", service, "-n", namespace, "--name=metering-test-adapter")
    host, rc = run_unchecked(
        "oc", "get", "route", "metering-test-adapter", "-n", namespace, "-o", "jsonpath={.spec.host}"
    )
    if rc != 0 or not host:
        raise RuntimeError(f"failed to expose the echo adapter route in namespace {namespace}")
    return f"http://{host}"


def pytest_collection_finish(session: pytest.Session) -> None:
    # Collection and fixture plans do not need metering preflight or a route.
    if session.config.getoption("collectonly") or session.config.getoption("setupplan"):
        return
    # The resilience test restarts shared services. Guard at collection time,
    # before the suite's autouse fixtures create resources or seed quota.
    resilience = [
        item
        for item in session.items
        if item.path.resolve() == Path(__file__).resolve().parent / "vmaas" / "regression" / "test_metering_restart.py"
    ]
    if resilience and os.environ.get("OSAC_METERING_RESILIENCE_E2E") == "true":
        if (
            len(resilience) != len(session.items)
            or hasattr(session.config, "workerinput")
            or session.config.getoption("numprocesses", default=0) not in (0, None)
        ):
            raise pytest.UsageError("Run the metering resilience test alone with -n 0")
        missing = [name for name in resilience[0].module._REQUIRED if not os.environ.get(name)]
        if missing:
            raise pytest.UsageError("Metering resilience prerequisites missing: " + ", ".join(missing))
        config_override = resilience[0].module._override("OSAC_RESILIENCE_KCAT_CONFIG")
        if config_override == "/path/to/read-only-kcat.conf":
            config_override = None
        config_path = Path(config_override) if config_override else None
        if config_path is not None and (not config_path.is_file() or not os.access(config_path, os.R_OK)):
            raise pytest.UsageError("OSAC_RESILIENCE_KCAT_CONFIG must name a readable file")
        if config_path is not None and not shutil.which("kcat"):
            raise pytest.UsageError("A local kcat executable is required with OSAC_RESILIENCE_KCAT_CONFIG")
        try:
            delivery_delay = int(os.environ["OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS"])
        except ValueError:
            raise pytest.UsageError("OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer") from None
        if delivery_delay < 0:
            raise pytest.UsageError("OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer")
        # Check Kafka access before the autouse fixtures touch the lab.
        from tests.e2e.core.metering_resilience_io import (
            ConsumerLagUnavailable,
            KafkaConsumerLag,
            KafkaEvidence,
            KafkaTopicPending,
            TemporaryKafkaConfig,
            TemporaryKcatPod,
        )

        tenant = _tenant_for_jwt_username(env("OSAC_JWT_USERNAME", "tenant1_admin"))
        configured_tenant = os.environ.get("OSAC_RESILIENCE_TENANT")
        if configured_tenant is not None and configured_tenant != tenant:
            raise pytest.UsageError("OSAC_RESILIENCE_TENANT differs from the authenticated E2E user's tenant")
        try:
            hub = K8sClient(namespace=env("OSAC_NAMESPACE"))
            discovery = resilience[0].module._discover(hub)
            lag_config = config_path
            if config_path is None:
                temporary = TemporaryKafkaConfig(
                    hub=hub,
                    namespace=discovery.kafka_namespace,
                    cluster=discovery.kafka_cluster,
                    meter_pod=discovery.metering_pod,
                    tenant=tenant,
                    event_topic=f"{discovery.event_prefix}{tenant}",
                    consumer_group=discovery.echo_group,
                )
                session.config.add_cleanup(temporary.close)
                lag_config = temporary.create()
                pod = TemporaryKcatPod(
                    hub=hub,
                    namespace=discovery.kafka_namespace,
                    secret_name=temporary.name,
                    username=temporary.name,
                    ca_bundle=lag_config.ca_bundle,
                    image=resilience[0].module._override("OSAC_RESILIENCE_KCAT_IMAGE"),
                )
                session.config.add_cleanup(pod.close)
                pod.create()
                observer = KafkaEvidence(
                    brokers=discovery.brokers,
                    config=pod.config_path,
                    prefix=pod.command_prefix,
                    check=pod.check,
                    deadline_check=pod.check,
                )
            else:
                observer = KafkaEvidence(brokers=discovery.brokers, config=str(config_path))
            heartbeat_topic = f"osac.metering.heartbeat.{tenant}"
            ready_topics: set[str] = set()
            source_topic = f"{discovery.event_prefix}{tenant}"
            for topic in (heartbeat_topic, f"osac.metering.dlq.{tenant}", source_topic):
                try:
                    observer.verify_topic(topic)
                except KafkaTopicPending:
                    # Tenant setup runs after collection and can cause OSAC to
                    # create these topics; the test waits for them afterward.
                    continue
                ready_topics.add(topic)
                observer.probe(topic)
            if heartbeat_topic in ready_topics:
                lag = KafkaConsumerLag(
                    hub=hub,
                    namespace=discovery.kafka_namespace,
                    cluster=discovery.kafka_cluster,
                    brokers=discovery.internal_brokers,
                    group=discovery.echo_group,
                    config=lag_config,
                )
                try:
                    lag.sample(heartbeat_topic)
                except ConsumerLagUnavailable as exc:
                    # A new tenant may not yet have a committed offset; a query
                    # failure, including an authorization failure, is still fatal.
                    if exc.reason != "no_committed_offset":
                        raise
            session.config.stash[resilience[0].module._KAFKA_OBSERVER_KEY] = observer
            session.config.stash[resilience[0].module._KAFKA_CONFIG_KEY] = lag_config
        except Exception as exc:
            raise pytest.UsageError(f"Metering resilience discovery or Kafka preflight failed: {exc}") from None
    # Restart tests discover the adapter themselves and must not create a route.
    metering_tests = [item for item in session.items if item not in resilience and item.get_closest_marker("metering")]
    if metering_tests and not os.environ.get("METERING_ADAPTER_URL"):
        try:
            _expose_metering_adapter_route(env("OSAC_NAMESPACE", "osac-devel"))
        except RuntimeError as exc:
            pytest.fail(
                f"METERING_ADAPTER_URL is not set and the echo adapter route could not be exposed "
                f"for {len(metering_tests)} metering test(s): {exc}. "
                "Set the env var, enable metering.echoAdapter, or run with -m 'not metering'.",
                pytrace=False,
            )


@pytest.fixture(scope="session")
def metering_adapter_url(namespace: str) -> str:
    """The metering echo adapter's URL.

    METERING_ADAPTER_URL wins when set (CI exports it after creating the
    route); otherwise the echo adapter Service is exposed here, so a local
    run needs no preparation beyond the install.
    """
    if url := os.environ.get("METERING_ADAPTER_URL"):
        return url
    return _expose_metering_adapter_route(namespace)


@pytest.fixture
def metering(metering_adapter_url: str, jwt_tenant: str) -> Iterator[MeteringCollector]:
    """Composable metering verifier. Inject into any test to verify
    that lifecycle events appear via the test adapter HTTP API.

    Records a start timestamp on setup, verifies all expectations
    (including CloudEvent structure validation) on teardown. Every
    heartbeat must name the JWT user's tenant: the echo adapter
    aggregates every tenant's topics, so only the value catches an
    event published to the wrong tenant.
    """
    with metering_collector(metering_adapter_url, jwt_tenant) as collector:
        yield collector
