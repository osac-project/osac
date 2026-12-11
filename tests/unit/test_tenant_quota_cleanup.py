"""Test ownership-safe cleanup after uncertain tenant creation."""

import warnings
from contextlib import ExitStack
from unittest.mock import Mock

import pytest

with warnings.catch_warnings():
    warnings.simplefilter("ignore", pytest.PytestUnknownMarkWarning)
    from tests.e2e.vmaas.regression import test_tenant_quota as quota


@pytest.mark.parametrize("response_lost", [False, True])
def test_tenant_cleanup_when_create_response_succeeds_or_is_lost(
    monkeypatch: pytest.MonkeyPatch, response_lost: bool
) -> None:
    grpc = Mock()
    deleted = Mock()
    monkeypatch.setattr(quota, "_delete", deleted)
    monkeypatch.setattr(quota.secrets, "token_hex", lambda _: "owner-token")
    grpc.get_tenant_by_name.return_value = {
        "id": "tenant-id",
        "metadata": {"name": "tenant", "labels": {quota._OWNER_LABEL: "owner-token"}},
    }
    if response_lost:
        grpc.call.side_effect = TimeoutError("create response lost")
    else:
        grpc.call.return_value = {"object": {"id": "tenant-id"}}
    with ExitStack() as cleanup:
        if response_lost:
            with pytest.raises(TimeoutError):
                quota._create_test_tenant(grpc, cleanup, "tenant")
        else:
            assert quota._create_test_tenant(grpc, cleanup, "tenant") == "tenant-id"
        assert grpc.call.call_args.kwargs["data"]["object"]["metadata"]["labels"] == {quota._OWNER_LABEL: "owner-token"}
    deleted.assert_called_once_with(grpc, "Tenants", "tenant-id", quota.WaitResourceKind.TENANT)


@pytest.mark.parametrize("found", [None, {"id": "other-id", "metadata": {"labels": {}}}])
def test_failed_create_never_deletes_absent_or_unowned_tenant(
    monkeypatch: pytest.MonkeyPatch, found: dict | None
) -> None:
    grpc = Mock()
    grpc.call.side_effect = TimeoutError("create response lost")
    grpc.get_tenant_by_name.return_value = found
    deleted = Mock()
    monkeypatch.setattr(quota, "_delete", deleted)
    with ExitStack() as cleanup:
        with pytest.raises(TimeoutError):
            quota._create_test_tenant(grpc, cleanup, "tenant")
        if found is not None:
            with pytest.raises(RuntimeError, match="ownership label does not match"):
                cleanup.close()
    deleted.assert_not_called()
