"""Windows user-data Secret input, isolation and immutability regressions.

Deployed [QE] cases from testplan OSAC-6781: invalid Secret creates through
the public API leave no persisted Secret and return the fixed, content-free
validation messages (an empty value, the 64 KiB boundary, non-UTF-8 bytes
and a file-entity directive); a VM create rejects a Windows user-data Secret
reference from another project, the shared tenant or another tenant with the
same status code and no foreign content as an unknown Secret ID; and the
dedicated type's data and type stay immutable through the public API while
a metadata update and deletion keep working.
"""

from __future__ import annotations

import base64
import json
import subprocess
from collections.abc import Iterator
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.core.conformance import grpc_status
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import assert_grpc_rejected, grpc_error_message, unique_name
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.regression.ssh_key_registry.helpers import (
    _assert_tenant_user,
    _create_owned_secret,
    _definite_create_rejection,
    _delete_owned_membership,
    _owned_project_ids_named,
    _project_ids_named,
    _project_secrets,
    _recover_owned_membership,
    _require_tenant1_fixture_profile,
    _rpc_status,
    _shared_secrets,
)

pytestmark = [pytest.mark.regression]

WINDOWS_USER_DATA_TYPE = "SECRET_TYPE_WINDOWS_USER_DATA"
USER_DATA_KEY = "userdata"
SIZE_LIMIT_BYTES = 64 * 1024
WINDOWS_CLI_TYPE = "windows-user-data"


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


def _windows_xml(sentinel: str) -> bytes:
    """A well-formed Windows answer file whose only free text is the sentinel."""
    return (
        '<?xml version="1.0" encoding="utf-8"?>'
        f'<unattend><settings pass="specialize"><!--{sentinel}--></settings></unattend>'
    ).encode()


def _create_windows_secret(
    grpc: GRPCClient, *, api: str, name: str, payload: bytes, tenant: str = ""
) -> dict[str, Any]:
    """Create a WINDOWS_USER_DATA Secret through *api* and return its object."""
    metadata: dict[str, str] = {"name": name}
    if tenant:
        metadata["tenant"] = tenant
    return grpc.call(
        service=f"{api}.Secrets/Create",
        data={
            "object": {
                "metadata": metadata,
                "type": WINDOWS_USER_DATA_TYPE,
                "data": {USER_DATA_KEY: _encode_userdata(payload)},
            }
        },
    )["object"]


def _assert_windows_secret(secret: dict[str, Any], *, secret_id: str, payload: bytes) -> None:
    """A WINDOWS_USER_DATA Secret still carries its original userdata bytes."""
    __tracebackhide__ = True
    if secret.get("id") != secret_id:
        raise AssertionError("Secret identity changed")
    if secret.get("type") not in (WINDOWS_USER_DATA_TYPE, WINDOWS_CLI_TYPE):
        raise AssertionError("Secret type changed")
    try:
        userdata = base64.b64decode((secret.get("data") or {}).get("userdata", ""), validate=True)
    except (ValueError, UnicodeError) as exc:
        raise AssertionError("Secret userdata was not valid encoded data") from exc
    if userdata != payload:
        raise AssertionError("Secret userdata changed")


def _assert_rejection_hides(error: subprocess.CalledProcessError, needles: tuple[tuple[str, str], ...]) -> None:
    """A rejection's gRPC output must not contain the labeled user-data material."""
    __tracebackhide__ = True
    detail = f"{error.stdout or ''} {error.stderr or ''}"
    for label, needle in needles:
        if needle in detail:
            raise AssertionError(f"the rejection disclosed {label}")


def _delete_instances_named(grpc: GRPCClient, name: str) -> None:
    """Remove any ComputeInstance a broken rejection check left under an exact name."""
    filter_expr = f"this.metadata.name == {json.dumps(name)}"
    for item in grpc.list_with_filter(service=f"{PUBLIC_API}.ComputeInstances/List", filter_expr=filter_expr):
        instance_id = str(item["id"])
        grpc.delete_compute_instance(ci_id=instance_id)
        poll_until(
            fn=lambda instance_id=instance_id: (
                instance_id
                not in [
                    found.get("id")
                    for found in grpc.list_with_filter(
                        service=f"{PUBLIC_API}.ComputeInstances/List", filter_expr=filter_expr
                    )
                ]
            ),
            until=bool,
            retries=60,
            delay=2,
            description=f"ComputeInstance {name} removal",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=instance_id,
        )


