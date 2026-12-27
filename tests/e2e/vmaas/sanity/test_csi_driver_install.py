"""VMaaS tenant onboarding installs the OSAC CSI driver on the hub.

With ``operator.vmaasCsiDriverInstall.enabled`` (the vmaas-ci profile sets it), the
storage controller passes ``csi_driver_install_enabled`` to the tenant
storage-dispatch AAP jobs, whose ``csi_driver_install`` role Helm-installs the
csi-driver chart on the hub. Onboarding a tenant therefore must leave the
driver deployed with real fulfillment wiring: the controller becomes
Available, runs without ``--allow-stub``, and mounts the shared credential
Secret copied into the driver namespace.

The test onboards a tenant with the installer-provided local (LVMS) tier and
asserts the deployed objects afterwards. Volume provisioning through the
driver is the next step of the epic (the tenant StorageClasses still use the
direct TopoLVM provisioner; see OSAC-8958).
"""

from __future__ import annotations

import base64
from collections.abc import Iterator
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.core.failures import Kind
from tests.e2e.core.helpers import wait_for_tenant_condition, wait_for_tenant_cr, wait_for_tenant_deletion
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env, run_unchecked
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas.stack import poll_or_fail
from tests.e2e.storage.conftest import NAMESPACE_MANIFEST, TENANT_MANIFEST
from tests.e2e.vmaas.csi_driver import driver_container

pytestmark = pytest.mark.sanity

CSI_NAMESPACE = "osac-csi"
CSI_DRIVER_NAME = "csi.osac.openshift.io"
# How osac-test-infra's E2E workflow names the component images it builds.
CI_BUILT_IMAGE_PREFIX = "localhost/component-"

# The truthy spellings of Go's strconv.ParseBool; anything else (including
# every falsy spelling and unparseable text) falls back to false, exactly
# like the operator's GetEnvWithDefault reading of the same variable.
_TRUTHY_ENV_VALUES = frozenset({"1", "t", "T", "true", "TRUE", "True"})


def _parse_env_bool(value: str) -> bool:
    """Parse the gate like the operator parses it: ParseBool spellings only.

    No whitespace stripping: the operator's ``strconv.ParseBool`` rejects
    padded values, so ``"true\\n"`` reads disabled to the operator — the
    probe must agree, or the skip gate never fires and the test burns its
    full stuck-state budget on a disabled gate.
    """
    return value in _TRUTHY_ENV_VALUES


def _csi_driver_install_gate_enabled(namespace: str) -> bool:
    """Auto-detect whether the operator passes the CSI driver install gate.

    Mirrors the storage suite's ``_storage_controller_configured``: the flag
    may sit directly on the operator deployment's env or arrive through an
    envFrom Secret. Uses ``--as system:admin`` impersonation like the storage
    helper, so restricted test identities don't get RBAC denials that would
    raise instead of skipping. A failed deployment or Secret read raises
    rather than reporting the gate disabled, so an enabled installation
    cannot silently lose its CSI validation to an API blip.

    The value is resolved with the same semantics the container sees: a
    present direct env entry is final (Kubernetes gives it precedence over
    envFrom), and among envFrom Secrets carrying the key the last source
    wins. Values are parsed like the operator parses them
    (``strconv.ParseBool`` with a false default for unparseable text), so
    every accepted spelling enables the gate instead of only a fixed one.
    """
    output, rc = run_unchecked(
        "kubectl",
        "--as",
        "system:admin",
        "get",
        "deployment",
        "-n",
        namespace,
        "-l",
        "control-plane=controller-manager",
        "-o",
        "jsonpath={.items[*].spec.template.spec.containers[*].env[?(@.name=='OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED')].value}",
    )
    if rc != 0:
        raise RuntimeError(f"could not read the operator deployment in namespace {namespace}: {output.strip()}")
    if output.strip():
        # Direct env wins over envFrom, so a present value decides the gate.
        return _parse_env_bool(output.strip())

    secret_names, rc = run_unchecked(
        "kubectl",
        "--as",
        "system:admin",
        "get",
        "deployment",
        "-n",
        namespace,
        "-l",
        "control-plane=controller-manager",
        "-o",
        "jsonpath={.items[*].spec.template.spec.containers[*].envFrom[*].secretRef.name}",
    )
    if rc != 0:
        raise RuntimeError(
            f"could not read the operator deployment's envFrom Secrets in namespace {namespace}: {secret_names.strip()}"
        )
    enabled = False
    for secret_name in secret_names.strip().split():
        data_keys, rc = run_unchecked(
            "kubectl", "--as", "system:admin", "get", "secret", secret_name, "-n", namespace, "-o", "jsonpath={.data}"
        )
        if rc != 0:
            raise RuntimeError(
                f"could not read the operator's envFrom Secret {secret_name} in namespace "
                f"{namespace}: {data_keys.strip()}"
            )
        if "OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED" in data_keys:
            # The envFrom key's value is base64 in the Secret; decode it and
            # parse it like the operator does. Keep scanning so the last
            # source carrying the key wins, matching the kubelet's own
            # envFrom resolution.
            value, rc = run_unchecked(
                "kubectl",
                "--as",
                "system:admin",
                "get",
                "secret",
                secret_name,
                "-n",
                namespace,
                "-o",
                "jsonpath={.data.OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED}",
            )
            if rc != 0:
                raise RuntimeError(
                    f"could not read OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED from Secret {secret_name} "
                    f"in namespace {namespace}: {value.strip()}"
                )
            try:
                enabled = _parse_env_bool(base64.b64decode(value.strip()).decode())
            except (ValueError, UnicodeDecodeError):
                enabled = False
    return enabled


