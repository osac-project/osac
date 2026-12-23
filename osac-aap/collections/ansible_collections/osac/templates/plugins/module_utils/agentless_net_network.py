"""Shared Linux network-namespace and veth operations for AgentlessNet."""

from __future__ import annotations

import ipaddress
import json
import shlex
import subprocess
from typing import Any, Callable


class NetworkCommandError(Exception):
    """A Linux networking command could not complete."""


COMMAND_TIMEOUT_SECONDS = 30
AGENTLESS_NET_HOST_INTERFACE_PREFIX = "osacvn"
MAX_RULE_DELETIONS = 64


def run_command(
    command: list[str],
    check: bool = True,
    input_text: str | None = None,
) -> subprocess.CompletedProcess[str]:
    try:
        result = subprocess.run(
            command,
            capture_output=True,
            text=True,
            check=False,
            timeout=COMMAND_TIMEOUT_SECONDS,
            input=input_text,
        )
    except subprocess.TimeoutExpired as error:
        raise NetworkCommandError(
            f"{command[0]} timed out after {COMMAND_TIMEOUT_SECONDS:g} seconds"
        ) from error
    except OSError as error:
        raise NetworkCommandError(f"{command[0]} could not run") from error
    if check and result.returncode != 0:
        raise NetworkCommandError(f"{command[0]} failed (exit status {result.returncode})")
    return result


def validate_ipv4_address(
    value: Any,
    context: str,
    *,
    reject_unspecified: bool = False,
    error_type: type[Exception] = NetworkCommandError,
) -> ipaddress.IPv4Address:
    if not isinstance(value, str):
        raise error_type(f"{context} must be IPv4")
    try:
        address = ipaddress.ip_address(value)
    except ValueError as error:
        raise error_type(f"{context} must be IPv4") from error
    if (
        not isinstance(address, ipaddress.IPv4Address)
        or (reject_unspecified and address.is_unspecified)
        or str(address) != value
    ):
        raise error_type(f"{context} must be canonical IPv4")
    return address


def parse_canonical_ipv4_network(
    value: Any,
    *,
    context: str = "IPv4 CIDR",
    wrong_family_message: str | None = None,
) -> ipaddress.IPv4Network:
    if not isinstance(value, str):
        raise TypeError(f"{context} must be a string")
    prefix = ipaddress.ip_network(value, strict=True)
    if not isinstance(prefix, ipaddress.IPv4Network):
        raise ValueError(wrong_family_message or f"{context} must be an IPv4 CIDR")
    if str(prefix) != value:
        raise ValueError(f"{context} must be canonical")
    return prefix


def iptables_prefix(table: str, namespace: str | None = None) -> list[str]:
    prefix = ["iptables", "-w", "-t", table]
    if namespace is not None:
        return ["ip", "netns", "exec", namespace, *prefix]
    return prefix


def iptables_chain_rules(
    runner: Callable[..., Any],
    table: str,
    chain: str,
    *,
    namespace: str | None = None,
    checked: bool = False,
    error_type: type[Exception] = NetworkCommandError,
) -> list[list[str]]:
    result = runner(
        [*iptables_prefix(table, namespace), "-S", chain],
        check=False,
    )
    if result.returncode != 0:
        if checked:
            raise error_type(f"could not read iptables chain {chain}")
        return []
    rules = []
    for line in result.stdout.splitlines():
        parts = shlex.split(line)
        if parts[:2] == ["-A", chain]:
            rules.append(parts[2:])
    return rules


def ensure_iptables_rule(
    runner: Callable[..., Any],
    table: str,
    chain: str,
    rule: list[str],
    *,
    namespace: str | None = None,
    insert: bool = False,
    error_type: type[Exception] = NetworkCommandError,
) -> bool:
    prefix = iptables_prefix(table, namespace)
    if runner([*prefix, "-C", chain, *rule], check=False).returncode == 0:
        return False
    action = ["-I", chain, "1"] if insert else ["-A", chain]
    runner([*prefix, *action, *rule])
    if runner([*prefix, "-C", chain, *rule], check=False).returncode != 0:
        raise error_type(f"owned iptables rule did not converge in {chain}")
    return True