def test_windows_user_data_secret_updates_are_restricted(jwt_grpc_tenant1: GRPCClient) -> None:
    # TC-FR7-02.
    """Data and type updates are rejected; a metadata update and delete work."""
    name = unique_name("e2e-win-immutable")
    sentinel = unique_name("e2e-win-sentinel")
    replacement_sentinel = unique_name("e2e-win-replacement")
    payload = _windows_xml(sentinel)
    replacement = _windows_xml(replacement_sentinel)
    if _secrets_named(jwt_grpc_tenant1, name):
        raise AssertionError("Test Secret name already exists")
    create_attempted = False
    try:
        create_attempted = True
        secret = _create_windows_secret(jwt_grpc_tenant1, api=PUBLIC_API, name=name, payload=payload)
        secret_id = str(secret["id"])
        hidden_material = (
            ("the original sentinel", sentinel),
            ("the replacement sentinel", replacement_sentinel),
            ("the encoded original user data", base64.b64encode(payload).decode("ascii")),
            ("the encoded replacement user data", base64.b64encode(replacement).decode("ascii")),
        )

        with pytest.raises(subprocess.CalledProcessError) as exc_info:
            jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.Secrets/Update",
                data={
                    "object": {"id": secret_id, "data": {"userdata": base64.b64encode(replacement).decode("ascii")}},
                    "updateMask": {"paths": ["data"]},
                },
            )
        assert_grpc_rejected(exc_info, "InvalidArgument")
        if "immutable" not in grpc_error_message(exc_info.value):
            raise AssertionError("data update was rejected for another reason")
        _assert_rejection_hides(exc_info.value, hidden_material)

        with pytest.raises(subprocess.CalledProcessError) as exc_info:
            jwt_grpc_tenant1.call(
                service=f"{PUBLIC_API}.Secrets/Update",
                data={"object": {"id": secret_id, "type": "SECRET_TYPE_USER_DATA"}, "updateMask": {"paths": ["type"]}},
            )
        assert_grpc_rejected(exc_info, "InvalidArgument")
        if "immutable" not in grpc_error_message(exc_info.value):
            raise AssertionError("type update was rejected for another reason")
        _assert_rejection_hides(exc_info.value, hidden_material)

        fetched = jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Secrets/Get", data={"id": secret_id})["object"]
        _assert_windows_secret(fetched, secret_id=secret_id, payload=payload)

        jwt_grpc_tenant1.call(
            service=f"{PUBLIC_API}.Secrets/Update",
            data={
                "object": {"id": secret_id, "metadata": {"labels": {"e2e-osac-9498": "tc-fr7-02"}}},
                "updateMask": {"paths": ["metadata.labels"]},
            },
        )
        fetched = jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Secrets/Get", data={"id": secret_id})["object"]
        _assert_windows_secret(fetched, secret_id=secret_id, payload=payload)
        metadata = fetched.get("metadata") or {}
        if metadata.get("labels", {}).get("e2e-osac-9498") != "tc-fr7-02":
            raise AssertionError("label update was not persisted")

        jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": secret_id})
        with pytest.raises(subprocess.CalledProcessError) as exc_info:
            jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Secrets/Get", data={"id": secret_id})
        assert_grpc_rejected(exc_info, "NotFound")
    finally:
        if create_attempted:
            for item in _secrets_named(jwt_grpc_tenant1, name):
                try:
                    jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": item["id"]})
                except subprocess.CalledProcessError as exc:
                    if _rpc_status(f"{exc.stdout or ''} {exc.stderr or ''}") != "notfound":
                        raise
            poll_until(
                fn=lambda: not _secrets_named(jwt_grpc_tenant1, name),
                until=bool,
                retries=30,
                delay=2,
                description=f"Secret {name} removal",
                resource_kind=WaitResourceKind.SECRET,
                resource_id=name,
            )


