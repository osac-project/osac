"""AgentlessNet ExternalIPAttachment Linux networking operations."""

from __future__ import annotations

import re
import shlex
from typing import Any, TypedDict

from ansible_collections.osac.templates.plugins.module_utils import agentless_net_network as network


class ExternalIPProviderError(network.NetworkCommandError):
    """An ExternalIPAttachment provider operation could not be verified."""


class _ManagementRecord(TypedDict):
    """Validated host path a management attachment operates on."""

    uid: str
    owner: str
    external_ip: str
    vip: str
    host_interface: str
    external_interface: str
    tenant_interfaces: list[str]


EXTERNAL_FORWARD_CHAIN = "OSAC-EXTERNAL"
SAFE_INTERFACE_NAME = re.compile(r"^[A-Za-z0-9_.-]{1,15}$")
# Management interfaces reach iptables argv directly, so an option-like
# leading "-" is rejected even though the shared pattern above allows it.
SAFE_MANAGEMENT_INTERFACE_NAME = re.compile(r"^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$")
OWNER_COMMENT = re.compile(
    r"^osac-eia:([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}):(in|out)$"
)


def _run(
    command: list[str], *, check: bool = True, input_text: str | None = None
):
    try:
        return network.run_command(command, check=check, input_text=input_text)
    except network.NetworkCommandError as error:
        raise ExternalIPProviderError(str(error)) from error


def _ipv4(value: Any, context: str) -> str:
    return str(
        network.validate_ipv4_address(
            value,
            context,
            reject_unspecified=True,
            error_type=ExternalIPProviderError,
        )
    )


def _interface(value: Any, context: str) -> str:
    if not isinstance(value, str) or SAFE_INTERFACE_NAME.fullmatch(value) is None:
        raise ExternalIPProviderError(f"{context} is invalid")
    return value


def _management_interface(value: Any, context: str) -> str:
    """Validate a management interface name and reject option-like values."""
    if (
        not isinstance(value, str)
        or SAFE_MANAGEMENT_INTERFACE_NAME.fullmatch(value) is None
    ):
        raise ExternalIPProviderError(f"{context} is invalid")
    return value


def _management_provider_interface(value: Any, context: str) -> str:
    """Reject provider interfaces that are tenant VirtualNetwork uplinks."""
    interface = _management_interface(value, f"management {context}")
    if interface.startswith(network.AGENTLESS_NET_HOST_INTERFACE_PREFIX):
        raise ExternalIPProviderError(
            f"management {context} is a tenant VirtualNetwork uplink"
        )
    return interface


def _owner(uid: str) -> str:
    if not isinstance(uid, str) or OWNER_COMMENT.fullmatch(f"osac-eia:{uid}:in") is None:
        raise ExternalIPProviderError("ExternalIPAttachment UID is invalid")
    return f"osac-eia:{uid}"


def _ensure_iptables_rule(table: str, chain: str, rule: list[str], *, insert: bool) -> bool:
    return network.ensure_iptables_rule(
        _run,
        table,
        chain,
        rule,
        insert=insert,
        error_type=ExternalIPProviderError,
    )


def _delete_iptables_rule(
    table: str,
    chain: str,
    rule: list[str],
    *,
    namespace: str | None = None,
) -> bool:
    return network.delete_iptables_rule(
        _run,
        table,
        chain,
        rule,
        namespace=namespace,
        error_message="too many duplicate owned iptables rules",
        error_type=ExternalIPProviderError,
    )


def _chain_rules() -> list[list[str]]:
    return _chain_rules_for(EXTERNAL_FORWARD_CHAIN)


def _forwarding_rule_signature(rule: list[str]) -> tuple[list[tuple[str, str]], list[str]]:
    """Compare selector semantics without relying on iptables output ordering."""
    selectors: list[tuple[str, str]] = []
    remainder: list[str] = []
    index = 0
    while index < len(rule):
        token = rule[index]
        if token in {"-d", "-i", "-o", "-s"}:
            if index + 1 >= len(rule):
                raise ExternalIPProviderError("ExternalIP forwarding rule has an incomplete selector")
            selectors.append((token, rule[index + 1]))
            index += 2
        elif token == "--ctstate":
            if index + 1 >= len(rule):
                raise ExternalIPProviderError("ExternalIP forwarding rule has incomplete conntrack state")
            states = rule[index + 1].split(",")
            remainder.extend((token, ",".join(sorted(states))))
            index += 2
        else:
            remainder.append(token)
            index += 1
    return sorted(selectors), remainder


def _host_selector(value: str, context: str) -> str:
    if value.endswith("/32"):
        value = value[:-3]
    return _ipv4(value, context)


def _normalized_forwarding_signature(rule: list[str]):
    normalized = list(rule)
    if "--ctorigdst" in normalized:
        index = normalized.index("--ctorigdst") + 1
        if index < len(normalized):
            normalized[index] = _host_selector(
                normalized[index], "management forwarding original destination"
            )
    return _forwarding_rule_signature(normalized)