def ensure_iptables_rules(
    runner: Callable[..., Any],
    table: str,
    chain: str,
    rules: list[list[str]],
    *,
    namespace: str | None = None,
    insert: bool = False,
) -> bool:
    """Ensure missing rules after one chain snapshot, avoiding repeated scans."""
    existing_rules = iptables_chain_rules(runner, table, chain, namespace=namespace)
    present = {tuple(rule) for rule in existing_rules}
    prefix = iptables_prefix(table, namespace)
    changed = False
    for rule in rules:
        signature = tuple(rule)
        if signature in present:
            continue
        action = ["-I", chain, "1"] if insert else ["-A", chain]
        runner([*prefix, *action, *rule])
        present.add(signature)
        changed = True
    return changed


def delete_iptables_rule(
    runner: Callable[..., Any],
    table: str,
    chain: str,
    rule: list[str],
    *,
    namespace: str | None = None,
    error_message: str,
    error_type: type[Exception] = NetworkCommandError,
) -> bool:
    prefix = iptables_prefix(table, namespace)
    return remove_repeated_rule(
        runner,
        [*prefix, "-C", chain, *rule],
        [*prefix, "-D", chain, *rule],
        error_message=error_message,
        error_type=error_type,
    )


def remove_repeated_rule(
    runner: Callable[..., Any],
    check_rule: list[str],
    delete_rule: list[str],
    *,
    error_message: str,
    error_type: type[Exception] = NetworkCommandError,
) -> bool:
    """Delete duplicate firewall rules with a shared safety bound.

    A probe exits with status 1 only when the rule is absent. Any other
    nonzero status means the absence could not be confirmed, so cleanup
    fails and the caller keeps its claim instead of dropping saved state
    while an owned rule may remain.
    """
    removed = False
    deletions = 0
    while True:
        probe = runner(check_rule, check=False)
        if probe.returncode == 1:
            return removed
        if probe.returncode != 0:
            raise error_type("could not confirm firewall rule absence")
        if deletions >= MAX_RULE_DELETIONS:
            raise error_type(error_message)
        runner(delete_rule)
        deletions += 1
        removed = True


def parse_json_object_list(output: str, *, description: str) -> list[dict[str, Any]]:
    try:
        entries = json.loads(output or "[]")
    except (json.JSONDecodeError, TypeError) as error:
        raise NetworkCommandError(f"could not parse {description} JSON: {error}") from error
    if not isinstance(entries, list) or any(not isinstance(item, dict) for item in entries):
        raise NetworkCommandError(f"{description} JSON must be a list of objects")
    return entries


def _json_ip_output(command: list[str], *, description: str) -> list[dict[str, Any]]:
    return parse_json_object_list(run_command(command).stdout, description=description)


def link_details(namespace: str | None, interface: str) -> dict[str, Any] | None:
    command = ["ip", "-j", "-d", "link", "show", "dev", interface]
    if namespace is not None:
        command = ["ip", "netns", "exec", namespace, *command]
    result = run_command(command, check=False)
    if result.returncode != 0:
        return None
    links = parse_json_object_list(result.stdout, description="link details")
    if len(links) != 1 or links[0].get("ifname") != interface:
        raise NetworkCommandError(f"unexpected link details for interface {interface}")
    if not isinstance(links[0].get("flags"), list) or any(
        not isinstance(flag, str) for flag in links[0]["flags"]
    ):
        raise NetworkCommandError(f"interface {interface} has invalid link flags")
    if not isinstance(links[0].get("ifalias", ""), str):
        raise NetworkCommandError(f"interface {interface} has invalid ownership alias")
    if "linkinfo" in links[0] and not isinstance(links[0]["linkinfo"], dict):
        raise NetworkCommandError(f"interface {interface} has invalid link details")
    return links[0]


