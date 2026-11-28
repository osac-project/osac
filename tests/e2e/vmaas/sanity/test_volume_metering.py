"""Volume capacity metering: a volume bills gibibyte-seconds while it exists.

The volume is the only meter whose quantity multiplies a size (the provisioned
GiB) by time, so this journey pins the multiplier: each heartbeat's quantity
must equal GiB x interval seconds exactly, not approximately.

The volume is created through the private API the way the OSAC CSI driver
creates one, because a node-local (LVMS) volume needs the node topology
segment and the public VolumeSpec carries no topology field: node-local
volumes are CSI-only by design.
"""

from __future__ import annotations

import contextlib
import itertools
import subprocess
from datetime import UTC, datetime
from decimal import Decimal
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import (
    HEARTBEAT_TYPE,
    RELEASE_STAMP_TOLERANCE,
    MeteringCollector,
    assert_exact_contiguous_life,
    delete_recording_timestamp,
    interval_seconds,
    parse_time,
    usage_interval,
)
from tests.e2e.core.runner import poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = [pytest.mark.sanity, pytest.mark.metering]

VOLUME_SIZE_GIB = 5
HEARTBEAT_TIMEOUT: int = 300

# The topology segment the LVMS provisioner requires: a node-local volume pins
# its node, and the cluster under test is single-node.
NODE_TOPOLOGY_SEGMENT = "osac.io/node"


@pytest.fixture
def metering_project(grpc: GRPCClient):
    """A project the volume's billed dimensions are attributed to."""
    name = unique_name("e2e-volume-metering-project")
    project_id: str = grpc.create_project(name=name)
    yield name
    with contextlib.suppress(Exception):
        grpc.delete_project(project_id=project_id)


def test_volume_bills_gibibyte_seconds(
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    metering: MeteringCollector,
    metering_project: str,
    jwt_tenant: str,
) -> None:
    """An AVAILABLE volume bills capacity x size per interval; deletion bills the
    final partial interval up to the recorded deletion, then ends billing."""
    # The volume phase only moves past Progressing when the operator has a
    # vendor provisioner (e.g. the in-cluster LVMS controller). The vcluster
    # CI flavor runs without one — the CRDs it watches do not exist in a
    # vanilla Kubernetes vcluster — so the volume can never become AVAILABLE
    # and the test would wait its full budget for a state that cannot occur.
    # Read through the hub client: a vcluster run keeps the ambient context on
    # the outer cluster, where the operator deployment does not exist.
    vendor_env = k8s_hub_client.get_jsonpath(
        resource="deployment",
        name="osac-operator",
        jsonpath="{.spec.template.spec.containers[0].env[?(@.name=='OSAC_VENDOR_CONTROLLERS')].value}",
    )
    if not vendor_env.strip():
        pytest.skip("no vendor volume provisioner configured; volume cannot become AVAILABLE in this flavor")
    node = run("kubectl", "get", "nodes", "-o", "jsonpath={.items[0].metadata.name}")
    name = unique_name("e2e-volume-metering")
    response: dict[str, Any] = private_grpc.call(
        service=f"{PRIVATE_API}.Volumes/Create",
        data={
            "object": {
                # The tenant the JWT authenticates as; the private Create carries
                # it explicitly, like the CSI driver does.
                "metadata": {"name": name, "tenant": jwt_tenant, "project": metering_project},
                "spec": {
                    "storageTier": "local",
                    "sizeGib": VOLUME_SIZE_GIB,
                    "accessMode": "VOLUME_ACCESS_MODE_READ_WRITE_ONCE",
                    "topology": {"segments": {NODE_TOPOLOGY_SEGMENT: node}},
                },
            }
        },
    )
    volume_id: str = response["object"]["id"]
    volume_cr_name: str | None = None
    release_observed: datetime | None = None

    try:
        volume = poll_until(
            fn=lambda: private_grpc.call(service=f"{PRIVATE_API}.Volumes/Get", data={"id": volume_id}),
            until=lambda v: v.get("object", {}).get("status", {}).get("state") == "VOLUME_STATE_AVAILABLE",
            retries=60,
            delay=5,
            description=f"{name} volume AVAILABLE",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=volume_id,
        )
        # grpcurl renders proto int64 fields as strings.
        assert int(volume["object"]["spec"]["sizeGib"]) == VOLUME_SIZE_GIB

        # Resolve the Volume CR before any delete can remove it: the feedback
        # controller finds it by the volume-uuid label, and the deletion
        # assertions below need its recorded deletion timestamp.
        volume_cr_name = poll_until(
            fn=lambda: k8s_hub_client.get_by_label(
                resource="volumes.osac.openshift.io",
                label=f"osac.openshift.io/volume-uuid={volume_id}",
                jsonpath="{.items[0].metadata.name}",
            ),
            until=lambda name: name != "",
            retries=30,
            delay=2,
            description=f"Volume CR for {volume_id}",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=volume_id,
        )

        # The first heartbeat that carries the storage_tier dimension is the first
        # one billed under the capacity meter.
        heartbeat = metering.heartbeat_with_dimensions(
            volume_id, {"storage_tier": "local"}, timeout=HEARTBEAT_TIMEOUT, resource_kind=WaitResourceKind.VOLUME
        )
        metering.verify_event(heartbeat, resource_id=volume_id)

        data = heartbeat["data"]
        assert data["meter"] == "capacity", f"meter is {data['meter']!r}, want 'capacity'"
        assert data["usage"]["unit"] == "gibibyte_second", f"unit is {data['usage']['unit']!r}"
        assert data["billing_dimensions"]["storage_tier"] == "local"
        assert data["billing_dimensions"]["project"] == metering_project

        # The multiplier: wait for a second heartbeat, then every typed heartbeat's
        # quantity must equal size x the exact length of its interval in seconds,
        # and consecutive intervals must be contiguous with no billed gap.
        poll_until(
            fn=lambda: len(metering.typed_heartbeats(volume_id, dimension="storage_tier")),
            until=lambda count: count >= 2,
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"two typed heartbeats of volume {volume_id}",
            resource_kind=WaitResourceKind.VOLUME,
            resource_id=volume_id,
        )
        typed = metering.typed_heartbeats(volume_id, dimension="storage_tier")
        for event in typed:
            start, end, quantity = usage_interval(event)
            expected = Decimal(VOLUME_SIZE_GIB) * interval_seconds(start, end)
            assert quantity == expected, (
                f"quantity {quantity} is not {VOLUME_SIZE_GIB} GiB x "
                f"{interval_seconds(start, end)}s: the size multiplier is wrong"
            )
        for previous, following in itertools.pairwise(typed):
            previous_end = parse_time(previous["data"]["usage"]["to"])
            following_start = parse_time(following["data"]["usage"]["from"])
            assert following_start == previous_end, (
                f"billed intervals are not contiguous: {previous_end} then {following_start}"
            )
    finally:
        deletion_recorded = _delete_volume(private_grpc, k8s_hub_client, volume_id=volume_id, cr_name=volume_cr_name)
        release_observed = datetime.now(UTC)

    assert deletion_recorded is not None, "the Volume CR was never deleted, so no deletion timestamp was recorded"

    # The billing end is the meter's own last interval end, anchored on the
    # recorded deletion: a round skips its tick while the fold lags the event
    # topic, so the final partial piece can land several round intervals after
    # the deletion, and reading the end before the piece lands anchors on an
    # intermediate round, making the piece read as billing past the anchor.
    # Capacity bills through DELETING until the volume is actually removed.
    billing_end = metering.wait_for_billing_end(volume_id, deletion=deletion_recorded, late_meters={"capacity"})
    assert release_observed is not None
    assert billing_end <= release_observed + RELEASE_STAMP_TOLERANCE, (
        f"volume capacity billed until {billing_end.isoformat()}, more than "
        f"{RELEASE_STAMP_TOLERANCE} after the volume was observed removed at {release_observed.isoformat()}"
    )

    # The billed life is exact: the typed heartbeats collapse into contiguous
    # net intervals, each billing exactly its size in GiB per second, and the
    # last interval reaches the recorded deletion.
    assert_exact_contiguous_life(
        metering.typed_heartbeats(volume_id, dimension="storage_tier"),
        multiplier=Decimal(VOLUME_SIZE_GIB),
        deletion=deletion_recorded,
        label=f"typed heartbeats of volume {volume_id}",
    )

    # Nothing bills past the end, and past the final interval nothing more
    # arrives: the meter stopped.
    metering.assert_no_events(HEARTBEAT_TYPE, volume_id, since=billing_end.isoformat(), within=120)


