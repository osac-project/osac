"""Resource producers share the parent's journal and only confirm owned cleanup."""

from __future__ import annotations

import json
import subprocess
from pathlib import Path

import pytest

from tests.conformance.cleaner import Cleaner
from tests.conformance.model import ObjectState
from tests.e2e.core.conformance import child_cleaner, mark_kept, track_create
from tests.e2e.core.grpc_client import GRPCClient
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


@pytest.mark.parametrize("lost_kind", ["NetworkPolicy", "Pod"])
def test_partial_helper_create_only_deletes_confirmed_uids(
    lost_kind: str, parent: Cleaner, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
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
            return subprocess.CompletedProcess(args, 0, f"uid-{args[1]}", "")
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
    assert deletes == ([secret] if lost_kind == "NetworkPolicy" else [policy, secret])
    [leftover] = parent.run()
    assert leftover.object == f"Kubernetes/{lost_kind.lower()}"
    assert leftover.state is ObjectState.PENDING
    assert parent.records()[0].state is ObjectState.DELETED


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


def test_ordinary_e2e_has_no_child_journal(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_CONFORMANCE_RUN_ID", raising=False)
    monkeypatch.delenv("OSAC_CONFORMANCE_RESULTS_DIR", raising=False)
    assert child_cleaner() is None
    assert track_create("ExternalIP", "ordinary-e2e", lambda: "created", str) == "created"
