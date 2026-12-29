"""Unit tests for the background jobs of ordered E2E modules."""

from __future__ import annotations

import threading

import pytest

from tests.e2e.core.background import BackgroundJobs


def test_a_job_runs_beside_the_caller_and_returns_its_result() -> None:
    released = threading.Event()

    def job() -> str:
        assert released.wait(10), "the caller did not go on while the job ran"
        return "billed"

    with BackgroundJobs({"nat": job}) as jobs:
        jobs.start("nat")
        released.set()
        assert jobs.result("nat") == "billed"


def test_a_job_runs_once() -> None:
    runs: list[int] = []
    with BackgroundJobs({"nat": lambda: runs.append(1)}) as jobs:
        jobs.start("nat")
        jobs.start("nat")
        jobs.result("nat")
    assert runs == [1]


def test_a_job_nobody_started_runs_when_its_result_is_wanted() -> None:
    with BackgroundJobs({"nat": lambda: "billed"}) as jobs:
        assert jobs.result("nat") == "billed"


def test_a_failure_reaches_only_the_reader_of_the_result() -> None:
    def fail() -> None:
        pytest.fail("wrong meter")

    with BackgroundJobs({"nat": fail, "eip": lambda: "billed"}) as jobs:
        jobs.start("nat")
        assert jobs.result("eip") == "billed"
        with pytest.raises(pytest.fail.Exception, match="wrong meter"):
            jobs.result("nat")


def test_wait_ends_started_jobs_starts_none_and_raises_nothing() -> None:
    go, ran = threading.Event(), []

    def job() -> None:
        assert go.wait(10)
        ran.append("nat")
        raise ValueError("wrong meter")

    with BackgroundJobs({"nat": job, "eip": lambda: ran.append("eip")}) as jobs:
        jobs.start("nat")
        threading.Timer(0.2, go.set).start()
        jobs.wait()
        assert ran == ["nat"]


def test_leaving_waits_for_a_job_whose_result_nobody_read(caplog: pytest.LogCaptureFixture) -> None:
    cleaned = threading.Event()

    def job() -> None:
        try:
            raise ValueError("secret detail")
        finally:
            cleaned.set()

    with BackgroundJobs({"nat": job}) as jobs:
        jobs.start("nat")
    assert cleaned.is_set()
    assert "nat" in caplog.text and "ValueError" in caplog.text
    assert "secret detail" not in caplog.text


def test_a_skipped_group_starts_nothing_and_skips_the_reader() -> None:
    runs: list[int] = []
    with BackgroundJobs({"nat": lambda: runs.append(1)}, skip_reason="no adapter") as jobs:
        jobs.start("nat")
        with pytest.raises(pytest.skip.Exception, match="no adapter"):
            jobs.result("nat")
    assert runs == []