def _owned_forward_rules(
    rules: list[list[str]], chain_label: str
) -> list[tuple[list[str], re.Match]]:
    """Validate the common owned-rule shape of an ExternalIP forwarding chain."""
    if not rules:
        raise ExternalIPProviderError(f"{chain_label} forwarding chain has no rules")
    if rules[-1] != ["-j", "RETURN"] or rules.count(["-j", "RETURN"]) != 1:
        raise ExternalIPProviderError(
            f"{chain_label} forwarding chain must end with one RETURN"
        )
    owned: list[tuple[list[str], re.Match]] = []
    for rule in rules[:-1]:
        if not rule or rule[-1] != "ACCEPT" or "-j" not in rule:
            raise ExternalIPProviderError(
                f"{chain_label} forwarding chain has an unsupported rule"
            )
        try:
            comment = rule[rule.index("--comment") + 1]
        except (ValueError, IndexError) as error:
            raise ExternalIPProviderError(
                f"{chain_label} forwarding rule has no owner comment"
            ) from error
        match = OWNER_COMMENT.fullmatch(comment)
        if match is None:
            raise ExternalIPProviderError(
                f"{chain_label} forwarding rule owner is invalid"
            )
        option = "-d" if match.group(2) == "in" else "-s"
        if option not in rule:
            raise ExternalIPProviderError(
                f"{chain_label} forwarding rule is not address-scoped"
            )
        index = rule.index(option) + 1
        if index >= len(rule) or not rule[index].endswith("/32"):
            raise ExternalIPProviderError(
                f"{chain_label} forwarding rule is not address-scoped"
            )
        _ipv4(rule[index][:-3], "ExternalIP forwarding address")
        owned.append((rule, match))
    return owned


def verify_external_forwarding_chain(rules: list[list[str]] | None = None) -> None:
    """Reject broad rules in the shared chain used before VN host isolation drops."""
    if rules is None:
        rules = _chain_rules()
    if not rules:
        return
    for rule, match in _owned_forward_rules(rules, "ExternalIP"):
        if "-i" not in rule or "-o" not in rule:
            raise ExternalIPProviderError("ExternalIP forwarding rule interfaces are missing")
        option = "-d" if match.group(2) == "in" else "-s"
        external_ip = rule[rule.index(option) + 1][:-3]
        if match.group(2) == "in":
            expected = [
                "-i", _interface(rule[rule.index("-i") + 1], "ExternalIP uplink"),
                "-o", _interface(rule[rule.index("-o") + 1], "VirtualNetwork interface"),
                "-d", f"{external_ip}/32", "-m", "comment", "--comment",
                rule[rule.index("--comment") + 1],
                "-j", "ACCEPT",
            ]
        else:
            expected = [
                "-i", _interface(rule[rule.index("-i") + 1], "VirtualNetwork interface"),
                "-o", _interface(rule[rule.index("-o") + 1], "ExternalIP uplink"),
                "-s", f"{external_ip}/32", "-m", "conntrack", "--ctstate",
                "ESTABLISHED,RELATED", "-m", "comment", "--comment",
                rule[rule.index("--comment") + 1],
                "-j", "ACCEPT",
            ]
        if _forwarding_rule_signature(rule) != _forwarding_rule_signature(expected):
            raise ExternalIPProviderError("ExternalIP forwarding rule is broader than its contract")


def _ensure_forward_chain(
    chain_name: str,
    anchor_chains: list[str] | None,
    verify,
) -> bool:
    changed = network.ensure_shared_chain(
        _run,
        "filter",
        "FORWARD",
        chain_name,
        anchor_chains=anchor_chains,
        error_type=ExternalIPProviderError,
    )
    if verify is not None:
        verify(_chain_rules_for(chain_name))
    return changed


def _chain_rules_for(chain_name: str, *, checked: bool = False) -> list[list[str]]:
    return network.iptables_chain_rules(
        _run,
        "filter",
        chain_name,
        checked=checked,
        error_type=ExternalIPProviderError,
    )


def _ensure_external_forwarding_chain() -> bool:
    return _ensure_forward_chain(
        EXTERNAL_FORWARD_CHAIN, None, verify_external_forwarding_chain
    )


def _dnat_rule(owner: str, external_ip: str, destination: str) -> list[str]:
    return [
        "-d", f"{external_ip}/32", "-m", "comment", "--comment", f"{owner}:dnat",
        "-j", "DNAT", "--to-destination", destination,
    ]


def _forwarding_rules(attachment: dict[str, Any]) -> tuple[list[str], list[str]]:
    provider = attachment["provider"]
    address = f"{attachment['context']['external_ip']['address']}/32"
    owner = _owner(attachment["uid"])
    inbound = [
        "-i", provider["external_interface"], "-o", provider["host_interface"],
        "-d", address, "-m", "comment", "--comment", f"{owner}:in", "-j", "ACCEPT",
    ]
    outbound = [
        "-i", provider["host_interface"], "-o", provider["external_interface"],
        "-s", address, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED",
        "-m", "comment", "--comment", f"{owner}:out", "-j", "ACCEPT",
    ]
    return inbound, outbound


