from __future__ import annotations

import contextlib
import itertools
import json
import logging
import re
import time
import urllib.error
from collections.abc import Callable, Collection
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from http.client import RemoteDisconnected
from pathlib import Path
from typing import Any
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from tests.e2e.core import flight_recorder
from tests.e2e.core.failure_snapshot import (
    HELM_RELEASE,
    SourceFn,
    Window,
    metering_fullname,
    record_error,
    write_json,
    write_text,
)
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import StuckState, poll_until, run, timeout_context
from tests.e2e.core.wait_kinds import WaitResourceKind

logger = logging.getLogger(__name__)

HEARTBEAT_TYPE = "osac.resource.heartbeat.v2"
BILLING_ACCOUNT_FIELD = "external_billing_account_id"

# The resource types the metering engine bills, in the shape heartbeats carry.
HEARTBEAT_RESOURCE_TYPES = (
    "compute_instance",
    "cluster_order",
    "bare_metal_instance",
    "external_ip",
    "nat_gateway",
    "volume",
)

# Every meter sends these dimensions; a meter's own dimensions ride along.
# Project is an identity field a resource carries only when it was created
# inside one: expect_no_project() asserts that absence for a project-less
# resource instead of skipping the check.
COMMON_DIMENSIONS = ("deployment", "tenant", "meter_type")

# Dimensions that legitimately land after RUNNING: the operator reports the running
# instance type 15-20 s after the state, so a compute heartbeat that predates the fact
# bills on a dimensionless meter and a later heartbeat corrects it onto the typed one.
# Such a dimension is required only from the first heartbeat that carries it:
# heartbeats before that pass validation; heartbeats after it must carry it.
LATE_DIMENSIONS: dict[str, tuple[str, ...]] = {"compute_instance": ("instance_type",)}

_QUANTITY_RE = re.compile(r"^-?\d+\.\d{6}$")

# Net usage past a moment is a proportional overlap, and the division can
# leave a rounding tail smaller than this without being real billing.
_NET_USAGE_TOLERANCE = Decimal("0.000001")


def billing_account_id(event: dict[str, Any]) -> str | None:
    """The heartbeat's external billing account, or None when the field is omitted.

    The round copies the latest non-empty tenant fact onto new heartbeats and
    leaves already published ones unchanged. Absence is a missing or empty JSON
    key, never a billing meter of its own.
    """
    value = event.get("data", {}).get(BILLING_ACCOUNT_FIELD)
    if value is None or value == "":
        return None
    return str(value)


def parse_time(s: str) -> datetime:
    """Parse an RFC3339 timestamp, accepting the ``Z`` suffix event payloads use."""
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    return datetime.fromisoformat(s)


# The CR stamps the API server writes and the meter's interval boundaries both
# carry whole seconds, but they come from different clocks: comparisons between
# the two allow one second of cross-clock truncation.
CR_STAMP_TOLERANCE = timedelta(seconds=1)

# Release observations are taken on the test runner's clock after the resource
# is confirmed gone, so they include polling delay and cross-clock skew. Allow
# two minutes before calling a later billing end an overrun.
RELEASE_STAMP_TOLERANCE = timedelta(minutes=2)


def usage_interval(event: dict[str, Any]) -> tuple[datetime, datetime, Decimal]:
    """A heartbeat's usage interval and its quantity."""
    usage = event["data"]["usage"]
    return parse_time(usage["from"]), parse_time(usage["to"]), Decimal(usage["quantity"])


def interval_seconds(start: datetime, end: datetime) -> Decimal:
    """The exact interval length in seconds, without a float round-trip.

    Partial intervals carry quantities like ``37.000000``; ``total_seconds()``
    goes via a binary float and can differ from the exact decimal.
    """
    delta = end - start
    micros = (delta.days * 86400 + delta.seconds) * 1_000_000 + delta.microseconds
    return Decimal(micros) / Decimal(1_000_000)


def net_intervals(events: list[dict[str, Any]]) -> list[tuple[datetime, datetime, Decimal]]:
    """Collapse signed heartbeats into the intervals the meter actually bills.

    Each heartbeat bills its quantity over its usage interval and a negative
    correction cancels the overlap, so a canceled tail disappears from the net
    instead of showing up as a gap or an overlap between raw intervals.
    Return the contiguous net-billed intervals with their net quantity.
    """
    rates = [
        (start, end, quantity / interval_seconds(start, end))
        for start, end, quantity in (usage_interval(event) for event in events)
    ]
    boundaries = sorted({moment for start, end, _ in rates for moment in (start, end)})
    intervals: list[tuple[datetime, datetime, Decimal]] = []
    for start, end in itertools.pairwise(boundaries):
        rate = sum(r for r_start, r_end, r in rates if r_start <= start and r_end >= end)
        if rate <= 0:
            continue
        quantity = rate * interval_seconds(start, end)
        if intervals and intervals[-1][1] == start:
            previous_start, _, previous_quantity = intervals[-1]
            intervals[-1] = (previous_start, end, previous_quantity + quantity)
        else:
            intervals.append((start, end, quantity))
    return intervals


