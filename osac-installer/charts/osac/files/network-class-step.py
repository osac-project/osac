#!/usr/bin/env python3
"""The installer's NetworkClass step.

Creates the NetworkClass through the fulfillment private API when none exists.
When one exists, it fails on a changed fabric_manager, k8s_manager,
secondary_k8s_manager, spec.defaults, spec.east_west_capabilities,
spec.external_ip_protocol_ports or spec.address_plan: the NetworkClass spec is
immutable after creation. While a record is still deleting, the step waits for
it to disappear: the one-NetworkClass gate blocks its replacement.

Input: the JSON in NETWORK_CLASS_STEP_INPUT (rendered by the osac chart's
osac.networking.stepInput helper), the access token in AUTH_TOKEN, the API URL
in FULFILLMENT_URL and the CA bundle in FULFILLMENT_CA_FILE.
"""

from __future__ import annotations

import ipaddress
import json
import os
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

NETWORK_CLASSES = "/api/private/v1/network_classes"
TITLE = "OSAC NetworkClass"
DESCRIPTION = "Default NetworkClass created by the OSAC installer."

# gRPC status codes in grpc-gateway error bodies.
ALREADY_EXISTS = 6
FAILED_PRECONDITION = 9

DEFAULTS_PATH = "global.networking.networkClass.defaults"
PLAN_PATH = "global.networking.networkClass.addressPlan"
EXCLUDED_PATH = "global.networking.excludedIpv4Cidrs"
SECONDARY_PATH = "global.networking.secondaryK8sManager"
PAIRS_PATH = "global.networking.kubernetesOnly.externalIPProtocolPorts"
PLAN_SHARES = (("overlay", "overlay"), ("fabric", "fabric"), ("lb_vip", "lbVip"))

# The chart names the protocols the way the NetworkClass CR does; the private
# API carries the proto enum names.
PROTOCOL_TO_API = {
    "TCP": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP",
    "UDP": "EXTERNAL_IP_SERVICE_PROTOCOL_UDP",
}
API_TO_PROTOCOL = {api: name for name, api in PROTOCOL_TO_API.items()}


class StepError(Exception):
    """A failure that ends the step with its message."""


class APIError(Exception):
    """An HTTP error response from the fulfillment API."""

    def __init__(self, status: int, body: dict):
        """Store the HTTP status and the parsed grpc-gateway error body."""
        self.status = status
        self.code = body.get("code") if isinstance(body, dict) else None
        self.message = body.get("message", "") if isinstance(body, dict) else ""
        super().__init__(f"HTTP {status}: {self.message or body}")

    @property
    def retryable(self) -> bool:
        """Whether the request can succeed again later without new input."""
        return self.status == 409 or self.code in (ALREADY_EXISTS, FAILED_PRECONDITION)

    @property
    def failed_precondition(self) -> bool:
        """Whether the API reported a failed precondition (grpc code 9)."""
        return self.code == FAILED_PRECONDITION


class Client:
    """Minimal JSON-over-HTTPS client for the fulfillment internal API."""

    def __init__(self, base_url: str, token: str, ca_file: str | None = None):
        """Point the client at base_url, authenticating with a bearer token."""
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.context = ssl.create_default_context(cafile=ca_file) if ca_file else None

    def request(self, method: str, path: str, body: dict | None = None) -> dict:
        """Run one request and return the parsed JSON response."""
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(self.base_url + path, data=data, method=method)
        req.add_header("Authorization", f"Bearer {self.token}")
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=30, context=self.context) as resp:
                text = resp.read().decode()
        except urllib.error.HTTPError as err:
            text = err.read().decode()
            try:
                parsed = json.loads(text)
            except ValueError:
                parsed = {"message": text}
            raise APIError(err.code, parsed) from None
        return json.loads(text) if text else {}


