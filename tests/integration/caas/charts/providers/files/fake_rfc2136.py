"""CaaS authoritative RFC 2136 DNS fixture for endpoint lifecycle tests."""

from __future__ import annotations

import base64
import http.server
import json
import os
import signal
import socketserver
import struct
import threading
import urllib.parse
import xml.etree.ElementTree as ET
import xml.parsers.expat as expat

import dns.exception
import dns.flags
import dns.message
import dns.name
import dns.opcode
import dns.rcode
import dns.rdataclass
import dns.rdatatype
import dns.rrset
import dns.tsig

ROUTE53_NAMESPACE = "https://route53.amazonaws.com/doc/2013-04-01/"
ROUTE53_ZONE_ID = "ZCAASITFIXTURE"
ET.register_namespace("", ROUTE53_NAMESPACE)


def route53_element(parent: ET.Element, name: str, value: object | None = None) -> ET.Element:
    """Build one namespaced Route 53 response element."""
    element = ET.SubElement(parent, f"{{{ROUTE53_NAMESPACE}}}{name}")
    if value is not None:
        element.text = str(value)
    return element


def route53_child(parent: ET.Element, name: str) -> ET.Element | None:
    """Find one direct Route 53 request element regardless of its prefix."""
    return next((child for child in parent if child.tag.rsplit("}", 1)[-1] == name), None)


def route53_text(parent: ET.Element, *names: str) -> str:
    """Read a required nested Route 53 request value."""
    current = parent
    for name in names:
        child = route53_child(current, name)
        if child is None:
            raise ValueError(f"missing Route 53 {name}")
        current = child
    return current.text or ""


def route53_xml(root: ET.Element) -> bytes:
    """Serialize an AWS Query XML response."""
    return ET.tostring(root, encoding="utf-8", xml_declaration=True)


def parse_route53_request(data: bytes) -> ET.Element:
    """Parse a Route 53 request without accepting DTDs or entity declarations."""
    builder = ET.TreeBuilder()
    parser = expat.ParserCreate(namespace_separator="}")
    parser.SetParamEntityParsing(expat.XML_PARAM_ENTITY_PARSING_NEVER)

    def expanded(name: str) -> str:
        return "{" + name if "}" in name else name

    def start(name: str, attributes: dict[str, str]) -> None:
        builder.start(expanded(name), {expanded(key): value for key, value in attributes.items()})

    def reject_doctype(*_args: object) -> None:
        raise ValueError("Route 53 requests cannot contain a DTD")

    parser.StartElementHandler = start
    parser.EndElementHandler = lambda name: builder.end(expanded(name))
    parser.CharacterDataHandler = builder.data
    parser.StartDoctypeDeclHandler = reject_doctype
    parser.Parse(data, True)
    return builder.close()