def assert_contiguous_exact_seconds(events: list[dict[str, Any]], meter: str) -> None:
    """Every heartbeat bills exactly its interval; consecutive intervals touch."""
    assert events, f"no typed {meter} heartbeats to assert arithmetic on"
    for event in events:
        start, end, quantity = usage_interval(event)
        assert quantity == interval_seconds(start, end), (
            f"{meter} quantity {quantity} is not the exact length of its interval ({start}..{end})"
        )
    for previous, following in itertools.pairwise(events):
        previous_end = parse_time(previous["data"]["usage"]["to"])
        following_start = parse_time(following["data"]["usage"]["from"])
        assert following_start == previous_end, (
            f"{meter} billed intervals are not contiguous: {previous_end} then {following_start}"
        )


def delete_recording_timestamp(
    k8s: K8sClient, *, resource: str, cr_name: str, delete: Callable[[], Any], resource_kind: WaitResourceKind
) -> datetime | None:
    """Run `delete` and return the deletion time the API server recorded on the CR.

    The teardown can finish in under a second, so the deletion timestamp is
    read through a watch established before the delete request: the watch
    always delivers the modification that stamps it, where a plain get can
    arrive after the object is already gone. None when the CR never got a
    timestamp.
    """
    deletion_recorded: datetime | None = None
    try:
        with k8s.watch_deletion_timestamp(resource=resource, name=cr_name) as deletion_stamp:
            with contextlib.suppress(Exception):
                delete()
            with contextlib.suppress(Exception):
                deletion_recorded = parse_time(
                    poll_until(
                        fn=deletion_stamp,
                        until=lambda stamp: bool(stamp),
                        retries=30,
                        delay=2,
                        description=f"deletion timestamp of {cr_name}",
                        resource_kind=resource_kind,
                        resource_id=cr_name,
                    )
                )
    except Exception:
        # A watch that never started must not leak the resource: the delete
        # above never ran, so issue it now, then fail loudly.
        with contextlib.suppress(Exception):
            delete()
        raise
    return deletion_recorded


def assert_dimension_sets_disjoint(events: list[dict[str, Any]], label: str) -> None:
    """No two billing dimension sets of one resource bill the same span.

    Compares net intervals, not raw spans: a round that ran before a transition
    was folded bills the old value past it, and a correction cancels only the
    tail, so the raw spans overlap on correct billing.
    """
    by_dimensions: dict[tuple[tuple[str, str], ...], list[dict[str, Any]]] = {}
    for event in events:
        by_dimensions.setdefault(dimension_key(event), []).append(event)
    dimension_sets = [net_intervals(group) for group in by_dimensions.values()]
    for first, second in itertools.combinations(dimension_sets, 2):
        for first_start, first_end, _ in first:
            for second_start, second_end, _ in second:
                overlaps = first_start < second_end and second_start < first_end
                assert not overlaps, (
                    f"two dimension sets of {label} billed the same span: "
                    f"{first_start}..{first_end} overlaps {second_start}..{second_end}"
                )


def assert_exact_contiguous_life(
    events: list[dict[str, Any]], *, multiplier: Decimal, deletion: datetime, label: str
) -> None:
    """One resource's billed life is exact, contiguous, and reaches the deletion.

    Every net interval bills exactly ``multiplier`` per second of its length
    (for a volume the multiplier is its size in GiB, for allocation and
    consumption meters it is one), consecutive intervals touch with no billed
    gap, and the last interval reaches the recorded deletion, so a dropped
    final partial interval or a stale-phase overrun cannot pass.
    """
    net = net_intervals(events)
    assert net, f"no {label} to assert the billed life on"
    for start, end, quantity in net:
        assert quantity == multiplier * interval_seconds(start, end), (
            f"net interval {start}..{end} of {label} bills {quantity}, not {multiplier} per second of its exact length"
        )
    for (_, previous_end, _), (start, _, _) in itertools.pairwise(net):
        assert start == previous_end, f"billed intervals of {label} are not contiguous: {previous_end} then {start}"
    assert net[-1][1] >= deletion - CR_STAMP_TOLERANCE, (
        f"the final interval of {label} ends at {net[-1][1]}, before the recorded "
        f"deletion at {deletion}: the partial final interval was dropped"
    )


def _matches(event: dict[str, Any], event_type: str, resource_id: str) -> bool:
    return event.get("type") == event_type and (
        event.get("resource_id") == resource_id
        or event.get("osacresourceid") == resource_id
        or event.get("data", {}).get("resource_id") == resource_id
    )


def _interval_start(event: dict[str, Any]) -> datetime:
    """The start of a heartbeat's usage interval, for ordering a sequence.

    A heartbeat whose interval start is missing or unparsable sorts last; the
    structure validation that follows fails it with the specific assert.
    """
    text = event.get("data", {}).get("usage", {}).get("from") or ""
    try:
        return parse_time(text)
    except ValueError:
        return datetime.max.replace(tzinfo=UTC)


