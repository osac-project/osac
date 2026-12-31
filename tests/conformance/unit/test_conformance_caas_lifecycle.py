"""Offline regressions for the CaaS lifecycle evidence helpers."""

from __future__ import annotations

import time
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from typing import Any

import pytest

import tests.e2e.caas.sanity.test_cluster_create as caas_lifecycle
from tests.e2e.caas.sanity.test_cluster_create import (
    _assert_ingress_activation_follows_worker_ready,
    _cluster_order_publication_order,
    _first_ready_times,
    _teardown_order,
)


def _node_event(
    event_type: str, name: str, ready: str, transition: str, *, created: str = "2026-12-30T09:00:00Z"
) -> dict[str, Any]:
    return {
        "type": event_type,
        "object": {
            "metadata": {"name": name, "creationTimestamp": created},
            "status": {"conditions": [{"type": "Ready", "status": ready, "lastTransitionTime": transition}]},
        },
    }


def test_first_ready_transition_survives_a_flap() -> None:
    events = [
        _node_event("ADDED", "worker-1", "False", "2026-12-30T10:00:00Z"),
        _node_event("MODIFIED", "worker-1", "True", "2026-12-30T10:01:00Z"),
        _node_event("MODIFIED", "worker-1", "False", "2026-12-30T10:02:00Z"),
        _node_event("MODIFIED", "worker-1", "True", "2026-12-30T10:03:00Z"),
    ]

    assert _first_ready_times(events) == {"worker-1": datetime(2026, 12, 30, 10, 1, tzinfo=UTC)}


def test_first_ready_transition_is_tracked_per_node() -> None:
    events = [
        _node_event("ADDED", "worker-1", "True", "2026-12-30T10:01:00Z"),
        _node_event("ADDED", "worker-2", "True", "2026-12-30T10:02:00Z"),
        _node_event("MODIFIED", "worker-1", "True", "2026-12-30T10:03:00Z"),
    ]

    assert _first_ready_times(events) == {
        "worker-1": datetime(2026, 12, 30, 10, 1, tzinfo=UTC),
        "worker-2": datetime(2026, 12, 30, 10, 2, tzinfo=UTC),
    }


def _cluster_order_event(gate: str | None, phases: list[str]) -> dict[str, Any]:
    conditions = [] if gate is None else [{"type": "ClusterTeardownReady", "status": gate}]
    return {
        "type": "MODIFIED",
        "object": {"status": {"conditions": conditions, "workers": [{"phase": phase} for phase in phases]}},
    }


def test_teardown_order_places_the_gate_before_worker_teardown() -> None:
    events = [
        _cluster_order_event(None, ["Ready"]),
        _cluster_order_event("True", ["Ready"]),
        _cluster_order_event("True", ["Unbinding"]),
    ]

    gate_index, teardown_index = _teardown_order(events)

    assert gate_index == 1
    assert teardown_index == 2


def test_teardown_order_detects_worker_teardown_before_the_gate() -> None:
    events = [
        _cluster_order_event(None, ["Ready"]),
        _cluster_order_event(None, ["Unbinding"]),
        _cluster_order_event("True", ["Unbinding"]),
    ]

    gate_index, teardown_index = _teardown_order(events)

    assert gate_index == 2
    assert teardown_index == 1


def _publication_event(
    *,
    dns_published: bool = False,
    ingress_endpoint: str = "",
    console_url: str = "",
    endpoints_ready: bool = False,
    status_time: str = "",
) -> dict[str, Any]:
    jobs = []
    if dns_published:
        jobs = [{"task": "publish_public_dns_ingress", "manager": "none", "state": "Succeeded"}]
    conditions = [{"type": "EndpointsReady", "status": "True"}] if endpoints_ready else []
    metadata = {}
    if status_time:
        metadata["managedFields"] = [
            {"subresource": "status", "time": status_time, "fieldsV1": {"f:status": {"f:ingressEndpoint": {}}}}
        ]
    return {
        "type": "MODIFIED",
        "object": {
            "metadata": metadata,
            "status": {
                "jobs": jobs,
                "ingressEndpoint": ingress_endpoint,
                "consoleURL": console_url,
                "conditions": conditions,
            },
        },
    }


def test_publication_order_places_dns_before_activation_and_endpoints() -> None:
    events = [
        _publication_event(),
        _publication_event(dns_published=True),
        _publication_event(dns_published=True, ingress_endpoint="192.0.2.10"),
        _publication_event(dns_published=True, ingress_endpoint="192.0.2.10", endpoints_ready=True),
    ]

    assert _cluster_order_publication_order(events) == (1, 2, 3)


def test_publication_order_detects_activation_before_dns() -> None:
    events = [
        _publication_event(),
        _publication_event(ingress_endpoint="192.0.2.10"),
        _publication_event(dns_published=True, ingress_endpoint="192.0.2.10"),
        _publication_event(dns_published=True, ingress_endpoint="192.0.2.10", endpoints_ready=True),
    ]

    dns_index, activation_index, endpoints_index = _cluster_order_publication_order(events)

    assert (dns_index, activation_index, endpoints_index) == (2, 1, 3)
    assert activation_index is not None and dns_index is not None and activation_index < dns_index