def _network(value: str, field: str) -> ipaddress.IPv4Network:
    """Parse a canonical IPv4 CIDR or fail with the field's path."""
    try:
        return ipaddress.IPv4Network(value, strict=True)
    except (ValueError, TypeError):
        # The value stays out of the message: the step's log is collected on
        # failure, and the CIDR is customer infrastructure data.
        raise StepError(f"{field} must be a canonical IPv4 CIDR (host bits must be zero)") from None


def prefix_limit(plan: dict) -> int:
    """Return the smallest subnet prefix the address plan can allocate."""
    sixteenths = [round(plan[share] * 16) for share, _ in PLAN_SHARES if plan[share] > 0]
    for exp, m in reversed(list(enumerate((1, 2, 4, 8, 16)))):
        if all(n % m == 0 for n in sixteenths):
            return 24 + exp
    return 24


def normalize_plan(plan: dict | None) -> dict:
    """Fill the plan's missing shares with zero and return it keyed like PLAN_SHARES."""
    plan = plan or {}
    return {share: float(plan.get(share) or 0) for share, _ in PLAN_SHARES}


def validate(inp: dict) -> None:
    """Re-check the values the chart validated, plus the rules render time cannot."""
    services = inp.get("services", {})
    k8s_manager = inp.get("k8s_manager") or ""
    if inp.get("secondary_k8s_manager"):
        if not inp["provisioning_enabled"]:
            raise StepError("secondaryK8sManager needs provider networking enabled")
        if not k8s_manager:
            raise StepError(f"{SECONDARY_PATH} needs global.networking.k8sManager (set cudn_evpn)")
        if not inp["fabric_manager"]:
            raise StepError(f"{SECONDARY_PATH} needs a Fabric Manager: the Kubernetes-only profile does not support it")
        if not services.get("vmaas"):
            raise StepError(f"{SECONDARY_PATH} needs VMaaS: set global.services.vmaas.enabled=true")
    plan = normalize_plan(inp["address_plan"])
    for share, name in PLAN_SHARES:
        value = plan[share]
        if value != value or not 0 <= value <= 1 or value * 16 != int(value * 16):
            raise StepError(f"{PLAN_PATH}.{name} must be a multiple of 0.0625 from 0 to 1 (got {value})")
    total = sum(plan.values())
    if total != 1:
        raise StepError(f"{PLAN_PATH} shares must sum to exactly 1 (got {total})")
    if (plan["overlay"] > 0) != bool(k8s_manager):
        raise StepError(f"{PLAN_PATH}.overlay must be greater than 0 exactly when global.networking.k8sManager is set")
    if services.get("vmaas") and not k8s_manager:
        raise StepError("global.networking.k8sManager is required when VMaaS is enabled (set cudn_evpn)")
    if (services.get("bmaas") or services.get("caas")) and plan["fabric"] == 0:
        raise StepError(f"{PLAN_PATH}.fabric must be greater than 0 when BMaaS or CaaS is enabled")
    if services.get("caas") and plan["lb_vip"] == 0:
        raise StepError(f"{PLAN_PATH}.lbVip must be greater than 0 when CaaS is enabled")

    defaults = inp["defaults"]
    vn = _network(defaults["virtual_network_ipv4_cidr"], f"{DEFAULTS_PATH}.virtualNetworkIPv4CIDR")
    subnet = _network(defaults["subnet_ipv4_cidr"], f"{DEFAULTS_PATH}.subnetIPv4CIDR")
    if not subnet.subnet_of(vn):
        raise StepError(f"{DEFAULTS_PATH}.subnetIPv4CIDR must be inside virtualNetworkIPv4CIDR")
    limit = prefix_limit(plan)
    if subnet.prefixlen > limit:
        raise StepError(
            f"{DEFAULTS_PATH}.subnetIPv4CIDR prefix /{subnet.prefixlen} is longer than "
            f"the address plan's prefix limit /{limit}"
        )
    for direction, name in (("ingress_rules", "ingressRules"), ("egress_rules", "egressRules")):
        for i, rule in enumerate(defaults.get(direction) or []):
            _network(rule.get("ipv4_cidr"), f"{DEFAULTS_PATH}.{name}[{i}].ipv4Cidr")
            if "port_from" in rule and "port_to" in rule and rule["port_from"] > rule["port_to"]:
                raise StepError(
                    f"{DEFAULTS_PATH}.{name}[{i}]: portFrom ({rule['port_from']}) must be <= portTo ({rule['port_to']})"
                )

    _pairs(inp.get("external_ip_protocol_ports"))

    excluded = [
        _network(cidr, f"{EXCLUDED_PATH}[{i}]")
        for i, cidr in enumerate(inp.get("excluded_ipv4_cidrs") or [])
    ]
    for i, cidr in enumerate(excluded):
        if cidr.overlaps(vn):
            # The CIDRs stay out of the message: the step's log is collected
            # on failure, and both ranges are customer infrastructure data.
            raise StepError(f"{EXCLUDED_PATH}[{i}] overlaps the default VirtualNetwork CIDR")