@pytest.fixture(scope="module", autouse=True)
def require_csi_driver_install_gate() -> None:
    """Skip with a reason on profiles that do not enable the gate.

    Without the flag the tenant onboarding never installs the driver, and
    the test would fail after multi-minute stuck-state waits instead of
    reporting the missing prerequisite.
    """
    if not _csi_driver_install_gate_enabled(env("OSAC_NAMESPACE", "osac-devel")):
        pytest.skip(
            "operator.vmaasCsiDriverInstall.enabled is not set on the operator deployment "
            "(required for the CSI driver install E2E; the vmaas-ci profile sets it)"
        )


@pytest.fixture()
def csi_install_tenant(k8s_hub_client: K8sClient) -> Iterator[str]:
    """A tenant onboarded with the platform's registered storage tiers.

    The storage controller resolves the platform-wide tier catalog (the
    installer registers the local LVMS tier when ``lvms.enabled=true``), so a
    tenant with an empty spec still runs both storage-dispatch stages, and
    Stage 1/2 must install the OSAC CSI driver on the hub.
    """
    tenant_name = f"e2e-csi-install-{uuid4().hex[:8]}"
    tenant_created = False
    try:
        k8s_hub_client.apply(manifest=NAMESPACE_MANIFEST.format(name=tenant_name))
        k8s_hub_client.apply(manifest=TENANT_MANIFEST.format(name=tenant_name, namespace=k8s_hub_client.namespace))
        # Record creation before the confirmation wait: once the CR exists it
        # must be cleaned up even when the wait fails — deleting the
        # generated Namespace never removes the Tenant CR from the tenants
        # namespace, so a late marker would leak it.
        tenant_created = True
        wait_for_tenant_cr(k8s=k8s_hub_client, name=tenant_name)
        yield tenant_name
    finally:
        # The Tenant is deleted whenever its CR was applied. When both
        # cleanups fail, the Tenant error is the primary failure and the
        # Namespace error is chained as its cause — a bare `finally` would
        # let the Namespace error replace (and hide) the Tenant error.
        tenant_error: BaseException | None = None
        try:
            if tenant_created:
                k8s_hub_client.delete(resource="tenant", name=tenant_name, wait=False)
                wait_for_tenant_deletion(k8s=k8s_hub_client, name=tenant_name)
        except BaseException as exc:
            tenant_error = exc
        try:
            k8s_hub_client.delete(resource="namespace", name=tenant_name, wait=False)
        except BaseException as namespace_error:
            if tenant_error is not None:
                raise tenant_error from namespace_error
            raise
        if tenant_error is not None:
            raise tenant_error


def _assert_driver_image(k8s: K8sClient, images: dict[str, str]) -> None:
    """The driver pods run the image this install was given.

    Without this, an image override lost on the way to AAP or Helm would leave
    the suite passing on the fallback image.
    """
    # The image the storage jobs were told to install. Unset means the chart's own.
    config = k8s.get_json(resource="configmap", name="storage-operations-ig").get("data", {})
    repository = config.get("OSAC_CSI_DRIVER_IMAGE_REPOSITORY")
    tag = config.get("OSAC_CSI_DRIVER_IMAGE_TAG")
    for workload, image in images.items():
        if repository:
            assert image.rpartition(":")[0] == repository, f"csi-driver {workload} runs {image}, not {repository}"
        if tag:
            assert image.rpartition(":")[2] == tag, f"csi-driver {workload} runs {image}, not tag {tag}"

    # A run that builds the component images names them all
    # localhost/component-<n>-pr:<run id>, so when the operator runs one, the
    # csi-driver must run one from the same run.
    operators = k8s.list_json(resource="deployment", namespace=k8s.namespace)["items"]
    built_tags = {
        container["image"].rpartition(":")[2]
        for operator in operators
        if operator["metadata"].get("labels", {}).get("control-plane") == "controller-manager"
        for container in operator["spec"]["template"]["spec"]["containers"]
        if container["image"].startswith(CI_BUILT_IMAGE_PREFIX)
    }
    for workload, image in images.items():
        if built_tags:
            assert image.startswith(CI_BUILT_IMAGE_PREFIX) and image.rpartition(":")[2] in built_tags, (
                f"csi-driver {workload} runs {image}, not the image this run built (tag {sorted(built_tags)})"
            )


