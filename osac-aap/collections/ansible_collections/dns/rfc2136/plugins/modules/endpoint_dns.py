#!/usr/bin/python
"""Manage generation-guarded CaaS endpoint DNS on an RFC 2136 primary."""

from __future__ import annotations

import base64
import ipaddress
import re
from typing import NamedTuple

from ansible.module_utils.basic import AnsibleModule

try:
    import dns.exception
    import dns.flags
    import dns.message
    import dns.name
    import dns.query
    import dns.rcode
    import dns.rdataclass
    import dns.rdatatype
    import dns.rrset
    import dns.tsig
    import dns.update
except ImportError:
    HAS_DNSPYTHON = False
else:
    HAS_DNSPYTHON = True


DOCUMENTATION = r"""
---
module: endpoint_dns
short_description: Manage generation-guarded CaaS endpoint DNS
version_added: "1.0.0"
author:
  - OSAC project
description:
  - Initializes or advances endpoint TXT markers and replaces endpoint A RRsets using signed RFC 2136 transactions.
  - Confirms the published address and TTL using signed authoritative queries to the primary.
  - Revokes a generation and removes its A RRsets atomically, then verifies the retained marker and record absence.
  - The caller must own the persisted endpoint identity and generation.
requirements:
  - dnspython
options:
  operation:
    description: Lifecycle operation to perform.
    type: str
    choices: [initialize, activate_replacement, publish, revoke_and_remove]
    required: true
  endpoint_kind:
    description: Selects the managed marker and A owners.
    type: str
    choices: [api, ingress]
    required: true
  cluster_name:
    description: HostedCluster name as one DNS label.
    type: raw
    required: true
  base_domain:
    description: HostedCluster DNS base domain.
    type: raw
    required: true
  generation:
    description: Persisted positive decimal generation.
    type: raw
    required: true
  predecessor_generation:
    description:
      - Authorized predecessor. Required for replacement activation and optional for revocation.
      - Supply it for revocation when the persisted predecessor may still be current.
    type: raw
  zone:
    description: Authoritative update zone. If unset, use O(base_domain).
    type: raw
  address:
    description: IPv4 address, required only for publication.
    type: str
  ttl:
    description: TTL in seconds for publication only. Defaults to 1800 seconds.
    type: raw
  server:
    description: Literal IPv4 or IPv6 address of the writable primary.
    type: str
    required: true
  port:
    description: DNS port on the writable primary.
    type: raw
    default: 53
  protocol:
    description: Transport for updates and verification.
    type: str
    choices: [tcp, udp]
    default: tcp
  key_name:
    description: TSIG key name in DNS name form.
    type: str
    required: true
  key_algorithm:
    description: SHA-2 TSIG algorithm.
    type: str
    choices: [hmac-sha224, hmac-sha256, hmac-sha384, hmac-sha512]
    default: hmac-sha256
  key_secret:
    description: Base64-encoded TSIG key material.
    type: str
    required: true
attributes:
  check_mode:
    description: Validates input without contacting DNS.
    support: full
"""

EXAMPLES = r"""
- name: Publish the persisted API endpoint
  dns.rfc2136.endpoint_dns:
    operation: publish
    endpoint_kind: api
    cluster_name: example-cluster
    base_domain: clusters.example.test
    generation: 1
    address: 192.0.2.10
    server: 192.0.2.53
    key_name: osac-update
    key_secret: "{{ lookup('ansible.builtin.env', 'DNS_RFC2136_KEY_SECRET') }}"
  no_log: true
"""

RETURN = r"""
operation_verified:
  description: Whether execution verified the requested operation against the primary.
  type: bool
  returned: on success
failure:
  description: Fixed diagnostic category without DNS data.
  type: str
  returned: on failure
"""

LABEL = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?")
DECIMAL = re.compile(r"0|[1-9][0-9]*")
# The longer "revoked:" prefix must also fit in a 255-byte TXT string.
MAX_GENERATION = 10**247 - 1
TIMEOUT = 5

