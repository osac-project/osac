from __future__ import annotations

import json

from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState
from tests.e2e.mcp.client import MCPClient


def describe_cleanup_error(exc: BaseException) -> str:
    if isinstance(exc, CommandFailed | CommandTimedOut | StuckState):
        return f"{type(exc).__name__}: {exc}"
    return type(exc).__name__


def discover_id(client: MCPClient, resource_type: str, *, by_id: str | None = None, by_name: str | None = None) -> str:
    if (by_id is None) == (by_name is None):
        raise ValueError("Discover exactly one resource by ID or name")
    field = "this.id" if by_id is not None else "this.metadata.name"
    value = by_id if by_id is not None else by_name
    result = client.call_tool(
        "list_resources",
        {"resource_type": resource_type, "filter": f"{field} == {json.dumps(value)}"},
        require_structured=True,
    )
    items = result.get("items", [])
    assert len(items) == 1, f"Expected one {resource_type} for {value}, found {len(items)}"
    return items[0]["id"]
