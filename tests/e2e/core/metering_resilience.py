"""Compare observed usage with a VM's independently recorded running spans."""

from __future__ import annotations

import itertools
import re
from datetime import datetime, timedelta
from decimal import Decimal
from typing import Any

from tests.e2e.core.metering import dimension_key, interval_seconds, usage_interval

# Both published schemas carry the usage and dimension fields this test checks.
SUPPORTED_HEARTBEAT_TYPES = frozenset({"osac.resource.heartbeat.v1", "osac.resource.heartbeat.v2"})


class UnsupportedHeartbeatType(ValueError):
    """A VM heartbeat names a schema this test does not validate."""


def validate_heartbeat_type(event: dict[str, Any]) -> str:
    """Accept known event types without changing the captured CloudEvent."""
    event_type = event.get("type")
    if isinstance(event_type, str) and event_type in SUPPORTED_HEARTBEAT_TYPES:
        return event_type
    # Do not put arbitrary event contents in a failure message.
    if not isinstance(event_type, str) or not re.fullmatch(r"osac\.resource\.heartbeat\.v[0-9]{1,9}", event_type):
        event_type = "<invalid or missing>"
    raise UnsupportedHeartbeatType(f"Unsupported heartbeat type {event_type}; supported versions are v1 and v2")


def reconcile_usage(
    records: list[dict[str, Any]],
    applications: list[dict[str, Any]],
    *,
    resource_id: str,
    tenant: str,
    running_spans: list[tuple[datetime, datetime]],
    tolerance: timedelta,
) -> int:
    """Check raw Kafka events, durable billing applications and VM state.

    ``records`` contains one CloudEvent per observed Kafka record, including
    replays. ``applications`` contains one CloudEvent per durable billing
    application, not a deduplicated view. The caller must independently prove
    that both captures are complete. Return the number of Kafka replays.
    """
    if not running_spans or tolerance < timedelta(0):
        raise ValueError("running spans and a nonnegative clock tolerance are required")
    spans = sorted(running_spans)
    if any(start >= end for start, end in spans) or any(
        end > next_start for (_, end), (next_start, _) in itertools.pairwise(spans)
    ):
        raise ValueError("running spans must be nonempty and not overlap")
    if any(end - start <= 2 * tolerance for start, end in spans) or any(
        next_start - end <= 2 * tolerance for (_, end), (next_start, _) in itertools.pairwise(spans)
    ):
        raise ValueError("clock tolerance leaves no verifiable running or stopped interval")

    def belongs(event: dict[str, Any]) -> bool:
        return event.get("osacresourceid") == resource_id or event.get("data", {}).get("resource_id") == resource_id

    observed: dict[str, dict[str, Any]] = {}
    replays = 0
    intervals: list[tuple[datetime, datetime, Decimal, tuple[tuple[str, str], ...]]] = []
    for event in records:
        if not belongs(event):
            continue
        validate_heartbeat_type(event)
        event_id = event.get("id")
        assert isinstance(event_id, str) and event_id, "usage event has no CloudEvent ID"
        if event_id in observed:
            assert observed[event_id] == event, f"replayed event {event_id} has conflicting contents"
            replays += 1
            continue
        data = event.get("data", {})
        assert event.get("source") == "osac-metering", f"unexpected event source for {event_id}"
        assert (
            event.get("osactenant") == data.get("tenant_id") == tenant
            and event.get("osacresourceid") == data.get("resource_id") == resource_id
            and event.get("osacresourcetype") == data.get("resource_type") == "compute_instance"
            and data.get("meter") == data.get("component") == "compute"
        ), f"incorrect identity or meter for {event_id}"
        dimensions = data.get("billing_dimensions", {})
        assert dimensions.get("tenant") == tenant and dimensions.get("meter_type") == "second", (
            f"incorrect billing dimensions for {event_id}"
        )
        usage = data.get("usage", {})
        assert usage.get("unit") == "second" and usage.get("semantics") == "interval", (
            f"incorrect usage unit or semantics for {event_id}"
        )
        start, end, quantity = usage_interval(event)
        assert start < end and abs(quantity) == interval_seconds(start, end), (
            f"incorrect usage interval or quantity for {event_id}"
        )
        intervals.append((start, end, quantity, dimension_key(event)))
        observed[event_id] = event
    assert observed, f"no Kafka usage records for {resource_id}"

    applied: dict[str, dict[str, Any]] = {}
    for event in applications:
        if not belongs(event):
            continue
        validate_heartbeat_type(event)
        event_id = event.get("id")
        assert isinstance(event_id, str) and event_id, "billing application has no event ID"
        assert event_id not in applied, f"billing applied event {event_id} more than once"
        applied[event_id] = event
    assert observed.keys() == applied.keys(), (
        f"billing applications differ from Kafka events: missing={sorted(observed.keys() - applied.keys())}; "
        f"unexpected={sorted(applied.keys() - observed.keys())}"
    )
    for event_id, event in observed.items():
        assert applied[event_id] == event, f"billing application differs from Kafka event {event_id}"

    boundaries = sorted(
        {moment for start, end, _, _ in intervals for moment in (start, end)}
        | {
            moment
            for start, end in spans
            for moment in (start - tolerance, start + tolerance, end - tolerance, end + tolerance)
        }
    )
    for start, end in itertools.pairwise(boundaries):
        rates: dict[tuple[tuple[str, str], ...], Decimal] = {}
        for event_start, event_end, quantity, key in intervals:
            if event_start <= start and end <= event_end:
                rates[key] = rates.get(key, Decimal(0)) + quantity / interval_seconds(event_start, event_end)
        assert all(Decimal(0) <= rate <= Decimal(1) for rate in rates.values()), (
            f"invalid net usage on a billing key during {start}..{end}: {rates}"
        )
        net = sum(rates.values(), Decimal(0))
        assert net <= 1, f"overlapping billed usage during {start}..{end}: {net}"
        definitely_running = any(begin + tolerance <= start and end <= stop - tolerance for begin, stop in spans)
        possibly_running = any(begin - tolerance < end and start < stop + tolerance for begin, stop in spans)
        if definitely_running:
            assert net == 1, f"missing running usage during {start}..{end}: {net}"
        elif not possibly_running:
            assert net == 0, f"usage outside running spans during {start}..{end}: {net}"
    return replays