def _delete_volume(grpc: GRPCClient, k8s: K8sClient, *, volume_id: str, cr_name: str | None) -> datetime | None:
    """Delete the volume and return the deletion time the API server recorded.

    None when the volume never had a CR to watch: the cleanup path after a
    failed setup.
    """
    deletion_recorded: datetime | None = None
    if cr_name is None:
        with contextlib.suppress(Exception):
            grpc.call(service=f"{PRIVATE_API}.Volumes/Delete", data={"id": volume_id})
    else:
        deletion_recorded = delete_recording_timestamp(
            k8s,
            resource="volumes.osac.openshift.io",
            cr_name=cr_name,
            delete=lambda: grpc.call(service=f"{PRIVATE_API}.Volumes/Delete", data={"id": volume_id}),
            resource_kind=WaitResourceKind.VOLUME,
        )
        with contextlib.suppress(Exception):
            poll_until(
                fn=lambda: not k8s.is_present(resource="volumes.osac.openshift.io", name=cr_name),
                until=lambda gone: gone is True,
                retries=60,
                delay=5,
                description=f"{cr_name} Volume CR deletion",
                resource_kind=WaitResourceKind.VOLUME,
                resource_id=cr_name,
            )
    poll_until(
        fn=lambda: _volume_gone(grpc, volume_id),
        until=lambda gone: gone is True,
        retries=60,
        delay=5,
        description=f"{volume_id} volume removed",
        resource_kind=WaitResourceKind.VOLUME,
        resource_id=volume_id,
    )
    return deletion_recorded


def _volume_gone(grpc: GRPCClient, volume_id: str) -> bool:
    try:
        grpc.call(service=f"{PUBLIC_API}.Volumes/Get", data={"id": volume_id})
    except subprocess.CalledProcessError:
        return True
    return False