def _validate_parent(parent: dict[str, Any], subnet: dict[str, Any], attachment: dict[str, Any]) -> None:
    provider = attachment["provider"]
    if not network.namespace_exists(parent["namespace_name"]):
        raise ExternalIPProviderError("VirtualNetwork namespace is not present")
    host_link = network.link_details(None, provider["host_interface"])
    namespace_link = network.link_details(parent["namespace_name"], provider["namespace_interface"])
    if host_link is None or namespace_link is None:
        raise ExternalIPProviderError("VirtualNetwork transit interfaces are not present")
    if host_link.get("ifalias") != f"osac-vn:{parent['uid']}" or host_link.get("linkinfo", {}).get("info_kind") != "veth":
        raise ExternalIPProviderError("VirtualNetwork host interface ownership is invalid")
    subnet_link = network.link_details(parent["namespace_name"], subnet["vlan_interface"])
    if subnet_link is None or "UP" not in subnet_link.get("flags", []):
        raise ExternalIPProviderError("Subnet VLAN interface is not ready")
    uplink = network.link_details(None, provider["external_interface"])
    if uplink is None or "UP" not in uplink.get("flags", []):
        raise ExternalIPProviderError("ExternalIP provider uplink is not ready")
    if subnet["virtual_network_uid"] != parent["uid"] or subnet["phase"] != "ready":
        raise ExternalIPProviderError("Subnet is not Ready under the saved VirtualNetwork")


def _route_prefix(address: str) -> str:
    return f"{_ipv4(address, 'ExternalIP address')}/32"


def _route_lines(address: str) -> list[list[str]]:
    prefix = _route_prefix(address)
    pattern = f"^ip route {re.escape(prefix)}[[:space:]]"
    output = _run(["vtysh", "-c", f"show running-config | include {pattern}"]).stdout
    return [
        shlex.split(line.strip())
        for line in output.splitlines()
        if line.strip()
    ]


def _route_output(address: str):
    return _run(["vtysh", "-c", f"show ip route {_route_prefix(address)}"], check=False)


def _route_uses_next_hop(address: str, next_hop: str) -> bool:
    result = _route_output(address)
    if result.returncode != 0:
        return False
    lines = result.stdout.splitlines()
    exact_route = any(f"{address}/32" in line for line in lines)
    return exact_route and any(next_hop in line for line in lines)


def _configured_external_route(
    address: str, next_hop: str, *, mismatch_message: str
) -> tuple[str, bool]:
    prefix = f"{address}/32"
    configured = _route_lines(address)
    if any(len(line) < 4 or line[:3] != ["ip", "route", prefix] for line in configured):
        raise ExternalIPProviderError("ExternalIP route configuration is malformed")
    if any(line[3] != next_hop for line in configured):
        raise ExternalIPProviderError(mismatch_message)
    return prefix, bool(configured)


def ensure_external_route(address: str, next_hop: str) -> bool:
    address = _ipv4(address, "ExternalIP address")
    next_hop = _ipv4(next_hop.split("/", 1)[0], "VirtualNetwork transit next hop")
    prefix, configured = _configured_external_route(
        address,
        next_hop,
        mismatch_message="ExternalIP route is configured with a different next hop",
    )
    changed = False
    if not configured:
        _run(["vtysh", "-c", "configure terminal", "-c", f"ip route {prefix} {next_hop}", "-c", "end"])
        changed = True
    if not _route_uses_next_hop(address, next_hop):
        raise ExternalIPProviderError("ExternalIP /32 route did not converge through its saved next hop")
    return changed


def withdraw_external_route(address: str, next_hop: str) -> bool:
    address = _ipv4(address, "ExternalIP address")
    next_hop = _ipv4(next_hop.split("/", 1)[0], "VirtualNetwork transit next hop")
    prefix, configured = _configured_external_route(
        address,
        next_hop,
        mismatch_message="ExternalIP route changed next hop; refusing to remove it",
    )
    changed = configured
    if configured:
        _run(["vtysh", "-c", "configure terminal", "-c", f"no ip route {prefix} {next_hop}", "-c", "end"])
    if _route_uses_next_hop(address, next_hop):
        raise ExternalIPProviderError("ExternalIP /32 route remains after withdrawal")
    result = _route_output(address)
    if result.returncode == 0 and f"{address}/32" in result.stdout:
        raise ExternalIPProviderError("an ExternalIP /32 route remains after withdrawal")
    return changed


def _conntrack_prefix(namespace: str | None) -> list[str]:
    if namespace is None:
        return ["conntrack"]
    return ["ip", "netns", "exec", namespace, "conntrack"]


def _conntrack_matches(
    namespace: str | None, address: str, *, context: str = "VirtualNetwork"
) -> list[str]:
    needle = {f"src={address}", f"dst={address}"}
    matches: list[str] = []
    for selector in ("-s", "-d"):
        result = _run(
            [*_conntrack_prefix(namespace), "-L", "-f", "ipv4", selector, address],
            check=False,
        )
        if result.returncode != 0:
            raise ExternalIPProviderError(f"could not inspect {context} conntrack state")
        matches.extend(
            line for line in result.stdout.splitlines() if needle.intersection(line.split())
        )
    return matches


def _delete_external_conntrack(
    namespace: str | None, address: str, *, context: str = "VirtualNetwork"
) -> bool:
    changed = False
    matches = _conntrack_matches(namespace, address, context=context)
    if matches:
        prefix = _conntrack_prefix(namespace)
        _run([*prefix, "-D", "-f", "ipv4", "-s", address], check=False)
        _run([*prefix, "-D", "-f", "ipv4", "-d", address], check=False)
        changed = True
    if _conntrack_matches(namespace, address, context=context):
        raise ExternalIPProviderError(f"{context} conntrack state remains after cleanup")
    return changed


def _cleanup_forward_chain(chain_name: str, verify=None) -> bool:
    return network.cleanup_chain_if_empty(
        _run, "filter", "FORWARD", chain_name, verify=verify
    )


