"""Shared deployed VMaaS disk-provisioning scenario — Journey A.

One ComputeInstance with a registry boot disk and one additional blank disk
is provisioned once per module; the test functions below are the assertion
groups the OSAC-7749 testplan maps to this scenario. Each story adds its
groups as separate test functions on the shared fixture instead of
provisioning another ComputeInstance:

- OSAC-8042 (this file): TC-REQ4-01 and TC-REQ4-05 — volume lifecycle
  reporting through the public API.
- OSAC-8048 (to be added on this skeleton): TC-REQ2-01, TC-REQ3-01 and
  TC-REQ6-01 — DataVolume shape, placement, and boot-disk assertions.
- OSAC-8037 remainder (to be added): TC-REQ1-01 — owner visibility.

Volume names follow the amended design: the DataVolume name is the volume's
own deterministic record name, ``ci-<ci-id>-<disk-key>`` — the CI controller
builds it as ``"ci-" + <ci-id> + "-" + <disk-key>`` over the bare record id
(OSAC-8047) — referenced from the Create response; the CI controller
computes no storage names. The disk keys of a ComputeInstance with a boot
disk and one additional disk are ``boot`` and ``disk-1``.
"""

from __future__ import annotations

import contextlib
import subprocess
import time
from collections.abc import Iterator
from types import SimpleNamespace
from typing import Any

import pytest

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_provision,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import run

pytestmark = [pytest.mark.regression, pytest.mark.requires_vmaas]

# The topology segment the LVMS provisioner requires: a node-local volume
# pins its node, and the cluster under test is single-node. The CSI-driver-
# style volume create carries it, like test_volume_metering.py does.
NODE_TOPOLOGY_SEGMENT = "osac.io/node"

# Volume lifecycle states in monotonic order (design §4.1 state mapping).
# AVAILABLE and FAILED are both terminal settles; DELETING/DELETED follow
# them on the delete path.
_VOLUME_STATE_RANK = {
    "VOLUME_STATE_PENDING": 0,
    "VOLUME_STATE_CREATING": 1,
    "VOLUME_STATE_AVAILABLE": 2,
    "VOLUME_STATE_FAILED": 2,
    "VOLUME_STATE_DELETING": 3,
    "VOLUME_STATE_DELETED": 4,
}
_SETTLED_STATES = ("VOLUME_STATE_AVAILABLE", "VOLUME_STATE_FAILED")
# A fast pickup may move a volume to CREATING — or a fast blank disk
# straight to AVAILABLE — before the first read; that is not a failure
# (TC-REQ4-05's order tolerance). The deterministic PENDING → CREATING
# order proof is TC-REQ4-04's, at the integration tier.
_VALID_FIRST_OBSERVATIONS = ("VOLUME_STATE_PENDING", "VOLUME_STATE_CREATING", "VOLUME_STATE_AVAILABLE")

# A registry import takes minutes; the bound matches the suite's other
# long waits (10 minutes).
_VOLUME_SETTLE_RETRIES = 120
_VOLUME_SETTLE_DELAY = 5

_JOURNEY_DISK_COUNT = 2  # boot disk + one additional disk


def _list_journey_volumes(grpc: GRPCClient, *, ci_id: str) -> list[dict[str, Any]]:
    """Public Volumes/List entries whose deterministic name belongs to the
    ComputeInstance (the record name is ``ci-<ci-id>-<disk-key>``)."""
    response: dict[str, Any] = grpc.call(
        service=f"{PUBLIC_API}.Volumes/List", data={"filter": f'this.metadata.name.startsWith("ci-{ci_id}-")'}
    )
    prefix = f"ci-{ci_id}-"
    return [
        item for item in (response.get("items") or []) if item.get("metadata", {}).get("name", "").startswith(prefix)
    ]


def _public_volume_get(grpc: GRPCClient, *, volume_id: str) -> dict[str, Any]:
    return grpc.call(service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id})["object"]


