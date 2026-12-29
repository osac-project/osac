"""Run with the repository's VMaaS E2E fixtures from the repository root.

For a cluster using the ``osac`` namespace, for example::

    export KUBECONFIG=/home/kni/clusterconfigs/auth/kubeconfig
    export OSAC_VM_KUBECONFIG="$KUBECONFIG"  # when the hub also hosts the VMs
    export OSAC_NAMESPACE=osac
    uv run pytest -n 0 tests/e2e/vmaas/regression/test_metering_multivm.py

The suite also requires configured OSAC API and tenant credentials.
"""

from __future__ import annotations

import itertools
import json
import logging
import sys
import time
from collections import defaultdict
from collections.abc import Callable
from contextlib import ExitStack
from dataclasses import dataclass, field
from datetime import datetime, timedelta
from decimal import Decimal
from functools import partial
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_provision,
    wait_for_running,
    wait_for_tenant_default_networking_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import (
    CR_STAMP_TOLERANCE,
    SUPPORTED_HEARTBEAT_TYPES,
    MeteringCollector,
    dimension_key,
    get_echo_buffer_capacity,
    interval_seconds,
    net_intervals,
    parse_time,
    read_echo_snapshot,
    usage_interval,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until, run_unchecked
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack
from tests.e2e.vmaas.conftest import DEFAULT_DISK_IMAGE_SOURCE_REF

pytestmark = [pytest.mark.regression, pytest.mark.metering]
logger = logging.getLogger(__name__)


def _cleanup(action: Callable[[], None]) -> None:
    original_failure = sys.exc_info()[0] is not None
    try:
        action()
    except Exception:
        if not original_failure:
            raise
        logger.exception("Cleanup failed while preserving the original test failure")


@dataclass
class VM:
    tenant: str
    uuid: str
    cr: str
    cli: OsacCLI
    grpc: GRPCClient
    image: str
    catalog: str
    template: str
    delete: Callable[[], None]
    type_at: datetime | None = None
    periods: list[list[datetime]] = field(default_factory=list)


def _await_tenant(private_grpc: GRPCClient, k8s: K8sClient, tenant: str, tier: str) -> None:
    wait_for_tenant_default_networking_ready(grpc=private_grpc, tenant_name=tenant)
    poll_until(
        fn=lambda: run_unchecked(*k8s.base_args(), "get", "storageclass", f"osac-{tenant}-{tier}", "-o", "name")[1],
        until=lambda code: code == 0,
        retries=120,
        delay=10,
        description=f"local storage class for tenant {tenant}",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant,
    )


def _phase_time(k8s: K8sClient, name: str) -> datetime:
    stamp = k8s.get_jsonpath(resource="computeinstance", name=name, jsonpath="{.status.phaseTransitionTime}")
    assert stamp, f"INCONCLUSIVE: {name} has no phase transition timestamp"
    return parse_time(stamp)


def _change_state(vm: VM, k8s: K8sClient, *, start: bool) -> datetime:
    target = "Running" if start else "Stopped"
    with k8s.watch_phase_transition(resource="computeinstance", name=vm.cr) as phases:
        vm.grpc.update_compute_instance_run_strategy(ci_id=vm.uuid, run_strategy="Always" if start else "Halted")
        stamps = poll_until(
            fn=phases,
            until=lambda values: bool(values.get(target)),
            retries=180,
            delay=5,
            description=f"{vm.uuid} transition to {target}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=vm.uuid,
        )
        if not start and not stamps.get("Stopping"):
            pytest.skip(
                f"INCONCLUSIVE: {vm.uuid} reached Stopped without a recorded Stopping timestamp; "
                "the end of its billable running period cannot be verified"
            )
        return parse_time(stamps[target if start else "Stopping"])


def _adapter_identity(k8s: K8sClient) -> tuple[str, str, tuple[tuple[str, str, int], ...]]:
    endpoints = k8s.get_json(resource="endpoints", name="osac-metering-echo-adapter")
    addresses = [address for subset in endpoints.get("subsets", []) for address in subset.get("addresses", [])]
    not_ready = [address for subset in endpoints.get("subsets", []) for address in subset.get("notReadyAddresses", [])]
    assert len(addresses) == 1 and not not_ready and addresses[0].get("targetRef", {}).get("kind") == "Pod", (
        "INCONCLUSIVE: expected one ready echo adapter pod"
    )
    ref = addresses[0]["targetRef"]
    pod = k8s.get_json(resource="pod", name=ref["name"])
    assert pod["metadata"]["uid"] == ref["uid"], "INCONCLUSIVE: echo adapter endpoint changed"
    containers = pod.get("status", {}).get("containerStatuses", [])
    assert containers and all(c.get("ready") and c.get("containerID") for c in containers), (
        "INCONCLUSIVE: echo adapter container is not ready"
    )
    return ref["name"], ref["uid"], tuple(sorted((c["name"], c["containerID"], c["restartCount"]) for c in containers))


def _capture(
    url: str,
    path: Path,
    snapshots: list[list[dict[str, Any]]],
    *,
    k8s: K8sClient,
    identity: tuple[str, str, tuple[tuple[str, str, int], ...]],
    capacity: int,
) -> list[dict[str, Any]]:
    assert _adapter_identity(k8s) == identity, "INCONCLUSIVE: echo adapter restarted or was replaced"
    snapshot = read_echo_snapshot(url)
    assert _adapter_identity(k8s) == identity, "INCONCLUSIVE: echo adapter restarted during collection"
    assert isinstance(snapshot, list), "INCONCLUSIVE: echo adapter did not return an event array"
    assert all(isinstance(event, dict) and event.get("id") for event in snapshot), (
        "INCONCLUSIVE: echo adapter returned an event without an ID"
    )
    assert len(snapshot) <= capacity, "INCONCLUSIVE: echo buffer exceeds configured capacity"
    if snapshots:
        previous = snapshots[-1]
        if len(snapshot) < capacity:
            assert snapshot[: len(previous)] == previous, "INCONCLUSIVE: echo adapter lost events or restarted"
        else:
            # The oldest entries may have been evicted when the FIFO first filled.
            # Require the retained suffix to be the current snapshot's prefix.
            assert previous, (
                "INCONCLUSIVE: echo buffer filled after an empty snapshot; "
                "events may have been evicted before collection"
            )
            assert any(
                previous[index]["id"] == snapshot[0]["id"] and previous[index:] == snapshot[: len(previous) - index]
                for index in range(len(previous))
            ), "INCONCLUSIVE: echo adapter snapshots have no continuous FIFO overlap"
        if snapshot == previous:
            return snapshot
    (path / f"events-{len(snapshots):03d}.json").write_text(json.dumps(snapshot, indent=2))
    snapshots.append(snapshot)
    return snapshot


def _settle(capture: Callable[[], None], snapshots: list[list[dict[str, Any]]], vms: list[VM]) -> None:
    """Accumulate snapshots until each VM's billed events settle past its stop."""
    deadline = time.monotonic() + 900
    previous: tuple[tuple[str, ...], ...] | None = None
    unchanged_since = 0.0
    while True:
        capture()
        events_by_vm = [_collect(snapshots, vm) for vm in vms]
        event_ids = tuple(tuple(sorted(event["id"] for event in events)) for events in events_by_vm)
        now = time.monotonic()
        if event_ids != previous:
            previous, unchanged_since = event_ids, now
        reached_stop = all(
            (net := net_intervals([event for event in events if event.get("data", {}).get("meter") == "compute"]))
            and net[-1][1] >= vm.periods[-1][1] - CR_STAMP_TOLERANCE
            for vm, events in zip(vms, events_by_vm, strict=True)
        )
        if reached_stop and now - unchanged_since >= 150:
            return
        if now >= deadline:
            raise TimeoutError("INCONCLUSIVE: VM billing events did not settle near the stop boundary within 900s")
        time.sleep(10)


def _collect(snapshots: list[list[dict[str, Any]]], vm: VM) -> list[dict[str, Any]]:
    seen: dict[str, dict[str, Any]] = {}
    for event in itertools.chain.from_iterable(snapshots):
        if event.get("data", {}).get("resource_id") != vm.uuid and event.get("osacresourceid") != vm.uuid:
            continue
        event_id = event["id"]
        assert event_id not in seen or seen[event_id] == event, f"INCONCLUSIVE: conflicting event ID {event_id}"
        seen[event_id] = event
    assert seen, f"INCONCLUSIVE: no events captured for {vm.uuid}"
    return list(seen.values())


def _validate(vm: VM, events: list[dict[str, Any]], *, instance_type: str, deployment: str) -> None:
    assert vm.type_at is not None, f"INCONCLUSIVE: {vm.uuid} has no instance type timestamp"
    groups: dict[tuple[tuple[str, str], ...], list[tuple[datetime, datetime, Decimal]]] = defaultdict(list)
    for event in events:
        data = event.get("data", {})
        dimensions = data.get("billing_dimensions", {})
        assert event.get("type") in SUPPORTED_HEARTBEAT_TYPES, f"{vm.uuid}: unexpected event type {event.get('type')}"
        assert data.get("meter") == "compute", f"{vm.uuid}: unexpected meter {data.get('meter')}"
        assert data.get("component") == "compute", f"{vm.uuid}: unexpected component {data.get('component')}"
        assert data.get("resource_id") == vm.uuid and event.get("osacresourceid") == vm.uuid, f"{vm.uuid}: wrong ID"
        assert event.get("osactenant") == vm.tenant, f"{vm.uuid}: wrong envelope tenant {event.get('osactenant')!r}"
        assert data.get("tenant_id") == vm.tenant and dimensions.get("tenant") == vm.tenant, f"{vm.uuid}: wrong tenant"
        assert data.get("resource_type") == "compute_instance", f"{vm.uuid}: wrong resource type"
        assert data.get("usage", {}).get("unit") == "second", f"{vm.uuid}: wrong unit"
        assert data.get("usage", {}).get("semantics") == "interval", f"{vm.uuid}: wrong semantics"
        for name, expected in {
            "deployment": deployment,
            "meter_type": "second",
            "image": vm.image,
            "boot_disk_size_gib": "20",
            "template": vm.template,
            "project": None,
            "catalog": vm.catalog,
        }.items():
            actual = dimensions.get(name)
            assert actual == expected, f"{vm.uuid}: dimension {name} is {actual!r}, expected {expected!r}"
        assert dimensions.get("instance_type") in (None, instance_type), f"{vm.uuid}: wrong instance type"
        start, end, quantity = usage_interval(event)
        assert start < end and abs(quantity) == interval_seconds(start, end), f"{vm.uuid}: invalid quantity or interval"
        groups[dimension_key(event)].append((start, end, quantity))

    points = sorted(
        {point for intervals in groups.values() for start, end, _ in intervals for point in (start, end)}
        | {point for period in vm.periods for point in period}
        | {vm.type_at}
    )
    for start, end in itertools.pairwise(points):
        nets = [
            sum((Decimal(1) if q > 0 else Decimal(-1)) for s, e, q in entries if s <= start and e >= end)
            for entries in groups.values()
        ]
        assert all(0 <= net <= 1 for net in nets), f"{vm.uuid}: invalid correction or duplicate usage at {start}"
        actual = sum(nets)
        for key, net in zip(groups, nets, strict=True):
            if net > 0 and start >= vm.type_at:
                assert dict(key).get("instance_type") == instance_type, (
                    f"{vm.uuid}: billing after {vm.type_at} lacks expected instance type {instance_type}"
                )
        expected = int(any(a <= start and end <= b for a, b in vm.periods))
        # Fulfillment feedback can advance a RUNNING timestamp by one
        # microsecond when it equals the preceding phase's CR timestamp.
        if (
            expected == 1
            and actual == 0
            and any(start == a and end <= a + timedelta(microseconds=1) for a, _ in vm.periods)
        ):
            continue
        assert actual == expected, (
            f"INCONCLUSIVE: {vm.uuid} tenant {vm.tenant}: billed count {actual}, "
            f"expected {expected} from {start} to {end}. "
            "Check cluster clock agreement and timestamp precision when investigating short mismatches."
        )


@pytest.mark.parametrize("across_tenants", [False, True], ids=["same-tenant", "separate-tenants"])
def test_metering_two_vm_lifecycles(
    across_tenants: bool,
    jwt_cli_admin: OsacCLI,
    jwt_grpc_tenant1_admin: GRPCClient,
    jwt_cli_tenant2_admin: OsacCLI,
    jwt_grpc_tenant2_admin: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    metering_adapter_url: str,
    vm_template: str,
    default_instance_type: str,
    default_storage_tier: str,
    tmp_path: Path,
    request: pytest.FixtureRequest,
) -> None:
    """Two independently metered VM lifecycles in the same or different tenants."""
    tenants = [("tenant1", jwt_cli_admin, jwt_grpc_tenant1_admin)]
    if across_tenants:
        tenants.append(("tenant2", jwt_cli_tenant2_admin, jwt_grpc_tenant2_admin))
    collector = MeteringCollector(base_url=metering_adapter_url)
    snapshots: list[list[dict[str, Any]]] = []
    guests: list[dict[str, str]] = []
    print(f"Metering evidence: {tmp_path}")
    snapshot_name = unique_name("metering-multivm")
    stack.register_guest_snapshot(snapshot_name, guests, identity_file=None)
    request.addfinalizer(partial(stack.unregister_guest_snapshot, snapshot_name))
    vms: list[VM] = []

    def save_timeline() -> None:
        evidence = [
            {
                "id": vm.uuid,
                "tenant": vm.tenant,
                "compute_instance": vm.cr,
                "image": vm.image,
                "catalog": vm.catalog,
                "instance_type": default_instance_type,
                "instance_type_transition_time": vm.type_at.isoformat() if vm.type_at else None,
                "template": vm.template,
                "storage_tier": default_storage_tier,
                "running_periods": [[stamp.isoformat() for stamp in period] for period in vm.periods],
            }
            for vm in vms
        ]
        (tmp_path / "timeline.json").write_text(json.dumps(evidence, indent=2))

    # Keep live guests available for failure snapshots until pytest teardown.
    cleanup = ExitStack()
    request.addfinalizer(cleanup.close)
    catalogs: dict[str, tuple[str, str]] = {}
    for tenant, _, grpc in tenants:
        _await_tenant(private_grpc, k8s_virt_client, tenant, default_storage_tier)
        image = unique_name("metering-image")
        image_id = grpc.create_disk_image(
            name=image,
            source_ref=DEFAULT_DISK_IMAGE_SOURCE_REF,
            guest_os_family="GUEST_OS_FAMILY_LINUX",
            architecture=["ARCHITECTURE_AMD64"],
        )
        cleanup.callback(_cleanup, partial(grpc.delete_disk_image, disk_image_id=image_id))
        catalog = unique_name("metering-catalog")
        fields = {
            "boot_disk": {
                "storage_tier": {"editable": {"default_value": {"name": default_storage_tier}}},
                "size_gib": {"editable": {"default_value": 20}},
            },
            "disk_image": {"editable": {"default_value": {"id": image_id}}},
            "instance_type": {"editable": {"default_value": {"name": default_instance_type, "shared": True}}},
            "network_attachments": {"editable": {}},
            "run_strategy": {"editable": {}},
        }
        catalog_id = grpc.create_compute_instance_catalog_item(name=catalog, template=vm_template, fields=fields)
        cleanup.callback(_cleanup, partial(grpc.delete_compute_instance_catalog_item, catalog_item_id=catalog_id))
        catalogs[tenant] = (catalog, catalog_id)

    def create(tenant: str, cli: OsacCLI, grpc: GRPCClient) -> VM:
        catalog_name, catalog_id = catalogs[tenant]
        uuid = cli.create_compute_instance_with_catalog_item(name=unique_name("metering-vm"), catalog_item=catalog_id)
        cr: str | None = None
        deleted = False

        def delete() -> None:
            nonlocal deleted
            if deleted:
                return
            cli.delete_compute_instance(uuid=uuid)
            if cr is not None:
                wait_for_deletion(k8s=k8s_hub_client, name=cr)
            wait_for_grpc_removal(grpc=grpc, uuid=uuid)
            deleted = True

        cleanup.callback(_cleanup, delete)
        cr = wait_for_cr(k8s=k8s_hub_client, uuid=uuid)
        guests.append(
            {"name": uuid, "cr": cr, "vm_namespace": k8s_hub_client.get_compute_instance_vm_namespace(name=cr)}
        )
        wait_for_provision(k8s=k8s_hub_client, name=cr)
        wait_for_running(k8s=k8s_hub_client, name=cr)
        spec = grpc.get_compute_instance(ci_id=uuid)["object"]["spec"]
        catalog_ref = spec["catalogItem"]
        image_ref = spec["diskImage"]
        template_ref = spec["template"]
        assert catalog_ref.get("id") == catalog_id or catalog_ref.get("name") == catalog_name, (
            f"{uuid}: VM uses an unexpected catalog"
        )
        vm = VM(
            tenant=tenant,
            uuid=uuid,
            cr=cr,
            cli=cli,
            grpc=grpc,
            image=image_ref.get("name") or image_ref["id"],
            catalog=catalog_ref.get("name") or catalog_ref["id"],
            template=template_ref.get("name") or template_ref["id"],
            delete=delete,
        )
        vm.periods.append([_phase_time(k8s_hub_client, cr)])
        return vm

    identity = _adapter_identity(k8s_hub_client)
    capacity = get_echo_buffer_capacity(k8s_hub_client, identity[0])
    assert _adapter_identity(k8s_hub_client) == identity, "INCONCLUSIVE: echo adapter changed while reading capacity"

    def capture() -> None:
        save_timeline()
        _capture(metering_adapter_url, tmp_path, snapshots, k8s=k8s_hub_client, identity=identity, capacity=capacity)

    capture()
    a = create(*tenants[0])
    vms.append(a)
    save_timeline()
    collector.heartbeat_with_dimensions(
        a.uuid,
        {"instance_type": default_instance_type},
        after=a.periods[0][0] + timedelta(minutes=3),
        event_types=SUPPORTED_HEARTBEAT_TYPES,
        timeout=600,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
    )
    capture()
    a.type_at = parse_time(a.grpc.get_compute_instance(ci_id=a.uuid)["object"]["status"]["instanceTypeTransitionTime"])
    b = create(*tenants[-1])
    vms.append(b)
    save_timeline()
    assert a.uuid != b.uuid, "the two VMs have the same ID"
    collector.heartbeat_with_dimensions(
        b.uuid,
        {"instance_type": default_instance_type},
        after=b.periods[0][0] + timedelta(minutes=3),
        event_types=SUPPORTED_HEARTBEAT_TYPES,
        timeout=600,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
    )
    b.type_at = parse_time(b.grpc.get_compute_instance(ci_id=b.uuid)["object"]["status"]["instanceTypeTransitionTime"])
    a.periods[-1].append(_change_state(a, k8s_hub_client, start=False))
    save_timeline()
    collector.heartbeat_with_dimensions(
        b.uuid,
        {"instance_type": default_instance_type},
        after=a.periods[-1][1] + timedelta(minutes=3),
        event_types=SUPPORTED_HEARTBEAT_TYPES,
        timeout=600,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
    )
    assert k8s_hub_client.get_compute_instance_phase(name=b.cr) == "Running", f"{b.uuid} stopped when {a.uuid} stopped"
    assert k8s_hub_client.get_compute_instance_phase(name=a.cr) == "Stopped", (
        f"{a.uuid} did not stay stopped while {b.uuid} continued running"
    )
    capture()
    a.periods.append([_change_state(a, k8s_hub_client, start=True)])
    save_timeline()
    collector.heartbeat_with_dimensions(
        a.uuid,
        {"instance_type": default_instance_type},
        after=a.periods[-1][0] + timedelta(minutes=3),
        event_types=SUPPORTED_HEARTBEAT_TYPES,
        timeout=600,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
    )
    a.periods[-1].append(_change_state(a, k8s_hub_client, start=False))
    save_timeline()
    b.periods[-1].append(_change_state(b, k8s_hub_client, start=False))
    save_timeline()
    b.periods.append([_change_state(b, k8s_hub_client, start=True)])
    save_timeline()
    collector.heartbeat_with_dimensions(
        b.uuid,
        {"instance_type": default_instance_type},
        after=b.periods[-1][0] + timedelta(minutes=3),
        event_types=SUPPORTED_HEARTBEAT_TYPES,
        timeout=600,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
    )
    b.periods[-1].append(_change_state(b, k8s_hub_client, start=False))
    save_timeline()
    _settle(capture, snapshots, vms)
    for vm in vms:
        vm.delete()
    _settle(capture, snapshots, vms)
    metering_deployment = k8s_hub_client.get_json(resource="deployment", name="osac-metering")
    deployment_ids = [
        env["value"]
        for container in metering_deployment["spec"]["template"]["spec"]["containers"]
        for env in container.get("env", [])
        if env.get("name") == "METERING_DEPLOYMENT_ID" and env.get("value")
    ]
    assert len(deployment_ids) == 1, "INCONCLUSIVE: unable to identify metering deployment ID"
    deployment = deployment_ids[0]
    for vm in vms:
        _validate(vm, _collect(snapshots, vm), instance_type=default_instance_type, deployment=deployment)