def test_publication_order_ignores_unsuccessful_dns_jobs() -> None:
    running = {
        "type": "MODIFIED",
        "object": {"status": {"jobs": [{"task": "publish_public_dns_ingress", "manager": "none", "state": "Running"}]}},
    }
    events = [running, _publication_event(dns_published=True)]

    assert _cluster_order_publication_order(events)[0] == 1


def test_ingress_activation_must_not_precede_the_first_worker_ready() -> None:
    worker_ready_at = datetime(2026, 12, 30, 10, 1, tzinfo=UTC)
    events = [
        _publication_event(),
        _publication_event(ingress_endpoint="192.0.2.10", status_time="2026-12-30T10:00:30Z"),
    ]

    with pytest.raises(AssertionError, match="before the first worker was Ready"):
        _assert_ingress_activation_follows_worker_ready(co_name="order", events=events, worker_ready_at=worker_ready_at)


def test_ingress_activation_after_the_first_worker_ready_is_accepted() -> None:
    worker_ready_at = datetime(2026, 12, 30, 10, 1, tzinfo=UTC)
    events = [
        _publication_event(),
        _publication_event(ingress_endpoint="192.0.2.10", status_time="2026-12-30T10:01:01Z"),
    ]

    _assert_ingress_activation_follows_worker_ready(co_name="order", events=events, worker_ready_at=worker_ready_at)


def test_ingress_activation_requires_an_authoritative_timestamp() -> None:
    events = [_publication_event(ingress_endpoint="192.0.2.10")]

    with pytest.raises(AssertionError, match="no authoritative status managedFields timestamp"):
        _assert_ingress_activation_follows_worker_ready(
            co_name="order", events=events, worker_ready_at=datetime(2026, 12, 30, 10, 1, tzinfo=UTC)
        )


def _management_pod(name: str, containers: list[tuple[str, bool]]) -> dict[str, Any]:
    return {
        "metadata": {"name": name},
        "status": {
            "phase": "Running",
            "containerStatuses": [
                {"name": container, "imageID": "image", "ready": ready} for container, ready in containers
            ],
        },
    }


def test_konnectivity_image_pull_accepts_a_kube_apiserver_sidecar() -> None:
    pods = [_management_pod("kube-apiserver-abc", [("kube-apiserver", True), ("konnectivity-server", True)])]

    assert caas_lifecycle._konnectivity_image_pulled(pods)


def test_konnectivity_image_pull_accepts_a_standalone_pod() -> None:
    pods = [_management_pod("konnectivity-server-abc", [("konnectivity-server", True)])]

    assert caas_lifecycle._konnectivity_image_pulled(pods)


def test_konnectivity_image_pull_rejects_a_missing_sidecar() -> None:
    pods = [_management_pod("kube-apiserver-abc", [("kube-apiserver", True)])]

    assert not caas_lifecycle._konnectivity_image_pulled(pods)


def test_konnectivity_image_pull_rejects_an_unready_sidecar() -> None:
    pods = [_management_pod("kube-apiserver-abc", [("kube-apiserver", True), ("konnectivity-server", False)])]

    assert not caas_lifecycle._konnectivity_image_pulled(pods)


def test_watch_process_establishment_barrier_returns_after_initial_object() -> None:
    watch = caas_lifecycle._WatchProcess(
        args=["bash", "-c", 'printf \'%s\\n\' \'{"type":"ADDED","object":{"metadata":{"name":"x"}}}\'; sleep 10'],
        prefix="osac-test-watch-",
        description="test",
    )
    try:
        watch.wait_until_established(timeout=5)
    finally:
        watch.close()


def test_watch_process_establishment_reports_early_exit() -> None:
    watch = caas_lifecycle._WatchProcess(
        args=["bash", "-c", "echo 'watch failed' >&2; exit 1"], prefix="osac-test-watch-", description="test"
    )
    try:
        with pytest.raises(RuntimeError, match="exited before establishment"):
            watch.wait_until_established(timeout=5)
    finally:
        watch.close()


def test_watch_process_establishment_times_out_without_an_object() -> None:
    watch = caas_lifecycle._WatchProcess(args=["bash", "-c", "sleep 10"], prefix="osac-test-watch-", description="test")
    try:
        with pytest.raises(RuntimeError, match="produced no initial object"):
            watch.wait_until_established(timeout=0.2)
    finally:
        watch.close()


class _FakeTeardownK8s:
    def __init__(self, gate_statuses: list[str]) -> None:
        self.namespace = "osac"
        self._gate_statuses = iter(gate_statuses)
        self._last = gate_statuses[-1]

    def get_condition(self, *, resource: str, name: str, condition_type: str) -> dict[str, Any]:
        self._last = next(self._gate_statuses, self._last)
        return {"status": self._last}

    def list_json(self, *, resource: str, namespace: str) -> dict[str, Any]:
        return {"items": []}

    def get_json_optional(self, *, resource: str, name: str) -> dict[str, Any] | None:
        return None