def _pairs(pairs: list | None) -> list:
    """Validate the inbound pairs and project them to (protocol, port).

    The list is empty unless the installation is Kubernetes-only: a Netris
    ExternalIP is an address mapping, not a port surface, so the chart leaves
    the section out. The chart checks the length, protocol, port and duplicate
    rules; this re-check covers the values a rollout reuses from a stored
    NetworkClass.
    """
    projected = []
    seen = {}
    for i, pair in enumerate(pairs):
        protocol = pair.get("protocol") if isinstance(pair, dict) else None
        if protocol not in PROTOCOL_TO_API:
            raise StepError(f"{PAIRS_PATH}[{i}].protocol must be TCP or UDP")
        port = pair.get("port")
        if isinstance(port, bool) or not isinstance(port, int) or not 1 <= port <= 65535:
            raise StepError(f"{PAIRS_PATH}[{i}].port must be an integer from 1 to 65535")
        if (protocol, port) in seen:
            raise StepError(
                f"{PAIRS_PATH} must not repeat a protocol and port pair: "
                f"{protocol}/{port} appears at [{seen[(protocol, port)]}] and [{i}]"
            )
        seen[(protocol, port)] = i
        projected.append((protocol, port))
    return projected


def _rules(rules: list | None) -> list:
    """Project security rules to the fields the NetworkClass spec carries."""
    return [
        {
            "protocol": rule.get("protocol", ""),
            "ipv4_cidr": rule.get("ipv4_cidr", ""),
            "port_from": rule.get("port_from"),
            "port_to": rule.get("port_to"),
        }
        for rule in rules or []
    ]


def _defaults(defaults: dict | None) -> dict:
    """Project defaults to the comparable field set shared by stored and wanted."""
    defaults = defaults or {}
    return {
        "virtual_network_ipv4_cidr": defaults.get("virtual_network_ipv4_cidr", ""),
        "subnet_ipv4_cidr": defaults.get("subnet_ipv4_cidr", ""),
        "ingress_rules": _rules(defaults.get("ingress_rules")),
        "egress_rules": _rules(defaults.get("egress_rules")),
    }


def changed_fields(stored: dict, inp: dict) -> list[str]:
    """List the NetworkClass fields the stored class would need changed."""
    spec = stored.get("spec") or {}
    stored_ew = bool((spec.get("east_west_capabilities") or {}).get("supports_east_west_ethernet"))
    wanted_ew = bool(inp["east_west_capabilities"].get("supports_east_west_ethernet"))
    fields = []
    if (stored.get("fabric_manager") or "") != inp["fabric_manager"]:
        fields.append("fabric_manager")
    if (stored.get("k8s_manager") or "") != (inp.get("k8s_manager") or ""):
        fields.append("k8s_manager")
    if (stored.get("secondary_k8s_manager") or "") != (inp.get("secondary_k8s_manager") or ""):
        fields.append("secondary_k8s_manager")
    if _defaults(spec.get("defaults")) != _defaults(inp["defaults"]):
        fields.append("spec.defaults")
    if stored_ew != wanted_ew:
        fields.append("spec.east_west_capabilities")
    if _stored_pairs(spec.get("external_ip_protocol_ports")) != _pairs(inp.get("external_ip_protocol_ports")):
        fields.append("spec.external_ip_protocol_ports")
    return fields