def _cleanup_empty_external_chain() -> bool:
    return _cleanup_forward_chain(
        EXTERNAL_FORWARD_CHAIN, verify_external_forwarding_chain
    )


def reconcile_external_ip_attachment(
    parent: dict[str, Any], subnet: dict[str, Any], attachment: dict[str, Any]
) -> bool:
    _validate_parent(parent, subnet, attachment)
    context = attachment["context"]
    namespace = parent["namespace_name"]
    external_ip = _ipv4(context["external_ip"]["address"], "ExternalIP address")
    target_ip = _ipv4(context["destination"]["address"], "ExternalIP destination address")
    provider = attachment["provider"]
    _interface(provider["namespace_interface"], "VirtualNetwork namespace interface")
    _interface(provider["host_interface"], "VirtualNetwork host interface")
    _interface(provider["external_interface"], "ExternalIP uplink")
    owner = _owner(attachment["uid"])

    nat_rule = _dnat_rule(owner, external_ip, target_ip)
    changed = False
    prefix = ["ip", "netns", "exec", namespace, "iptables", "-w", "-t", "nat"]
    if _run([*prefix, "-C", "PREROUTING", *nat_rule], check=False).returncode != 0:
        _run([*prefix, "-A", "PREROUTING", *nat_rule])
        changed = True
    if _run([*prefix, "-C", "PREROUTING", *nat_rule], check=False).returncode != 0:
        raise ExternalIPProviderError("ExternalIP DNAT rule did not converge")

    changed = _ensure_external_forwarding_chain() or changed
    inbound, outbound = _forwarding_rules(attachment)
    changed = _ensure_iptables_rule("filter", EXTERNAL_FORWARD_CHAIN, inbound, insert=True) or changed
    changed = _ensure_iptables_rule("filter", EXTERNAL_FORWARD_CHAIN, outbound, insert=True) or changed
    verify_external_forwarding_chain()

    forwarding = _run(["sysctl", "-n", "net.ipv4.ip_forward"]).stdout.strip()
    if forwarding != "1":
        _run(["sysctl", "-w", "net.ipv4.ip_forward=1"])
        changed = True

    changed = ensure_external_route(external_ip, provider["next_hop"]) or changed
    if _run([*prefix, "-C", "PREROUTING", *nat_rule], check=False).returncode != 0:
        raise ExternalIPProviderError("ExternalIP DNAT rule is absent after route installation")
    if not _route_uses_next_hop(external_ip, provider["next_hop"].split("/", 1)[0]):
        raise ExternalIPProviderError("ExternalIP route is absent after installation")
    return changed


def delete_external_ip_attachment(attachment: dict[str, Any]) -> bool:
    context = attachment["context"]
    provider = attachment["provider"]
    external_ip = _ipv4(context["external_ip"]["address"], "ExternalIP address")
    namespace = provider["namespace_name"]
    owner = _owner(attachment["uid"])
    changed = withdraw_external_route(external_ip, provider["next_hop"])

    prefix = ["ip", "netns", "exec", namespace, "iptables", "-w", "-t", "nat"]
    nat_rule = _dnat_rule(owner, external_ip, context["destination"]["address"])
    if network.namespace_exists(namespace):
        changed = _delete_iptables_rule(
            "nat", "PREROUTING", nat_rule, namespace=namespace
        ) or changed

    inbound, outbound = _forwarding_rules(attachment)
    changed = _delete_iptables_rule("filter", EXTERNAL_FORWARD_CHAIN, inbound) or changed
    changed = _delete_iptables_rule("filter", EXTERNAL_FORWARD_CHAIN, outbound) or changed
    if network.namespace_exists(namespace):
        changed = _delete_external_conntrack(namespace, external_ip) or changed
    changed = _cleanup_empty_external_chain() or changed
    return changed


MANAGEMENT_FORWARD_CHAIN = "OSAC-MGMT-EXTERNAL"
# The NATGateway hook is a shared FORWARD anchor. The NATGateway module
# imports this one, so the chain name is repeated here instead.
NAT_GATEWAY_FORWARD_CHAIN = "OSAC-SNAT-FORWARD"
MANAGEMENT_ROUTE_TAG = 4242
MANAGEMENT_PROVIDER_REQUIRED_KEYS = {
    "host_name",
    "host_interface",
    "external_interface",
}
MANAGEMENT_PROVIDER_KEYS = MANAGEMENT_PROVIDER_REQUIRED_KEYS | {"tenant_interfaces"}
MANAGEMENT_ROUTING_DOMAIN_KEYS = {"type"}
# The net-node alias must be a DNS-safe name: option-like or padded values
# never reach iptables argv or state payloads.
SAFE_HOST_NAME = re.compile(r"^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$")


