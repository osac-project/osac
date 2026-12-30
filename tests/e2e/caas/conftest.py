from __future__ import annotations

import base64
import json
import os
import shlex
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.caas.acm_registration import assert_auto_import_disabled
from tests.e2e.core import failure_snapshot
from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import registered_ssh_key_secret, unique_name
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind


@pytest.fixture(scope="module", autouse=True)
def caas_failure_snapshot_sources(k8s_hub_client: K8sClient, namespace: str) -> Iterator[None]:
    """Keep CaaS management and guest reads scoped to CaaS runs."""
    failure_snapshot.SOURCES.register("caas", failure_snapshot.caas_source(k8s_hub_client, namespace))
    failure_snapshot.SOURCES.register("caas-workers", failure_snapshot.caas_worker_source(k8s_hub_client, namespace))
    failure_snapshot.SOURCES.register("caas-guest", failure_snapshot.caas_guest_source(k8s_hub_client, namespace))
    yield
    failure_snapshot.SOURCES.unregister("caas")
    failure_snapshot.SOURCES.unregister("caas-workers")
    failure_snapshot.SOURCES.unregister("caas-guest")


# Default to the tenant-admin JWT so Clusters and their workers are tenant-owned.
# The optional service-account path must also use a tenant-scoped identity:
# administrator identities default to shared, where Cluster creation is rejected.
# Switching authentication is not a workaround for tenant storage teardown failures.
@pytest.fixture(scope="session")
def cli(namespace: str, fulfillment_address: str, service_account: str, jwt_cli_admin: OsacCLI) -> Iterator[OsacCLI]:
    if env("OSAC_CAAS_USE_JWT", "true").lower() == "true":
        yield jwt_cli_admin
        return
    instance = OsacCLI(
        binary=env("OSAC_CLI_PATH", "osac"),
        address=f"https://{fulfillment_address}",
        token_script=f"oc create token -n {shlex.quote(namespace)} {shlex.quote(service_account)} --as system:admin",
        namespace=namespace,
    )
    yield instance
    instance.close()


@pytest.fixture(scope="session", autouse=True)
def disabled_acm_auto_import(k8s_hub_client: K8sClient) -> None:
    """Check the administrator-owned policy before any CaaS scenario provisions."""
    assert_auto_import_disabled(k8s=k8s_hub_client)


@pytest.fixture(scope="session")
def cluster_template() -> str:
    """CaaS cluster template name, overridable via OSAC_CLUSTER_TEMPLATE."""
    return env("OSAC_CLUSTER_TEMPLATE", "ocp-ci-small")


@pytest.fixture(scope="session")
def pull_secret_path() -> str:
    """Filesystem path to the OCP pull secret (OSAC_PULL_SECRET_PATH)."""
    return env("OSAC_PULL_SECRET_PATH")


@pytest.fixture(scope="session")
def ssh_public_key_path() -> str:
    """Filesystem path to the SSH public key, default ~/.ssh/id_rsa.pub (OSAC_SSH_PUBLIC_KEY_PATH)."""
    return env("OSAC_SSH_PUBLIC_KEY_PATH", os.path.expanduser("~/.ssh/id_rsa.pub"))


@pytest.fixture(scope="session")
def ssh_key_secret(cli: OsacCLI, ssh_public_key_path: str, test_run_id: str) -> Iterator[str]:
    """Register the configured SSH public key as a tenant Secret for CaaS journeys.

    The Cluster API only accepts a registered SSH-key Secret reference, so the
    suite registers the key once per session with the same CLI identity that
    creates the clusters, and cleans it up afterward.
    """
    public_key = Path(ssh_public_key_path).read_text().strip()
    with registered_ssh_key_secret(cli, public_key, f"e2e-caas-key-{test_run_id}") as name:
        yield name


@pytest.fixture(scope="session")
def protected_ssh_key_secret(
    private_grpc: GRPCClient, ssh_public_key_path: str, test_run_id: str, jwt_tenant: str
) -> Iterator[str]:
    """Create a tenant-owned SSH key in the protected system project through the private API."""
    name = unique_name(f"e2e-caas-protected-key-{test_run_id}")
    project = "system"
    filter_expr = (
        f"this.metadata.tenant == {json.dumps(jwt_tenant)} && "
        f"this.metadata.project == {json.dumps(project)} && this.metadata.name == {json.dumps(name)}"
    )

    def matching_secrets() -> list[dict[str, Any]]:
        response = private_grpc.call(service=f"{PRIVATE_API}.Secrets/List", data={"filter": filter_expr})
        return response.get("items", [])

    if matching_secrets():
        raise AssertionError(f"Protected SSH-key Secret name already exists: {name}")

    secret_id: str | None = None
    create_attempted = False
    try:
        public_key = Path(ssh_public_key_path).read_text().strip().encode()
        create_attempted = True
        response = private_grpc.call(
            service=f"{PRIVATE_API}.Secrets/Create",
            data={
                "object": {
                    "metadata": {"name": name, "tenant": jwt_tenant, "project": project},
                    "type": "SECRET_TYPE_SSH_PUBLIC_KEY",
                    "data": {"public_key": base64.b64encode(public_key).decode("ascii")},
                }
            },
        )
        created_id = response.get("object", {}).get("id")
        if not isinstance(created_id, str) or not created_id:
            raise RuntimeError(f"Protected SSH-key Secret {name} was created without an ID")
        secret_id = created_id
        yield name
    finally:
        if create_attempted and not secret_id:
            matches = matching_secrets()
            if len(matches) > 1:
                raise RuntimeError(f"Protected SSH-key Secret {name} has an uncertain creation outcome")
            if matches:
                match_id = matches[0].get("id")
                if not isinstance(match_id, str) or not match_id:
                    raise RuntimeError(f"Protected SSH-key Secret {name} has an uncertain creation outcome")
                secret_id = match_id
        if secret_id:
            private_grpc.call(service=f"{PRIVATE_API}.Secrets/Delete", data={"id": secret_id})
            poll_until(
                fn=lambda: private_grpc.resource_absent("Secret", secret_id, api=PRIVATE_API),
                until=bool,
                retries=30,
                delay=2,
                description=f"Protected SSH-key Secret {name} removal",
                retry_on_error=True,
                resource_kind=WaitResourceKind.SECRET,
                resource_id=secret_id,
            )


@pytest.fixture(scope="session")
def test_run_id() -> str:
    from uuid import uuid4

    return str(uuid4())[:8]
