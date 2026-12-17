from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.conftest import _create_missing_test_tenants, _require_existing_test_tenants
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.networking.vmaas.test_vmaas_networking import _effective_tenant


def test_conformance_requires_precreated_tenants() -> None:
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.get_tenant_by_name.side_effect = lambda *, name: {"tenant1": object(), "tenant2": None}[name]

    with pytest.raises(AssertionError, match=r"missing \['tenant2'\]"):
        _require_existing_test_tenants(private_grpc)

    private_grpc.ensure_tenant.assert_not_called()


def test_normal_e2e_creates_missing_tenants() -> None:
    private_grpc = Mock(spec=GRPCClient)

    _create_missing_test_tenants(private_grpc)

    private_grpc.get_tenant_by_name.assert_not_called()
    private_grpc.ensure_tenant.assert_any_call(name="tenant1")
    private_grpc.ensure_tenant.assert_any_call(name="tenant2")


def test_effective_tenant_uses_tenant_list_without_user_directory_access() -> None:
    client = Mock(spec=GRPCClient)
    client.call.return_value = {"items": [{"metadata": {"name": "shared"}}, {"metadata": {"name": "tenant1"}}]}

    assert _effective_tenant(client) == "tenant1"
    client.call.assert_called_once_with(service="osac.public.v1.Tenants/List", emit_defaults=True)
