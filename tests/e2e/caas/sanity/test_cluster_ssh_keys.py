"""SSH key bundle journeys for CaaS worker authorization.

Provisioning checks that run wherever the CaaS sanity tier runs, plus
per-identity login evidence a qualifying environment must opt into:

- explicit two-key override: the registered bundle Secret rides the whole
  chain — ClusterOrder reference, child BareMetalInstance reference and
  materialized ``sshPublicKey`` template parameter, one InfraEnv
  ``sshAuthorizedKey`` — never merged with provider-default material;
- single-key regression: a one-key Secret keeps its historical behavior;
- default-only two-key provisioning (isolated deployments only): the
  provider-default credentials Secret carries a bundle and workers receive
  every key with no per-cluster reference at all.

Login checks require ``OSAC_CAAS_WORKER_SSH_E2E=true`` and worker addresses
reachable from the runner. The suite generates short-lived local keypairs,
never puts a private key into a Secret, log, or fixture, and reports only
key fingerprints as evidence. The default-only journey additionally requires
``OSAC_CAAS_DEFAULT_CREDENTIALS_SECRET`` (plus optional
``OSAC_CAAS_DEFAULT_CREDENTIALS_NAMESPACE``) so a shared deployment's
default Secret is never mutated.
"""

from __future__ import annotations

import base64
import contextlib
import json
import logging
import tempfile
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient, host_quota_dimension
from tests.e2e.core.helpers import (
    registered_ssh_key_secret,
    unique_name,
    wait_for_cluster_order_condition,
    wait_for_cluster_order_cr,
    wait_for_cluster_progressing,
    wait_for_cluster_ready,
    wait_for_guest_cluster_health,
    wait_for_hosted_cluster_kubeconfig,
    wait_for_hosted_cluster_reference,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = pytest.mark.sanity

logger = logging.getLogger(__name__)

TEST_RELEASE_IMAGE = env("OSAC_TEST_RELEASE_IMAGE", "quay.io/openshift-release-dev/ocp-release:4.22.0-multi")
RHCOS_IMAGE = env("OSAC_RHCOS_BMI_IMAGE", "oci://quay.io/osac-project/rhcos:4.22.0")

GUEST_USER = "core"
# Login evidence budget: bounded connect timeout and bounded retries, with no
# password or agent fallback. Host keys are pinned on first use into a
# run-scoped known_hosts file and verified from then on.
LOGIN_CONNECT_TIMEOUT_SECONDS = 20
LOGIN_RETRIES = 12
LOGIN_RETRY_DELAY_SECONDS = 30


@dataclass(frozen=True)
class GuestIdentity:
    """A short-lived local keypair; only the public half reaches the system under test."""

    tag: str
    private_path: Path
    public_text: str

    def fingerprint(self, scratch: Path) -> str:
        """The ssh-keygen fingerprint of the public key; never the material itself."""
        pub_file = scratch / f"{self.tag}.pub"
        pub_file.write_text(self.public_text)
        return run("ssh-keygen", "-lf", str(pub_file))

    @staticmethod
    def fingerprint_of_line(line: str, scratch: Path) -> str:
        line_file = scratch / "authorized-line.pub"
        line_file.write_text(line)
        return run("ssh-keygen", "-lf", str(line_file))


def _generate_identity(tag: str, directory: Path) -> GuestIdentity:
    run("ssh-keygen", "-t", "ed25519", "-N", "", "-C", f"ci-osac-e2e-{tag}", "-f", str(directory / tag))
    return GuestIdentity(
        tag=tag, private_path=directory / tag, public_text=(directory / f"{tag}.pub").read_text().strip()
    )


def _ssh_options(known_hosts: Path) -> list[str]:
    return [
        "-o",
        "IdentitiesOnly=yes",
        "-o",
        "BatchMode=yes",
        "-o",
        "PasswordAuthentication=no",
        "-o",
        "StrictHostKeyChecking=accept-new",
        "-o",
        f"UserKnownHostsFile={known_hosts}",
        "-o",
        f"ConnectTimeout={LOGIN_CONNECT_TIMEOUT_SECONDS}",
    ]


def _worker_login_worker_addresses(*, k8s: K8sClient, co_name: str) -> list[str]:
    """Resolve the guest's worker node addresses through the hosted cluster's kubeconfig."""
    hosted_cluster_name, hosted_cluster_ns = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)
    workload_kubeconfig = wait_for_hosted_cluster_kubeconfig(
        k8s=k8s, hosted_cluster_namespace=hosted_cluster_ns, hosted_cluster_name=hosted_cluster_name
    )
    with tempfile.NamedTemporaryFile(prefix="osac-workload-", suffix=".kubeconfig") as kubeconfig_file:
        kubeconfig_file.write(workload_kubeconfig)
        kubeconfig_file.flush()
        workload_k8s = K8sClient(namespace=hosted_cluster_ns, kubeconfig=kubeconfig_file.name, as_system_admin=False)
        nodes = workload_k8s.list_json(resource="nodes").get("items", [])
    addresses: list[str] = []
    for node in nodes:
        labels = node.get("metadata", {}).get("labels", {})
        if labels.get("node-role.kubernetes.io/worker") is None:
            continue
        node_addresses = {
            entry.get("type"): entry.get("address") for entry in node.get("status", {}).get("addresses", [])
        }
        address = node_addresses.get("ExternalIP") or node_addresses.get("InternalIP")
        if address:
            addresses.append(address)
    return addresses