def _address_present(namespace: str | None, interface: str, expected: str) -> bool:
    command = ["ip", "-j", "-4", "address", "show", "dev", interface]
    if namespace is not None:
        command = ["ip", "netns", "exec", namespace, *command]
    entries = _json_ip_output(command, description="IPv4 address")
    expected_interface = ipaddress.ip_interface(expected)
    if not isinstance(expected_interface, ipaddress.IPv4Interface):
        raise NetworkCommandError("expected uplink address must be IPv4")
    for entry in entries:
        if entry.get("ifname") != interface:
            raise NetworkCommandError(f"unexpected IPv4 address interface for {interface}")
        address_info = entry.get("addr_info")
        if not isinstance(address_info, list):
            raise NetworkCommandError("IPv4 address JSON has no addr_info list")
        for address in address_info:
            if not isinstance(address, dict):
                raise NetworkCommandError("IPv4 address entry is invalid")
            if (
                address.get("family") == "inet"
                and address.get("local") == str(expected_interface.ip)
                and address.get("prefixlen") == expected_interface.network.prefixlen
            ):
                return True
    return False


def _link_is_up(namespace: str | None, interface: str) -> bool:
    details = link_details(namespace, interface)
    if details is None:
        raise NetworkCommandError(f"interface {interface} is absent")
    flags = details.get("flags")
    if not isinstance(flags, list) or any(not isinstance(flag, str) for flag in flags):
        raise NetworkCommandError(f"interface {interface} has invalid link flags")
    return "UP" in flags


def _default_route_present(namespace: str, gateway: str, interface: str) -> bool:
    command = ["ip", "-j", "-4", "route", "show", "default"]
    command = ["ip", "netns", "exec", namespace, *command]
    routes = _json_ip_output(command, description="IPv4 default route")
    return any(
        route.get("dst") == "default"
        and route.get("gateway") == gateway
        and route.get("dev") == interface
        for route in routes
    )


def namespace_exists(namespace: str) -> bool:
    return run_command(
        ["ip", "netns", "exec", namespace, "true"], check=False
    ).returncode == 0


def ensure_namespace(namespace: str) -> bool:
    if namespace_exists(namespace):
        return False
    run_command(["ip", "netns", "add", namespace])
    return True


def _ensure_host_veth_owner_alias(host_interface: str, owner_alias: str) -> bool:
    details = link_details(None, host_interface)
    if details is None or details.get("linkinfo", {}).get("info_kind") != "veth":
        raise NetworkCommandError("host uplink exists but is not an owned veth")
    existing_alias = details.get("ifalias", "")
    if existing_alias not in ("", owner_alias):
        raise NetworkCommandError("host uplink alias does not match its VirtualNetwork UID")
    if existing_alias == "":
        run_command(["ip", "link", "set", "dev", host_interface, "alias", owner_alias])
        return True
    return False


def ensure_veth_pair(
    namespace: str,
    namespace_interface: str,
    host_interface: str,
    *,
    owner_alias: str | None = None,
) -> bool:
    changed = ensure_namespace(namespace)
    stale_peer_removed = False
    host_link = run_command(
        ["ip", "-o", "link", "show", "dev", host_interface], check=False
    )
    namespace_link = run_command(
        [
            "ip",
            "netns",
            "exec",
            namespace,
            "ip",
            "-o",
            "link",
            "show",
            "dev",
            namespace_interface,
        ],
        check=False,
    )
    if host_link.returncode == 0 and namespace_link.returncode != 0:
        if owner_alias is not None:
            _ensure_host_veth_owner_alias(host_interface, owner_alias)
        # Removing the stale peer can complete after the probes above, so the
        # delete is best-effort and the verified listings decide the outcome.
        deleted = run_command(["ip", "link", "delete", "dev", host_interface], check=False)
        changed = changed or deleted.returncode == 0
        if host_interface in _listed_interface_names():
            raise NetworkCommandError("stale host uplink remains after deletion")
        if namespace_interface in _listed_interface_names(namespace):
            raise NetworkCommandError("stale namespace uplink remains after deletion")
        stale_peer_removed = True
    if host_link.returncode != 0 and namespace_link.returncode == 0:
        raise NetworkCommandError("namespace uplink exists without its host peer")
    if stale_peer_removed or host_link.returncode != 0:
        run_command(
            [
                "ip",
                "link",
                "add",
                host_interface,
                "type",
                "veth",
                "peer",
                "name",
                namespace_interface,
            ]
        )
        run_command(["ip", "link", "set", namespace_interface, "netns", namespace])
        if owner_alias is not None:
            run_command(["ip", "link", "set", "dev", host_interface, "alias", owner_alias])
        changed = True
    elif owner_alias is not None:
        changed = _ensure_host_veth_owner_alias(host_interface, owner_alias) or changed
    return changed