def normalize_management_provider(provider: Any) -> dict[str, Any]:
    """Validate and normalize a saved management provider path.

    The state layer calls this before writing the provider snapshot and
    again on every load; the host helpers call it when building a record.
    """
    if not isinstance(provider, dict):
        raise ExternalIPProviderError(
            "ExternalIPAttachment management provider state has an invalid shape"
        )
    if (
        set(provider) - MANAGEMENT_PROVIDER_KEYS
        or not MANAGEMENT_PROVIDER_REQUIRED_KEYS.issubset(provider)
    ):
        raise ExternalIPProviderError(
            "ExternalIPAttachment management provider state has an invalid shape"
        )
    for key in ("host_name", "host_interface", "external_interface"):
        if (
            not isinstance(provider[key], str)
            or not provider[key]
            or provider[key] != provider[key].strip()
        ):
            raise ExternalIPProviderError(
                f"ExternalIPAttachment management provider {key} is required"
            )
    if SAFE_HOST_NAME.fullmatch(provider["host_name"]) is None:
        raise ExternalIPProviderError(
            "ExternalIPAttachment management provider host_name is invalid"
        )
    normalized = {"host_name": provider["host_name"]}
    for key in ("host_interface", "external_interface"):
        interface = provider[key]
        if SAFE_MANAGEMENT_INTERFACE_NAME.fullmatch(interface) is None:
            raise ExternalIPProviderError(
                f"ExternalIPAttachment management provider {key} is invalid"
            )
        if interface.startswith(network.AGENTLESS_NET_HOST_INTERFACE_PREFIX):
            raise ExternalIPProviderError(
                f"ExternalIPAttachment management provider {key} "
                "is a tenant VirtualNetwork uplink"
            )
        normalized[key] = interface
    raw_tenant_interfaces = provider.get("tenant_interfaces", [])
    if not isinstance(raw_tenant_interfaces, list):
        raise ExternalIPProviderError(
            "ExternalIPAttachment management provider tenant interfaces are invalid"
        )
    normalized["tenant_interfaces"] = sorted(
        {
            _management_interface(value, "management tenant interface")
            for value in raw_tenant_interfaces
        }
    )
    return normalized


def _management_record(attachment: dict[str, Any]) -> _ManagementRecord:
    """Validate the resolved management attachment path used by the helpers."""
    if not isinstance(attachment, dict):
        raise ExternalIPProviderError("management attachment state is invalid")
    owner = _owner(attachment.get("uid"))
    context = attachment.get("context")
    if not isinstance(context, dict):
        raise ExternalIPProviderError("management attachment context is invalid")
    external = context.get("external_ip")
    destination = context.get("destination")
    if not isinstance(external, dict) or not isinstance(destination, dict):
        raise ExternalIPProviderError("management attachment destination is invalid")
    external_ip = _ipv4(external.get("address"), "ExternalIP address")
    vip = _ipv4(destination.get("address"), "management destination address")
    domain = destination.get("routing_domain")
    if (
        not isinstance(domain, dict)
        or set(domain) != MANAGEMENT_ROUTING_DOMAIN_KEYS
        or domain.get("type") != "provider_management"
    ):
        raise ExternalIPProviderError("management attachment routing domain is invalid")
    provider = attachment.get("provider")
    normalized_provider = normalize_management_provider(provider)
    return {
        "uid": attachment["uid"],
        "owner": owner,
        "external_ip": external_ip,
        "vip": vip,
        "host_interface": normalized_provider["host_interface"],
        "external_interface": normalized_provider["external_interface"],
        "tenant_interfaces": normalized_provider["tenant_interfaces"],
    }


def _management_preflight(record: _ManagementRecord) -> None:
    """Require forwarding and ready host links; never change forwarding policy."""
    for interface, context in (
        (record["host_interface"], "management host interface"),
        (record["external_interface"], "management external interface"),
    ):
        link = network.link_details(None, interface)
        if link is None or "UP" not in link.get("flags", []):
            raise ExternalIPProviderError(f"{context} is not ready")
    forwarding = _run(["sysctl", "-n", "net.ipv4.ip_forward"]).stdout.strip()
    if forwarding != "1":
        raise ExternalIPProviderError(
            "host IPv4 forwarding must be enabled before management attachment"
        )
    for interface in record["tenant_interfaces"]:
        if interface in {record["external_interface"], record["host_interface"]}:
            raise ExternalIPProviderError(
                "management tenant interface duplicates a provider interface"
            )
        link = network.link_details(None, interface)
        if (
            link is None
            or "UP" not in link.get("flags", [])
            or str(link.get("ifalias", "")).find("osac-vn:") != 0
            or link.get("linkinfo", {}).get("info_kind") != "veth"
        ):
            raise ExternalIPProviderError(
                "management tenant interface is not an owned VirtualNetwork link"
            )
    try:
        links = network.parse_json_object_list(
            _run(["ip", "-j", "-4", "addr", "show"]).stdout,
            description="net-node addresses",
        )
    except network.NetworkCommandError as error:
        raise ExternalIPProviderError("could not inspect net-node addresses") from error
    local_addresses = {
        address.get("local")
        for link in links
        for address in link.get("addr_info", [])
        if address.get("family") == "inet"
    }
    if record["vip"] in local_addresses:
        raise ExternalIPProviderError(
            "management VIP must not be local to the net-node"
        )


def _management_nexthop_devices(nhid: Any) -> set[str]:
    """Resolve a nexthop ID to the devices its members use."""
    if not isinstance(nhid, int) or isinstance(nhid, bool) or nhid <= 0:
        raise ExternalIPProviderError("management route has an invalid nexthop id")
    entries = network.parse_json_object_list(
        _run(["ip", "-j", "nexthop", "get", "id", str(nhid)]).stdout,
        description="management nexthop lookup",
    )
    if len(entries) != 1 or entries[0].get("id") != nhid:
        raise ExternalIPProviderError("management nexthop lookup is ambiguous")
    nexthop = entries[0]
    if "blackhole" in nexthop:
        raise ExternalIPProviderError("management route egress is a blackhole")
    devices: set[str] = set()
    group = nexthop.get("group")
    if isinstance(group, list):
        for member in group:
            if not isinstance(member, dict) or member.get("id") is None:
                raise ExternalIPProviderError("management nexthop group is malformed")
            devices |= _management_nexthop_devices(member["id"])
    device = nexthop.get("dev")
    if isinstance(device, str) and device:
        devices.add(device)
    if not devices:
        raise ExternalIPProviderError("management nexthop has no egress interface")
    return devices


