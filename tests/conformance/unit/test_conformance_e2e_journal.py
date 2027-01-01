"""Resource producers share the parent's journal and only confirm owned cleanup."""

from __future__ import annotations

import json
import subprocess
from pathlib import Path

import pytest

from tests.conformance.cleaner import Cleaner
from tests.conformance.model import ObjectState
from tests.e2e.core.conformance import child_cleaner, grpc_status, mark_kept, track_automatic, track_create
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.teardown import wait_owned_gone
from tests.e2e.networking.vmaas import ssh_helper


@pytest.fixture
def parent(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Cleaner:
    monkeypatch.setenv("OSAC_CONFORMANCE_RUN_ID", "testrun1")
    monkeypatch.setenv("OSAC_CONFORMANCE_RESULTS_DIR", str(tmp_path))
    return Cleaner(tmp_path, "testrun1")


@pytest.mark.parametrize("cr_exists", [False, True])
def test_accepted_delete_needs_both_api_and_cr_absence(
    cr_exists: bool, parent: Cleaner, monkeypatch: pytest.MonkeyPatch
) -> None:
    grpc = GRPCClient(address="example.test:443")
    identity = track_create("ExternalIP", "test-allocation", lambda: "id-1", str)
    reads = []

    def read(*, service: str, data: dict[str, str]) -> dict[str, object]:
        assert service.endswith("ExternalIPs/Get")
        reads.append(data["id"])
        if len(reads) == 1:
            return {"object": {"id": identity}}
        raise subprocess.CalledProcessError(1, ["grpcurl"], stderr="  Code: NotFound")

    monkeypatch.setattr(grpc, "call", read)

    def teardown() -> None:
        wait_owned_gone(
            grpc=grpc,
            description="allocation gone",
            api_gone=lambda: True,
            cr_gone=lambda: not cr_exists,
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=identity,
            delete=lambda: None,
            retries=2,
            delay=0,
        )

    if cr_exists:
        with pytest.raises(TimeoutError):
            teardown()
        assert parent.run()[0].state is ObjectState.FAILED
    else:
        teardown()
        assert parent.run() == ()
        assert parent.records()[0].state is ObjectState.DELETED
    assert reads == [identity, identity]


@pytest.mark.parametrize(("lost_kind", "secret_replaced"), [("NetworkPolicy", False), ("Pod", False), ("Pod", True)])
def test_partial_helper_create_only_deletes_confirmed_uids(
    lost_kind: str, secret_replaced: bool, parent: Cleaner, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    ssh_helper.reset_state()
    identity = tmp_path / "test-identity"
    identity.write_text("synthetic test payload")
    deletes = []

    def kubectl(
        args: list[str], *, timeout: int, payload: str | None = None, secrets: tuple[str, ...] = ()
    ) -> subprocess.CompletedProcess[str]:
        if args[0] == "create":
            item = json.loads(payload or "{}")
            assert item["metadata"]["labels"]["osac-e2e/run"] == "testrun1"
            assert parent.records()[-1].state is ObjectState.PENDING
            if item["kind"] == lost_kind:
                raise TimeoutError("helper create response lost")
            return subprocess.CompletedProcess(args, 0, f"uid-{item['kind'].lower()}", "")
        if args[0] == "get":
            assert args[2].endswith("-testrun1")
            if args[1] == "secret" and secret_replaced:
                return subprocess.CompletedProcess(args, 0, "different-uid", "")
            uid = f"uid-{args[1]}"
            present = not any(deleted_uid == uid for _, deleted_uid in deletes)
            return subprocess.CompletedProcess(args, 0, uid if present else "", "")
        if args[0] == "delete":
            deletes.append((args[2], json.loads(payload or "{}")["preconditions"]["uid"]))
        return subprocess.CompletedProcess(args, 0, "", "")

    monkeypatch.setattr(ssh_helper, "_kubectl", kubectl)
    with pytest.raises(TimeoutError, match="response lost"):
        ssh_helper.ensure_helper("test-namespace", str(identity))
    ssh_helper.remove_helper("test-namespace")
    secret = ("/api/v1/namespaces/test-namespace/secrets/osac-e2e-ssh-key-testrun1", "uid-secret")
    policy = (
        "/apis/networking.k8s.io/v1/namespaces/test-namespace/networkpolicies/osac-e2e-ssh-helper-testrun1",
        "uid-networkpolicy",
    )
    expected = [policy] if lost_kind == "Pod" else []
    if not secret_replaced:
        expected.append(secret)
    assert deletes == expected
    [leftover] = parent.run()
    assert leftover.object == f"Kubernetes/{lost_kind.lower()}"
    assert leftover.state is ObjectState.PENDING
    assert parent.records()[0].state is ObjectState.DELETED


@pytest.mark.parametrize(
    ("output", "expected"),
    [
        ("  Code: InvalidArgument", True),
        ("rpc error: code = InvalidArgument desc = interface not found", True),
        ("rpc error: code = NotFound desc = missing", False),
        ("connection timed out", False),
    ],
)
def test_grpc_status_matches_grpcurl_and_osac_cli(output: str, expected: bool) -> None:
    error = subprocess.CalledProcessError(1, ["command"], stderr=output)
    assert grpc_status(error, "InvalidArgument") is expected


def test_keep_and_rejected_create_distinguish_owned_objects(parent: Cleaner) -> None:
    def rejected() -> str:
        raise subprocess.CalledProcessError(1, ["grpcurl"], stderr="  Code: AlreadyExists")

    with pytest.raises(subprocess.CalledProcessError):
        track_create("ExternalIP", "existing", rejected, str)
    track_create("ExternalIP", "created", lambda: "owned", str)
    mark_kept(["owned"])
    [leftover] = parent.run()
    assert leftover.api_id == "owned"
    assert leftover.state is ObjectState.KEPT


def test_automatic_allocation_requires_controller_and_run_owned_workload(parent: Cleaner) -> None:
    track_create("ComputeInstance", "owned-instance", lambda: "owned", str)
    metadata = {
        "name": "auto-ip",
        "creator": "other",
        "labels": {"osac.openshift.io/auto-created": "true", "osac.openshift.io/auto-created-for": "owned"},
    }
    allocation = {"id": "allocation", "metadata": metadata}

    assert not track_automatic("ExternalIP", allocation, workload_id="owned")
    metadata["creator"] = "system"
    metadata["labels"]["osac.openshift.io/auto-created-for"] = "foreign"
    assert not track_automatic("ExternalIP", allocation, workload_id="foreign")
    metadata["labels"]["osac.openshift.io/auto-created-for"] = "owned"
    assert track_automatic("ExternalIP", allocation, workload_id="owned")
    assert [record.api_id for record in parent.records()] == ["owned", "allocation"]


def test_ordinary_e2e_has_no_child_journal(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_CONFORMANCE_RUN_ID", raising=False)
    monkeypatch.delenv("OSAC_CONFORMANCE_RESULTS_DIR", raising=False)
    assert child_cleaner() is None
    assert track_create("ExternalIP", "ordinary-e2e", lambda: "created", str) == "created"


@pytest.mark.parametrize("delete_code", ["OK", "NotFound", "PermissionDenied"])
def test_secret_teardown_uses_only_the_created_api_id(
    parent: Cleaner, monkeypatch: pytest.MonkeyPatch, delete_code: str
) -> None:
    def run_cli(_client: OsacCLI, *args: str) -> str:
        assert args[0] in {"login", "create"}
        return "Created secret 'key' (ID: owned-secret)."

    calls = []

    def call(*, service: str, data: dict[str, str]) -> dict[str, object]:
        calls.append((service, data))
        if delete_code != "OK":
            raise subprocess.CalledProcessError(1, ["grpcurl"], stderr=f"  Code: {delete_code}")
        return {}

    monkeypatch.setattr(OsacCLI, "_run", run_cli)
    grpc = GRPCClient(address="example.test:443")
    monkeypatch.setattr(grpc, "call", call)
    cli = OsacCLI(binary="osac", address="example.test:443", token_script="", namespace="test")
    try:
        cli.delete_secret(name="adopted", grpc=grpc)
        cli.create_secret(name="key", from_files={})
        if delete_code == "PermissionDenied":
            with pytest.raises(subprocess.CalledProcessError):
                cli.delete_secret(name="key", grpc=grpc)
            assert parent.run()[0].state is ObjectState.CREATED
        else:
            cli.delete_secret(name="key", grpc=grpc)
            assert parent.run() == ()
            assert parent.records()[0].state is ObjectState.DELETED
    finally:
        cli.close()
    assert calls == [("osac.public.v1.Secrets/Delete", {"id": "owned-secret"})]
