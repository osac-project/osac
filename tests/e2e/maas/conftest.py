from __future__ import annotations

import os
import shlex
import subprocess
from collections.abc import Iterator

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import run


@pytest.fixture(scope="session")
def namespace() -> str:
    return os.environ.get("OSAC_NAMESPACE", "osac")


@pytest.fixture(scope="session")
def private_grpc(namespace: str) -> GRPCClient:
    account = os.environ.get("OSAC_SERVICE_ACCOUNT", "admin")
    token = run("oc", "create", "token", account, "-n", namespace, "--duration", "4h")
    return GRPCClient(address=os.environ["OSAC_FULFILLMENT_PRIVATE_ADDRESS"], token=token)


@pytest.fixture(scope="session")
def private_cli(namespace: str) -> Iterator[OsacCLI]:
    address = os.environ["OSAC_FULFILLMENT_PRIVATE_ADDRESS"]
    account = os.environ.get("OSAC_SERVICE_ACCOUNT", "admin")
    cli = OsacCLI(
        binary=os.environ["OSAC_CLI_PATH"],
        address=f"https://{address}",
        token_script=shlex.join(["oc", "create", "token", "-n", namespace, account, "--duration=4h"]),
        namespace=namespace,
        private=True,
    )
    yield cli
    cli.close()


@pytest.fixture(scope="session")
def k8s_hub_client(namespace: str) -> K8sClient:
    client = K8sClient(namespace=namespace, as_system_admin=False)
    client.get_json(resource="namespace", name=namespace)
    return client


@pytest.fixture(scope="session", autouse=True)
def tenant_custom_resources(namespace: str) -> None:
    for name in sorted({namespace, "shared"}):
        manifest = (
            "apiVersion: osac.openshift.io/v1alpha1\n"
            "kind: Tenant\n"
            "metadata:\n"
            f"  name: {name}\n"
            f"  namespace: {namespace}\n"
            "spec: {}\n"
        )
        subprocess.run(
            ["kubectl", "apply", "-f", "-"], input=manifest, text=True, capture_output=True, check=True, timeout=120
        )
