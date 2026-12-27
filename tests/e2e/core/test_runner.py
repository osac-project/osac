from __future__ import annotations

import pytest

from tests.e2e.core.runner import StuckState, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

_FAKE_TOKEN = "abc123secret"
_FAKE_SECRET = f"token={_FAKE_TOKEN}"


def _poll(*, fn: object = lambda: 0, context: object = None) -> object:
    return poll_until(
        fn=fn,  # type: ignore[arg-type]
        until=lambda value: value > 0,
        retries=2,
        delay=0,
        description="vm-7 becomes ready",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id="vm-7",
        context=context,  # type: ignore[arg-type]
    )


def test_timeout_appends_the_sanitized_context() -> None:
    with pytest.raises(StuckState, match="not reached") as raised:
        _poll(context=lambda: f"timeline: {_FAKE_SECRET}")

    assert "timeline: token=<redacted>" in str(raised.value)
    assert _FAKE_TOKEN not in str(raised.value)


def test_context_is_not_built_when_the_wait_succeeds() -> None:
    def fail_if_built() -> str:
        raise AssertionError("the context was built on success")

    assert _poll(fn=lambda: 1, context=fail_if_built) == 1


def test_a_failing_context_does_not_hide_the_timeout() -> None:
    def broken() -> str:
        raise RuntimeError("diagnostics unavailable")

    with pytest.raises(StuckState, match="not reached"):
        _poll(context=broken)
