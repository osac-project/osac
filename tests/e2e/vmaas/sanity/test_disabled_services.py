from __future__ import annotations

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient

pytestmark = pytest.mark.sanity


def test_shared_infrastructure_always_available(private_grpc: GRPCClient) -> None:
    for service_method in (
        f"{PRIVATE_API}.Tenants/List",
        f"{PRIVATE_API}.VirtualNetworks/List",
        f"{PRIVATE_API}.StorageTiers/List",
    ):
        output, rc = private_grpc.call_unchecked(service=service_method)
        assert rc == 0, f"{service_method} should succeed (shared infra), got rc={rc}: {output}"


def test_enabled_services_function_normally(grpc: GRPCClient) -> None:
    ci_output, ci_rc = grpc.call_unchecked(service=f"{PUBLIC_API}.ComputeInstances/List")
    assert ci_rc == 0, f"ComputeInstances.List (VMaaS) should succeed, got rc={ci_rc}: {ci_output}"