def _observe_journey_volume_states(grpc: GRPCClient, *, ci_id: str, expected_count: int) -> dict[str, Any]:
    """Poll the ComputeInstance's volumes through the public API from first
    appearance until every volume settles, recording every observed state per
    volume (TC-REQ4-05's order-tolerant observation).

    Returns a dict with the observed state sequences (``observed``) and the
    settled volume objects (``settled``).
    """
    observed: dict[str, list[str]] = {}
    settled: dict[str, dict[str, Any]] = {}
    for _ in range(_VOLUME_SETTLE_RETRIES):
        for item in _list_journey_volumes(grpc, ci_id=ci_id):
            name = item["metadata"]["name"]
            state = (item.get("status") or {}).get("state") or ""
            if not state:
                continue
            sequence = observed.setdefault(name, [])
            if not sequence or sequence[-1] != state:
                sequence.append(state)
            if state in _SETTLED_STATES:
                settled[name] = item
        if len(settled) >= expected_count:
            return {"observed": observed, "settled": settled}
        time.sleep(_VOLUME_SETTLE_DELAY)
    raise E2EFailure(
        Kind.STUCK_STATE,
        f"volumes of ComputeInstance {ci_id} did not settle within "
        f"{_VOLUME_SETTLE_RETRIES * _VOLUME_SETTLE_DELAY}s; observed states: {observed!r}",
        ids={"compute_instance": ci_id},
    )


def _observe_volume_states_by_id(grpc: GRPCClient, *, volume_id: str) -> list[str]:
    """Poll one volume through the public API until it settles, recording
    every observed state (TC-REQ4-05, standalone-volume variant)."""
    observed: list[str] = []
    for _ in range(_VOLUME_SETTLE_RETRIES):
        volume = _public_volume_get(grpc, volume_id=volume_id)
        state = (volume.get("status") or {}).get("state") or ""
        if state and (not observed or observed[-1] != state):
            observed.append(state)
        if state in _SETTLED_STATES:
            return observed
        time.sleep(_VOLUME_SETTLE_DELAY)
    raise E2EFailure(
        Kind.STUCK_STATE,
        f"volume {volume_id} did not settle within "
        f"{_VOLUME_SETTLE_RETRIES * _VOLUME_SETTLE_DELAY}s; observed states: {observed!r}",
        ids={"volume": volume_id},
    )


def _assert_valid_lifecycle_observations(name: str, sequence: list[str]) -> None:
    """TC-REQ4-05: every observation is a valid lifecycle state, the sequence
    never moves backward, and the first observation is an order-tolerant
    start (PENDING, CREATING, or a fast AVAILABLE)."""
    assert sequence, f"volume {name} produced no state observations"
    for state in sequence:
        assert state in _VOLUME_STATE_RANK, f"volume {name} reported unknown state {state!r}"
    ranks = [_VOLUME_STATE_RANK[state] for state in sequence]
    assert ranks == sorted(ranks), f"volume {name} state sequence moved backward: {sequence!r}"
    assert sequence[0] in _VALID_FIRST_OBSERVATIONS, (
        f"volume {name} started from invalid first state {sequence[0]!r}; expected one of {_VALID_FIRST_OBSERVATIONS}"
    )


@pytest.fixture(scope="module")
def journey_compute_instance(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
    default_storage_tier: str,
    default_instance_type: str,
) -> Iterator[SimpleNamespace]:
    """Journey A: provision one ComputeInstance (registry boot disk + one
    additional blank disk) and observe its volumes from first appearance
    until they settle.

    The observation starts immediately after Create returns, before any CR
    exists, so the earliest publicly visible state is recorded (TC-REQ4-05).
    The teardown deletes the instance; Journey B (TC-REQ5-01, cascade-delete
    assertions) hooks its own scenario on a separate instance.
    """
    name = unique_name("e2e-ci-journey")
    ci_id = cli.create_compute_instance(
        name=name,
        template=vm_template,
        instance_type=default_instance_type,
        network_attachments=[default_network_attachment],
        boot_disk_storage_tier=default_storage_tier,
        additional_disks=[{"size_gib": 1, "storage_tier": {"name": default_storage_tier}}],
    )

    ci_name: str | None = None
    try:
        volumes = _observe_journey_volume_states(grpc, ci_id=ci_id, expected_count=_JOURNEY_DISK_COUNT)

        # Scenario integrity: the deterministic record names of the boot
        # disk and the additional disk (design §4.1, Amendment 1).
        expected_names = {f"ci-{ci_id}-boot", f"ci-{ci_id}-disk-1"}
        assert set(volumes["observed"]) == expected_names, (
            f"expected volume names {sorted(expected_names)}, got {sorted(volumes['observed'])}"
        )

        ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=ci_id)
        wait_for_provision(k8s=k8s_hub_client, name=ci_name)
        yield SimpleNamespace(
            ci_id=ci_id, ci_name=ci_name, name=name, observed=volumes["observed"], settled=volumes["settled"]
        )
    finally:
        grpc.delete_compute_instance(ci_id=ci_id)
        if ci_name is not None:
            wait_for_deletion(k8s=k8s_hub_client, name=ci_name)
    wait_for_grpc_removal(grpc=grpc, uuid=ci_id)


