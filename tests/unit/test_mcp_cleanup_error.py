from __future__ import annotations

import requests

from tests.e2e.core.runner import CommandTimedOut
from tests.e2e.mcp.helpers import describe_cleanup_error


def test_describe_cleanup_error_hides_unsanitized_exception_details() -> None:
    exc = requests.HTTPError("remote termination failed: https://internal-host.example.test/mcp")

    assert describe_cleanup_error(exc) == "HTTPError"


def test_describe_cleanup_error_preserves_sanitized_command_errors() -> None:
    exc = CommandTimedOut(["grpcurl", "-d", '{"id":"resource-id"}'], 30)

    assert describe_cleanup_error(exc) == f"CommandTimedOut: {exc}"