class State:
    """Small single-zone store for signed updates and authoritative queries."""

    def __init__(self) -> None:
        secret = base64.b64decode(os.environ["DNS_RFC2136_KEY_SECRET"], validate=True)
        self.zone = dns.name.from_text(os.environ["DNS_ZONE"])
        self.key = dns.tsig.Key(
            os.environ["DNS_RFC2136_KEY_NAME"],
            secret,
            os.environ.get("DNS_RFC2136_KEY_ALGORITHM", "hmac-sha256"),
        )
        self.records: dict[tuple[dns.name.Name, int], tuple[int, set[str]]] = {}
        self.failed_writes: set[dns.name.Name] = set()
        self.updates = 0
        self.lock = threading.Lock()

    def handle(self, wire: bytes) -> bytes | None:
        """Apply one protocol request and return its DNS response."""
        with self.lock:
            try:
                try:
                    request = dns.message.from_wire(wire, keyring={self.key.name: self.key})
                    bad_key = False
                except (dns.message.UnknownTSIGKey, dns.tsig.BadSignature, dns.tsig.BadAlgorithm, dns.tsig.BadKey):
                    request = dns.message.from_wire(wire, keyring=False)
                    bad_key = True
            except dns.exception.FormError:
                return None

            response = dns.message.make_response(request)
            if bad_key:
                response.tsig = None
                response.set_rcode(dns.rcode.NOTAUTH)
                return response.to_wire()

            if request.opcode() == dns.opcode.UPDATE:
                if not request.had_tsig:
                    response.set_rcode(dns.rcode.REFUSED)
                else:
                    response.set_rcode(self.update(request))
            elif request.opcode() == dns.opcode.QUERY:
                self.query(request, response)
            else:
                response.set_rcode(dns.rcode.REFUSED)
            return response.to_wire()

    def query(self, request: dns.message.Message, response: dns.message.Message) -> None:
        if not request.question:
            response.set_rcode(dns.rcode.FORMERR)
            return
        response.flags |= dns.flags.AA
        question = request.question[0]
        record = self.records.get((question.name, question.rdtype))
        query_name_exists = any(
            owner == question.name or owner.is_subdomain(question.name)
            for owner, _ in self.records
        )
        wildcard_owner_exists = False

        if record is None and not query_name_exists and len(question.name.labels) > 1:
            wildcard_name = dns.name.Name((b"*",) + question.name.labels[1:])
            wildcard_owner_exists = any(owner == wildcard_name for owner, _ in self.records)
            record = self.records.get((wildcard_name, question.rdtype))

        if record is not None:
            ttl, values = record
            response.answer.append(
                dns.rrset.from_text_list(question.name, ttl, "IN", question.rdtype, sorted(values))
            )
            return

        if not query_name_exists and not wildcard_owner_exists:
            response.set_rcode(dns.rcode.NXDOMAIN)
        response.authority.append(
            dns.rrset.from_text(self.zone, 60, "IN", "SOA", f"ns.{self.zone} hostmaster.{self.zone} 1 60 60 60 60")
        )

    def update(self, request: dns.message.Message) -> int:
        if len(request.zone) != 1 or request.zone[0].name != self.zone:
            return dns.rcode.NOTAUTH
        for rrset in (*request.prerequisite, *request.update):
            if not rrset.name.is_subdomain(self.zone):
                return dns.rcode.NOTZONE
        if any(rrset.name in self.failed_writes for rrset in request.update):
            return dns.rcode.SERVFAIL

        for rrset in request.prerequisite:
            record = self.records.get((rrset.name, rrset.rdtype))
            if rrset.ttl or (rrset.deleting is not None and rrset):
                return dns.rcode.FORMERR
            if rrset.deleting == dns.rdataclass.NONE:
                if rrset.rdtype == dns.rdatatype.ANY:
                    if any(owner == rrset.name for owner, _ in self.records):
                        return dns.rcode.YXDOMAIN
                elif record is not None:
                    return dns.rcode.YXRRSET
            elif rrset.deleting is None:
                wanted = {item.to_text() for item in rrset}
                if record is None or record[1] != wanted:
                    return dns.rcode.NXRRSET
            else:
                return dns.rcode.FORMERR

        for rrset in request.update:
            key = (rrset.name, rrset.rdtype)
            if rrset.deleting is None:
                _, values = self.records.get(key, (rrset.ttl, set()))
                self.records[key] = (rrset.ttl, values | {item.to_text() for item in rrset})
            elif rrset.deleting == dns.rdataclass.ANY:
                if rrset.rdtype == dns.rdatatype.ANY:
                    for current in [item for item in self.records if item[0] == rrset.name]:
                        del self.records[current]
                else:
                    self.records.pop(key, None)
        if request.update:
            self.updates += 1
        return dns.rcode.NOERROR

    def snapshot(self) -> dict[str, object]:
        with self.lock:
            records = []
            for (owner, record_type), (ttl, values) in sorted(
                self.records.items(), key=lambda item: (item[0][0].to_text(), item[0][1])
            ):
                records.append({
                    "name": owner.to_text(),
                    "type": dns.rdatatype.to_text(record_type),
                    "ttl": ttl,
                    "values": sorted(values),
                })
            return {
                "zone": self.zone.to_text(),
                "updates": self.updates,
                "records": records,
                "failedWrites": sorted(name.to_text() for name in self.failed_writes),
            }

    def set_write_failure(self, name: str, enabled: bool) -> None:
        """Fail writes for one DNS owner while preserving all other records."""
        owner = dns.name.from_text(name)
        if not owner.is_subdomain(self.zone) or owner == self.zone:
            raise ValueError("invalid DNS write-failure owner")
        with self.lock:
            if enabled:
                self.failed_writes.add(owner)
            else:
                self.failed_writes.discard(owner)

    def route53_record_sets(self) -> list[tuple[str, str, int, list[str]]]:
        """Return a stable Route 53 view of the authoritative A records."""
        with self.lock:
            return [
                (owner.to_text(), dns.rdatatype.to_text(record_type), ttl, sorted(values))
                for (owner, record_type), (ttl, values) in sorted(
                    self.records.items(), key=lambda item: (item[0][0].to_text(), item[0][1])
                )
                if record_type == dns.rdatatype.A
            ]

    def route53_change(self, action: str, name: str, record_type: str, ttl: int, values: set[str]) -> int:
        """Apply a Route 53 change to the same records served by DNS queries."""
        owner = dns.name.from_text(name)
        if not owner.is_subdomain(self.zone) or record_type != "A" or not values or ttl < 1:
            raise ValueError("invalid Route 53 record set")
        key = (owner, dns.rdatatype.A)
        with self.lock:
            if owner in self.failed_writes:
                raise TemporaryDNSFailure("DNS writes are temporarily unavailable")
            current = self.records.get(key)
            if action == "CREATE" and current is None:
                self.records[key] = (ttl, values)
            elif action == "UPSERT":
                self.records[key] = (ttl, values)
            elif action == "DELETE" and current == (ttl, values):
                del self.records[key]
            else:
                raise ValueError("Route 53 deletion does not match the stored record set")
            self.updates += 1
            return self.updates