def _assert_identity_can_login(*, identity: GuestIdentity, host: str, known_hosts: Path, scratch: Path) -> None:
    """One identity logs into one worker and its key is present, with only fingerprints logged."""

    def _attempt_login() -> str:
        return run(
            "ssh",
            *_ssh_options(known_hosts),
            "-i",
            str(identity.private_path),
            f"{GUEST_USER}@{host}",
            "--",
            "cat ~/.ssh/authorized_keys",
            timeout=LOGIN_CONNECT_TIMEOUT_SECONDS + 10,
        )

    output = poll_until(
        fn=_attempt_login,
        until=lambda value: bool(value.strip()),
        retries=LOGIN_RETRIES,
        delay=LOGIN_RETRY_DELAY_SECONDS,
        description=f"worker login as {identity.tag} on {host}",
        retry_on_error=True,
    )
    authorized = [line.strip() for line in output.splitlines() if line.strip()]
    want = identity.fingerprint(scratch)
    got = {identity.fingerprint_of_line(line, scratch) for line in authorized}
    assert want in got, (
        f"worker {host} must authorize {identity.tag} "
        f"(want fingerprint {want.split()[1]}, authorized: {[entry.split()[1] for entry in got]})"
    )


def _assert_guest_authorizes_identities(
    *, k8s: K8sClient, co_name: str, identities: list[GuestIdentity], scratch: Path
) -> None:
    for host in _worker_login_worker_addresses(k8s=k8s, co_name=co_name):
        with tempfile.NamedTemporaryFile(prefix="caas-ssh-known-", suffix=".hosts") as known_hosts_file:
            known_hosts = Path(known_hosts_file.name)
            for identity in identities:
                _assert_identity_can_login(identity=identity, host=host, known_hosts=known_hosts, scratch=scratch)
        logger.info("worker %s authorized all expected identities", host)


def _maybe_assert_login_evidence(
    *, k8s: K8sClient, co_name: str, identities: list[GuestIdentity], scratch: Path
) -> None:
    if env("OSAC_CAAS_WORKER_SSH_E2E", "false").lower() != "true":
        logger.info("worker login evidence skipped: set OSAC_CAAS_WORKER_SSH_E2E=true on a qualifying environment")
        return
    _assert_guest_authorizes_identities(k8s=k8s, co_name=co_name, identities=identities, scratch=scratch)


def _list_cluster_worker_bmis(*, grpc: GRPCClient, co_name: str, tenant: str) -> dict[str, dict[str, Any]]:
    bmi_filter = f'this.metadata.labels["osac.openshift.io/cluster-order"] == "{co_name}"'
    workers: dict[str, dict[str, Any]] = {}
    for bmi_id in grpc.list_baremetal_instance_ids(filter_expr=bmi_filter):
        bmi = grpc.get_baremetal_instance(bmi_id=bmi_id)["object"]
        assert bmi["metadata"]["tenant"] == tenant, "child workers must stay inside the ordering tenant"
        assert bmi["metadata"]["labels"]["osac.openshift.io/cluster-order"] == co_name, (
            "child workers must carry their ClusterOrder label"
        )
        workers[bmi_id] = bmi
    return workers