def test_volume_reports_available_when_import_succeeds(
    journey_compute_instance: SimpleNamespace, grpc: GRPCClient
) -> None:
    """TC-REQ4-01: the volume reports AVAILABLE when the DataVolume import
    succeeds — with an empty status.message, and never FAILED on the way."""
    journey = journey_compute_instance
    for volume_name, volume in journey.settled.items():
        fetched = _public_volume_get(grpc, volume_id=volume["id"])
        status = fetched.get("status") or {}
        assert status.get("state") == "VOLUME_STATE_AVAILABLE", (
            f"volume {volume_name} settled at {status.get('state')!r}, expected AVAILABLE"
        )
        assert not (status.get("message") or ""), (
            f"volume {volume_name} reports AVAILABLE with a non-empty message: {status.get('message')!r}"
        )
    for volume_name, sequence in journey.observed.items():
        assert "VOLUME_STATE_FAILED" not in sequence, (
            f"volume {volume_name} reported FAILED during a successful import: {sequence!r}"
        )


def test_volume_states_start_valid_and_never_regress_ci_owned(journey_compute_instance: SimpleNamespace) -> None:
    """TC-REQ4-05 (CI-owned variant): the observed state sequence is
    monotonic and every observation is a valid lifecycle state."""
    journey = journey_compute_instance
    assert len(journey.observed) == _JOURNEY_DISK_COUNT
    for volume_name, sequence in journey.observed.items():
        _assert_valid_lifecycle_observations(volume_name, sequence)


def test_volume_states_start_valid_and_never_regress_caas(
    grpc: GRPCClient, private_grpc: GRPCClient, default_storage_tier: str, jwt_tenant: str
) -> None:
    """TC-REQ4-05 (CaaS/CSI variant): a standalone volume created the way the
    OSAC CSI driver creates one (node topology, no owner) starts at a valid
    initial state and settles monotonically — the initial state applies to
    every creation flow."""
    node = run("kubectl", "get", "nodes", "-o", "jsonpath={.items[0].metadata.name}")
    name = unique_name("e2e-volume-pending")
    response: dict[str, Any] = private_grpc.call(
        service=f"{PRIVATE_API}.Volumes/Create",
        data={
            "object": {
                # The tenant the JWT authenticates as; the private Create
                # carries it explicitly, like the CSI driver does.
                "metadata": {"name": name, "tenant": jwt_tenant},
                "spec": {
                    "storageTier": default_storage_tier,
                    "sizeGib": 1,
                    "accessMode": "VOLUME_ACCESS_MODE_READ_WRITE_ONCE",
                    "topology": {"segments": {NODE_TOPOLOGY_SEGMENT: node}},
                },
            }
        },
    )
    volume_id: str = response["object"]["id"]

    try:
        sequence = _observe_volume_states_by_id(grpc, volume_id=volume_id)
        _assert_valid_lifecycle_observations(name, sequence)
        assert sequence[-1] == "VOLUME_STATE_AVAILABLE", (
            f"CaaS volume {name} settled at {sequence[-1]!r}, expected AVAILABLE: {sequence!r}"
        )
    finally:
        with contextlib.suppress(Exception):
            private_grpc.call(service=f"{PRIVATE_API}.Volumes/Delete", data={"id": volume_id})
        try:
            _public_volume_get(grpc, volume_id=volume_id)
        except subprocess.CalledProcessError:
            pass
        else:
            raise AssertionError(f"CaaS volume {name} still visible after deletion")