ARGUMENT_SPEC = {
    "operation": {
        "type": "str",
        "choices": ["initialize", "activate_replacement", "publish", "revoke_and_remove"],
        "required": True,
    },
    "endpoint_kind": {"type": "str", "choices": ["api", "ingress"], "required": True},
    "cluster_name": {"type": "raw", "required": True},
    "base_domain": {"type": "raw", "required": True},
    "generation": {"type": "raw", "required": True},
    "predecessor_generation": {"type": "raw"},
    "zone": {"type": "raw"},
    "address": {"type": "str"},
    "ttl": {"type": "raw"},
    "server": {"type": "str", "required": True},
    "port": {"type": "raw", "default": 53},
    "protocol": {"type": "str", "choices": ["tcp", "udp"], "default": "tcp"},
    "key_name": {"type": "str", "required": True},
    "key_algorithm": {
        "type": "str",
        "choices": ["hmac-sha224", "hmac-sha256", "hmac-sha384", "hmac-sha512"],
        "default": "hmac-sha256",
    },
    "key_secret": {"type": "str", "required": True, "no_log": True},
}


class DriverError(Exception):
    """Carries only a static diagnostic category."""


class EndpointRequest(NamedTuple):
    operation: str
    generation: int
    predecessor: int | None
    zone: dns.name.Name
    marker: dns.name.Name
    owners: tuple[dns.name.Name, ...]
    address: str | None
    ttl: int | None
    server: str
    port: int
    protocol: str
    key: dns.tsig.Key

    @property
    def active(self) -> str:
        return f'"active:{self.generation}"'

    @property
    def revoked(self) -> str:
        return f'"revoked:{self.generation}"'


def parse_decimal(value, low, high, failure="invalid_input") -> int:
    if isinstance(value, str) and len(value) <= len(str(high)) and DECIMAL.fullmatch(value):
        value = int(value)
    if type(value) is not int or not low <= value <= high:
        raise DriverError(failure)
    return value


def dns_name(value, failure="invalid_name") -> dns.name.Name:
    if not isinstance(value, str):
        raise DriverError(failure)
    labels = value.removesuffix(".").split(".")
    if len(value) > 254 or any(not LABEL.fullmatch(label) for label in labels):
        raise DriverError(failure)
    try:
        return dns.name.from_text(value.lower())
    except dns.exception.DNSException:
        raise DriverError(failure) from None


def parse_request(params: dict) -> EndpointRequest:
    operation = params["operation"]
    generation = parse_decimal(params["generation"], 1, MAX_GENERATION)
    predecessor = params["predecessor_generation"]
    address, ttl = params["address"], params["ttl"]
    if operation == "activate_replacement" or (operation == "revoke_and_remove" and predecessor is not None):
        predecessor = parse_decimal(predecessor, 1, MAX_GENERATION)
        if generation != predecessor + 1:
            raise DriverError("invalid_input")
    elif predecessor is not None or (operation == "initialize" and generation != 1):
        raise DriverError("invalid_input")
    if operation == "publish":
        try:
            address = str(ipaddress.IPv4Address(address))
        except (ValueError, TypeError):
            raise DriverError("invalid_address") from None
        ttl = 1800 if ttl is None else parse_decimal(ttl, 0, 2**31 - 1, "invalid_ttl")
    elif address is not None or ttl is not None:
        raise DriverError("invalid_input")

    cluster = params["cluster_name"]
    if not isinstance(cluster, str) or not LABEL.fullmatch(cluster):
        raise DriverError("invalid_name")
    base = dns_name(params["base_domain"])
    zone = base if params["zone"] is None else dns_name(params["zone"])
    kind = params["endpoint_kind"]
    prefixes = ((b"api",), (b"api-int",)) if kind == "api" else ((b"*", b"apps"),)
    suffix = (cluster.lower().encode("ascii"), *base.labels)
    try:
        marker = dns.name.Name((f"_osac-publish-{kind}".encode("ascii"), *suffix))
        owners = tuple(dns.name.Name((*prefix, *suffix)) for prefix in prefixes)
    except dns.exception.DNSException:
        raise DriverError("invalid_name") from None
    if not all(name.is_subdomain(zone) for name in (marker, *owners)):
        raise DriverError("out_of_zone")

    try:
        server = str(ipaddress.ip_address(params["server"]))
        if "%" in server:
            raise ValueError
    except ValueError:
        raise DriverError("invalid_server") from None
    port = parse_decimal(params["port"], 1, 65535, "invalid_port")
    key_name = dns_name(params["key_name"], "invalid_key")
    try:
        secret = base64.b64decode(params["key_secret"], validate=True)
    except ValueError:
        raise DriverError("invalid_key") from None
    if not secret:
        raise DriverError("invalid_key")
    key = dns.tsig.Key(key_name, secret, params["key_algorithm"])
    return EndpointRequest(
        operation, generation, predecessor, zone, marker, owners, address, ttl, server, port, params["protocol"], key
    )