def dimension_key(event: dict[str, Any]) -> tuple[tuple[str, str], ...]:
    """The dimension set a heartbeat bills on, as a comparable key.

    A negative correction reverses the same set it cancels, so the set groups
    a heartbeat with its corrections.
    """
    dimensions = event.get("data", {}).get("billing_dimensions", {})
    return tuple(sorted((name, str(value)) for name, value in dimensions.items()))


def _deduplicate_by_id(events: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Drop repeated CloudEvent IDs, keeping the first copy.

    The relay resends a heartbeat with the same ID after a crash, by design:
    delivery is at-least-once and the provider drops repeats. The echo store
    keeps every copy it consumed, so counting both would report correct
    behavior as over-billing. One copy per ID is what the provider bills.
    """
    seen: set[str] = set()
    unique: list[dict[str, Any]] = []
    for event in events:
        event_id = event.get("id", "")
        if event_id in seen:
            continue
        seen.add(event_id)
        unique.append(event)
    return unique


def _net_usage_by_dimension(events: list[dict[str, Any]]) -> dict[tuple[tuple[str, str], ...], Decimal]:
    """Net signed usage per dimension set: each meter's quantities summed.

    A meter whose net is zero is reversed history: it was billed and taken
    back, as when a dimensionless early heartbeat is reversed onto the typed
    meter that replaces it. Events whose quantity does not parse are skipped;
    structure validation reports them with its specific assert.
    """
    nets: dict[tuple[tuple[str, str], ...], Decimal] = {}
    for event in events:
        try:
            quantity = Decimal(event["data"]["usage"]["quantity"])
        except (KeyError, ValueError, ArithmeticError):
            continue
        key = dimension_key(event)
        nets[key] = nets.get(key, Decimal(0)) + quantity
    return nets


def net_usage_past_by_dimension(
    events: list[dict[str, Any]], *, past: datetime
) -> dict[tuple[tuple[str, str], ...], Decimal]:
    """Net billed usage past a moment, per dimension set.

    Each heartbeat bills its quantity over its usage interval, and a negative
    correction cancels the part of an earlier heartbeat past the moment, so
    the net collapses corrections and reversals: a full interval that
    overruns a stop followed by its negative correction nets to zero.
    """
    nets: dict[tuple[tuple[str, str], ...], Decimal] = {}
    for event in events:
        try:
            start = parse_time(event["data"]["usage"]["from"])
            end = parse_time(event["data"]["usage"]["to"])
            quantity = Decimal(event["data"]["usage"]["quantity"])
        except (KeyError, ValueError, ArithmeticError):
            continue
        if end <= past:
            continue
        # The quantity accrues over the interval, so the part past the moment
        # counts in the interval's proportion.
        overlap = interval_seconds(max(start, past), end)
        length = interval_seconds(start, end)
        key = dimension_key(event)
        nets[key] = nets.get(key, Decimal(0)) + quantity * overlap / length
    return nets


# The metering metrics a billing failure needs: how far each round got, what it failed on and what it skipped.
METERING_METRICS = (
    "osac_metering_round_last_time_seconds",
    "osac_metering_round_failures_total",
    "osac_metering_events_skipped_total",
    "osac_metering_outbox_depth",
)


def id_key(kind: WaitResourceKind | None) -> str:
    """The failure-ids key for a resource kind, in snake case: ComputeInstance is compute_instance."""
    if kind is None:
        return "resource"
    text = re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", str(kind))
    return re.sub(r"([A-Z]+)([A-Z][a-z])", r"\1_\2", text).lower()


def _heartbeat_summary(event: dict[str, Any]) -> dict[str, Any]:
    """The fields a billing failure needs from one heartbeat: its interval, quantity, meter and sign."""
    data = event.get("data", {})
    usage = data.get("usage", {})
    quantity = str(usage.get("quantity", ""))
    return {
        "from": usage.get("from", ""),
        "to": usage.get("to", ""),
        "quantity": quantity,
        "meter": data.get("meter", ""),
        "correction": quantity.startswith("-"),
    }


def _metering_metrics(directory: Path, window: Window, k8s: K8sClient, namespace: str, release: str) -> None:
    """The metering metric lines, read through the metering service's proxy; a missing service is recorded."""
    path = f"/api/v1/namespaces/{namespace}/services/{metering_fullname(release)}:metrics/proxy/metrics"
    try:
        text = run(*k8s.base_args(), "get", "--raw", path, timeout=window.timeout())
    except Exception as exc:
        record_error(directory, "metering-metrics", f"{type(exc).__name__}: {exc}")
        return
    lines = [line for line in text.splitlines() if line.startswith(METERING_METRICS)]
    write_text(directory, "metering-metrics.txt", "\n".join(lines) + "\n")


def metering_source(
    collector: MeteringCollector, k8s: K8sClient, namespace: str, release: str = HELM_RELEASE
) -> SourceFn:
    """Heartbeats, net intervals and metering metrics for the resources in a billing failure's IDs."""

    def source(directory: Path, window: Window) -> None:
        for key, resource_id in sorted(window.ids.items()):
            try:
                events = sorted(collector.get_all_events(HEARTBEAT_TYPE, resource_id), key=_interval_start)
            except Exception as exc:
                record_error(directory, f"metering:{resource_id}", f"{type(exc).__name__}: {exc}")
                continue
            net = {
                meter: [
                    {"from": start.isoformat(), "to": end.isoformat(), "quantity": str(quantity)}
                    for start, end, quantity in intervals
                ]
                for meter, intervals in _net_by_meter(events).items()
            }
            heartbeats = [_heartbeat_summary(event) for event in events]
            write_json(directory, f"metering-{key}-{resource_id}.json", {"heartbeats": heartbeats, "net": net})
        _metering_metrics(directory, window, k8s, namespace, release)

    return source


@dataclass
class ExpectedEvent:
    event_type: str
    resource_id: str
    resource_kind: WaitResourceKind
    timeout: int = 60


def _net_by_meter(events: list[dict[str, Any]]) -> dict[str, list[tuple[datetime, datetime, Decimal]]]:
    """Each meter's net billed intervals, keyed by meter name; a meter with no net usage is left out."""
    meters: dict[str, list[dict[str, Any]]] = {}
    for event in events:
        meters.setdefault(event.get("data", {}).get("meter", ""), []).append(event)
    intervals: dict[str, list[tuple[datetime, datetime, Decimal]]] = {}
    for meter, meter_events in meters.items():
        if net := net_intervals(meter_events):
            intervals[meter] = net
    return intervals


class MeteringCollector:
    """Collects heartbeat CloudEvents from the metering test adapter HTTP API and verifies
    expectations.

    The test adapter runs inside the Kubernetes cluster, reads every tenant's
    heartbeat topic, and exposes
    ``GET /events?type={event_type}&resource_id={resource_id}&since={RFC3339}``
    which returns a JSON array of CloudEvents.

    Metering sends one event type, ``osac.resource.heartbeat.v2``: a quantity of
    usage over an interval, positive or negative, on the resource's heartbeat
    topic. Lifecycle and correction events do not exist; a state change shows up
    as the next heartbeat's dimensions or as a negative correction.

    Usage in tests::

        metering.expect("osac.resource.heartbeat.v2", resource_id=uuid, resource_kind=WaitResourceKind.COMPUTE_INSTANCE)
        # ... test actions ...
        # metering.verify() runs automatically on fixture teardown
    """

    def __init__(self, *, base_url: str) -> None:
        self._base_url = base_url.rstrip("/")
        self._expectations: list[ExpectedEvent] = []
        self._matched: set[str] = set()
        self._verified: dict[tuple[str, str], dict[str, Any]] = {}
        self._expect_no_project = False
        self._expected_tenant: str | None = None

    def start(self) -> None:
        """Initialize collection without comparing clocks across runner and pod."""

    def stop(self) -> None:
        """No-op -- no background resources to clean up."""

    def expect_no_project(self) -> MeteringCollector:
        """Require the project dimension to be absent.

        A resource created without a project sends none, because the engine
        emits only the facts a resource carries: a heartbeat that names one
        anyway is misattributed, so validation fails instead of skipping the
        project check.
        """
        self._expect_no_project = True
        return self

    def with_tenant(self, tenant: str) -> MeteringCollector:
        """Require every heartbeat to name this tenant.

        The echo adapter aggregates every tenant's topics, so presence alone
        cannot catch an event published to the wrong tenant's topic: only the
        value can.
        """
        self._expected_tenant = tenant
        return self

    def expect(self, event_type: str, resource_id: str, *, resource_kind: WaitResourceKind, timeout: int = 60) -> None:
        if event_type != HEARTBEAT_TYPE:
            raise ValueError(
                f"metering sends only {HEARTBEAT_TYPE}; lifecycle and correction "
                f"events do not exist, got {event_type!r}"
            )
        self._expectations.append(
            ExpectedEvent(event_type=event_type, resource_id=resource_id, resource_kind=resource_kind, timeout=timeout)
        )

    def verify(self) -> None:
        if not self._expectations:
            if not self._verified:
                logger.warning("verify() called with no expectations — did you forget to call expect()?")
            return
        for exp in self._expectations:
            event = self._poll_for_event(exp)
            self._validate_resource_events(exp)
            self._verified[(exp.event_type, exp.resource_id)] = event
        self._expectations.clear()

    def _validate_resource_events(self, expected: ExpectedEvent) -> None:
        """Validate every captured heartbeat of the resource, in interval order.

        verify() runs at teardown over everything captured, which includes the
        early heartbeats of a resource whose late dimensions have not landed
        yet; a late dimension is required only from the first heartbeat that
        carries it (see LATE_DIMENSIONS).
        """
        events = [
            ev
            for ev in self._fetch_events(expected.event_type, expected.resource_id)
            if _matches(ev, expected.event_type, expected.resource_id)
        ]
        events.sort(key=_interval_start)
        # Reversed history: a meter whose quantities net to zero was billed and
        # taken back, so no late dimension is demanded of it. Tied interval
        # starts order events by fetch order, and a typed replacement can be
        # returned before the untyped history it reverses.
        reversed_meters = {key for key, net in _net_usage_by_dimension(events).items() if net == 0}
        carried: set[str] = set()
        for event in events:
            dimensions = event.get("data", {}).get("billing_dimensions", {})
            carried.update(
                dimension
                for dimension in LATE_DIMENSIONS.get(event.get("osacresourcetype", ""), ())
                if dimensions.get(dimension)
            )
            late_required = carried
            if dimension_key(event) in reversed_meters:
                late_required = set()
            self._validate_structure(
                event,
                expected.resource_id,
                late_required=late_required,
                expect_no_project=self._expect_no_project,
                expected_tenant=self._expected_tenant,
            )

    def verify_event(self, event: dict[str, Any], *, resource_id: str) -> None:
        """Validate one event's envelope and dimension set.

        Use where the first heartbeat of a resource legitimately lacks a
        dimension that lands later, such as the running instance type, which
        the operator reports 15-20 s after RUNNING: wait for the event that
        carries the dimension, then verify that one, instead of verify(),
        which polls for and validates the first match. The event given here is
        validated with every late dimension required, so passing it an early
        heartbeat that predates the fact fails.
        """
        late = LATE_DIMENSIONS.get(event.get("osacresourcetype", ""), ())
        self._validate_structure(
            event,
            resource_id,
            late_required=set(late),
            expect_no_project=self._expect_no_project,
            expected_tenant=self._expected_tenant,
        )
        if event_id := event.get("id", ""):
            self._matched.add(event_id)
        self._verified[(HEARTBEAT_TYPE, resource_id)] = event

    def get_event(
        self, event_type: str, resource_id: str, *, resource_kind: WaitResourceKind, timeout: int = 60
    ) -> dict[str, Any]:
        """Return a verified event, or poll for one if not yet verified."""
        key = (event_type, resource_id)
        if key in self._verified:
            return self._verified[key]
        exp = ExpectedEvent(
            event_type=event_type, resource_id=resource_id, resource_kind=resource_kind, timeout=timeout
        )
        return self._poll_for_event(exp)

    def assert_no_events(self, event_type: str, resource_id: str, *, since: str, within: int = 60) -> None:
        """Assert that no net usage of the given type bills past ``since`` for the resource.

        A round that runs before a halt is folded still sends a full interval
        past the halt, and the negative correction that follows cancels it, so
        the check is on net usage per dimension set: the resource bills past
        the halt exactly when a meter's net usage past it is not zero.

        The window is polled, not slept through: a late round whose correction
        lands after one final fetch would otherwise pass, and a round that
        overruns the window would be missed entirely. A disconnected read can
        be retried before the deadline, but success requires a read that
        completes at or after it.
        """
        since_dt = parse_time(since)
        deadline = time.monotonic() + within
        while True:
            try:
                events = self._fetch_events(event_type, resource_id)
            except RemoteDisconnected as exc:
                if time.monotonic() >= deadline:
                    raise TimeoutError(
                        f"Could not verify no {event_type} events for {resource_id} billing past {since}: "
                        f"metering event read failed at the {within}s deadline: {exc}"
                    ) from exc
            else:
                sampled_at = time.monotonic()
                matching = [ev for ev in events if _matches(ev, event_type, resource_id)]
                nets = net_usage_past_by_dimension(matching, past=since_dt)
                if any(abs(net) > _NET_USAGE_TOLERANCE for net in nets.values()):
                    raise AssertionError(
                        f"Expected no {event_type} events for {resource_id} billing past {since}, "
                        f"but net usage past it is {nets}"
                    )
                if sampled_at >= deadline:
                    return
            time.sleep(min(5, max(1, deadline - time.monotonic())))

    def get_all_events(self, event_type: str, resource_id: str) -> list[dict[str, Any]]:
        """Return all events matching type and resource_id (for N+1 count assertions)."""
        return self._fetch_events(event_type, resource_id)

    def typed_heartbeats(self, resource_id: str, *, dimension: str, meter: str | None = None) -> list[dict[str, Any]]:
        """The heartbeats that carry a billing dimension, in interval order.

        A resource's first heartbeats can legitimately lack a dimension that
        lands later (the running instance type, the storage tier), so exact
        billing assertions read only the heartbeats that carry it. A meter
        name narrows a multi-meter resource such as a bare-metal instance.
        """
        typed = [
            event
            for event in self.get_all_events(HEARTBEAT_TYPE, resource_id)
            if event.get("data", {}).get("billing_dimensions", {}).get(dimension)
            and (meter is None or event.get("data", {}).get("meter") == meter)
        ]
        typed.sort(key=_interval_start)
        return typed

    def wait_for_billing_end(
        self,
        resource_id: str,
        *,
        deletion: datetime,
        late_meters: Collection[str] = (),
        quiet: int = 150,
        timeout: int = 600,
        resource_kind: WaitResourceKind | None = None,
        context: Callable[[], str] | None = None,
    ) -> datetime:
        """The end of the resource's billed life: the latest net interval end
        across its meters, read only once every meter reaches the recorded
        deletion and the heartbeat stream has gone quiet for longer than one
        round.

        The end must reach the deletion because a round skips its tick while
        the fold lags the event topic, so the final partial piece can land
        two or more round intervals after the deletion. The quiet window is
        still needed because a round that ticks before the fold consumes the
        deletion sends a full interval past it and the negative correction
        that follows lands in a later round: an end read before the
        correction lands reads as billing past the anchor. The whole net
        interval state, not just the latest end, must be unchanged for the
        quiet window, because a correction can change billed usage inside
        the life without moving the end. Each meter's last end must sit
        within the clock tolerance of the deletion: a final interval that
        ends a little early is still the recorded boundary, while a larger
        overrun is an uncorrected overshoot and keeps the wait open. A meter
        named in ``late_meters`` may end after the deletion: BMaaS allocation
        bills the host until it is released, which can follow the CR deletion
        request. Every other meter stays inside the clock tolerance. Each
        meter is tracked separately, so one meter's final piece landing does
        not end the wait for another meter's.

        A timeout raises an E2EFailure of kind METERING_NOT_STOPPED that names the resource by its kind. Its
        message ends with `context()` when given, else with the billing diagnostics of the resource.
        """
        deadline = time.monotonic() + timeout
        latest: dict[str, list[tuple[datetime, datetime, Decimal]]] = {}
        unchanged_since: float | None = None
        while True:
            try:
                intervals = self._latest_net_intervals(resource_id)
            except (OSError, json.JSONDecodeError) as exc:
                now = time.monotonic()
                if now >= deadline:
                    raise self._billing_timeout(
                        f"metering events stayed unreachable until the {timeout}s deadline: {exc}",
                        resource_id,
                        deletion=deletion,
                        resource_kind=resource_kind,
                        context=context,
                    ) from exc
                # A missed observation cannot count toward the quiet window: restart it
                # when the next fetch succeeds.
                unchanged_since = None
                logger.warning("Transient error fetching events during billing-end wait: %s", exc)
                time.sleep(10)
                continue
            now = time.monotonic()
            if intervals != latest or unchanged_since is None:
                latest, unchanged_since = intervals, now
            if (
                latest
                and unchanged_since is not None
                and now - unchanged_since >= quiet
                and all(
                    net[-1][1] >= deletion - CR_STAMP_TOLERANCE
                    and (meter in late_meters or net[-1][1] <= deletion + CR_STAMP_TOLERANCE)
                    for meter, net in latest.items()
                )
            ):
                return max(net[-1][1] for net in latest.values())
            if now >= deadline:
                ends = {meter: net[-1][1] for meter, net in latest.items()}
                raise self._billing_timeout(
                    f"did not reach the deletion at {deletion} and go quiet within {timeout}s: "
                    f"last interval ends {ends}",
                    resource_id,
                    deletion=deletion,
                    resource_kind=resource_kind,
                    context=context,
                )
            time.sleep(10)

    def _billing_timeout(
        self,
        message: str,
        resource_id: str,
        *,
        deletion: datetime,
        resource_kind: WaitResourceKind | None,
        context: Callable[[], str] | None,
    ) -> E2EFailure:
        """The failure for a billing wait that timed out: its kind, the resource's ID, and the timeout context."""
        diagnostics = timeout_context(context or (lambda: self.billing_diagnostics(resource_id, deletion=deletion)))
        text = f"billing of {resource_id} {message}"
        if diagnostics:
            text = f"{text}\n{diagnostics}"
        return E2EFailure(Kind.METERING_NOT_STOPPED, text, ids={id_key(resource_kind): resource_id})

    def billing_diagnostics(self, resource_id: str, *, deletion: datetime) -> str:
        """What a billing wait saw: each meter's net billed intervals, then the worker's recorded timeline."""
        lines = [f"billing diagnostics for {resource_id}, deletion recorded at {deletion.isoformat()}:"]
        try:
            for meter, net in sorted(self._latest_net_intervals(resource_id).items()):
                for start, end, quantity in net:
                    lines.append(f"  net {meter} {start.isoformat()}..{end.isoformat()} quantity {quantity}")
        except (OSError, json.JSONDecodeError) as exc:
            lines.append(f"  heartbeats unavailable: {type(exc).__name__}")
        recorder = flight_recorder.active()
        if recorder is None:
            lines.append("  flight recorder: not running")
        else:
            lines.append("  flight recorder timeline (last 40):")
            lines.extend(
                f"    {json.dumps(line, sort_keys=True)}" for line in recorder.timeline({"id": resource_id})[-40:]
            )
        return "\n".join(lines)

    def _latest_net_intervals(self, resource_id: str) -> dict[str, list[tuple[datetime, datetime, Decimal]]]:
        """Each meter's net billed intervals, keyed by meter name.

        The net intervals, not the raw heartbeats or just their latest end,
        are what the billed-life assertions check: a negative correction can
        change billed usage inside the life without moving the latest end,
        and per-meter keys keep one meter's convergence from hiding another
        meter's pending final piece.
        """
        return _net_by_meter(self.get_all_events(HEARTBEAT_TYPE, resource_id))

    def heartbeat_with_dimensions(
        self,
        resource_id: str,
        wanted: dict[str, str],
        *,
        resource_kind: WaitResourceKind,
        after: datetime | None = None,
        timeout: int = 300,
        delay: int = 10,
    ) -> dict[str, Any]:
        """Return the first heartbeat of the resource whose dimensions match, waiting for one.

        ``wanted`` maps billing-dimension names to the values the heartbeat must
        carry. ``after`` bounds the search: only heartbeats whose usage interval
        starts at or after that moment match, so a check that follows an event
        cannot be satisfied by a heartbeat from before it.
        """
        last_disconnect: RemoteDisconnected | None = None

        def find() -> dict[str, Any] | None:
            nonlocal last_disconnect
            try:
                events = self.get_all_events(HEARTBEAT_TYPE, resource_id)
            except RemoteDisconnected as exc:
                last_disconnect = exc
                return None
            last_disconnect = None
            for event in events:
                dimensions = event.get("data", {}).get("billing_dimensions", {})
                if not all(dimensions.get(key) == value for key, value in wanted.items()):
                    continue
                if after is not None and parse_time(event["data"]["usage"]["from"]) < after:
                    continue
                return event
            return None

        try:
            return poll_until(
                fn=find,
                until=lambda event: event is not None,
                retries=timeout // delay,
                delay=delay,
                description=f"heartbeat of {resource_id} with dimensions {wanted}",
                resource_kind=resource_kind,
                resource_id=resource_id,
            )
        except StuckState as exc:
            if last_disconnect is not None:
                raise StuckState(
                    exc.description, exc.last_value, exc.elapsed_s, f"RemoteDisconnected: {last_disconnect}"
                ) from last_disconnect
            raise

    def _fetch_events(self, event_type: str, resource_id: str) -> list[dict[str, Any]]:
        # Resource IDs are unique per test resource. Avoid filtering by a
        # runner-side timestamp because the echo adapter uses pod time.
        params = urlencode({"type": event_type, "resource_id": resource_id})
        url = f"{self._base_url}/events?{params}"
        last_exc: OSError | None = None
        for attempt in range(3):
            try:
                req = Request(url)
                with urlopen(req, timeout=10) as resp:
                    events = json.loads(resp.read().decode("utf-8"))
                    return _deduplicate_by_id(events)
            except (urllib.error.URLError, OSError) as exc:
                last_exc = exc
                logger.warning("Transient HTTP error fetching events (attempt %d/3): %s", attempt + 1, exc)
                time.sleep(2)
        raise last_exc  # type: ignore[misc]

    def _poll_for_event(self, expected: ExpectedEvent) -> dict[str, Any]:
        result: list[dict[str, Any]] = []

        def find() -> bool:
            try:
                events = self._fetch_events(expected.event_type, expected.resource_id)
            except (urllib.error.URLError, json.JSONDecodeError, OSError) as exc:
                logger.warning("Transient error fetching metering events, will retry: %s", exc)
                return False
            for ev in events:
                ev_id = ev.get("id", "")
                if ev_id and ev_id in self._matched:
                    continue
                if _matches(ev, expected.event_type, expected.resource_id):
                    if ev_id:
                        self._matched.add(ev_id)
                    result.append(ev)
                    return True
            return False

        poll_until(
            fn=find,
            until=lambda found: found is True,
            retries=expected.timeout // 2,
            delay=2,
            description=f"metering event type={expected.event_type} resource_id={expected.resource_id}",
            resource_kind=expected.resource_kind,
            resource_id=expected.resource_id,
        )
        return result[0]

    @staticmethod
    def _validate_structure(
        event: dict[str, Any],
        resource_id: str,
        *,
        late_required: set[str] | None = None,
        expect_no_project: bool = False,
        expected_tenant: str | None = None,
    ) -> None:
        late_required = late_required or set()
        assert event.get("specversion") == "1.0", f"Wrong specversion: {event.get('specversion')}"
        assert event.get("type") == HEARTBEAT_TYPE, f"Wrong type: {event.get('type')}"
        assert event.get("source") == "osac-metering", f"Wrong source: {event.get('source')}"
        assert event.get("id"), "Missing event id"
        assert event.get("time"), "Missing event time"
        assert event.get("osacresourceid") == resource_id, f"Wrong osacresourceid: {event.get('osacresourceid')}"
        assert event.get("osacresourcetype") in HEARTBEAT_RESOURCE_TYPES, (
            f"Wrong osacresourcetype: {event.get('osacresourcetype')}"
        )
        assert event.get("osactenant"), "Missing osactenant"

        data = event.get("data", {})
        assert data.get("resource_id") == resource_id, f"Wrong resource_id in data: {data.get('resource_id')}"
        assert data.get("resource_type") == event.get("osacresourcetype"), (
            f"Mismatched resource types: {data.get('resource_type')!r} != {event.get('osacresourcetype')!r}"
        )
        assert data.get("tenant_id"), "Missing tenant_id in data"
        if expected_tenant is not None:
            assert data.get("tenant_id") == expected_tenant, (
                f"Heartbeat names tenant {data.get('tenant_id')!r}, want {expected_tenant!r}: "
                "the event may be published to the wrong tenant's topic"
            )
        assert data.get("meter"), "Missing meter in data"
        assert data.get("component"), "Missing component in data"
        assert data.get("heartbeat_time"), "Missing heartbeat_time in data"
        assert data.get("rules_revision"), "Missing rules_revision in data"
        parse_time(data["heartbeat_time"])

        usage = data.get("usage", {})
        assert usage.get("semantics") == "interval", f"Wrong usage semantics: {usage.get('semantics')}"
        assert usage.get("unit"), "Missing usage unit"
        assert usage.get("precision") == "second", f"Wrong usage precision: {usage.get('precision')}"
        assert usage.get("from") and usage.get("to"), "Missing usage interval"
        from_dt = parse_time(usage["from"])
        to_dt = parse_time(usage["to"])
        assert from_dt < to_dt, f"Usage interval is not forward: {usage['from']}..{usage['to']}"
        assert parse_time(event["time"]) == from_dt, "CloudEvent time must be the interval's start"
        assert _QUANTITY_RE.match(usage.get("quantity", "")), (
            f"Quantity is not exact fixed-point text: {usage.get('quantity')!r}"
        )

        bd = data.get("billing_dimensions", {})
        for dimension in COMMON_DIMENSIONS:
            assert bd.get(dimension), f"Missing {dimension} in billing_dimensions"
        if expect_no_project:
            assert not bd.get("project"), f"Unexpected project in billing_dimensions: {bd.get('project')!r}"
        else:
            assert bd.get("project"), "Missing project in billing_dimensions"
        for dimension in LATE_DIMENSIONS.get(event["osacresourcetype"], ()):
            if dimension in late_required:
                assert bd.get(dimension), f"Missing or empty {dimension} in billing_dimensions"
        validator = _DIMENSION_VALIDATORS.get(event["osacresourcetype"])
        if validator is not None:
            validator(bd)


def _validate_compute_dimensions(bd: dict[str, Any]) -> None:
    # instance_type is not checked here: it lands 15-20 s after RUNNING, so the
    # collector enforces it as a late dimension, from the first heartbeat that
    # carries it onward.
    assert bd.get("image"), "Missing or empty image in billing_dimensions"
    assert bd.get("boot_disk_size_gib"), "Missing or empty boot_disk_size_gib in billing_dimensions"


def _validate_cluster_dimensions(bd: dict[str, Any]) -> None:
    assert bd.get("template"), "Missing or empty template in billing_dimensions"
    assert bd.get("version"), "Missing or empty version in billing_dimensions"


def _validate_bare_metal_dimensions(bd: dict[str, Any]) -> None:
    assert bd.get("instance_type"), "Missing or empty instance_type in billing_dimensions"


def _validate_volume_dimensions(bd: dict[str, Any]) -> None:
    assert bd.get("storage_tier"), "Missing or empty storage_tier in billing_dimensions"


def _validate_external_ip_dimensions(bd: dict[str, Any]) -> None:
    assert bd.get("pool"), "Missing or empty pool in billing_dimensions"
    assert bd.get("ip_family") in ("ipv4", "ipv6"), f"Wrong ip_family: {bd.get('ip_family')!r}"
    assert isinstance(bd.get("attached"), bool) or bd.get("attached") in ("true", "false"), (
        f"attached should be boolean, got {bd.get('attached')!r}"
    )
    if bd.get("attached") in (True, "true"):
        assert bd.get("attribution"), "Missing attribution for an attached ExternalIP"


def _validate_nat_gateway_dimensions(bd: dict[str, Any]) -> None:
    assert bd.get("virtual_network"), "Missing or empty virtual_network in billing_dimensions"
    assert bd.get("external_ip"), "Missing or empty external_ip in billing_dimensions"


_DIMENSION_VALIDATORS = {
    "compute_instance": _validate_compute_dimensions,
    "cluster_order": _validate_cluster_dimensions,
    "bare_metal_instance": _validate_bare_metal_dimensions,
    "volume": _validate_volume_dimensions,
    "external_ip": _validate_external_ip_dimensions,
    "nat_gateway": _validate_nat_gateway_dimensions,
}