@pytest.fixture(scope="module")
def windows_reference_targets(
    jwt_cli_user: OsacCLI,
    jwt_grpc_tenant1: GRPCClient,
    jwt_grpc_tenant1_admin: GRPCClient,
    jwt_grpc_tenant2_admin: GRPCClient,
    private_grpc: GRPCClient,
    tmp_path_factory: pytest.TempPathFactory,
) -> Iterator[dict[str, Any]]:
    """Project 2 of tenant1 plus the WINDOWS_USER_DATA Secrets it cannot own.

    The tenant1 user manages project 2, so both projects are visible to the
    caller and only the reference lookup can reject its Secrets: one in
    project 2 (created through the CLI), one in the shared tenant (private
    API) and one owned by tenant2.
    """
    _assert_tenant_user(jwt_cli_user)
    _require_tenant1_fixture_profile(jwt_cli_user)
    project = unique_name("e2e-win-project")
    owner = unique_name("e2e-win-owner")
    membership_name = unique_name("e2e-win-manager")
    secret_names = {
        "project": unique_name("e2e-win-project-secret"),
        "shared": unique_name("e2e-win-shared-secret"),
        "tenant": unique_name("e2e-win-tenant2-secret"),
    }
    sentinels = {scope: unique_name("e2e-win-sentinel") for scope in secret_names}
    payloads = {scope: _windows_xml(sentinels[scope]) for scope in secret_names}
    targets: dict[str, Any] = {
        "project": project,
        "secret_names": secret_names,
        "sentinels": sentinels,
        "payloads": payloads,
        "vm_names": [],
    }
    project_id: str | None = None
    uncertain_project = False
    membership_id: str | None = None
    uncertain_membership = False
    project_secret_id: str | None = None
    project_secret_attempted = False
    shared_secret_id: str | None = None
    tenant2_secret_id: str | None = None
    tenant2_project_id = ""
    if _project_ids_named(jwt_grpc_tenant1_admin, project):
        raise AssertionError("Test project name already exists")
    if _shared_secrets(private_grpc, secret_names["shared"]):
        raise AssertionError("Test Secret name already exists in the shared tenant")
    try:
        uncertain_project = True
        try:
            response = jwt_grpc_tenant1_admin.call(
                service=f"{PUBLIC_API}.Projects/Create",
                data={"object": {"metadata": {"name": project, "labels": {"e2e-owner": owner}}}},
            )
        except subprocess.CalledProcessError as exc:
            if _definite_create_rejection(f"{exc.stdout or ''} {exc.stderr or ''}"):
                uncertain_project = False
            raise
        project_id = str(response["object"]["id"])
        uncertain_project = False

        uncertain_membership = True
        try:
            response = private_grpc.call(
                service=f"{PRIVATE_API}.ProjectMemberships/Create",
                data={
                    "object": {
                        "metadata": {
                            "name": membership_name,
                            "tenant": "tenant1",
                            "project": project,
                            "labels": {"e2e-owner": owner},
                        },
                        "spec": {"role": "PROJECT_MEMBERSHIP_ROLE_MANAGER", "users": [{"name": "tenant1-user"}]},
                    }
                },
            )
        except subprocess.CalledProcessError as exc:
            if _definite_create_rejection(f"{exc.stdout or ''} {exc.stderr or ''}"):
                uncertain_membership = False
            raise
        membership_id = str(response["object"]["id"])
        uncertain_membership = False
        poll_until(
            fn=lambda: (
                private_grpc.call(service=f"{PRIVATE_API}.ProjectMemberships/Get", data={"id": membership_id})["object"]
                .get("status", {})
                .get("state", "")
            ),
            until=lambda state: state == "PROJECT_MEMBERSHIP_STATE_READY",
            retries=60,
            delay=2,
            description=f"Project membership {membership_name} ready",
            resource_kind=WaitResourceKind.PROJECT_MEMBERSHIP,
            resource_id=membership_id,
        )
        jwt_cli_user.relogin()
        if jwt_grpc_tenant1._token_factory is None:
            raise AssertionError("A refreshable tenant1 token is required")
        targets["tenant1"] = GRPCClient(address=jwt_grpc_tenant1.address, token_factory=jwt_grpc_tenant1._token_factory)

        project_secret_attempted = True
        xml_path = tmp_path_factory.mktemp("windows-user-data") / f"{secret_names['project']}.xml"
        xml_path.write_bytes(payloads["project"])
        if _project_secrets(jwt_cli_user, project, secret_names["project"]):
            raise AssertionError("Test Secret name already exists in project 2")
        project_secret_id = _create_owned_secret(
            jwt_cli_user,
            {},
            set(),
            name=secret_names["project"],
            secret_type=WINDOWS_CLI_TYPE,
            field="userdata",
            path=xml_path,
            project=project,
        )
        targets["project_secret_id"] = project_secret_id

        shared_secret = _create_windows_secret(
            private_grpc, api=PRIVATE_API, name=secret_names["shared"], payload=payloads["shared"], tenant="shared"
        )
        shared_secret_id = str(shared_secret["id"])
        targets["shared_secret_id"] = shared_secret_id

        tenant2_secret = _create_windows_secret(
            jwt_grpc_tenant2_admin, api=PUBLIC_API, name=secret_names["tenant"], payload=payloads["tenant"]
        )
        tenant2_secret_id = str(tenant2_secret["id"])
        tenant2_project_id = str((tenant2_secret.get("metadata") or {}).get("project") or "")
        targets["tenant2_secret_id"] = tenant2_secret_id
        targets["tenant2_project_id"] = tenant2_project_id

        yield targets
    finally:
        errors: list[Exception] = []
        # A rejected create must never persist a VM; sweep the names the rows used
        # with the same identity that created them.
        for vm_name in targets["vm_names"]:
            try:
                _delete_instances_named(targets["tenant1"], vm_name)
            except Exception as exc:
                errors.append(exc)
        if project_secret_attempted:
            try:
                for item in _project_secrets(jwt_cli_user, project, secret_names["project"]):
                    jwt_cli_user._run("--project", project, "delete", "secret", item["id"])
                poll_until(
                    fn=lambda: not _project_secrets(jwt_cli_user, project, secret_names["project"]),
                    until=bool,
                    retries=30,
                    delay=2,
                    description=f"Secret {secret_names['project']} removal from {project}",
                    resource_kind=WaitResourceKind.SECRET,
                    resource_id=project_secret_id or secret_names["project"],
                )
            except Exception as exc:
                errors.append(exc)
        try:
            for item in _shared_secrets(private_grpc, secret_names["shared"]):
                try:
                    private_grpc.call(service=f"{PRIVATE_API}.Secrets/Delete", data={"id": item["id"]})
                except subprocess.CalledProcessError as exc:
                    if _rpc_status(f"{exc.stdout or ''} {exc.stderr or ''}") != "notfound":
                        raise
            poll_until(
                fn=lambda: not _shared_secrets(private_grpc, secret_names["shared"]),
                until=bool,
                retries=30,
                delay=2,
                description=f"Shared Secret {secret_names['shared']} removal",
                resource_kind=WaitResourceKind.SECRET,
                resource_id=shared_secret_id or secret_names["shared"],
            )
        except Exception as exc:
            errors.append(exc)
        try:
            for item in _secrets_named(jwt_grpc_tenant2_admin, secret_names["tenant"]):
                try:
                    jwt_grpc_tenant2_admin.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": item["id"]})
                except subprocess.CalledProcessError as exc:
                    if _rpc_status(f"{exc.stdout or ''} {exc.stderr or ''}") != "notfound":
                        raise
            poll_until(
                fn=lambda: not _secrets_named(jwt_grpc_tenant2_admin, secret_names["tenant"]),
                until=bool,
                retries=30,
                delay=2,
                description=f"Tenant2 Secret {secret_names['tenant']} removal",
                resource_kind=WaitResourceKind.SECRET,
                resource_id=tenant2_secret_id or secret_names["tenant"],
            )
        except Exception as exc:
            errors.append(exc)
        if uncertain_membership:
            try:
                membership_id = _recover_owned_membership(private_grpc, membership_name, project, owner)
            except Exception as exc:
                errors.append(exc)
        if membership_id is not None:
            try:
                _delete_owned_membership(private_grpc, membership_id)
            except Exception as exc:
                errors.append(exc)
        if errors:
            raise ExceptionGroup("Could not clean up Secret isolation resources; preserving the project", errors)
        if uncertain_project:
            try:
                recovered = poll_until(
                    fn=lambda: _owned_project_ids_named(jwt_grpc_tenant1_admin, project, owner),
                    until=bool,
                    retries=30,
                    delay=2,
                    description=f"Recover project {project}",
                    resource_kind=WaitResourceKind.PROJECT,
                    resource_id=project,
                )
                project_id = recovered[0]
            except Exception as exc:
                errors.append(exc)
        if project_id is not None:
            try:
                jwt_grpc_tenant1_admin.delete_project(project_id=project_id)
                poll_until(
                    fn=lambda: project_id not in _project_ids_named(jwt_grpc_tenant1_admin, project),
                    until=bool,
                    retries=30,
                    delay=2,
                    description=f"Project {project} removal",
                    resource_kind=WaitResourceKind.PROJECT,
                    resource_id=project_id,
                )
            except Exception as exc:
                errors.append(exc)
        if errors:
            raise ExceptionGroup("Could not clean up the test project", errors)