def resolve_management_egress(vip: str) -> str:
    """Resolve the single net-node interface that carries traffic to the VIP.

    A plain route lookup reports only the selected path, so the fibmatch form
    is used: it exposes equal-cost paths across different interfaces, which
    would make the management path ambiguous. Routes installed through a
    nexthop object may report only the nexthop ID, so the referenced object
    and its group members are resolved to their devices.
    """
    vip = _ipv4(vip, "management destination address")
    entries = network.parse_json_object_list(
        _run(["ip", "-j", "-4", "route", "get", "fibmatch", vip]).stdout,
        description="management route lookup",
    )
    if len(entries) != 1:
        raise ExternalIPProviderError("management route lookup is ambiguous")
    route = entries[0]
    devices: set[str] = set()
    nexthops = route.get("nexthops")
    if isinstance(nexthops, list):
        for hop in nexthops:
            if not isinstance(hop, dict) or not isinstance(hop.get("dev"), str) or not hop["dev"]:
                raise ExternalIPProviderError("management route is ambiguous")
            devices.add(hop["dev"])
    elif isinstance(route.get("dev"), str) and route["dev"]:
        devices.add(route["dev"])
    elif route.get("nhid") is not None:
        devices = _management_nexthop_devices(route["nhid"])
    if not devices:
        raise ExternalIPProviderError("management route has no egress interface")
    if len(devices) != 1:
        raise ExternalIPProviderError("management route is ambiguous")
    device = next(iter(devices))
    if device == "lo" or route.get("type") == "local":
        raise ExternalIPProviderError("management VIP is local to the net-node")
    device = _management_interface(device, "management egress interface")
    if device.startswith(network.AGENTLESS_NET_HOST_INTERFACE_PREFIX):
        raise ExternalIPProviderError(
            "management route egress is a tenant VirtualNetwork uplink"
        )
    return device


def preflight_management_external_ip_attachment(attachment: dict[str, Any]) -> None:
    """Run the read-only host checks a management attach must pass first."""
    _management_preflight(_management_record(attachment))


def _management_route_is_owned(line: list[str], prefix: str) -> bool:
    if len(line) < 3 or line[:3] != ["ip", "route", prefix]:
        return False
    if len(line) < 4 or line[3].lower() != "null0":
        return False
    if "tag" not in line:
        return False
    tag_index = line.index("tag") + 1
    return tag_index < len(line) and line[tag_index] == str(MANAGEMENT_ROUTE_TAG)


def _management_route_configured_from(lines: list[list[str]], address: str) -> bool:
    prefix = _route_prefix(address)
    foreign = [line for line in lines if not _management_route_is_owned(line, prefix)]
    if foreign:
        raise ExternalIPProviderError(
            "ExternalIP /32 route is not owned by OSAC management attachments"
        )
    return bool(lines)


def _management_route_configured(address: str) -> bool:
    return _management_route_configured_from(_route_lines(address), address)


def _management_route_installed(address: str) -> bool:
    prefix = _route_prefix(address)
    result = _run(["vtysh", "-c", f"show ip fib {prefix}"], check=False)
    output = result.stdout
    if result.returncode == 0:
        return prefix in output and "blackhole" in output.lower()
    if "Network not in FIB" in output or "Network not in RIB" in output:
        return False
    raise ExternalIPProviderError(
        "could not verify the management /32 route"
    )


def _ensure_management_route(address: str) -> bool:
    prefix = _route_prefix(address)
    _run(
        [
            "vtysh",
            "-c",
            "configure terminal",
            "-c",
            f"ip route {prefix} Null0 tag {MANAGEMENT_ROUTE_TAG}",
            "-c",
            "end",
        ]
    )
    if not _management_route_installed(address):
        raise ExternalIPProviderError("ExternalIP /32 route did not converge")
    return True


def _withdraw_management_route(address: str) -> bool:
    prefix = _route_prefix(address)
    configured = _management_route_configured_from(_route_lines(address), address)
    changed = False
    if configured:
        _run(
            [
                "vtysh",
                "-c",
                "configure terminal",
                "-c",
                f"no ip route {prefix} Null0",
                "-c",
                "end",
            ]
        )
        changed = True
    if _route_lines(address):
        raise ExternalIPProviderError("ExternalIP /32 route remains after withdrawal")
    if _management_route_installed(address):
        raise ExternalIPProviderError("an ExternalIP /32 route remains after withdrawal")
    return changed


def _management_nat_rules(record: _ManagementRecord) -> list[list[str]]:
    # Translate on the external uplink (customers) and on tenant VirtualNetwork
    # host interfaces (NATGateway hairpin). Forwarding is gated separately by
    # conntrack DNAT state, the original destination, and the translated VIP;
    # a local management VIP is rejected before any write.
    rule = _dnat_rule(record["owner"], record["external_ip"], record["vip"])
    interfaces = [record["external_interface"], *record["tenant_interfaces"]]
    return [["-i", interface, *rule] for interface in interfaces]