def new_update(request: EndpointRequest) -> dns.update.Update:
    return dns.update.Update(request.zone, keyring=request.key, keyalgorithm=request.key.algorithm)


def build_update(request: EndpointRequest) -> dns.update.Update:
    message = new_update(request)
    if request.operation == "initialize":
        message.absent(request.marker)
        message.add(request.marker, 1800, "TXT", request.active)
    elif request.operation == "activate_replacement":
        message.present(request.marker, "TXT", f'"revoked:{request.predecessor}"')
        message.replace(request.marker, 1800, "TXT", request.active)
    else:
        message.present(request.marker, "TXT", request.active)
        for owner in request.owners:
            # An existing CNAME can silently suppress an A addition.
            message.absent(owner, "CNAME")
            message.replace(owner, request.ttl, "A", request.address)
    return message


def exchange(message: dns.message.Message, request: EndpointRequest) -> dns.message.Message:
    transport = dns.query.tcp if request.protocol == "tcp" else dns.query.udp
    try:
        response = transport(message, request.server, port=request.port, timeout=TIMEOUT)
    except (
        dns.message.UnknownTSIGKey,
        dns.tsig.BadAlgorithm,
        dns.tsig.BadKey,
        dns.tsig.BadSignature,
        dns.tsig.BadTime,
        dns.tsig.PeerError,
    ):
        raise DriverError("authentication") from None
    except (OSError, EOFError, dns.exception.Timeout):
        raise DriverError("transport") from None
    except dns.exception.FormError as error:
        # dnspython 2.9+ rejects an unsigned reply to a signed request here.
        raise DriverError("authentication" if "TSIG" in str(error) else "invalid_response") from None
    except (dns.exception.DNSException, ValueError):
        raise DriverError("invalid_response") from None
    if not response.had_tsig or response.keyname != request.key.name or response.keyalgorithm != request.key.algorithm:
        raise DriverError("authentication")
    if response.flags & dns.flags.TC:
        raise DriverError("invalid_response")
    return response


def require_success(response: dns.message.Message) -> None:
    rcode = response.rcode()
    if rcode != dns.rcode.NOERROR:
        failure = {
            dns.rcode.REFUSED: "refused",
            dns.rcode.NOTAUTH: "zone",
            dns.rcode.NOTZONE: "zone",
            dns.rcode.YXDOMAIN: "prerequisite",
            dns.rcode.YXRRSET: "prerequisite",
            dns.rcode.NXRRSET: "prerequisite",
        }.get(rcode, "invalid_response")
        raise DriverError(failure)


def query_primary(request: EndpointRequest, owner: dns.name.Name, rdtype: int) -> dns.message.Message:
    query = dns.message.make_query(owner, rdtype, flags=0)
    query.use_tsig(request.key, algorithm=request.key.algorithm)
    return exchange(query, request)


def read_singleton_rrset(
    response: dns.message.Message, owner: dns.name.Name, rdtype: int, failure: str
) -> dns.rrset.RRset:
    require_success(response)
    if not response.flags & dns.flags.AA or len(response.answer) != 1:
        raise DriverError(failure)
    rrset = response.answer[0]
    if (
        rrset.name != owner
        or rrset.rdtype != rdtype
        or rrset.rdclass != dns.rdataclass.IN
        or len(rrset) != 1
    ):
        raise DriverError(failure)
    return rrset


def confirm_active(request: EndpointRequest, *, require_literal: bool) -> None:
    response = query_primary(request, request.marker, dns.rdatatype.TXT)
    rrset = read_singleton_rrset(response, request.marker, dns.rdatatype.TXT, "verification")
    if rrset[0].strings != (f"active:{request.generation}".encode("ascii"),):
        raise DriverError("verification")
    if require_literal:
        # Unlike a query answer, a prerequisite cannot match a synthesized wildcard.
        proof = new_update(request)
        proof.present(request.marker, "TXT", request.active)
        require_success(exchange(proof, request))


