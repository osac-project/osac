"""Windows user-data Secret input-rejection regressions.

Invalid Windows user-data Secret creates through the deployed public API leave
no persisted Secret and return the fixed, content-free validation messages:
an empty value, the 64 KiB boundary, non-UTF-8 bytes and a file-entity
directive.
"""

from __future__ import annotations

import base64
import json
import subprocess
from typing import Any

import pytest

from tests.e2e.core.conformance import grpc_status
from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import assert_grpc_rejected, grpc_error_message, unique_name
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = [pytest.mark.regression]

WINDOWS_USER_DATA_TYPE = "SECRET_TYPE_WINDOWS_USER_DATA"
USER_DATA_KEY = "userdata"
SIZE_LIMIT_BYTES = 64 * 1024


def _encode_userdata(value: bytes) -> str:
    """The base64 form grpcurl expects for `bytes` map values in JSON."""
    return base64.b64encode(value).decode("ascii")


def _create_windows_user_data_secret(grpc: GRPCClient, *, name: str, userdata: bytes) -> str:
    """Create a WINDOWS_USER_DATA Secret through the public API and return its id."""
    __tracebackhide__ = True
    return str(
        grpc.call(
            service=f"{PUBLIC_API}.Secrets/Create",
            data={
                "object": {
                    "metadata": {"name": name},
                    "type": WINDOWS_USER_DATA_TYPE,
                    "data": {USER_DATA_KEY: _encode_userdata(userdata)},
                }
            },
        )["object"]["id"]
    )


def _secrets_named(grpc: GRPCClient, name: str) -> list[dict[str, Any]]:
    """Secrets visible to the caller under an exact name, without their data."""
    __tracebackhide__ = True
    return grpc.list_with_filter(
        service=f"{PUBLIC_API}.Secrets/List", filter_expr=f"this.metadata.name == {json.dumps(name)}"
    )


def _require_unused_name(grpc: GRPCClient, name: str) -> None:
    __tracebackhide__ = True
    if _secrets_named(grpc, name):
        raise AssertionError("Test Secret name already exists")


def _cleanup_secrets_named(grpc: GRPCClient, name: str) -> None:
    """Delete every Secret left under the test name and wait for their removal."""
    __tracebackhide__ = True
    for item in _secrets_named(grpc, name):
        secret_id = str(item.get("id") or "")
        if not secret_id:
            continue
        try:
            grpc.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": secret_id})
        except subprocess.CalledProcessError as exc:
            if not grpc_status(exc, "NotFound"):
                raise
    poll_until(
        fn=lambda: not _secrets_named(grpc, name),
        until=bool,
        retries=30,
        delay=2,
        description=f"Secret {name} removal",
        resource_kind=WaitResourceKind.SECRET,
        resource_id=name,
    )


def _padded_xml(prefix: bytes, suffix: bytes, size: int) -> bytes:
    """Comment padding so a document reaches an exact byte size."""
    padding = size - len(prefix) - len(suffix)
    if padding < 0:
        raise ValueError(f"prefix and suffix already exceed {size} bytes")
    return prefix + b"x" * padding + suffix


_XML_AT_LIMIT = _padded_xml(b"<unattend><!--", b"--></unattend>", SIZE_LIMIT_BYTES)
_XML_OVER_LIMIT = _padded_xml(b"<unattend>", b"", SIZE_LIMIT_BYTES + 1)
_UTF16_DOCUMENT = b"\xff\xfe" + '<?xml version="1.0" encoding="UTF-16"?><unattend/>'.encode("utf-16-le")
_RAW_INVALID_UTF8 = b"\xff\x80<root/>"


def test_empty_userdata_value_is_rejected(jwt_grpc_tenant1: GRPCClient) -> None:
    """TC-FR2-05: an empty bytes value must survive the gateway encoding and
    still be rejected as empty, with no Secret persisted."""
    grpc = jwt_grpc_tenant1
    name = unique_name("e2e-win-userdata-empty")
    _require_unused_name(grpc, name)
    try:
        with pytest.raises(subprocess.CalledProcessError) as error:
            _create_windows_user_data_secret(grpc, name=name, userdata=b"")
        assert_grpc_rejected(error, "InvalidArgument")
        message = grpc_error_message(error.value)
        found = 'requires a non-empty data["userdata"]' in message
        assert found, "the rejection did not name the empty userdata entry"
        leaked = bool(_secrets_named(grpc, name))
        assert not leaked, "the rejected empty userdata value left a Secret behind"
    finally:
        _cleanup_secrets_named(grpc, name)


