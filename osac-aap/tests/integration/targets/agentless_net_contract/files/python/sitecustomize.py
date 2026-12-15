"""Replace managed-node Linux work with local state fixtures in the target."""

from __future__ import annotations

import os
from pathlib import Path


if os.environ.get("OSAC_AGENTLESS_NET_CONTRACT_TEST_MODE") == "true":
    from ansible.plugins.loader import init_plugin_loader

    init_plugin_loader()

    from ansible_collections.osac.templates.plugins.module_utils import (  # noqa: E402
        agentless_net_network,
        agentless_net_subnet,
        agentless_net_state,
    )

    agentless_net_state.reconcile_virtual_network = lambda *_args, **_kwargs: False
    agentless_net_state._verify_management_tenant_links = lambda _links: []
    agentless_net_state.agentless_net_external_ip.resolve_management_egress = (
        lambda _vip: "mgmt0"
    )

    def _management_fail_once(action, result):
        def stub(*_args, **_kwargs):
            mode = os.environ.get("OSAC_AGENTLESS_MGMT_FAIL_ONCE", "")
            marker = os.environ.get("OSAC_AGENTLESS_MGMT_FAIL_MARKER", "")
            if mode == action and marker and not os.path.exists(marker):
                Path(marker).write_text("failed\n", encoding="utf-8")
                raise agentless_net_state.agentless_net_external_ip.ExternalIPProviderError(
                    f"management {action} failed once"
                )
            return result

        return stub

    agentless_net_state.agentless_net_external_ip.preflight_management_external_ip_attachment = (  # noqa: E501
        _management_fail_once("preflight", None)
    )
    agentless_net_state.agentless_net_external_ip.reconcile_management_external_ip_attachment = (  # noqa: E501
        _management_fail_once("reconcile", False)
    )
    agentless_net_state.agentless_net_external_ip.delete_management_external_ip_attachment = (  # noqa: E501
        _management_fail_once("delete", False)
    )
    agentless_net_state.reconcile_virtual_network_dhcp = lambda *_args, **_kwargs: False
    # The Ansible module imports this helper directly from agentless_net_subnet,
    # so patch that module as well as the state module's imported alias.
    agentless_net_subnet.preflight_dhcp_supervisor = lambda _uid: "systemd"
    agentless_net_state.preflight_dhcp_supervisor = (
        agentless_net_subnet.preflight_dhcp_supervisor
    )
    agentless_net_state.agentless_net_nat_gateway.reconcile_nat_gateway = (
        lambda *_args, **_kwargs: False
    )
    agentless_net_state.agentless_net_nat_gateway.delete_nat_gateway = (
        lambda *_args, **_kwargs: False
    )
    agentless_net_state.ensure_subnet_data_plane = lambda *_args, **_kwargs: False
    agentless_net_state.prepare_subnet_delete_data_plane = lambda *_args, **_kwargs: False
    agentless_net_state.cleanup_virtual_network_dhcp = lambda *_args, **_kwargs: False
    agentless_net_state.delete_virtual_network = lambda *_args, **_kwargs: False
    agentless_net_state.agentless_net_external_ip.reconcile_external_ip_attachment = (
        lambda *_args, **_kwargs: False
    )
    agentless_net_state.agentless_net_external_ip.delete_external_ip_attachment = (
        lambda *_args, **_kwargs: False
    )
    agentless_net_state.dhcp_lease_path = lambda _uid: Path(
        os.environ["OSAC_AGENTLESS_DHCP_LEASE_FILE"]
    )
    agentless_net_network.reconcile_virtual_network = lambda *_args, **_kwargs: False