def _stored_pairs(pairs: list | None) -> list:
    """Project the API's enum names to the chart's names for comparison."""
    projected = []
    for pair in pairs or []:
        pair = pair or {}
        protocol = pair.get("protocol") or ""
        projected.append((API_TO_PROTOCOL.get(protocol, protocol), pair.get("port")))
    return projected


def create_body(inp: dict) -> dict:
    """Build the POST body that creates the NetworkClass from the step input."""
    body = {
        "title": TITLE,
        "description": DESCRIPTION,
        "fabric_manager": inp["fabric_manager"],
        "spec": {
            "defaults": inp["defaults"],
            "east_west_capabilities": inp["east_west_capabilities"],
            "external_ip_protocol_ports": [
                {"protocol": PROTOCOL_TO_API[protocol], "port": port}
                for protocol, port in _pairs(inp.get("external_ip_protocol_ports"))
            ],
            "address_plan": normalize_plan(inp["address_plan"]),
        },
    }
    if inp.get("k8s_manager"):
        body["k8s_manager"] = inp["k8s_manager"]
    if inp.get("secondary_k8s_manager"):
        body["secondary_k8s_manager"] = inp["secondary_k8s_manager"]
    return body


def run(client: Client, inp: dict, attempts: int = 30, delay: float = 10, sleep=time.sleep) -> str:
    """Run the step; return what it did, or raise StepError."""
    validate(inp)
    plan = normalize_plan(inp["address_plan"])
    for attempt in range(1, attempts + 1):
        items = client.request("GET", NETWORK_CLASSES).get("items") or []
        if len(items) > 1:
            raise StepError(f"expected at most one NetworkClass, found {len(items)}")
        if not items:
            try:
                client.request("POST", NETWORK_CLASSES, create_body(inp))
                return "created"
            except APIError as err:
                # A previous NetworkClass may still be deleting (Replacing the NetworkClass).
                if err.retryable and attempt < attempts:
                    print(f"NetworkClass create not possible yet ({err}); retrying", file=sys.stderr)
                    sleep(delay)
                    continue
                raise StepError(f"creating the NetworkClass failed: {err}") from None

        stored = items[0]
        if (stored.get("metadata") or {}).get("deletion_timestamp"):
            # Replacing the NetworkClass: the previous record is still going away and the
            # one-NetworkClass gate keeps the replacement from being created.
            if attempt < attempts:
                print("NetworkClass is still deleting; waiting", file=sys.stderr)
                sleep(delay)
                continue
            raise StepError(
                "NetworkClass is still deleting; wait for the deletion to finish and roll out again"
            )
        fields = changed_fields(stored, inp)
        stored_plan = normalize_plan((stored.get("spec") or {}).get("address_plan"))
        if stored_plan != plan:
            # The plan in force (explicit or derived from the enabled services) must match: the NetworkClass spec,
            # address plan included, never changes after installation.
            fields.append("spec.address_plan")
        if fields:
            raise StepError(
                f"NetworkClass {', '.join(fields)} cannot change after installation; see Replacing the NetworkClass"
            )
        return "unchanged"
    raise StepError("NetworkClass step did not finish")


def main() -> int:
    """Run the step from its environment and return the process exit code."""
    inp = json.loads(os.environ["NETWORK_CLASS_STEP_INPUT"])
    client = Client(
        os.environ.get("FULFILLMENT_URL", "https://fulfillment-internal-api:8001"),
        os.environ["AUTH_TOKEN"],
        os.environ.get("FULFILLMENT_CA_FILE") or None,
    )
    try:
        result = run(client, inp)
    except StepError as err:
        print(f"ERROR: {err}", file=sys.stderr)
        return 1
    print(f"NetworkClass {result}.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
