"""Replay the Kubernetes read failure from OSAC-9382 without a cluster."""

import json
import subprocess
from unittest.mock import patch

import pytest

from tests.e2e.core import runner
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed
from tests.e2e.vmaas.regression.provisioning.test_compute_instance_retry_status import Instance

_GET = ("kubectl", "get", "computeinstance", "vm-cr", "-n", "test-hub", "-o", "json")
_RUNNING = "attempt=2 state=Running"


@pytest.fixture
def instance() -> Instance:
    return Instance(id="vm-id", cr="vm-cr", hub=K8sClient(namespace="test-hub", as_system_admin=False))


def test_observes_attempt_two_after_api_timeout(instance: Instance) -> None:
    now = 0.0

    def advance(seconds: float) -> None:
        nonlocal now
        now += seconds

    responses = [
        subprocess.CalledProcessError(1, _GET, stderr="Error from server (Timeout): request timed out\n"),
        subprocess.CompletedProcess(
            _GET,
            0,
            stdout=json.dumps({"status": {"jobs": [{"task": "provision", "attempt": 2, "state": "Running"}]}}),
            stderr="",
        ),
    ]
    with (
        patch.object(runner, "time") as clock,
        patch("subprocess.run", side_effect=responses) as kubectl,
    ):
        clock.monotonic.side_effect = lambda: now
        clock.sleep.side_effect = advance
        instance.observe_job(_RUNNING)

    assert [call.args[0] for call in kubectl.call_args_list] == [_GET, _GET]


def test_observation_surfaces_forbidden_read_immediately(instance: Instance) -> None:
    error = subprocess.CalledProcessError(1, _GET, stderr="Error from server (Forbidden): access denied\n")
    with (
        patch("subprocess.run", side_effect=[error]) as kubectl,
        patch.object(runner, "time") as clock,
        pytest.raises(CommandFailed) as failure,
    ):
        clock.monotonic.return_value = 0.0
        instance.observe_job(_RUNNING)

    assert failure.value.stderr == error.stderr
    assert kubectl.call_args.args[0] == _GET
    kubectl.assert_called_once()
    clock.sleep.assert_not_called()
