"""Replace managed-node Linux work with local state fixtures in the target."""

from __future__ import annotations

import fcntl
import os
import stat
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

    # CaaS synthetic hosts have no DHCP daemon. Contract tests still exercise
    # missing leases without this opt-in.
    if os.environ.get("OSAC_AGENTLESS_CAAS_DHCP_LEASE_SIMULATOR") == "true":
        original_prepare_network_attachment = (
            agentless_net_state.StateStore.prepare_network_attachment
        )

        def _seed_caas_dhcp_lease(store, attachment):
            """Simulate a DHCP response for the reserved CaaS host interface."""
            lease_path = Path(os.environ["OSAC_AGENTLESS_DHCP_LEASE_FILE"])
            paths = {
                "lease_dir": lease_path.parent,
                "leases": lease_path,
                "marker": lease_path.parent / ".initialized",
            }
            with store._resource_locked(attachment["virtual_network_uid"]):
                agentless_net_subnet._ensure_lease_file(paths)
                # The fixture shares one lease file across all test VirtualNetworks.
                lock_path = lease_path.parent / ".caas-dhcp.lock"
                lock_flags = os.O_CREAT | os.O_RDWR | getattr(os, "O_NOFOLLOW", 0)
                lock_fd = os.open(lock_path, lock_flags, 0o600)
                with os.fdopen(lock_fd, "r+b") as lock_file:
                    lock_info = os.fstat(lock_file.fileno())
                    if (
                        not stat.S_ISREG(lock_info.st_mode)
                        or lock_info.st_uid != os.geteuid()
                    ):
                        raise OSError("CaaS DHCP fixture lock has unsafe type or owner")
                    os.fchmod(lock_file.fileno(), 0o600)
                    fcntl.flock(lock_file.fileno(), fcntl.LOCK_EX)
                    contents = agentless_net_subnet._ensure_lease_file(paths)
                    mac_address = attachment["mac_address"].lower().encode("ascii")
                    address = attachment["address"].encode("ascii")
                    retained = []
                    for line in contents.splitlines():
                        fields = line.split()
                        if fields[1].lower() != mac_address and fields[2] != address:
                            retained.append(line)
                    retained.append(b"0 " + mac_address + b" " + address + b" * *")
                    agentless_net_subnet._atomic_write(
                        lease_path, b"\n".join(retained) + b"\n"
                    )

        def _prepare_with_caas_dhcp_lease(store, *args, **kwargs):
            """Seed a lease after the state module reserves its address."""
            attachment, state_changed, dhcp_changed = (
                original_prepare_network_attachment(store, *args, **kwargs)
            )
            if not kwargs.get("check_mode", False):
                _seed_caas_dhcp_lease(store, attachment)
            return attachment, state_changed, dhcp_changed

        agentless_net_state.StateStore.prepare_network_attachment = (
            _prepare_with_caas_dhcp_lease
        )