def test_teardown_gate_fails_when_first_poll_finds_a_worker_missing(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s = _FakeTeardownK8s(["False", "False"])

    def _poll_once(*, fn: Callable[[], bool], **_: object) -> bool:
        fn()
        return True

    monkeypatch.setattr(caas_lifecycle, "poll_until", _poll_once)

    with pytest.raises(AssertionError, match="started worker Agent/BMI cleanup"):
        caas_lifecycle._assert_teardown_gate_precedes_worker_cleanup(
            k8s=k8s, co_name="order", bmi_ids={"bmi-id"}, expected_agents={"agent": "uid"}
        )


class _FakeNodeWatch:
    def __init__(self, events: list[dict[str, Any]], poll_result: int | None) -> None:
        self._events = events
        self._poll_result = poll_result

    def events(self) -> list[dict[str, Any]]:
        return list(self._events)

    def poll(self) -> int | None:
        return self._poll_result

    def close(self) -> None:
        pass


def _install_guest_watch_fakes(monkeypatch: pytest.MonkeyPatch, watches: list[_FakeNodeWatch]) -> None:
    remaining = iter(watches)
    monkeypatch.setattr(caas_lifecycle, "wait_for_hosted_cluster_reference", lambda **_: ("hosted", "namespace"))
    monkeypatch.setattr(caas_lifecycle, "wait_for_hosted_cluster_kubeconfig", lambda **_: b"kubeconfig")
    monkeypatch.setattr(caas_lifecycle, "K8sClient", lambda **_: object())
    monkeypatch.setattr(caas_lifecycle, "_NodeWatch", lambda *, k8s: next(remaining))


def _wait_until(predicate: Callable[[], bool], *, timeout: float = 5.0) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.01)
    assert predicate()


def test_guest_node_watch_retries_before_ready_history_is_available(monkeypatch: pytest.MonkeyPatch) -> None:
    ready_at = datetime(2026, 12, 30, 10, 1, tzinfo=UTC)
    created = (datetime.now(UTC) + timedelta(minutes=1)).isoformat()
    _install_guest_watch_fakes(
        monkeypatch,
        [
            _FakeNodeWatch([], poll_result=1),
            _FakeNodeWatch(
                [_node_event("ADDED", "worker-1", "True", "2026-12-30T10:01:00Z", created=created)], poll_result=None
            ),
        ],
    )
    watch = caas_lifecycle._GuestNodeWatch(k8s=object(), co_name="order")
    try:
        _wait_until(lambda: watch.first_ready_times() == {"worker-1": ready_at})
    finally:
        watch.close()


def test_guest_node_watch_reports_lost_established_history(monkeypatch: pytest.MonkeyPatch) -> None:
    created = (datetime.now(UTC) + timedelta(minutes=1)).isoformat()
    _install_guest_watch_fakes(
        monkeypatch,
        [
            _FakeNodeWatch(
                [_node_event("ADDED", "worker-1", "True", "2026-12-30T10:01:00Z", created=created)], poll_result=0
            )
        ],
    )
    watch = caas_lifecycle._GuestNodeWatch(k8s=object(), co_name="order")
    try:

        def _lost_history() -> bool:
            try:
                watch.first_ready_times()
            except AssertionError:
                return True
            return False

        _wait_until(_lost_history)
        with pytest.raises(AssertionError, match="lost Ready history"):
            watch.first_ready_times()
    finally:
        watch.close()


def _incomplete_history(watch: caas_lifecycle._GuestNodeWatch) -> bool:
    try:
        watch.first_ready_times()
    except AssertionError as error:
        return "first Ready history is incomplete" in str(error)
    return False


def test_guest_node_watch_reports_a_node_that_predates_the_watch(monkeypatch: pytest.MonkeyPatch) -> None:
    created = (datetime.now(UTC) - timedelta(minutes=5)).isoformat()
    _install_guest_watch_fakes(
        monkeypatch,
        [
            _FakeNodeWatch(
                [_node_event("ADDED", "worker-1", "True", "2026-12-30T10:01:00Z", created=created)], poll_result=None
            )
        ],
    )
    watch = caas_lifecycle._GuestNodeWatch(k8s=object(), co_name="order")
    try:
        _wait_until(lambda: _incomplete_history(watch))
        with pytest.raises(AssertionError, match="first Ready history is incomplete"):
            watch.first_ready_times()
    finally:
        watch.close()


def test_guest_node_watch_reports_a_flap_during_reconnect(monkeypatch: pytest.MonkeyPatch) -> None:
    created = (datetime.now(UTC) - timedelta(minutes=5)).isoformat()
    _install_guest_watch_fakes(
        monkeypatch,
        [
            _FakeNodeWatch([], poll_result=1),
            _FakeNodeWatch(
                [_node_event("ADDED", "worker-1", "True", "2026-12-30T10:01:00Z", created=created)], poll_result=None
            ),
        ],
    )
    watch = caas_lifecycle._GuestNodeWatch(k8s=object(), co_name="order")
    try:
        _wait_until(lambda: _incomplete_history(watch))
        with pytest.raises(AssertionError, match="first Ready history is incomplete"):
            watch.first_ready_times()
    finally:
        watch.close()