def _management_forward_rules(
    record: _ManagementRecord,
) -> list[list[str]]:
    external = f"{record['external_ip']}/32"
    vip = f"{record['vip']}/32"
    owner = record["owner"]

    def inbound(interface: str) -> list[str]:
        return [
            "-i", interface,
            "-d", vip,
            "-m", "conntrack", "--ctstate", "DNAT", "--ctorigdst", external,
            "-m", "comment", "--comment", f"{owner}:in",
            "-j", "ACCEPT",
        ]

    outbound = [
        "-s", vip,
        "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "--ctorigdst", external,
        "-m", "comment", "--comment", f"{owner}:out",
        "-j", "ACCEPT",
    ]
    interfaces = [record["external_interface"], *record["tenant_interfaces"]]
    return [*(inbound(interface) for interface in interfaces), outbound]


def _verify_management_rule_grammar(rule: list[str], match: re.Match) -> None:
    """Require a foreign management rule's canonical grammar and selectors."""
    signature = _normalized_forwarding_signature(rule)
    # Another attachment owns this rule; require canonical grammar and
    # reject wildcard or extra selectors.
    try:
        origin = rule[rule.index("--ctorigdst") + 1]
    except (ValueError, IndexError) as error:
        raise ExternalIPProviderError(
            "management forwarding rule has no original destination"
        ) from error
    try:
        origin = _host_selector(
            origin, "management forwarding original destination"
        )
    except ExternalIPProviderError as error:
        raise ExternalIPProviderError(
            "management forwarding rule has an invalid original destination"
        ) from error
    if match.group(2) == "in":
        try:
            interface = rule[rule.index("-i") + 1]
            destination = rule[rule.index("-d") + 1]
        except (ValueError, IndexError) as error:
            raise ExternalIPProviderError(
                "management inbound forwarding rule is incomplete"
            ) from error
        _management_interface(interface, "management tenant interface")
        expected = [
            "-i", interface,
            "-d", destination,
            "-m", "conntrack", "--ctstate", "DNAT", "--ctorigdst", f"{origin}/32",
            "-m", "comment", "--comment", rule[rule.index("--comment") + 1],
            "-j", "ACCEPT",
        ]
    else:
        try:
            source = rule[rule.index("-s") + 1]
        except (ValueError, IndexError) as error:
            raise ExternalIPProviderError(
                "management reply forwarding rule is incomplete"
            ) from error
        expected = [
            "-s", source,
            "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED",
            "--ctorigdst", f"{origin}/32",
            "-m", "comment", "--comment", rule[rule.index("--comment") + 1],
            "-j", "ACCEPT",
        ]
    if signature != _normalized_forwarding_signature(expected):
        raise ExternalIPProviderError(
            "management forwarding rule is broader than its contract"
        )


def verify_management_forward_chain(rules: list[list[str]] | None = None) -> None:
    """Reject broad or foreign rules in the shared management chain.

    The caller has already seen the chain's FORWARD hook, so a failed read
    must not pass as an empty chain; only a successful empty listing or an
    explicitly supplied empty list is accepted.
    """
    if rules is None:
        rules = _chain_rules_for(MANAGEMENT_FORWARD_CHAIN, checked=True)
    if not rules:
        return
    for rule, match in _owned_forward_rules(rules, "management"):
        _verify_management_rule_grammar(rule, match)


def _verify_management_forward_chain(
    record: _ManagementRecord, rules: list[list[str]] | None = None
) -> None:
    if rules is None:
        rules = _chain_rules_for(MANAGEMENT_FORWARD_CHAIN)
    expected_signatures: dict[str, list[tuple[Any, ...]]] = {}
    for expected in _management_forward_rules(record):
        comment = expected[expected.index("--comment") + 1]
        expected_signatures.setdefault(comment, []).append(
            _normalized_forwarding_signature(expected)
        )
    for rule, match in _owned_forward_rules(rules, "management"):
        comment = rule[rule.index("--comment") + 1]
        signature = _normalized_forwarding_signature(rule)
        if comment.startswith(f"{record['owner']}:"):
            if signature not in expected_signatures.get(comment, []):
                raise ExternalIPProviderError(
                    "management forwarding rule is broader than its contract"
                )
            continue
        _verify_management_rule_grammar(rule, match)


def _first_host_isolation_drop(rules: list[list[str]]) -> int | None:
    """Return the earliest tenant-isolation DROP index in the parent chain."""
    pattern = f"{network.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    indices = [
        index
        for index, rule in enumerate(rules)
        if rule in (["-i", pattern, "-j", "DROP"], ["-o", pattern, "-j", "DROP"])
    ]
    return min(indices) if indices else None