def configure_uplink(
    namespace: str,
    namespace_interface: str,
    host_interface: str,
    namespace_ip: str,
    host_ip: str,
    gateway: str,
) -> bool:
    changed = False
    if (
        not _address_present(None, host_interface, host_ip)
        or not _address_present(namespace, namespace_interface, namespace_ip)
        or not _link_is_up(None, host_interface)
        or not _link_is_up(namespace, namespace_interface)
    ):
        changed = True

    run_command(["ip", "address", "replace", host_ip, "dev", host_interface])
    run_command(["ip", "link", "set", "dev", host_interface, "up"])
    run_command(["ip", "netns", "exec", namespace, "ip", "link", "set", "dev", "lo", "up"])
    run_command(
        [
            "ip",
            "netns",
            "exec",
            namespace,
            "ip",
            "address",
            "replace",
            namespace_ip,
            "dev",
            namespace_interface,
        ]
    )
    run_command(
        [
            "ip",
            "netns",
            "exec",
            namespace,
            "ip",
            "link",
            "set",
            "dev",
            namespace_interface,
            "up",
        ]
    )

    if not _default_route_present(namespace, gateway, namespace_interface):
        changed = True
    run_command(
        [
            "ip",
            "netns",
            "exec",
            namespace,
            "ip",
            "route",
            "replace",
            "default",
            "via",
            gateway,
            "dev",
            namespace_interface,
        ]
    )
    return changed


def ensure_ipv4_forwarding(namespace: str) -> bool:
    namespace_forwarding = run_command(
        ["ip", "netns", "exec", namespace, "sysctl", "-n", "net.ipv4.ip_forward"]
    ).stdout.strip()
    if namespace_forwarding == "1":
        return False
    run_command(
        ["ip", "netns", "exec", namespace, "sysctl", "-w", "net.ipv4.ip_forward=1"]
    )
    return True


def _listed_namespace_names() -> set[str]:
    namespaces = set()
    for line in run_command(["ip", "netns", "list"]).stdout.splitlines():
        fields = line.split()
        if fields:
            namespaces.add(fields[0])
    return namespaces


def _listed_interface_names(namespace: str | None = None) -> set[str]:
    command = ["ip", "-j", "link", "show"]
    if namespace is not None:
        command = ["ip", "netns", "exec", namespace, *command]
    output = run_command(command).stdout
    if not output.strip():
        raise NetworkCommandError("link listing returned no output")
    links = parse_json_object_list(output, description="link")
    names = set()
    for link in links:
        name = link.get("ifname")
        if not isinstance(name, str) or not name:
            raise NetworkCommandError("link JSON has an invalid interface name")
        names.add(name)
    return names


def delete_uplink(namespace: str, host_interface: str) -> bool:
    changed = False
    if namespace_exists(namespace):
        run_command(["ip", "netns", "delete", namespace])
        changed = True

    host_link = run_command(
        ["ip", "-o", "link", "show", "dev", host_interface], check=False
    )
    if host_link.returncode == 0:
        # Removing the namespace can delete its veth peer asynchronously, after
        # the probe above saw it. Treat the delete as best-effort and decide by
        # the verified final state instead of the command's stderr.
        deleted = run_command(
            ["ip", "link", "delete", "dev", host_interface], check=False
        )
        changed = changed or deleted.returncode == 0

    # Both listings must succeed: a failed or malformed probe is not evidence
    # that cleanup finished, so the caller keeps its state and retries.
    namespace_remains = namespace in _listed_namespace_names()
    host_remains = host_interface in _listed_interface_names()
    if namespace_remains and host_remains:
        raise NetworkCommandError("network namespace and host uplink remain after deletion")
    if namespace_remains:
        raise NetworkCommandError("network namespace remains after deletion")
    if host_remains:
        raise NetworkCommandError("host uplink remains after deletion")
    return changed