@pytest.mark.parametrize(
    ("userdata", "accepted"),
    [
        pytest.param(_XML_AT_LIMIT, True, id="accepted-65536-bytes"),
        pytest.param(_XML_OVER_LIMIT, False, id="rejected-65537-bytes"),
    ],
)
def test_windows_user_data_secret_size_boundary(jwt_grpc_tenant1: GRPCClient, userdata: bytes, accepted: bool) -> None:
    """TC-FR2-06: the deployed gateway must pass a 64 KiB payload through to
    the server, which accepts exactly 65,536 bytes and refuses 65,537 with the
    size message rather than a malformed-XML one."""
    grpc = jwt_grpc_tenant1
    name = unique_name("e2e-win-userdata-size")
    _require_unused_name(grpc, name)
    try:
        if accepted:
            secret_id = _create_windows_user_data_secret(grpc, name=name, userdata=userdata)
            fetched = grpc.call(service=f"{PUBLIC_API}.Secrets/Get", data={"id": secret_id})
            stored = (fetched.get("object") or {}).get("data") or {}
            matches = base64.b64decode(stored.get(USER_DATA_KEY, "")) == userdata
            assert matches, "Get did not return the 65,536 submitted bytes unchanged"
            return
        with pytest.raises(subprocess.CalledProcessError) as error:
            _create_windows_user_data_secret(grpc, name=name, userdata=userdata)
        assert_grpc_rejected(error, "InvalidArgument")
        message = grpc_error_message(error.value)
        found = "exceeds the maximum of 65536 bytes" in message
        assert found, "the oversized userdata was rejected without the size message"
        wrong = "is not well-formed XML" in message
        assert not wrong, "the oversized userdata was rejected as malformed XML"
        leaked = bool(_secrets_named(grpc, name))
        assert not leaked, "the rejected oversized userdata left a Secret behind"
    finally:
        _cleanup_secrets_named(grpc, name)


@pytest.mark.parametrize(
    "userdata",
    [pytest.param(_UTF16_DOCUMENT, id="utf-16le-with-bom"), pytest.param(_RAW_INVALID_UTF8, id="raw-invalid-utf-8")],
)
def test_windows_user_data_secret_non_utf8_is_rejected(jwt_grpc_tenant1: GRPCClient, userdata: bytes) -> None:
    """TC-FR2-07: the server, not a transport layer, rejects non-UTF-8 bytes
    that passed the gateway unchanged, with no submitted bytes in the error."""
    grpc = jwt_grpc_tenant1
    name = unique_name("e2e-win-userdata-bytes")
    _require_unused_name(grpc, name)
    try:
        with pytest.raises(subprocess.CalledProcessError) as error:
            _create_windows_user_data_secret(grpc, name=name, userdata=userdata)
        assert_grpc_rejected(error, "InvalidArgument")
        message = grpc_error_message(error.value)
        found = "has an unsupported encoding; UTF-8 is required" in message
        assert found, "the non-UTF-8 userdata was rejected without the encoding message"
        output = (error.value.stderr or "") + (error.value.stdout or "")
        leaked = _encode_userdata(userdata) in output or "unattend" in output or "<root" in output
        assert not leaked, "the rejection output echoed submitted bytes"
        leaked = bool(_secrets_named(grpc, name))
        assert not leaked, "the rejected non-UTF-8 userdata left a Secret behind"
    finally:
        _cleanup_secrets_named(grpc, name)


def test_file_entity_directive_rejection_is_content_free(jwt_grpc_tenant1: GRPCClient) -> None:
    """TC-NFR1-03: a SYSTEM file-entity directive is refused without echoing
    the sentinel or the entity URI back to the tenant."""
    grpc = jwt_grpc_tenant1
    name = unique_name("e2e-win-userdata-directive")
    sentinel = unique_name("e2e-win-xml-sentinel")
    _require_unused_name(grpc, name)
    userdata = (f'<!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/hostname">]><x>{sentinel}&e;</x>').encode()
    try:
        with pytest.raises(subprocess.CalledProcessError) as error:
            _create_windows_user_data_secret(grpc, name=name, userdata=userdata)
        assert_grpc_rejected(error, "InvalidArgument")
        message = grpc_error_message(error.value)
        found = "contains a prohibited XML directive" in message
        assert found, "the directive input was rejected without the directive message"
        output = (error.value.stderr or "") + (error.value.stdout or "")
        leaked = sentinel in output or "file:///etc/hostname" in output
        assert not leaked, "the rejection output echoed the sentinel or the entity URI"
        leaked = bool(_secrets_named(grpc, name))
        assert not leaked, "the rejected directive userdata left a Secret behind"
    finally:
        _cleanup_secrets_named(grpc, name)