def verify_management_forward_hook_order(rules: list[list[str]] | None = None) -> None:
    """Reject a management hook that tenant-isolation drops make unreachable.

    ``ensure_shared_chain`` anchors the hook after any present allow-chain
    hook, so a displaced anchor also places it below a drop that then filters
    tenant hairpin traffic. A failed parent read must not pass as an empty
    chain. The isolation drops need not exist: management attach can run
    before any VirtualNetwork is created.
    """
    if rules is None:
        rules = _chain_rules_for("FORWARD", checked=True)
    hooks = [
        ["-j", EXTERNAL_FORWARD_CHAIN],
        ["-j", NAT_GATEWAY_FORWARD_CHAIN],
        ["-j", MANAGEMENT_FORWARD_CHAIN],
    ]
    if rules.count(hooks[-1]) != 1:
        raise ExternalIPProviderError(
            "management forwarding chain must be hooked once in FORWARD"
        )
    present = [rules.index(hook) for hook in hooks if hook in rules]
    if present != sorted(present):
        raise ExternalIPProviderError(
            "AgentlessNet forwarding chain hooks are out of order in FORWARD"
        )
    first_drop = _first_host_isolation_drop(rules)
    if first_drop is not None and any(index > first_drop for index in present):
        raise ExternalIPProviderError(
            "AgentlessNet forwarding chain hook is below host isolation rules"
        )


def _ensure_management_forward_chain() -> bool:
    # Reject an existing invalid chain before the hook is installed or
    # promoted: a failed attach must not leave foreign or broad rules
    # reachable above the tenant isolation drops. A probe failure is only
    # absence when a plain create succeeds; otherwise the chain may exist
    # and must pass a checked read before it can be reached.
    probe = _run(
        ["iptables", "-w", "-t", "filter", "-S", MANAGEMENT_FORWARD_CHAIN],
        check=False,
    )
    if probe.returncode not in (0, 1):
        raise ExternalIPProviderError("could not read management forwarding chain")
    created = False
    if probe.returncode == 0:
        # Checked read: a failure here must not pass as an empty chain.
        verify_management_forward_chain()
    else:
        creation = _run(
            ["iptables", "-w", "-t", "filter", "-N", MANAGEMENT_FORWARD_CHAIN],
            check=False,
        )
        created = creation.returncode == 0
        if not created:
            # Creation failed because the chain exists, so it is not new:
            # require a successful read and grammar validation.
            verify_management_forward_chain()
    changed = _ensure_forward_chain(
        MANAGEMENT_FORWARD_CHAIN,
        [NAT_GATEWAY_FORWARD_CHAIN, EXTERNAL_FORWARD_CHAIN],
        None,
    )
    return changed or created


def _cleanup_management_chain() -> bool:
    return _cleanup_forward_chain(MANAGEMENT_FORWARD_CHAIN)


def reconcile_management_external_ip_attachment(
    attachment: dict[str, Any],
    retired_tenant_interfaces: list[str] | None = None,
) -> bool:
    """Install host DNAT for a provider management destination and publish its /32.

    ``retired_tenant_interfaces`` names saved hairpin interfaces whose
    VirtualNetwork has been deleted; their exact rules are removed before the
    active rule set is verified, while the saved row keeps them for detach.
    """
    record = _management_record(attachment)
    _management_preflight(record)
    changed = False
    if retired_tenant_interfaces:
        retired = sorted(set(retired_tenant_interfaces))
        retired_record = {**record, "tenant_interfaces": retired}
        # The generated rule sets also cover the external uplink; retirement
        # deletes only the rules whose inbound interface is a retired tenant
        # uplink, so the active external path and the reply rule are kept.
        for rule in _management_nat_rules(retired_record):
            if (
                rule[0] == "-i"
                and rule[1] in retired
                and rule[1] != record["external_interface"]
            ):
                changed = _delete_iptables_rule(
                    "nat", "PREROUTING", rule
                ) or changed
        for rule in _management_forward_rules(retired_record):
            if (
                rule[0] == "-i"
                and rule[1] in retired
                and rule[1] != record["external_interface"]
            ):
                changed = _delete_iptables_rule(
                    "filter", MANAGEMENT_FORWARD_CHAIN, rule
                ) or changed
    route_configured = _management_route_configured(record["external_ip"])
    for rule in _management_nat_rules(record):
        changed = _ensure_iptables_rule(
            "nat", "PREROUTING", rule, insert=False
        ) or changed
    changed = _ensure_management_forward_chain() or changed
    for rule in _management_forward_rules(record):
        changed = _ensure_iptables_rule(
            "filter", MANAGEMENT_FORWARD_CHAIN, rule, insert=True
        ) or changed
    _verify_management_forward_chain(record)
    # Check the whole parent order before publishing: a valid child chain is
    # still unreachable for tenant hairpin traffic when a displaced anchor
    # placed its hook below the host isolation drops.
    verify_management_forward_hook_order()
    if not route_configured:
        changed = _ensure_management_route(record["external_ip"]) or changed
    elif not _management_route_installed(record["external_ip"]):
        raise ExternalIPProviderError("ExternalIP /32 route did not converge")
    return changed


def delete_management_external_ip_attachment(attachment: dict[str, Any]) -> bool:
    """Withdraw the owned route, then remove only this attachment's host state."""
    record = _management_record(attachment)
    changed = _withdraw_management_route(record["external_ip"])
    for rule in _management_nat_rules(record):
        changed = _delete_iptables_rule(
            "nat", "PREROUTING", rule
        ) or changed
    for rule in _management_forward_rules(record):
        changed = _delete_iptables_rule(
            "filter", MANAGEMENT_FORWARD_CHAIN, rule
        ) or changed
    changed = _delete_external_conntrack(
        None, record["external_ip"], context="management"
    ) or changed
    changed = _cleanup_management_chain() or changed
    return changed