@pytest.mark.parametrize("reference", ["project", "shared", "tenant", "unknown"])
def test_vm_create_rejects_foreign_windows_user_data_secret_references(
    windows_reference_targets: dict[str, Any],
    jwt_cli_user: OsacCLI,
    jwt_grpc_tenant2_admin: GRPCClient,
    private_grpc: GRPCClient,
    vm_template: str,
    default_disk_image: str,
    default_instance_type: str,
    default_storage_tier: str,
    default_subnet: str,
    default_security_group: str,
    reference: str,
) -> None:
    # TC-NFR2-03.
    """A VM create rejects a Windows Secret reference it cannot own, like an unknown ID."""
    targets = windows_reference_targets
    tenant1: GRPCClient = targets["tenant1"]
    secret_id = {
        "project": targets["project_secret_id"],
        "shared": targets["shared_secret_id"],
        "tenant": targets["tenant2_secret_id"],
        "unknown": str(uuid4()),
    }[reference]
    expected = {
        "project": f"there is no secret with identifier or name '{secret_id}'",
        "shared": f"there is no secret with identifier or name '{secret_id}'",
        "tenant": f'reference validation failed: object.spec.user_data_source.secret: Secret "{secret_id}" not found',
        "unknown": f'reference validation failed: object.spec.user_data_source.secret: Secret "{secret_id}" not found',
    }[reference]
    forbidden: list[tuple[str, str]] = [
        ("XML content", "<unattend>"),
        ("the project name", targets["project"]),
        ("the project-2 Secret name", targets["secret_names"]["project"]),
        ("the shared Secret name", targets["secret_names"]["shared"]),
        ("the tenant2 Secret name", targets["secret_names"]["tenant"]),
    ]
    sentinel = targets["sentinels"].get(reference)
    if sentinel is not None:
        forbidden.extend(
            [
                ("the sentinel", sentinel),
                ("the encoded user data", base64.b64encode(targets["payloads"][reference]).decode("ascii")),
            ]
        )
    if reference == "shared":
        forbidden.append(("the shared-tenant rejection text", "shared secrets cannot be used"))
    if targets["tenant2_project_id"]:
        forbidden.append(("the tenant2 project", targets["tenant2_project_id"]))

    vm_name = unique_name("e2e-win-iso-vm")
    targets["vm_names"].append(vm_name)
    spec: dict[str, Any] = {
        "template": {"name": vm_template, "shared": True},
        "disk_image": {"name": default_disk_image},
        "instance_type": {"name": default_instance_type},
        "boot_disk": {"storage_tier": {"name": default_storage_tier}},
        "network_attachments": [
            {"subnet": {"id": default_subnet}, "security_groups": [{"id": default_security_group}]}
        ],
        "user_data_source": {"secret": {"id": secret_id}},
    }
    with pytest.raises(subprocess.CalledProcessError) as exc_info:
        tenant1.call(
            service=f"{PUBLIC_API}.ComputeInstances/Create",
            data={"object": {"metadata": {"name": vm_name}, "spec": spec}},
        )
    assert_grpc_rejected(exc_info, "InvalidArgument")
    if expected not in grpc_error_message(exc_info.value):
        raise AssertionError(f"the {reference} reference was rejected with an unexpected message")
    _assert_rejection_hides(exc_info.value, tuple(forbidden))

    found = tenant1.list_with_filter(
        service=f"{PUBLIC_API}.ComputeInstances/List", filter_expr=f"this.metadata.name == {json.dumps(vm_name)}"
    )
    if any(item.get("metadata", {}).get("name") == vm_name for item in found):
        raise AssertionError("a rejected VM create persisted a ComputeInstance")

    # After every row each owner still reads its Secret unchanged.
    owned = _project_secrets(jwt_cli_user, targets["project"], targets["project_secret_id"])
    if len(owned) != 1:
        raise AssertionError("The project-2 Secret is no longer visible to its owner")
    _assert_windows_secret(owned[0], secret_id=targets["project_secret_id"], payload=targets["payloads"]["project"])
    shared = private_grpc.call(service=f"{PRIVATE_API}.Secrets/Get", data={"id": targets["shared_secret_id"]})["object"]
    _assert_windows_secret(shared, secret_id=targets["shared_secret_id"], payload=targets["payloads"]["shared"])
    tenant2 = jwt_grpc_tenant2_admin.call(
        service=f"{PUBLIC_API}.Secrets/Get", data={"id": targets["tenant2_secret_id"]}
    )["object"]
    _assert_windows_secret(tenant2, secret_id=targets["tenant2_secret_id"], payload=targets["payloads"]["tenant"])
