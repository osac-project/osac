"""Fixtures of the Netris VMaaS networking tests."""

from __future__ import annotations

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.networking.setup import (
    FABRIC_MANAGER_CONFIGMAP,
    K8S_MANAGER_CONFIGMAP,
    netris_evpn_install_problems,
    wait_for_ready_network_class,
)
from tests.e2e.vmaas.conftest import default_disk_image, default_instance_type, test_run_id  # noqa: F401


@pytest.fixture(scope="module", autouse=True)
def _netris_evpn_install_ready(private_grpc: GRPCClient, k8s_hub_client: K8sClient, namespace: str) -> None:
    """Fail early unless the Netris EVPN managers are registered and the NetworkClass is READY."""
    problems = netris_evpn_install_problems(
        fabric_cm=k8s_hub_client.get_configmap_json(FABRIC_MANAGER_CONFIGMAP),
        k8s_cm=k8s_hub_client.get_configmap_json(K8S_MANAGER_CONFIGMAP),
    )
    if problems:
        pytest.fail(f"Netris EVPN install is not ready in namespace {namespace}: " + "; ".join(problems))
    wait_for_ready_network_class(private_grpc)


@pytest.fixture
def billing_metering(request: pytest.FixtureRequest) -> MeteringCollector:
    """The metering collector, or a skip when this profile has no echo adapter.

    The tests carry no ``metering`` marker on purpose: that marker makes the whole session fail at
    collection when no adapter is reachable (tests/e2e/conftest.py), which would take every other test of
    the run down for a profile that only lacks this one dependency.
    """
    try:
        request.getfixturevalue("metering_adapter_url")
    except (RuntimeError, OSError) as exc:
        pytest.skip(f"no metering echo adapter: set METERING_ADAPTER_URL or enable metering.echoAdapter ({exc})")
    return request.getfixturevalue("metering")