class TCPHandler(socketserver.StreamRequestHandler):
    def handle(self) -> None:
        while True:
            header = self.rfile.read(2)
            if len(header) != 2:
                return
            (length,) = struct.unpack("!H", header)
            wire = self.rfile.read(length)
            if len(wire) != length:
                return
            response = self.server.state.handle(wire)
            if response is not None:
                self.wfile.write(struct.pack("!H", len(response)) + response)


class UDPHandler(socketserver.BaseRequestHandler):
    def handle(self) -> None:
        wire, sock = self.request
        response = self.server.state.handle(wire)
        if response is not None:
            sock.sendto(response, self.client_address)


class AdminHandler(http.server.BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        if self.path != "/__admin/state":
            self.send_error(404)
            return
        body = json.dumps(self.server.state.snapshot(), sort_keys=True).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_PUT(self) -> None:
        """Toggle one record owner's temporary write failure for a test case."""
        if self.path != "/__admin/write-failure":
            self.send_error(404)
            return
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if length < 1 or length > 512:
                raise ValueError("invalid DNS fault request length")
            request = json.loads(self.rfile.read(length))
            if (
                not isinstance(request, dict)
                or not isinstance(request.get("name"), str)
                or type(request.get("enabled")) is not bool
            ):
                raise ValueError("invalid DNS fault request")
            self.server.state.set_write_failure(request["name"], request["enabled"])
        except (ValueError, TypeError, KeyError):
            self.send_error(400, "invalid DNS fault request")
            return
        self.send_response(204)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *_: object) -> None:
        return