def _assert_child_bmi_shape(
    *, grpc: GRPCClient, k8s: K8sClient, co_name: str, tenant: str, expected_key_id: str, expected_material: str
) -> None:
    """The child BMI carries the bundle by reference and, materialized, in its template parameters."""
    candidates = poll_until(
        fn=lambda: _list_cluster_worker_bmis(grpc=grpc, co_name=co_name, tenant=tenant),
        until=bool,
        retries=60,
        delay=5,
        description=f"{co_name} tenant-visible child BareMetalInstances",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    assert candidates, f"{co_name} never exposed a child BareMetalInstance"
    for bmi_id, bmi in candidates.items():
        spec = bmi["spec"]
        assert spec.get("sshKey", spec.get("ssh_key", {})).get("id") == expected_key_id, (
            "child BMI must reference exactly the cluster's registered Secret"
        )
        assert not spec.get("sshPublicKey") and not spec.get("ssh_public_key"), "inline keys must never ride the BMI"
        cr_name = poll_until(
            fn=lambda bmi_id=bmi_id: k8s.get_baremetal_instance_name(uuid=bmi_id, checked=False),
            until=bool,
            retries=30,
            delay=2,
            description=f"{co_name} worker {bmi_id} Kubernetes BMI CR",
            retry_on_error=True,
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi_id,
        )
        cr = k8s.get_json(resource="baremetalinstance", name=cr_name)
        template_parameters = json.loads(cr["spec"]["templateParameters"])
        assert template_parameters.get("sshPublicKey") == expected_material, (
            "the BMI must materialize the whole bundle as one sshPublicKey parameter"
        )


def _assert_child_bmi_has_no_key(*, grpc: GRPCClient, co_name: str, tenant: str) -> None:
    """Default-only clusters never pin a key onto their workers."""
    candidates = poll_until(
        fn=lambda: _list_cluster_worker_bmis(grpc=grpc, co_name=co_name, tenant=tenant),
        until=bool,
        retries=60,
        delay=5,
        description=f"{co_name} tenant-visible child BareMetalInstances",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    for bmi in candidates.values():
        spec = bmi["spec"]
        assert not spec.get("sshKey", spec.get("ssh_key", {})).get("id"), (
            "a default-only cluster must not pin a Secret reference on its workers"
        )
        assert not spec.get("sshPublicKey") and not spec.get("ssh_public_key"), "inline keys must never ride the BMI"


def _assert_infraenv_key(*, k8s: K8sClient, co_name: str, expected_material: str | None) -> None:
    infra_env_name = poll_until(
        fn=lambda: k8s.get_cluster_order_infra_env_name(name=co_name, checked=False),
        until=lambda value: value != "",
        retries=30,
        delay=2,
        description=f"{co_name} InfraEnv name",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    infra_env = k8s.get_json(resource="infraenvs.agent-install.openshift.io", name=infra_env_name)
    actual = infra_env.get("spec", {}).get("sshAuthorizedKey", "")
    if expected_material is None:
        assert not actual, "a default-only cluster must not resolve any key into the InfraEnv"
    else:
        assert actual == expected_material, "the InfraEnv must carry the whole resolved bundle as one sshAuthorizedKey"


@dataclass
class _ProvisionedCluster:
    uuid: str
    co_name: str
    tenant: str


@contextlib.contextmanager
def _provision_worker_cluster(
    *,
    private_grpc: GRPCClient,
    grpc: GRPCClient,
    cli: OsacCLI,
    k8s: K8sClient,
    jwt_tenant: str,
    cluster_template: str,
    pull_secret_name: str,
    version: dict[str, Any],
    instance_type_id: str,
    ssh_key: str | None,
    expected_workers: int = 1,
) -> Iterator[_ProvisionedCluster]:
    """One catalog-item worker cluster with quota headroom and natural cleanup.

    The catalog item locks the version and the one-worker node set and keeps
    the SSH key caller-editable so each journey injects exactly its own key
    selection, the same offering shape as the owning sanity journey.
    """
    catalog_item_id = ""
    limit_id = ""
    uuid = ""
    host_dimension = host_quota_dimension("ci-worker-bm")
    report = private_grpc.call(
        service=f"{PRIVATE_API}.QuotaUsage/Get", data={"tenant": jwt_tenant}, emit_defaults=True
    )["report"]
    entries = [entry for entry in report.get("dimensions", []) if entry.get("dimension") == host_dimension]
    assert entries, f"the usage report of tenant {jwt_tenant} has no {host_dimension} entry"
    baseline_usage = int(entries[0]["usage"])
    try:
        catalog_item_id = private_grpc.create_cluster_catalog_item(
            name=unique_name("e2e-caas-ssh"),
            template=cluster_template,
            fields={
                "version": {"locked": {"id": version["id"]}},
                "ssh_key": {"editable": {}},
                "pull_secret_secret": {"editable": {}},
                "node_sets": {
                    "locked": {
                        "items": {"workers": {"size": 1, "bare_metal": {"instance_type": {"id": instance_type_id}}}}
                    }
                },
            },
            api=PRIVATE_API,
        )
        limit_id = private_grpc.upsert_quota_limit(
            dimension=host_dimension, value=baseline_usage + expected_workers, tenant=jwt_tenant
        )
        ssh_args: dict[str, Any] = {"pull_secret": pull_secret_name}
        if ssh_key is not None:
            ssh_args["ssh_key"] = ssh_key
        uuid = cli.create_cluster_with_catalog_item(
            catalog_item=catalog_item_id, name=unique_name("e2e-ssh-cluster"), **ssh_args
        )
        co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
        tenant = grpc.get_cluster(cluster_id=uuid)["object"]["metadata"]["tenant"]
        yield _ProvisionedCluster(uuid=uuid, co_name=co_name, tenant=tenant)
    finally:
        if uuid:
            with contextlib.suppress(Exception):
                cli.delete_cluster(uuid=uuid)
        if catalog_item_id:
            with contextlib.suppress(Exception):
                private_grpc.delete_cluster_catalog_item(catalog_item_id=catalog_item_id, api=PRIVATE_API)
        if limit_id:
            with contextlib.suppress(Exception):
                private_grpc.call(service=f"{PRIVATE_API}.QuotaLimits/Delete", data={"id": limit_id})
            poll_until(
                fn=lambda: next(
                    entry["usage"]
                    for entry in private_grpc.call(
                        service=f"{PRIVATE_API}.QuotaUsage/Get", data={"tenant": jwt_tenant}, emit_defaults=True
                    )["report"]["dimensions"]
                    if entry.get("dimension") == host_dimension
                ),
                until=lambda usage: int(usage) <= baseline_usage,
                retries=30,
                delay=5,
                description="host quota released",
                retry_on_error=True,
                resource_kind=WaitResourceKind.CLUSTER_ORDER,
                resource_id=uuid or "e2e-ssh-cluster",
            )


@pytest.fixture(scope="module")
def ssh_evidence_dir(tmp_path_factory: pytest.TempPathFactory) -> Path:
    """Scratch space for fingerprint files; private keys stay 0600 under pytest tmp."""
    return tmp_path_factory.mktemp("caas-ssh-evidence")


@pytest.fixture(scope="module")
def bundle_identities(tmp_path_factory: pytest.TempPathFactory) -> tuple[GuestIdentity, GuestIdentity]:
    directory = tmp_path_factory.mktemp("caas-ssh-keys")
    return (_generate_identity("worker-bundle-one", directory), _generate_identity("worker-bundle-two", directory))


@pytest.fixture(scope="module")
def single_identity(tmp_path_factory: pytest.TempPathFactory) -> GuestIdentity:
    return _generate_identity("worker-single", tmp_path_factory.mktemp("caas-ssh-single"))


@pytest.fixture(scope="module")
def bundle_secret(
    cli: OsacCLI, test_run_id: str, bundle_identities: tuple[GuestIdentity, GuestIdentity]
) -> Iterator[str]:
    bundle = f"{bundle_identities[0].public_text}\n{bundle_identities[1].public_text}"
    with registered_ssh_key_secret(cli, bundle, f"e2e-caas-ssh-bundle-{test_run_id}") as name:
        yield name


@pytest.fixture(scope="module")
def single_key_secret(cli: OsacCLI, test_run_id: str, single_identity: GuestIdentity) -> Iterator[str]:
    with registered_ssh_key_secret(cli, single_identity.public_text, f"e2e-caas-ssh-single-{test_run_id}") as name:
        yield name


@pytest.fixture(scope="module")
def provisioned_version(private_grpc: GRPCClient) -> dict[str, Any]:
    """The ClusterVersion every journey locks its offering to, created once per module."""
    disk_image_id = private_grpc.ensure_disk_image(name="rhcos-4-22", source_ref=RHCOS_IMAGE)
    return private_grpc.ensure_cluster_version(
        version="4.22.0-rhcos", image=TEST_RELEASE_IMAGE, disk_image=disk_image_id
    )


@pytest.fixture(scope="module")
def worker_instance_type_id(private_grpc: GRPCClient) -> str:
    return private_grpc.ensure_bare_metal_instance_type(name="ci-worker-bm")


def _wait_cluster_available(*, k8s: K8sClient, co_name: str) -> None:
    wait_for_cluster_progressing(k8s=k8s, name=co_name)
    wait_for_cluster_order_condition(k8s=k8s, name=co_name, condition_type="ClusterAvailable")
    wait_for_cluster_ready(k8s=k8s, name=co_name)
    wait_for_guest_cluster_health(k8s=k8s, co_name=co_name, expected_workers=1)


def test_cluster_ssh_bundle_provisioning(
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    jwt_tenant: str,
    cluster_template: str,
    pull_secret_name: str,
    provisioned_version: dict[str, Any],
    worker_instance_type_id: str,
    bundle_secret: str,
    bundle_identities: tuple[GuestIdentity, GuestIdentity],
    ssh_evidence_dir: Path,
) -> None:
    """A registered two-key bundle reaches every worker without truncation or default-key merging."""
    identities = list(bundle_identities)
    bundle = f"{identities[0].public_text}\n{identities[1].public_text}"
    with _provision_worker_cluster(
        private_grpc=private_grpc,
        grpc=grpc,
        cli=cli,
        k8s=k8s_hub_client,
        jwt_tenant=jwt_tenant,
        cluster_template=cluster_template,
        pull_secret_name=pull_secret_name,
        version=provisioned_version,
        instance_type_id=worker_instance_type_id,
        ssh_key=bundle_secret,
    ) as cluster:
        co_spec = k8s_hub_client.get_cluster_order_spec(name=cluster.co_name)
        cluster_ssh_key_id = co_spec.get("sshKey", {}).get("id", "")
        assert cluster_ssh_key_id, "the explicit reference must survive onto the ClusterOrder"
        assert "sshPublicKey" not in co_spec and "ssh_public_key" not in co_spec, (
            "key material must never cross the Fulfillment boundary"
        )
        _wait_cluster_available(k8s=k8s_hub_client, co_name=cluster.co_name)
        _assert_child_bmi_shape(
            grpc=grpc,
            k8s=k8s_hub_client,
            co_name=cluster.co_name,
            tenant=cluster.tenant,
            expected_key_id=cluster_ssh_key_id,
            expected_material=bundle,
        )
        _assert_infraenv_key(k8s=k8s_hub_client, co_name=cluster.co_name, expected_material=bundle)
        for identity in identities:
            logger.info("bundle identity %s: %s", identity.tag, identity.fingerprint(ssh_evidence_dir))
        _maybe_assert_login_evidence(
            k8s=k8s_hub_client, co_name=cluster.co_name, identities=identities, scratch=ssh_evidence_dir
        )


def test_cluster_ssh_single_key_regression(
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    jwt_tenant: str,
    cluster_template: str,
    pull_secret_name: str,
    provisioned_version: dict[str, Any],
    worker_instance_type_id: str,
    single_key_secret: str,
    single_identity: GuestIdentity,
    ssh_evidence_dir: Path,
) -> None:
    """A one-key Secret keeps the historical single-key journey intact."""
    with _provision_worker_cluster(
        private_grpc=private_grpc,
        grpc=grpc,
        cli=cli,
        k8s=k8s_hub_client,
        jwt_tenant=jwt_tenant,
        cluster_template=cluster_template,
        pull_secret_name=pull_secret_name,
        version=provisioned_version,
        instance_type_id=worker_instance_type_id,
        ssh_key=single_key_secret,
    ) as cluster:
        co_spec = k8s_hub_client.get_cluster_order_spec(name=cluster.co_name)
        cluster_ssh_key_id = co_spec.get("sshKey", {}).get("id", "")
        assert cluster_ssh_key_id, "the single-key reference must survive onto the ClusterOrder"
        _wait_cluster_available(k8s=k8s_hub_client, co_name=cluster.co_name)
        _assert_child_bmi_shape(
            grpc=grpc,
            k8s=k8s_hub_client,
            co_name=cluster.co_name,
            tenant=cluster.tenant,
            expected_key_id=cluster_ssh_key_id,
            expected_material=single_identity.public_text,
        )
        _assert_infraenv_key(k8s=k8s_hub_client, co_name=cluster.co_name, expected_material=single_identity.public_text)
        logger.info("single identity %s: %s", single_identity.tag, single_identity.fingerprint(ssh_evidence_dir))
        _maybe_assert_login_evidence(
            k8s=k8s_hub_client, co_name=cluster.co_name, identities=[single_identity], scratch=ssh_evidence_dir
        )


@contextlib.contextmanager
def _default_credentials_bundle(*, k8s: K8sClient, identities: tuple[GuestIdentity, GuestIdentity]) -> Iterator[None]:
    """Temporarily carry the bundle in an isolated deployment's default credentials Secret.

    The original ``ssh_public_key`` entry is backed up and restored in teardown;
    kubectl merges never remove keys, so the same entry is overwritten back.
    """
    secret_name = env("OSAC_CAAS_DEFAULT_CREDENTIALS_SECRET", "")
    if not secret_name:
        pytest.skip(
            "default-only bundle provisioning needs an isolated deployment default Secret; "
            "set OSAC_CAAS_DEFAULT_CREDENTIALS_SECRET (and optionally "
            "OSAC_CAAS_DEFAULT_CREDENTIALS_NAMESPACE)"
        )
    secret_namespace = env("OSAC_CAAS_DEFAULT_CREDENTIALS_NAMESPACE", "fulfillment-aap")
    secret = k8s.get_json(resource="secret", name=secret_name, namespace=secret_namespace)
    encoded = secret.get("data", {}).get("ssh_public_key", "")
    original = base64.b64decode(encoded).decode() if encoded else ""
    bundle = f"{identities[0].public_text}\n{identities[1].public_text}"
    k8s_patch = json.dumps({"stringData": {"ssh_public_key": bundle}})
    run(*k8s.base_args(), "patch", "secret", secret_name, "-n", secret_namespace, "--type=merge", "-p", k8s_patch)
    try:
        yield
    finally:
        restore = json.dumps({"stringData": {"ssh_public_key": original}})
        run(*k8s.base_args(), "patch", "secret", secret_name, "-n", secret_namespace, "--type=merge", "-p", restore)


def test_cluster_ssh_default_bundle_provisioning(
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    cli: OsacCLI,
    k8s_hub_client: K8sClient,
    jwt_tenant: str,
    cluster_template: str,
    pull_secret_name: str,
    provisioned_version: dict[str, Any],
    worker_instance_type_id: str,
    bundle_identities: tuple[GuestIdentity, GuestIdentity],
    ssh_evidence_dir: Path,
) -> None:
    """Workers of a reference-less cluster authorize every key of the deployment's default bundle."""
    identities = list(bundle_identities)
    with (
        _default_credentials_bundle(k8s=k8s_hub_client, identities=bundle_identities),
        _provision_worker_cluster(
            private_grpc=private_grpc,
            grpc=grpc,
            cli=cli,
            k8s=k8s_hub_client,
            jwt_tenant=jwt_tenant,
            cluster_template=cluster_template,
            pull_secret_name=pull_secret_name,
            version=provisioned_version,
            instance_type_id=worker_instance_type_id,
            ssh_key=None,
        ),
    ) as cluster:
        co_spec = k8s_hub_client.get_cluster_order_spec(name=cluster.co_name)
        assert not co_spec.get("sshKey", {}).get("id"), "a default-only cluster must not grow a key reference"
        _wait_cluster_available(k8s=k8s_hub_client, co_name=cluster.co_name)
        _assert_child_bmi_has_no_key(grpc=grpc, co_name=cluster.co_name, tenant=cluster.tenant)
        _assert_infraenv_key(k8s=k8s_hub_client, co_name=cluster.co_name, expected_material=None)
        for identity in identities:
            logger.info("default-bundle identity %s: %s", identity.tag, identity.fingerprint(ssh_evidence_dir))
        _maybe_assert_login_evidence(
            k8s=k8s_hub_client, co_name=cluster.co_name, identities=identities, scratch=ssh_evidence_dir
        )