def move_chain_hook(
    runner: Callable[..., Any],
    table: str,
    parent_chain: str,
    chain: str,
    insertion: int,
    *,
    namespace: str | None = None,
) -> None:
    """Move an existing parent-chain jump in one no-flush transaction.

    The delete and the insert run as one ``iptables-restore --noflush``
    transaction, so a rejected transaction leaves the live hook in place
    instead of removing it. ``insertion`` is 1-based, matching
    ``iptables -I``.
    """
    command = ["iptables-restore", "--noflush", "-w"]
    if namespace is not None:
        command = ["ip", "netns", "exec", namespace, *command]
    runner(
        command,
        input_text=(
            f"*{table}\n"
            f"-D {parent_chain} -j {chain}\n"
            f"-I {parent_chain} {insertion} -j {chain}\n"
            "COMMIT\n"
        ),
    )


def ensure_shared_chain(
    runner: Callable[..., Any],
    table: str,
    parent_chain: str,
    chain: str,
    *,
    namespace: str | None = None,
    anchor_chains: list[str] | None = None,
    error_type: type[Exception] = NetworkCommandError,
) -> bool:
    """Create a filter/nat chain, hook it once, and end it with one RETURN."""
    prefix = iptables_prefix(table, namespace)
    changed = False
    if runner([*prefix, "-S", chain], check=False).returncode != 0:
        runner([*prefix, "-N", chain])
        changed = True

    def insertion_index(parent_rules: list[list[str]]) -> int:
        for anchor_chain in anchor_chains or []:
            anchor = ["-j", anchor_chain]
            if anchor in parent_rules:
                return parent_rules.index(anchor) + 2
        return 1

    parent_rules = iptables_chain_rules(
        runner,
        table,
        parent_chain,
        namespace=namespace,
        checked=True,
        error_type=error_type,
    )
    hook = ["-j", chain]
    hook_count = parent_rules.count(hook)
    if hook_count > 1:
        raise error_type(f"duplicate {chain} hooks exist in {parent_chain}")
    insertion = insertion_index(parent_rules)
    if hook_count == 0:
        runner([*prefix, "-I", parent_chain, str(insertion), *hook])
        changed = True
    elif parent_rules.index(hook) != insertion - 1:
        remaining = [rule for rule in parent_rules if rule != hook]
        insertion = insertion_index(remaining)
        move_chain_hook(
            runner,
            table,
            parent_chain,
            chain,
            insertion,
            namespace=namespace,
        )
        changed = True

    chain_rules = iptables_chain_rules(runner, table, chain, namespace=namespace)
    returns = [index for index, rule in enumerate(chain_rules) if rule == ["-j", "RETURN"]]
    if not returns:
        runner([*prefix, "-A", chain, "-j", "RETURN"])
        changed = True
    elif returns != [len(chain_rules) - 1]:
        raise error_type(f"{chain} must end with one RETURN")
    return changed


def cleanup_chain_if_empty(
    runner: Callable[..., Any],
    table: str,
    parent_chain: str,
    chain: str,
    *,
    namespace: str | None = None,
    verify=None,
) -> bool:
    """Remove a hook and chain only when the chain holds just its RETURN rule."""
    rules = iptables_chain_rules(runner, table, chain, namespace=namespace)
    if not rules:
        return False
    if rules != [["-j", "RETURN"]]:
        if verify is not None:
            verify(rules)
        return False
    prefix = iptables_prefix(table, namespace)
    hook = ["-j", chain]
    remove_repeated_rule(
        runner,
        [*prefix, "-C", parent_chain, *hook],
        [*prefix, "-D", parent_chain, *hook],
        error_message=f"too many duplicate {chain} hooks",
    )
    runner([*prefix, "-F", chain])
    runner([*prefix, "-X", chain])
    return True