class Route53Handler(http.server.BaseHTTPRequestHandler):
    """Serve the Route 53 operations used by the production Ansible DNS role."""

    def do_GET(self) -> None:
        """List the fixture zone and records or report a completed change."""
        path = urllib.parse.urlsplit(self.path).path.rstrip("/")
        if path == "/2013-04-01/hostedzone":
            root = ET.Element(f"{{{ROUTE53_NAMESPACE}}}ListHostedZonesResponse")
            zones = route53_element(root, "HostedZones")
            zone = route53_element(zones, "HostedZone")
            route53_element(zone, "Id", f"/hostedzone/{ROUTE53_ZONE_ID}")
            route53_element(zone, "Name", self.server.state.zone.to_text())
            route53_element(zone, "CallerReference", "caas-it")
            config = route53_element(zone, "Config")
            route53_element(config, "PrivateZone", "false")
            route53_element(root, "IsTruncated", "false")
            route53_element(root, "MaxItems", "100")
            self.send_xml(200, root)
            return
        if path == f"/2013-04-01/hostedzone/{ROUTE53_ZONE_ID}/rrset":
            root = ET.Element(f"{{{ROUTE53_NAMESPACE}}}ListResourceRecordSetsResponse")
            sets = route53_element(root, "ResourceRecordSets")
            for name, record_type, ttl, values in self.server.state.route53_record_sets():
                record_set = route53_element(sets, "ResourceRecordSet")
                route53_element(record_set, "Name", name)
                route53_element(record_set, "Type", record_type)
                route53_element(record_set, "TTL", ttl)
                records = route53_element(record_set, "ResourceRecords")
                for value in values:
                    route53_element(route53_element(records, "ResourceRecord"), "Value", value)
            route53_element(root, "IsTruncated", "false")
            route53_element(root, "MaxItems", "300")
            self.send_xml(200, root)
            return
        if path.startswith("/2013-04-01/change/"):
            root = ET.Element(f"{{{ROUTE53_NAMESPACE}}}GetChangeResponse")
            info = route53_element(root, "ChangeInfo")
            route53_element(info, "Id", path.removeprefix("/2013-04-01"))
            route53_element(info, "Status", "INSYNC")
            route53_element(info, "SubmittedAt", "2026-01-01T00:00:00Z")
            self.send_xml(200, root)
            return
        self.send_error(404)

    def do_POST(self) -> None:
        """Apply one Route 53 record change to the authoritative DNS state."""
        if urllib.parse.urlsplit(self.path).path.rstrip("/") != f"/2013-04-01/hostedzone/{ROUTE53_ZONE_ID}/rrset":
            self.send_error(404)
            return
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if length < 1 or length > 1 << 20:
                raise ValueError("invalid Route 53 request length")
            request = parse_route53_request(self.rfile.read(length))
            changes = route53_child(route53_child(request, "ChangeBatch"), "Changes")
            change = route53_child(changes, "Change")
            record_set = route53_child(change, "ResourceRecordSet")
            records = route53_child(record_set, "ResourceRecords")
            if None in (changes, change, record_set, records):
                raise ValueError("incomplete Route 53 change")
            values = {route53_text(record, "Value") for record in records}
            change_id = self.server.state.route53_change(
                route53_text(change, "Action"),
                route53_text(record_set, "Name"),
                route53_text(record_set, "Type"),
                int(route53_text(record_set, "TTL")),
                values,
            )
        except TemporaryDNSFailure:
            self.send_error(503, "DNS writes are temporarily unavailable")
            return
        except (expat.ExpatError, ValueError, TypeError, AttributeError):
            self.send_error(400, "invalid Route 53 change")
            return
        root = ET.Element(f"{{{ROUTE53_NAMESPACE}}}ChangeResourceRecordSetsResponse")
        info = route53_element(root, "ChangeInfo")
        route53_element(info, "Id", f"/change/{change_id}")
        route53_element(info, "Status", "INSYNC")
        route53_element(info, "SubmittedAt", "2026-01-01T00:00:00Z")
        self.send_xml(200, root)

    def send_xml(self, status: int, root: ET.Element) -> None:
        """Send one AWS Query XML response with an explicit length."""
        body = route53_xml(root)
        self.send_response(status)
        self.send_header("Content-Type", "application/xml")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_: object) -> None:
        """Avoid request logs that could include DNS names from other cases."""
        return


class TemporaryDNSFailure(Exception):
    """One selected owner cannot be written until the fixture fault is lifted."""


def serve() -> None:
    state = State()
    dns_tcp = socketserver.ThreadingTCPServer(("0.0.0.0", 1053), TCPHandler)
    dns_udp = socketserver.ThreadingUDPServer(("0.0.0.0", 1053), UDPHandler)
    admin = http.server.ThreadingHTTPServer(("0.0.0.0", 8080), AdminHandler)
    route53 = http.server.ThreadingHTTPServer(("0.0.0.0", 8081), Route53Handler)
    for server in (dns_tcp, dns_udp, admin, route53):
        server.daemon_threads = True
        server.allow_reuse_address = True
        server.state = state
    threads = [
        threading.Thread(target=server.serve_forever, daemon=True)
        for server in (dns_tcp, dns_udp, admin, route53)
    ]
    for thread in threads:
        thread.start()
    stopped = threading.Event()
    signal.signal(signal.SIGTERM, lambda *_: stopped.set())
    signal.signal(signal.SIGINT, lambda *_: stopped.set())
    stopped.wait()
    for server in (dns_tcp, dns_udp, admin, route53):
        server.shutdown()
        server.server_close()


if __name__ == "__main__":
    serve()