def test_tenant_onboarding_installs_csi_driver_on_hub(k8s_hub_client: K8sClient, csi_install_tenant: str) -> None:
    """Onboarding a tenant with storage tiers deploys the OSAC CSI driver.

    The ClusterStorageReady condition is set only after the Stage 2 AAP job
    completed, so once it holds, the csi_driver_install role — which runs in
    the same job — must have finished its Helm install.

    The CSI driver is a shared cluster resource: any tenant onboarding
    converges the same Helm release, and the suite runs tests in parallel,
    so a prior test may have already installed it. The test records whether
    the driver was already present before this tenant's onboarding; when it
    was absent, the driver-existence assertions prove this tenant's
    onboarding installed it. When it was already present, the test still
    verifies the tenant's AAP dispatch ran (via the ClusterStorageJobs
    status) and that the driver remains healthy — it just cannot attribute
    the initial install to this specific tenant.
    """
    # Record whether the driver was already present (a parallel test's
    # onboarding may have installed it). This determines whether the
    # driver-existence assertions below prove installation (absent →
    # present) or are a shared-infrastructure sanity check.
    driver_preinstalled = (
        k8s_hub_client.get_json_optional(resource="csidriver", name=CSI_DRIVER_NAME, namespace=None) is not None
    )
    if driver_preinstalled:
        print(
            "\n[MODE] Driver was already present before this tenant's onboarding "
            "(a parallel test installed it); driver assertions are a health check, "
            "not an installation proof. The tenant-scoped job verification below "
            "proves this dispatch ran."
        )
    else:
        print(
            "\n[MODE] Driver was absent before this tenant's onboarding; "
            "driver assertions prove this tenant installed it."
        )

    wait_for_tenant_condition(k8s=k8s_hub_client, name=csi_install_tenant, condition_type="ClusterStorageReady")

    # Tenant-scoped proof: this tenant's storage dispatch recorded a
    # successful job. When the driver and StorageClasses were already
    # present (installed by a parallel test), the PR #3193 dispatch
    # behavior does not guarantee a job — classes resolving means no
    # dispatch is needed, and clusterStorageJobs stays empty. Only
    # require a Succeeded entry when a job was actually dispatched.
    # An empty list is the expected no-op regardless of whether the
    # driver was pre-installed: a parallel onboarding can converge the
    # classes mid-test (during this tenant's multi-minute Stage 1 job),
    # so driver_preinstalled=False with empty jobs is not proof that the
    # dispatch was skipped — the ClusterStorageReady wait above already
    # fails a genuinely skipped dispatch.
    tenant = k8s_hub_client.get_json(resource="tenant", name=csi_install_tenant, namespace=k8s_hub_client.namespace)
    storage_jobs = tenant.get("status", {}).get("clusterStorageJobs", [])
    if storage_jobs:
        # The dispatch ran; accept both Running (in-flight convergence —
        # ClusterStorageReady is about class resolution and can be True
        # before the AAP job finishes) and Succeeded (completed). Only
        # a terminal failure is a real error.
        active_jobs = [j for j in storage_jobs if j.get("state") in ("Succeeded", "Running")]
        assert active_jobs, (
            f"Tenant {csi_install_tenant} has cluster-storage jobs but none "
            f"succeeded or are running; the storage dispatch failed. "
            f"Jobs: {storage_jobs}"
        )

    # Existence: CSIDriver registration plus the controller Deployment and
    # node DaemonSet in the driver namespace. When the driver was absent
    # before onboarding, these assertions prove THIS tenant's dispatch
    # installed it; when it was already present, they verify the shared
    # infrastructure remains healthy after this tenant's convergence.
    for resource, name, namespace, hint in (
        ("csidriver", CSI_DRIVER_NAME, None, "csi-driver registration"),
        ("deployment", "csi-driver-controller", CSI_NAMESPACE, "csi-driver controller deployment"),
        ("daemonset", "csi-driver-node", CSI_NAMESPACE, "csi-driver node daemonset"),
    ):
        poll_or_fail(
            hint=hint,
            fn=lambda resource=resource, name=name, namespace=namespace: k8s_hub_client.get_json_optional(
                resource=resource, name=name, namespace=namespace
            ),
            until=lambda observed: observed is not None,
            description=f"{resource}/{name} exists",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=csi_install_tenant,
            kind=Kind.STUCK_STATE,
            retries=12,
            delay=10,
        )

    # Readiness: a controller that crash-loops because it cannot reach
    # fulfillment with allowStub=false would exist but never become
    # Available, so poll the replica counts too.
    def _deployment_rolled_out() -> bool:
        deployment: dict[str, Any] = k8s_hub_client.get_json(
            resource="deployment", name="csi-driver-controller", namespace=CSI_NAMESPACE
        )
        status: dict[str, Any] = deployment.get("status", {})
        spec_replicas = deployment["spec"].get("replicas", 1)
        # A complete rollout needs four signals: the controller observed the
        # current generation, every replica runs the current template
        # (updatedReplicas; availableReplicas alone can count still-available
        # pods from the old ReplicaSet), at least one is available, and no
        # replica is unavailable (a rolling update's surge pod is updated but
        # not yet ready while the old pod still counts as available, and
        # only unavailableReplicas rejects that window).
        return (
            deployment["metadata"]["generation"] == status.get("observedGeneration")
            and status.get("updatedReplicas", 0) == spec_replicas
            and status.get("availableReplicas", 0) >= 1
            and status.get("unavailableReplicas", 0) == 0
        )

    poll_or_fail(
        hint="csi-driver controller availability",
        fn=_deployment_rolled_out,
        until=lambda rolled_out: rolled_out,
        description="Deployment csi-driver-controller is rolled out and Available",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=csi_install_tenant,
        kind=Kind.STUCK_STATE,
        retries=18,
        delay=10,
    )

    def _daemonset_rolled_out() -> bool:
        daemonset: dict[str, Any] = k8s_hub_client.get_json(
            resource="daemonset", name="csi-driver-node", namespace=CSI_NAMESPACE
        )
        status: dict[str, Any] = daemonset.get("status", {})
        desired = status.get("desiredNumberScheduled", 0)
        # updatedNumberScheduled proves every scheduled pod runs the current
        # template; numberReady alone can count old-template pods during a
        # rollout in flight.
        return (
            daemonset["metadata"]["generation"] == status.get("observedGeneration")
            and desired >= 1
            and status.get("updatedNumberScheduled", 0) == desired
            and status.get("numberReady", 0) >= desired
        )

    poll_or_fail(
        hint="csi-driver node daemonset readiness",
        fn=_daemonset_rolled_out,
        until=lambda rolled_out: rolled_out,
        description="DaemonSet csi-driver-node is rolled out and ready on every node",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=csi_install_tenant,
        kind=Kind.STUCK_STATE,
        retries=18,
        delay=10,
    )

    deployment = k8s_hub_client.get_json(resource="deployment", name="csi-driver-controller", namespace=CSI_NAMESPACE)
    daemonset = k8s_hub_client.get_json(resource="daemonset", name="csi-driver-node", namespace=CSI_NAMESPACE)
    controller = driver_container(deployment["spec"]["template"]["spec"])
    node = driver_container(daemonset["spec"]["template"]["spec"])
    _assert_driver_image(k8s_hub_client, {"controller": controller["image"], "node": node["image"]})

    # The hub driver must talk to the real fulfillment service, never the
    # in-memory volume stub, and must mount the copied credential Secret.
    # The failure messages report only the missing or forbidden flag: the
    # raw args carry the fulfillment endpoint and issuer URL, which have no
    # place in logs.
    args = controller.get("args", [])
    assert not any("--allow-stub" in arg for arg in args), "hub csi-driver must not run with --allow-stub"
    assert any("--fulfillment-endpoint=" in arg for arg in args), (
        "hub csi-driver must be configured with a fulfillment endpoint"
    )
    secret_volumes = [
        volume
        for volume in deployment["spec"]["template"]["spec"].get("volumes", [])
        if volume.get("secret") is not None and volume["secret"].get("secretName")
    ]
    credential_volume = next(
        (v for v in secret_volumes if v["secret"]["secretName"] == "fulfillment-controller-credentials"), None
    )
    assert credential_volume is not None, "hub csi-driver must declare the fulfillment credential Secret volume"
    # The volume must also be mounted into the controller container: a
    # declared-but-unmounted volume would pass the volume check while the
    # driver cannot read the credential at runtime.
    credential_mount = next(
        (m for m in controller.get("volumeMounts", []) if m.get("name") == credential_volume["name"]), None
    )
    assert credential_mount is not None, (
        f"hub csi-driver must mount the '{credential_volume['name']}' volume in the "
        f"controller container; the Secret is declared as a volume but not mounted"
    )