def confirm_publication(request: EndpointRequest) -> None:
    # The primary can acknowledge the update but cap the stored TTL.
    for owner in request.owners:
        response = query_primary(request, owner, dns.rdatatype.A)
        rrset = read_singleton_rrset(response, owner, dns.rdatatype.A, "publication_verification")
        if rrset.ttl != request.ttl or rrset[0].address != request.address:
            raise DriverError("publication_verification")


def require_absence(response: dns.message.Message, zone: dns.name.Name, failure: str) -> None:
    if response.rcode() != dns.rcode.NXDOMAIN:
        require_success(response)
    # A negative answer must be from the configured zone, not a referral or
    # a negative answer from a different zone served by the same primary.
    if not response.flags & dns.flags.AA or response.answer or not any(
        rrset.name == zone and rrset.rdtype == dns.rdatatype.SOA and rrset.rdclass == dns.rdataclass.IN
        for rrset in response.authority
    ):
        raise DriverError(failure)


def revocation_prerequisite(request: EndpointRequest) -> str | None:
    response = query_primary(request, request.marker, dns.rdatatype.TXT)
    if not response.answer and response.rcode() in (dns.rcode.NXDOMAIN, dns.rcode.NOERROR):
        require_absence(response, request.zone, "cleanup_verification")
        if request.generation == 1:
            return None
        raise DriverError("prerequisite")

    candidates = [request.active, request.revoked]
    if request.predecessor is not None:
        candidates.append(f'"revoked:{request.predecessor}"')
    rrset = read_singleton_rrset(response, request.marker, dns.rdatatype.TXT, "cleanup_verification")
    for marker in candidates:
        if rrset[0].strings == (marker[1:-1].encode("ascii"),):
            return marker
    raise DriverError("prerequisite")


def revoke_and_remove(request: EndpointRequest) -> bool:
    # Readback can select a prerequisite, but only the primary's conditional
    # update can authorize a change. A race fails the job and retries afresh.
    expected = revocation_prerequisite(request)
    message = new_update(request)
    if expected is None:
        message.absent(request.marker)
        message.add(request.marker, 1800, "TXT", request.revoked)
    else:
        message.present(request.marker, "TXT", expected)
        if expected != request.revoked:
            message.replace(request.marker, 1800, "TXT", request.revoked)
    for owner in request.owners:
        message.delete(owner, "A")

    # A clean query alone cannot confirm a transaction with a lost reply.
    require_success(exchange(message, request))
    for owner in request.owners:
        response = query_primary(request, owner, dns.rdatatype.A)
        require_absence(response, request.zone, "cleanup_verification")
    # Check the marker last to detect a replacement during readback.
    response = query_primary(request, request.marker, dns.rdatatype.TXT)
    rrset = read_singleton_rrset(response, request.marker, dns.rdatatype.TXT, "cleanup_verification")
    if rrset[0].strings != (f"revoked:{request.generation}".encode("ascii"),):
        raise DriverError("cleanup_verification")
    return True


def apply_request(request: EndpointRequest) -> bool:
    if request.operation == "revoke_and_remove":
        return revoke_and_remove(request)
    response = exchange(build_update(request), request)
    retry_code = {
        "initialize": dns.rcode.YXDOMAIN,
        "activate_replacement": dns.rcode.NXRRSET,
    }.get(request.operation)
    if response.rcode() == retry_code:
        confirm_active(request, require_literal=True)
        return False
    require_success(response)
    if request.operation == "publish":
        confirm_publication(request)
    else:
        confirm_active(request, require_literal=False)
    return True


def main() -> None:
    module = AnsibleModule(argument_spec=ARGUMENT_SPEC, supports_check_mode=True)
    try:
        if not HAS_DNSPYTHON:
            raise DriverError("missing_dependency")
        request = parse_request(module.params)
        changed = False if module.check_mode else apply_request(request)
    except DriverError as error:
        module.fail_json(msg="RFC 2136 endpoint operation failed.", failure=error.args[0])
    module.exit_json(changed=changed, operation_verified=not module.check_mode)


if __name__ == "__main__":
    main()
