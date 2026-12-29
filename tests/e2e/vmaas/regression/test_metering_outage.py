"""Run this disruptive test alone using the repository's VMaaS E2E fixtures.

For a cluster using the ``osac`` namespace, for example::

    export KUBECONFIG=/home/kni/clusterconfigs/auth/kubeconfig
    export OSAC_VM_KUBECONFIG="$KUBECONFIG"  # when the hub also hosts the VMs
    export OSAC_NAMESPACE=osac
    OSAC_METERING_OUTAGE_E2E=true uv run pytest -n 0 -rs tests/e2e/vmaas/regression/test_metering_outage.py

The suite also requires configured OSAC API and tenant credentials. The test
interrupts fulfillment services for other users of the cluster.
"""

from __future__ import annotations

import itertools
import json
import os
import time
from collections.abc import Iterator
from contextlib import contextmanager
from datetime import datetime, timedelta
from decimal import Decimal
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import (
    SUPPORTED_HEARTBEAT_TYPES,
    MeteringCollector,
    dimension_key,
    get_echo_buffer_capacity,
    interval_seconds,
    parse_time,
    read_echo_snapshot,
    usage_interval,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, managed_process, poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack

pytestmark = [pytest.mark.regression]
if os.environ.get("OSAC_METERING_OUTAGE_E2E") == "true":
    pytestmark.append(pytest.mark.metering)

_DEPLOYMENTS = ("fulfillment-grpc-server", "fulfillment-controller", "fulfillment-event-publisher")


def _ready_replicas(k8s: K8sClient, name: str, replicas: int) -> bool:
    deployment = k8s.get_json(resource="deployment", name=name)
    spec, status, metadata = deployment["spec"], deployment.get("status", {}), deployment["metadata"]
    return (
        spec.get("replicas", 1) == replicas
        and status.get("observedGeneration", 0) >= metadata["generation"]
        and status.get("replicas", 0) == replicas
        and status.get("readyReplicas", 0) == replicas
        and (replicas == 0 or status.get("updatedReplicas", 0) == replicas)
        and (replicas == 0 or status.get("availableReplicas", 0) == replicas)
    )


def _wait_deployments(k8s: K8sClient, counts: dict[str, int]) -> None:
    for name, count in counts.items():
        poll_until(
            fn=lambda n=name, c=count: _ready_replicas(k8s, n, c),
            until=bool,
            retries=90,
            delay=5,
            description=f"deployment {name} has {count} ready replicas",
            resource_kind=WaitResourceKind.DEPLOYMENT,
            resource_id=name,
        )


@contextmanager
def _fulfillment_outage(k8s: K8sClient, evidence: Path, state: dict[str, bool]) -> Iterator[None]:
    """Save and restore every replica count, including after a partial scale failure."""
    original = {
        name: k8s.get_json(resource="deployment", name=name)["spec"].get("replicas", 1) for name in _DEPLOYMENTS
    }
    if any(not isinstance(count, int) or count < 1 for count in original.values()):
        raise RuntimeError(f"INCONCLUSIVE: fulfillment deployments must have positive replica counts: {original}")
    _wait_deployments(k8s, original)
    (evidence / "original-replicas.json").write_text(json.dumps(original, indent=2))
    try:
        # A failed scale command can still have changed the deployment.
        state["started"] = True
        for name in original:
            run(*k8s.base_args(), "-n", k8s.namespace, "scale", f"deployment/{name}", "--replicas=0")
        _wait_deployments(k8s, dict.fromkeys(original, 0))
        yield
    finally:
        errors: list[str] = []
        interruption: BaseException | None = None
        for name, count in original.items():
            try:
                run(*k8s.base_args(), "-n", k8s.namespace, "scale", f"deployment/{name}", f"--replicas={count}")
            except BaseException as exc:
                errors.append(f"{name}: {exc}")
                if not isinstance(exc, Exception) and interruption is None:
                    interruption = exc
        try:
            _wait_deployments(k8s, original)
        except BaseException as exc:
            errors.append(f"recovery confirmation: {exc}")
            if not isinstance(exc, Exception) and interruption is None:
                interruption = exc
        else:
            # A scale request may time out after the server applied it. Allow
            # cleanup when the observed replica counts verify restoration.
            state["restored"] = True
        if errors:
            action = "" if state["restored"] else " Restore the original replica counts manually."
            message = (
                f"INCONCLUSIVE: fulfillment restoration encountered errors (verified={state['restored']}); "
                f"original replicas {original}.{action} " + "; ".join(errors)
            )
            if interruption is not None:
                interruption.add_note(message)
                raise interruption
            raise RuntimeError(message)


def _adapter_identity(k8s: K8sClient) -> tuple[str, str, tuple[tuple[str, str, int], ...]]:
    endpoints = k8s.get_json(resource="endpoints", name="osac-metering-echo-adapter")
    subsets = endpoints.get("subsets", [])
    ready = [address["targetRef"] for subset in subsets for address in subset.get("addresses", [])]
    if len(ready) != 1 or any(subset.get("notReadyAddresses") for subset in subsets) or ready[0].get("kind") != "Pod":
        raise RuntimeError("INCONCLUSIVE: expected one ready echo-adapter pod")
    pod = k8s.get_json(resource="pod", name=ready[0]["name"])
    containers = pod.get("status", {}).get("containerStatuses", [])
    if pod["metadata"]["uid"] != ready[0]["uid"] or not containers or not all(c.get("ready") for c in containers):
        raise RuntimeError("INCONCLUSIVE: echo-adapter pod changed or is not ready")
    return (
        pod["metadata"]["name"],
        pod["metadata"]["uid"],
        tuple(sorted((c["name"], c.get("containerID", ""), c.get("restartCount", 0)) for c in containers)),
    )


def _deployment_pod(k8s: K8sClient, name: str) -> dict[str, Any]:
    uid = k8s.get_json(resource="deployment", name=name)["metadata"]["uid"]
    replicasets = k8s.list_json(resource="replicaset", namespace=k8s.namespace)["items"]
    owners = {
        item["metadata"]["uid"]
        for item in replicasets
        if any(ref.get("uid") == uid and ref.get("controller") for ref in item["metadata"].get("ownerReferences", []))
    }
    pods = [
        item
        for item in k8s.list_json(resource="pods", namespace=k8s.namespace)["items"]
        if item.get("status", {}).get("phase") == "Running"
        and item.get("status", {}).get("containerStatuses")
        and all(c.get("ready") for c in item["status"]["containerStatuses"])
        and any(
            ref.get("uid") in owners and ref.get("controller") for ref in item["metadata"].get("ownerReferences", [])
        )
    ]
    if len(pods) != 1:
        raise RuntimeError(f"INCONCLUSIVE: expected one ready pod owned by {name}; found {len(pods)}")
    return pods[0]


def _clock_samples(k8s: K8sClient) -> list[dict[str, Any]]:
    operator, meter = (_deployment_pod(k8s, f"osac-{role}") for role in ("operator", "metering"))
    meter_name = meter["metadata"]["name"]
    # Read only the database host, never the credential-bearing connection URI.
    host = run(
        *k8s.base_args(),
        "-n",
        k8s.namespace,
        "exec",
        meter_name,
        "--",
        "sh",
        "-c",
        'sed -E "s#^[^:]+://([^@/]*@)?([^:/?]+).*#\\2#" "$DB_URL_FILE"',
    )
    parts = host.split(".")
    if len(parts) not in (3, 5) or parts[2] != "svc" or (len(parts) == 5 and parts[3:] != ["cluster", "local"]):
        raise RuntimeError("INCONCLUSIVE: metering database host is not a Kubernetes service")
    service, db_namespace = parts[:2]
    endpoints = k8s.get_json(resource="endpoints", name=service, namespace=db_namespace)
    targets = [a["targetRef"] for subset in endpoints.get("subsets", []) for a in subset.get("addresses", [])]
    if len(targets) != 1 or targets[0].get("kind") != "Pod":
        raise RuntimeError("INCONCLUSIVE: expected one ready metering database pod")
    db = k8s.get_json(resource="pod", name=targets[0]["name"], namespace=db_namespace)
    if db["metadata"]["uid"] != targets[0].get("uid"):
        raise RuntimeError("INCONCLUSIVE: database endpoint changed during clock sampling")
    result = []
    for role, pod, namespace in (
        ("operator", operator, k8s.namespace),
        ("metering", meter, k8s.namespace),
        ("postgres", db, db_namespace),
    ):
        name, uid = pod["metadata"]["name"], pod["metadata"]["uid"]
        before = time.time_ns()
        remote = int(run(*k8s.base_args(), "-n", namespace, "exec", name, "--", "date", "-u", "+%s%3N")) * 1_000_000
        after = time.time_ns()
        if after < before or k8s.get_json(resource="pod", name=name, namespace=namespace)["metadata"]["uid"] != uid:
            raise RuntimeError(f"INCONCLUSIVE: clock sample or pod identity changed for {role}")
        result.append(
            {
                "role": role,
                "uid": uid,
                "offset_min_ns": remote - after - 1_000_000,
                "offset_max_ns": remote - before + 1_000_000,
            }
        )
    return result


@contextmanager
def _watch_vm(k8s: K8sClient, namespace: str, name: str, evidence: Path) -> Iterator[Any]:
    output, errors = evidence / "vm-watch.txt", evidence / "vm-watch.err"
    with (
        output.open("w") as stdout,
        errors.open("w") as stderr,
        managed_process(
            *k8s.base_args(),
            "get",
            "virtualmachine",
            name,
            "-n",
            namespace,
            "-o",
            'jsonpath={.status.printableStatus}{"\\n"}',
            "--watch",
            stdout=stdout,
            stderr=stderr,
        ) as process,
    ):

        def statuses() -> list[str]:
            if process.poll() is not None:
                raise RuntimeError(f"INCONCLUSIVE: VM watch disconnected; inspect {errors}")
            lines = output.read_text().splitlines(keepends=True)
            return [line.strip() for line in lines if line.endswith("\n") and line.strip()]

        poll_until(
            fn=statuses,
            until=lambda values: bool(values) and values[-1] == "Running",
            retries=30,
            delay=1,
            description=f"VM {name} watch running observation",
            resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
            resource_id=name,
        )
        yield statuses


class _Snapshots:
    """Retain unfiltered echo snapshots and reject observable buffer gaps."""

    def __init__(self, url: str, k8s: K8sClient, path: Path) -> None:
        self.url, self.k8s, self.path = url.rstrip("/"), k8s, path
        self.identity = _adapter_identity(k8s)
        self.capacity = get_echo_buffer_capacity(k8s, self.identity[0])
        if _adapter_identity(k8s) != self.identity:
            raise RuntimeError("INCONCLUSIVE: echo adapter changed while reading its buffer capacity")
        self.last: list[dict[str, Any]] | None = None
        self.events: dict[str, dict[str, Any]] = {}
        self.count = 0

    def capture(self) -> None:
        if _adapter_identity(self.k8s) != self.identity:
            raise RuntimeError("INCONCLUSIVE: echo adapter restarted or changed")
        events = read_echo_snapshot(self.url)
        if _adapter_identity(self.k8s) != self.identity or not isinstance(events, list):
            raise RuntimeError("INCONCLUSIVE: echo adapter changed or returned an invalid snapshot")
        if len(events) > self.capacity:
            raise RuntimeError("INCONCLUSIVE: echo snapshot exceeds the configured buffer capacity")
        if any(not isinstance(event, dict) or not event.get("id") for event in events):
            raise RuntimeError("INCONCLUSIVE: snapshot contains missing event IDs")
        if self.last is not None:
            if len(events) < self.capacity:
                continuous = events[: len(self.last)] == self.last
            else:
                continuous = any(
                    self.last[index] == events[0] and self.last[index:] == events[: len(self.last) - index]
                    for index in range(len(self.last))
                )
            if not continuous:
                raise RuntimeError("INCONCLUSIVE: event snapshots lack continuous FIFO overlap")
        updated = self.events.copy()
        for event in events:
            event_id = event["id"]
            if event_id in updated and updated[event_id] != event:
                raise RuntimeError(f"INCONCLUSIVE: event {event_id} changed between snapshots")
            updated[event_id] = event
        (self.path / f"events-{self.count:04d}.json").write_text(json.dumps(events, indent=2))
        self.events = updated
        self.count += 1
        self.last = events


def _validate(
    events: list[dict[str, Any]],
    *,
    vm_id: str,
    tenant: str,
    running: datetime,
    stopping: datetime,
    expected_dimensions: dict[str, str | None],
    type_at: datetime,
    expected_type: str,
    clock_tolerance: timedelta,
) -> None:
    selected = [
        event
        for event in events
        if event.get("data", {}).get("resource_id") == vm_id or event.get("osacresourceid") == vm_id
    ]
    if not selected:
        raise AssertionError(f"INCONCLUSIVE: no events for VM {vm_id}")
    intervals: list[tuple[datetime, datetime, Decimal, tuple[tuple[str, str], ...]]] = []
    for event in selected:
        data = event["data"]
        if event.get("type") not in SUPPORTED_HEARTBEAT_TYPES or data.get("meter") != "compute":
            raise AssertionError(f"FAIL: incorrect event type or meter for {vm_id}: {event.get('id')}")
        if (
            data.get("resource_id") != vm_id
            or data.get("tenant_id") != tenant
            or data.get("resource_type") != "compute_instance"
        ):
            raise AssertionError(f"FAIL: wrong resource, tenant or resource type for {vm_id}: {event.get('id')}")
        if event.get("osacresourceid") != vm_id or event.get("osactenant") != tenant:
            raise AssertionError(f"FAIL: incorrect resource or tenant envelope for {vm_id}: {event.get('id')}")
        if data.get("component") != "compute":
            raise AssertionError(f"FAIL: incorrect component for {vm_id}: {event.get('id')}")
        dimensions = data.get("billing_dimensions", {})
        for field, expected in expected_dimensions.items():
            if dimensions.get(field) != expected:
                raise AssertionError(
                    f"FAIL: event {event.get('id')} dimension {field}: "
                    f"expected {expected!r}, got {dimensions.get(field)!r}"
                )
        usage = data.get("usage", {})
        if usage.get("unit") != "second" or usage.get("semantics") != "interval":
            raise AssertionError(f"FAIL: wrong unit or semantics for {vm_id}: {event.get('id')}")
        start, end, quantity = usage_interval(event)
        if end <= start or abs(quantity) != interval_seconds(start, end):
            raise AssertionError(f"FAIL: invalid event interval or quantity for {vm_id}: {event.get('id')}")
        intervals.append((start, end, quantity, dimension_key(event)))
    points = sorted({running, stopping, type_at, *(value for start, end, _, _ in intervals for value in (start, end))})
    for start, end in itertools.pairwise(points):
        net: dict[tuple[tuple[str, str], ...], int] = {}
        for ev_start, ev_end, quantity, key in intervals:
            if ev_start <= start and end <= ev_end:
                net[key] = net.get(key, 0) + (1 if quantity > 0 else -1)
        if any(value not in (0, 1) for value in net.values()):
            raise AssertionError(f"FAIL: duplicate or invalid correction between {start} and {end}: {net}")
        for key, value in net.items():
            if value and dict(key).get("instance_type") != (expected_type if start >= type_at else None):
                raise AssertionError(f"FAIL: incorrect instance_type dimension between {start} and {end}: {key}")
        actual = sum(net.values())
        expected = int(running <= start and end <= stopping)
        if actual > 1:
            raise AssertionError(f"FAIL: duplicate billing across dimensions from {start} to {end}: net {actual}")
        if actual != expected:
            boundary_ambiguity = (
                any(
                    abs(point - boundary) <= clock_tolerance
                    for point in (start, end)
                    for boundary in (running, stopping)
                )
                and end - start <= clock_tolerance
            )
            category = "INCONCLUSIVE" if boundary_ambiguity else "FAIL"
            raise AssertionError(
                f"{category}: usage time mismatch for {vm_id}: {start} to {end} "
                f"({interval_seconds(start, end)} seconds), expected net billing {expected}, observed {actual}; "
                f"RUNNING began {running}, STOPPING began {stopping}; clock tolerance {clock_tolerance}"
            )


def _record_partial_result(node: pytest.Item, evidence: Path) -> None:
    """Expose verified work separately from an execution-gate skip in JUnit XML."""
    node.user_properties.extend(
        [
            ("osac_metering_outage_status", "partial_pass"),
            ("osac_metering_outage_verified", "fulfillment recovery, event attribution, dimensions and intervals"),
            ("osac_metering_outage_limitation", "exact physical VM stop time was not observed"),
            ("osac_metering_outage_evidence", str(evidence)),
        ]
    )


@pytest.mark.skipif(
    os.environ.get("OSAC_METERING_OUTAGE_E2E") != "true",
    reason="set OSAC_METERING_OUTAGE_E2E=true to interrupt fulfillment",
)
def test_metering_vm_stop_during_fulfillment_outage(request: pytest.FixtureRequest) -> None:
    """Observe a VM stop while all three fulfillment deployments are unavailable.

    This is destructive to shared service availability and must run in isolation.
    Evidence is retained in pytest's temporary directory. SIGKILL or machine failure
    prevents teardown: operators must restore original-replicas.json manually.
    """
    if os.environ.get("PYTEST_XDIST_WORKER") or len(request.session.items) != 1:
        pytest.skip("INCONCLUSIVE: run the outage test alone, without pytest-xdist")
    # Resolve fixtures only after isolation is verified; no VM or test network is
    # created by this test if another test is selected or an xdist worker runs it.
    cli: OsacCLI = request.getfixturevalue("cli")
    grpc: GRPCClient = request.getfixturevalue("grpc")
    k8s_hub_client: K8sClient = request.getfixturevalue("k8s_hub_client")
    k8s_virt_client: K8sClient = request.getfixturevalue("k8s_virt_client")
    vm_template: str = request.getfixturevalue("vm_template")
    default_subnet: str = request.getfixturevalue("default_subnet")
    default_security_group: str = request.getfixturevalue("default_security_group")
    # The test VM is not created in a project, so its heartbeats must omit it.
    metering: MeteringCollector = request.getfixturevalue("metering").expect_no_project()
    metering_adapter_url: str = request.getfixturevalue("metering_adapter_url")
    jwt_tenant: str = request.getfixturevalue("jwt_tenant")
    tmp_path: Path = request.getfixturevalue("tmp_path")
    storage_tier: str = request.getfixturevalue("default_storage_tier")
    if not cli.default_disk_image or not cli.default_instance_type:
        raise RuntimeError("INCONCLUSIVE: default disk image or instance type is missing")
    fields = {
        "boot_disk": {
            "storage_tier": {"editable": {"default_value": {"name": storage_tier}}},
            "size_gib": {"editable": {"default_value": 20}},
        },
        "disk_image": {"editable": {"default_value": {"name": cli.default_disk_image}}},
        "instance_type": {"editable": {"default_value": {"name": cli.default_instance_type, "shared": True}}},
        "network_attachments": {"editable": {}},
        "run_strategy": {"editable": {}},
    }
    catalog_id = grpc.create_compute_instance_catalog_item(
        name=unique_name("e2e-metering-outage-catalog"), template=vm_template, published=True, fields=fields
    )
    vm_id: str | None = None
    ci_name: str | None = None
    outage_state = {"started": False, "restored": False}
    recovery_confirmed = False
    guests: list[dict[str, str]] = []
    snapshot_name = unique_name("e2e-metering-outage-guest")

    def cleanup() -> None:
        if outage_state["started"] and not outage_state["restored"]:
            return
        if vm_id is not None:
            if outage_state["started"] and not recovery_confirmed:
                poll_until(
                    fn=lambda: grpc.get_compute_instance(ci_id=vm_id),
                    until=bool,
                    retries=90,
                    delay=5,
                    retry_on_error=True,
                    description="fulfillment API recovery before cleanup",
                    resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                    resource_id=vm_id,
                )
            cli.delete_compute_instance(uuid=vm_id)
            if ci_name is not None:
                wait_for_deletion(k8s=k8s_hub_client, name=ci_name)
            wait_for_grpc_removal(grpc=grpc, uuid=vm_id)
        grpc.delete_compute_instance_catalog_item(catalog_item_id=catalog_id)

    # Keep the VM available for the call-phase failure snapshot.
    request.addfinalizer(cleanup)
    try:
        stack.register_guest_snapshot(snapshot_name, guests, identity_file=None)
        request.addfinalizer(lambda: stack.unregister_guest_snapshot(snapshot_name))
        vm_id = cli.create_compute_instance_with_catalog_item(
            catalog_item=catalog_id,
            name=unique_name("e2e-metering-outage"),
            subnet=default_subnet,
            security_groups=[default_security_group],
        )
        guest = {"name": vm_id, "cr": "", "vm_namespace": ""}
        guests.append(guest)
        ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=vm_id)
        guest["cr"] = ci_name
        wait_for_provision(k8s=k8s_hub_client, name=ci_name)
        wait_for_running(k8s=k8s_hub_client, name=ci_name)
        ci = k8s_hub_client.get_json(resource="computeinstance", name=ci_name)
        reference = ci["status"]["virtualMachineReference"]
        vm_name, vm_ns = reference["kubeVirtVirtualMachineName"], reference["namespace"]
        guest["vm_namespace"] = vm_ns
        running = parse_time(ci["status"]["phaseTransitionTime"])
        snapshots = _Snapshots(metering_adapter_url, k8s_hub_client, tmp_path)
        heartbeat = metering.heartbeat_with_dimensions(
            vm_id,
            {"instance_type": cli.default_instance_type},
            event_types=SUPPORTED_HEARTBEAT_TYPES,
            timeout=180,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        )
        metering.verify_event(heartbeat, resource_id=vm_id, event_types=SUPPORTED_HEARTBEAT_TYPES)
        snapshots.capture()
        started = time.monotonic()

        def observe_running() -> bool:
            vm = k8s_virt_client.get_json(resource="virtualmachine", name=vm_name, namespace=vm_ns)
            if vm.get("status", {}).get("printableStatus") != "Running":
                raise AssertionError("INCONCLUSIVE: VM stopped before the outage")
            snapshots.capture()
            return time.monotonic() - started >= 180

        poll_until(
            fn=observe_running,
            until=bool,
            retries=30,
            delay=10,
            description="VM running before outage for three minutes",
            resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
            resource_id=vm_name,
        )
        instance = grpc.get_compute_instance(ci_id=vm_id)["object"]
        type_stamp = instance.get("status", {}).get("instanceTypeTransitionTime")
        if not type_stamp or not cli.default_instance_type or not cli.default_disk_image:
            raise RuntimeError("INCONCLUSIVE: VM billing configuration or instance type transition unavailable")
        type_at = parse_time(type_stamp)
        env = k8s_hub_client.get_json(resource="deployment", name="osac-metering")["spec"]["template"]["spec"]
        deployments = [
            v["value"]
            for c in env["containers"]
            for v in c.get("env", [])
            if v.get("name") == "METERING_DEPLOYMENT_ID" and v.get("value")
        ]
        if len(deployments) != 1:
            raise RuntimeError("INCONCLUSIVE: metering deployment ID is not uniquely configured")
        catalog = instance.get("spec", {}).get("catalogItem", {})
        if catalog.get("id") != catalog_id:
            raise AssertionError(f"FAIL: VM catalog ID {catalog.get('id')!r}, expected {catalog_id!r}")
        catalog_ref = catalog.get("name") or catalog.get("id")
        if not catalog_ref:
            raise RuntimeError("INCONCLUSIVE: VM catalog reference is unavailable")
        expected_dimensions = {
            "tenant": jwt_tenant,
            "image": cli.default_disk_image,
            "boot_disk_size_gib": "20",
            "template": vm_template,
            "catalog": catalog_ref,
            "project": None,
            "deployment": deployments[0],
            "meter_type": "second",
        }
        before_clocks = _clock_samples(k8s_hub_client)
        with (
            k8s_hub_client.watch_phase_transition(resource="computeinstance", name=ci_name) as phases,
            _watch_vm(k8s_virt_client, vm_ns, vm_name, tmp_path) as vm_statuses,
        ):
            if "Running" not in phases():
                raise RuntimeError("INCONCLUSIVE: independent watch did not observe RUNNING")
            with _fulfillment_outage(k8s_hub_client, tmp_path, outage_state):
                try:
                    grpc.call(service=f"{PUBLIC_API}.ComputeInstances/Get", data={"id": vm_id}, timeout=10)
                except CommandTimedOut:
                    pass
                except CommandFailed as exc:
                    if not any(
                        word in str(exc).lower() for word in ("unavailable", "connection refused", "deadline exceeded")
                    ):
                        raise RuntimeError(
                            f"INCONCLUSIVE: API failed for a reason other than unavailability: {exc}"
                        ) from exc
                else:
                    raise AssertionError("INCONCLUSIVE: fulfillment API remained available")
                if not all(_ready_replicas(k8s_hub_client, name, 0) for name in _DEPLOYMENTS):
                    raise AssertionError("INCONCLUSIVE: fulfillment recovered during the outage probe")
                outage_start = time.monotonic()

                def running_during_outage() -> bool:
                    if not all(_ready_replicas(k8s_hub_client, name, 0) for name in _DEPLOYMENTS):
                        raise AssertionError("INCONCLUSIVE: fulfillment recovered before the VM stop")
                    statuses = vm_statuses()
                    if not statuses or statuses[-1] != "Running":
                        raise AssertionError("INCONCLUSIVE: VM stopped before its stop request")
                    phases()
                    snapshots.capture()
                    return time.monotonic() - outage_start >= 10

                poll_until(
                    fn=running_during_outage,
                    until=bool,
                    retries=10,
                    delay=2,
                    description="VM remains running while fulfillment is unavailable",
                    resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
                    resource_id=vm_name,
                )
                virtctl_args = ["virtctl"]
                if k8s_virt_client.kubeconfig:
                    virtctl_args.extend(["--kubeconfig", k8s_virt_client.kubeconfig])
                if k8s_virt_client.as_system_admin:
                    virtctl_args.extend(["--as", "system:admin"])
                run(*virtctl_args, "-n", vm_ns, "stop", vm_name)

                def stopped() -> bool:
                    vm = k8s_virt_client.get_json(resource="virtualmachine", name=vm_name, namespace=vm_ns)
                    vmi = run(
                        *k8s_virt_client.base_args(),
                        "-n",
                        vm_ns,
                        "get",
                        "vmi",
                        vm_name,
                        "--ignore-not-found",
                        "-o",
                        "name",
                    )
                    return (
                        vm.get("status", {}).get("printableStatus") == "Stopped"
                        and not vm.get("status", {}).get("ready", False)
                        and not vmi
                    )

                poll_until(
                    fn=stopped,
                    until=bool,
                    retries=90,
                    delay=5,
                    description=f"VM {vm_name} stopped and VMI absent",
                    resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
                    resource_id=vm_name,
                )
                poll_until(
                    fn=vm_statuses,
                    until=lambda statuses: "Stopped" in statuses,
                    retries=30,
                    delay=1,
                    description=f"VM {vm_name} stopped watch observation",
                    resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
                    resource_id=vm_name,
                )
                start = time.monotonic()

                def verify_vm_watch() -> None:
                    statuses = vm_statuses()
                    if "Stopped" not in statuses or any(
                        value != "Stopped" for value in statuses[statuses.index("Stopped") :]
                    ):
                        raise AssertionError("INCONCLUSIVE: VM changed state after stop confirmation; inspect VM watch")

                def stopped_for_three_minutes() -> bool:
                    if not stopped() or not all(_ready_replicas(k8s_hub_client, name, 0) for name in _DEPLOYMENTS):
                        raise AssertionError("INCONCLUSIVE: VM restarted or fulfillment recovered during outage")
                    phases()
                    verify_vm_watch()
                    snapshots.capture()
                    return time.monotonic() - start >= 180

                poll_until(
                    fn=stopped_for_three_minutes,
                    until=bool,
                    retries=30,
                    delay=10,
                    description="VM remains stopped during fulfillment outage for three minutes",
                    resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
                    resource_id=vm_name,
                )
            poll_until(
                fn=lambda: grpc.get_compute_instance(ci_id=vm_id),
                until=bool,
                retries=90,
                delay=5,
                retry_on_error=True,
                description="fulfillment API recovery",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
            )
            recovery_confirmed = True
            after_clocks = _clock_samples(k8s_hub_client)
            (tmp_path / "clock-samples.json").write_text(
                json.dumps({"before": before_clocks, "after": after_clocks}, indent=2)
            )
            if any(a["uid"] != b["uid"] for a, b in zip(before_clocks, after_clocks, strict=True)):
                raise RuntimeError("INCONCLUSIVE: a cluster clock source changed during the test")
            low = min(s["offset_min_ns"] for s in before_clocks + after_clocks)
            high = max(s["offset_max_ns"] for s in before_clocks + after_clocks)
            if high - low > 2_000_000_000:
                raise RuntimeError(
                    f"INCONCLUSIVE: cluster clocks differed or moved by up to {(high - low) / 1e9:.3f} seconds"
                )
            if not stopped():
                raise AssertionError("INCONCLUSIVE: VM restarted after fulfillment recovery")
            verify_vm_watch()
            stamps = poll_until(
                fn=phases,
                until=lambda value: "Stopped" in value,
                retries=60,
                delay=2,
                description="independent STOPPED observation",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=ci_name,
            )
            if "Stopping" not in stamps:
                raise RuntimeError("INCONCLUSIVE: independent watch missed STOPPING")
            (tmp_path / "lifecycle.json").write_text(json.dumps(stamps, indent=2))
            stopping = parse_time(stamps["Stopping"])
            previous: set[str] | None = None
            unchanged_since = time.monotonic()

            def events_stable() -> bool:
                nonlocal previous, unchanged_since
                phases()  # Fail if the independent watch disconnected before evidence settled.
                verify_vm_watch()
                snapshots.capture()
                current = {
                    event_id
                    for event_id, event in snapshots.events.items()
                    if event.get("data", {}).get("resource_id") == vm_id or event.get("osacresourceid") == vm_id
                }
                if current != previous:
                    previous, unchanged_since = current, time.monotonic()
                return bool(current) and time.monotonic() - unchanged_since > 150

            poll_until(
                fn=events_stable,
                until=bool,
                retries=90,
                delay=10,
                description="VM usage events stable after recovery",
                resource_kind=WaitResourceKind.HEARTBEAT,
                resource_id=vm_id,
            )
        _validate(
            list(snapshots.events.values()),
            vm_id=vm_id,
            tenant=jwt_tenant,
            running=running,
            stopping=stopping,
            expected_dimensions=expected_dimensions,
            type_at=type_at,
            expected_type=cli.default_instance_type,
            clock_tolerance=timedelta(seconds=1 + (high - low) / 1_000_000_000),
        )
        _record_partial_result(request.node, tmp_path)
        pytest.skip(
            "PARTIAL PASS: operator interval checks passed; INCONCLUSIVE: exact physical stop time is not observed. "
            f"Evidence: {tmp_path}"
        )
    except Exception as exc:
        raise AssertionError(f"{exc}. Evidence: {tmp_path}") from exc
