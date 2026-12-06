from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp import test_network_journey as journey


@pytest.mark.parametrize(
    ("resource_type", "resource_kind"),
    [
        ("external_ip_attachment", WaitResourceKind.EXTERNAL_IP_ATTACHMENT),
        ("nat_gateway", WaitResourceKind.NAT_GATEWAY),
        ("external_ip", WaitResourceKind.EXTERNAL_IP),
        ("subnet", WaitResourceKind.SUBNET),
        ("security_group", WaitResourceKind.SECURITY_GROUP),
        ("virtual_network", WaitResourceKind.VIRTUAL_NETWORK),
    ],
)
def test_foreign_removal_uses_correct_resource_kind(
    monkeypatch: pytest.MonkeyPatch, resource_type: str, resource_kind: WaitResourceKind
) -> None:
    client = Mock()
    monkeypatch.setattr(journey, "_mcp_list_ids", lambda *_, **__: [])
    poll_or_fail = Mock()
    monkeypatch.setattr(journey.stack, "poll_or_fail", poll_or_fail)

    journey._wait_mcp_foreign_removal(client, resource_type, "resource-id")

    assert poll_or_fail.call_args.kwargs["resource_kind"] is resource_kind
