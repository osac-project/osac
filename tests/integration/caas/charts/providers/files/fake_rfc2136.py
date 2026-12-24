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
        return {"zone": self.zone.to_text(), "updates": self.updates, "records": records}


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

    def log_message(self, *_: object) -> None:
        return


def serve() -> None:
    state = State()
    dns_tcp = socketserver.ThreadingTCPServer(("0.0.0.0", 1053), TCPHandler)
    dns_udp = socketserver.ThreadingUDPServer(("0.0.0.0", 1053), UDPHandler)
    admin = http.server.ThreadingHTTPServer(("0.0.0.0", 8080), AdminHandler)
    for server in (dns_tcp, dns_udp, admin):
        server.daemon_threads = True
        server.allow_reuse_address = True
        server.state = state
    threads = [
        threading.Thread(target=server.serve_forever, daemon=True)
        for server in (dns_tcp, dns_udp, admin)
    ]
    for thread in threads:
        thread.start()
    stopped = threading.Event()
    signal.signal(signal.SIGTERM, lambda *_: stopped.set())
    signal.signal(signal.SIGINT, lambda *_: stopped.set())
    stopped.wait()
    for server in (dns_tcp, dns_udp, admin):
        server.shutdown()
        server.server_close()


if __name__ == "__main__":
    serve()
