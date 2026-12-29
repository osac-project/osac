"""Run independent checks beside the ordered tests of a module.

A test that mostly waits can start as a job while an earlier test runs; its own test then reads the result, so
its failure or skip is still reported under its own name.
"""

from __future__ import annotations

import logging
from collections.abc import Callable, Mapping
from concurrent.futures import Future, ThreadPoolExecutor, wait
from types import TracebackType

import pytest

_LOG = logging.getLogger(__name__)


class BackgroundJobs:
    """Named jobs that each run at most once. Leaving the context waits for every started job and its cleanup."""

    def __init__(self, jobs: Mapping[str, Callable[[], object]], *, skip_reason: str = "") -> None:
        self._jobs = jobs
        self._skip_reason = skip_reason
        self._futures: dict[str, Future[object]] = {}
        self._read: set[str] = set()
        self._executor = ThreadPoolExecutor(max_workers=max(len(jobs), 1))

    def __enter__(self) -> BackgroundJobs:
        return self

    def __exit__(
        self, exc_type: type[BaseException] | None, exc: BaseException | None, traceback: TracebackType | None
    ) -> None:
        self._executor.shutdown(wait=True)
        for name, future in self._futures.items():
            # A stopped run (-x) never reaches the test that reads the result. The type only: the message can
            # carry resource details.
            if name not in self._read and (failure := future.exception()) is not None:
                _LOG.warning("background job %s failed with %s; no test read its result", name, type(failure).__name__)

    def start(self, name: str) -> None:
        """Start the job unless it already runs or the group is skipped. Never raises the job's own failure."""
        if not self._skip_reason and name not in self._futures:
            self._futures[name] = self._executor.submit(self._jobs[name])

    def wait(self) -> None:
        """Wait for the started jobs. Starts none and raises no job's failure."""
        wait(self._futures.values())

    def result(self, name: str) -> object:
        """Wait for the job, which starts now if nobody started it, and return its result or raise its failure."""
        if self._skip_reason:
            pytest.skip(self._skip_reason)
        self.start(name)
        self._read.add(name)
        return self._futures[name].result()
