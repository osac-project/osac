from __future__ import annotations

from datetime import UTC, datetime
from pathlib import Path

from tests.e2e.core.failure_snapshot import SnapshotSources, Snapshotter, metering_deployments, metering_fullname
from tests.e2e.core.failures import Kind


def test_metering_deployments_follow_the_chart_fullname() -> None:
    assert metering_fullname("osac") == "osac-osac-metering"
    assert metering_fullname("osac-metering-dev") == "osac-metering-dev"
    assert metering_deployments("osac") == ("osac-osac-metering", "osac-osac-metering-echo-adapter")


def test_sources_get_the_failures_ids_and_only_their_kinds(tmp_path: Path) -> None:
    seen: list[dict[str, str]] = []
    sources = SnapshotSources()
    sources.register("billing", lambda _directory, window: seen.append(dict(window.ids)), [Kind.METERING_NOT_STOPPED])
    sources.register("other", lambda _directory, _window: seen.append({"other": "ran"}), [Kind.TRAFFIC_BLOCKED])
    snapshotter = Snapshotter(tmp_path, "gw1", sources)

    relative = snapshotter.take(
        "test_delete", Kind.METERING_NOT_STOPPED, datetime.now(UTC), ids={"compute_instance": "vm-7"}
    )

    assert relative.startswith("failures/gw1/01-")
    assert seen == [{"compute_instance": "vm-7"}]
