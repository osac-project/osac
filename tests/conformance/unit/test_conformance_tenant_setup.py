"""The Tenant setup that every E2E worker runs at the same moment."""

from __future__ import annotations

import subprocess
from unittest.mock import Mock

import pytest

from tests.e2e import conftest

_LOST_THE_RACE = subprocess.CalledProcessError(
    1, ["oc", "apply", "-f", "-"], stderr='Error from server (AlreadyExists): tenants "shared" already exists'
)


@pytest.fixture
def oc(monkeypatch: pytest.MonkeyPatch) -> Mock:
    command = Mock()
    monkeypatch.setattr(conftest.subprocess, "run", command)
    monkeypatch.setattr(conftest.time, "sleep", Mock())
    return command


def test_a_worker_that_loses_the_creation_race_applies_again(oc: Mock) -> None:
    oc.side_effect = [_LOST_THE_RACE, Mock(returncode=0)]
    conftest._apply_manifest("kind: Tenant\n")
    assert oc.call_count == 2
    assert {call.kwargs["input"] for call in oc.call_args_list} == {"kind: Tenant\n"}


def test_a_lasting_failure_is_raised_with_the_message_of_oc(oc: Mock) -> None:
    oc.side_effect = subprocess.CalledProcessError(1, ["oc"], stderr="error: You must be logged in to the server")
    with pytest.raises(RuntimeError, match="You must be logged in"):
        conftest._apply_manifest("kind: Tenant\n")
    assert oc.call_count == 3
