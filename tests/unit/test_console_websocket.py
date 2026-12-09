from __future__ import annotations

import logging
from unittest.mock import Mock

import pytest
import websocket

from tests.e2e.vmaas.sanity import test_console as console


def test_login_prompt_handles_many_small_frames_without_logging_each_frame(caplog: pytest.LogCaptureFixture) -> None:
    chunks = iter(["x"] * 10_000 + ["lo", "gi", "n:"])
    with caplog.at_level(logging.INFO, logger=console.__name__):
        console._wait_for_login_prompt(send=lambda _: None, recv=lambda _: next(chunks))

    assert len(caplog.records) < 10


def test_closed_websocket_is_not_treated_as_a_timeout() -> None:
    ws = Mock(spec=websocket.WebSocket)
    ws.recv.return_value = ""

    with pytest.raises(websocket.WebSocketConnectionClosedException):
        console._ws_recv(ws, 1)


def test_websocket_liveness_requires_matching_pong() -> None:
    ws = Mock(spec=websocket.WebSocket)
    ws.recv_data.side_effect = lambda **_: (websocket.ABNF.OPCODE_PONG, ws.ping.call_args.args[0])

    console._ws_verify_alive(ws)

    ws.ping.assert_called_once()
    ws.recv_data.assert_called_once_with(control_frame=True)


def test_websocket_liveness_rejects_close_after_buffered_output() -> None:
    ws = Mock(spec=websocket.WebSocket)
    ws.recv_data.side_effect = [(websocket.ABNF.OPCODE_BINARY, b"buffered login:"), (websocket.ABNF.OPCODE_CLOSE, b"")]

    with pytest.raises(websocket.WebSocketConnectionClosedException):
        console._ws_verify_alive(ws)


def test_websocket_liveness_rejects_a_pong_for_another_ping() -> None:
    ws = Mock(spec=websocket.WebSocket)
    ws.recv_data.side_effect = [
        (websocket.ABNF.OPCODE_PONG, b"unrelated"),
        websocket.WebSocketTimeoutException("timed out"),
    ]

    with pytest.raises(AssertionError, match="pong"):
        console._ws_verify_alive(ws)
