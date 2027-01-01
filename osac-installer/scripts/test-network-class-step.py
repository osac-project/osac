#!/usr/bin/env python3
"""Unit tests for the installer's NetworkClass step (charts/osac/files/network-class-step.py)."""

from __future__ import annotations

import contextlib
import copy
import http.server
import importlib.util
import io
import json
import pathlib
import threading
import unittest

SCRIPT = pathlib.Path(__file__).resolve().parents[1] / "charts/osac/files/network-class-step.py"
spec = importlib.util.spec_from_file_location("network_class_step", SCRIPT)
step = importlib.util.module_from_spec(spec)
spec.loader.exec_module(step)

INPUT = {
    "fabric_manager": "netris",
    "k8s_manager": "cudn_evpn",
    "defaults": {
        "virtual_network_ipv4_cidr": "10.200.0.0/16",
        "subnet_ipv4_cidr": "10.200.0.0/20",
        "ingress_rules": [],
        "egress_rules": [{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
    },
    "east_west_capabilities": {"supports_east_west_ethernet": False},
    "external_ip_protocol_ports": [],
    "address_plan": {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25},
    "address_plan_explicit": False,
    "services": {"vmaas": True, "bmaas": True, "caas": True},
    "excluded_ipv4_cidrs": ["192.0.2.0/24"],
    "provisioning_enabled": True,
}


def stored_class(**changes) -> dict:
    """A NetworkClass as the private API returns it for INPUT."""
    nc = {
        "id": "nc-1",
        "title": step.TITLE,
        "fabric_manager": "netris",
        "k8s_manager": "cudn_evpn",
        "spec": {
            "defaults": {
                "virtual_network_ipv4_cidr": "10.200.0.0/16",
                "subnet_ipv4_cidr": "10.200.0.0/20",
                "egress_rules": [{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            },
            "east_west_capabilities": {},
            "address_plan": {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25},
        },
    }
    nc.update(changes)
    return nc


class FakeAPI:
    """A fake fulfillment private API served over HTTP."""

    def __init__(self):
        self.network_classes: list[dict] = []
        self.virtual_networks: list[dict] = []
        self.requests: list[tuple[str, str, dict | None]] = []
        # Queued error responses per method: (HTTP status, gRPC code, message).
        self.errors: dict[str, list[tuple[int, int, str]]] = {}
        # Called after a PATCH error is returned, to model a VirtualNetwork appearing.
        api = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def _reply(self, status: int, body: dict):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def _handle(self, method: str):
                length = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(length)) if length else None
                api.requests.append((method, self.path, body))
                assert self.headers["Authorization"] == "Bearer token"
                queued = api.errors.get(method) or []
                if queued:
                    status, code, message = queued.pop(0)
                    return self._reply(status, {"code": code, "message": message})
                path = self.path.split("?")[0]
                if method == "GET" and path == step.NETWORK_CLASSES:
                    return self._reply(200, {"items": api.network_classes} if api.network_classes else {})
                if method == "GET" and path == step.VIRTUAL_NETWORKS:
                    return self._reply(200, {"items": api.virtual_networks, "total": len(api.virtual_networks)})
                if method == "POST" and path == step.NETWORK_CLASSES:
                    created = dict(body, id="nc-new")
                    api.network_classes.append(created)
                    return self._reply(200, created)
                if method == "PATCH" and path == f"{step.NETWORK_CLASSES}/nc-1":
                    api.network_classes[0]["spec"]["address_plan"] = body["spec"]["address_plan"]
                    return self._reply(200, api.network_classes[0])
                return self._reply(404, {"code": 5, "message": "not found"})

            def do_GET(self):
                self._handle("GET")

            def do_POST(self):
                self._handle("POST")

            def do_PATCH(self):
                self._handle("PATCH")

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.client = step.Client(f"http://127.0.0.1:{self.server.server_port}", "token")

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    def methods(self) -> list[str]:
        return [method for method, _, _ in self.requests]


class NetworkClassStepTest(unittest.TestCase):
    def setUp(self):
        self.api = FakeAPI()
        self.addCleanup(self.api.close)
        self.input = copy.deepcopy(INPUT)
        self.sleeps: list[float] = []

    def run_step(self, attempts: int = 5, sleep=None) -> str:
        return step.run(
            self.api.client, self.input, attempts=attempts, delay=1, sleep=sleep or self.sleeps.append
        )

    def assert_fails(self, message: str):
        with self.assertRaises(step.StepError) as ctx:
            self.run_step()
        self.assertEqual(str(ctx.exception), message)

    def test_creates_when_none_exists(self):
        self.assertEqual(self.run_step(), "created")
        method, path, body = self.api.requests[-1]
        self.assertEqual((method, path), ("POST", step.NETWORK_CLASSES))
        self.assertEqual(body["fabric_manager"], "netris")
        self.assertEqual(body["k8s_manager"], "cudn_evpn")
        self.assertEqual(body["title"], step.TITLE)
        self.assertEqual(body["spec"]["defaults"], INPUT["defaults"])
        self.assertEqual(body["spec"]["east_west_capabilities"], {"supports_east_west_ethernet": False})
        self.assertEqual(
            body["spec"]["external_ip_protocol_ports"],
            [],
        )
        self.assertEqual(body["spec"]["address_plan"], {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25})

    def test_create_sends_every_pair_in_order(self):
        self.input["external_ip_protocol_ports"] = [
            {"protocol": "TCP", "port": 22},
            {"protocol": "UDP", "port": 53},
            {"protocol": "TCP", "port": 443},
        ]
        self.run_step()
        body = self.api.requests[-1][2]
        self.assertEqual(
            body["spec"]["external_ip_protocol_ports"],
            [
                {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22},
                {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_UDP", "port": 53},
                {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 443},
            ],
        )

    def test_creates_the_kubernetes_only_class_and_refuses_a_pair_change(self):
        # The Kubernetes-only profile: an empty fabric_manager with k8s_manager
        # k8s_only, whose ExternalIP surface is the rendered protocol and port pairs.
        self.input.update(
            fabric_manager="",
            k8s_manager="k8s_only",
            external_ip_protocol_ports=[{"protocol": "TCP", "port": 22}],
            services={"vmaas": True, "bmaas": False, "caas": False},
        )
        self.assertEqual(self.run_step(), "created")
        body = self.api.requests[-1][2]
        self.assertEqual(body["fabric_manager"], "")
        self.assertEqual(body["k8s_manager"], "k8s_only")
        self.assertEqual(
            body["spec"]["external_ip_protocol_ports"],
            [{"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22}],
        )

        created = stored_class(fabric_manager="", k8s_manager="k8s_only")
        created["spec"]["external_ip_protocol_ports"] = [
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22}
        ]
        self.api.network_classes = [created]
        self.assertEqual(self.run_step(), "unchanged")

        created["spec"]["external_ip_protocol_ports"] = [
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22},
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_UDP", "port": 53},
        ]
        self.assert_fails(
            "NetworkClass spec.external_ip_protocol_ports cannot change after installation; "
            "see Replacing the NetworkClass"
        )
        self.assertNotIn("PATCH", self.api.methods())

    def test_unchanged_pairs_compare_through_the_enum_names(self):
        self.input["external_ip_protocol_ports"] = [{"protocol": "TCP", "port": 22}]
        nc = stored_class()
        nc["spec"]["external_ip_protocol_ports"] = [
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22}
        ]
        self.api.network_classes = [nc]
        self.assertEqual(self.run_step(), "unchanged")

    def test_create_sends_plan_as_floats_and_omits_empty_k8s_manager(self):
        self.input.update(
            k8s_manager="",
            address_plan={"overlay": 0, "fabric": 1, "lb_vip": 0},
            services={"vmaas": False, "bmaas": True, "caas": False},
        )
        self.run_step()
        body = self.api.requests[-1][2]
        self.assertNotIn("k8s_manager", body)
        for share in ("overlay", "fabric", "lb_vip"):
            self.assertIsInstance(body["spec"]["address_plan"][share], float)

    def test_create_sends_the_secondary_k8s_manager_only_when_set(self):
        self.input["secondary_k8s_manager"] = "openperouter_evpn"
        self.assertEqual(self.run_step(), "created")
        self.assertEqual(self.api.requests[-1][2]["secondary_k8s_manager"], "openperouter_evpn")
        self.assertEqual(self.run_step(), "unchanged")

        self.api.network_classes = []
        self.input["secondary_k8s_manager"] = ""
        self.assertEqual(self.run_step(), "created")
        self.assertNotIn("secondary_k8s_manager", self.api.requests[-1][2])

    def test_changed_secondary_k8s_manager_fails(self):
        message = (
            "NetworkClass secondary_k8s_manager cannot change after installation; see Replacing the NetworkClass"
        )
        for stored, wanted in ((None, "openperouter_evpn"), ("openperouter_evpn", "")):
            with self.subTest(stored=stored, wanted=wanted):
                self.api.network_classes = [stored_class(secondary_k8s_manager=stored)]
                self.input["secondary_k8s_manager"] = wanted
                self.assert_fails(message)
        self.assertNotIn("POST", self.api.methods())

    def test_create_retries_on_failed_precondition(self):
        self.api.errors["POST"] = [(400, step.FAILED_PRECONDITION, "previous NetworkClass is deleting")] * 2
        self.assertEqual(self.run_step(), "created")
        self.assertEqual(self.api.methods().count("POST"), 3)
        self.assertEqual(self.sleeps, [1, 1])

    def test_create_retries_on_conflict(self):
        self.api.errors["POST"] = [(409, step.ALREADY_EXISTS, "exists")]
        self.assertEqual(self.run_step(), "created")
        self.assertEqual(len(self.sleeps), 1)

    def test_create_gives_up_after_attempts(self):
        self.api.errors["POST"] = [(400, step.FAILED_PRECONDITION, "deleting")] * 5
        with self.assertRaises(step.StepError) as ctx:
            self.run_step(attempts=3)
        self.assertIn("creating the NetworkClass failed", str(ctx.exception))

    def test_create_surfaces_invalid_argument(self):
        self.api.errors["POST"] = [(400, 3, "virtual_network_ipv4_cidr overlaps excludedIpv4Cidrs")]
        with self.assertRaises(step.StepError) as ctx:
            self.run_step()
        self.assertIn("virtual_network_ipv4_cidr overlaps excludedIpv4Cidrs", str(ctx.exception))
        self.assertEqual(self.sleeps, [])

    def test_unchanged_class_is_left_alone(self):
        self.api.network_classes = [stored_class()]
        self.assertEqual(self.run_step(), "unchanged")
        self.assertEqual(self.api.methods(), ["GET"])

    def test_one_changed_field(self):
        self.api.network_classes = [stored_class(fabric_manager="agentless_net")]
        self.assert_fails(
            "NetworkClass fabric_manager cannot change after installation; see Replacing the NetworkClass"
        )

    def test_changed_fields_are_listed_in_order(self):
        nc = stored_class(k8s_manager="")
        nc["spec"]["east_west_capabilities"] = {"supports_east_west_ethernet": True}
        nc["spec"]["defaults"]["subnet_ipv4_cidr"] = "10.200.0.0/24"
        self.api.network_classes = [nc]
        self.assert_fails(
            "NetworkClass k8s_manager, spec.defaults, spec.east_west_capabilities cannot change after "
            "installation; see Replacing the NetworkClass"
        )

    def test_changed_rule_is_a_defaults_change(self):
        nc = stored_class()
        nc["spec"]["defaults"]["egress_rules"] = [
            {"protocol": "PROTOCOL_TCP", "ipv4_cidr": "0.0.0.0/0", "port_from": 1, "port_to": 2}
        ]
        self.api.network_classes = [nc]
        self.assert_fails("NetworkClass spec.defaults cannot change after installation; see Replacing the NetworkClass")

    def test_changed_pairs_fail(self):
        nc = stored_class()
        nc["spec"]["external_ip_protocol_ports"] = [
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_TCP", "port": 22},
            {"protocol": "EXTERNAL_IP_SERVICE_PROTOCOL_UDP", "port": 53},
        ]
        self.api.network_classes = [nc]
        self.assert_fails(
            "NetworkClass spec.external_ip_protocol_ports cannot change after installation; "
            "see Replacing the NetworkClass"
        )

    def test_waits_for_a_deleting_network_class_to_disappear(self):
        # Replacing the NetworkClass: until the previous record is gone, the
        # one-NetworkClass gate blocks the replacement.
        deleting = stored_class()
        deleting["metadata"] = {"deletion_timestamp": "2026-12-09T00:00:00Z"}
        self.api.network_classes = [deleting]

        def finish_deletion(_):
            self.sleeps.append(1)
            self.api.network_classes = []

        self.assertEqual(self.run_step(sleep=finish_deletion), "created")
        self.assertEqual(self.sleeps, [1])
        self.assertEqual(self.api.methods()[-1], "POST")

    def test_deleting_network_class_fails_once_the_wait_is_exhausted(self):
        deleting = stored_class()
        deleting["metadata"] = {"deletion_timestamp": "2026-12-09T00:00:00Z"}
        self.api.network_classes = [deleting]
        self.assert_fails(
            "NetworkClass is still deleting; wait for the deletion to finish and roll out again"
        )
        self.assertEqual(self.sleeps, [1, 1, 1, 1])
        self.assertNotIn("POST", self.api.methods())

    def test_plan_change_fails_without_virtual_networks(self):
        # The NetworkClass spec, address plan included, is immutable after creation.
        nc = stored_class()
        nc["spec"]["address_plan"] = {"overlay": 0.75, "fabric": 0.25}
        self.api.network_classes = [nc]
        self.assert_fails(
            "NetworkClass spec.address_plan cannot change after installation; see Replacing the NetworkClass"
        )
        self.assertNotIn("PATCH", self.api.methods())

    def test_plan_change_fails_with_other_changes(self):
        nc = stored_class(k8s_manager=None)
        nc["spec"]["address_plan"] = {"overlay": 0.75, "fabric": 0.25}
        self.api.network_classes = [nc]
        self.assert_fails(
            "NetworkClass k8s_manager, spec.address_plan cannot change after installation; "
            "see Replacing the NetworkClass"
        )

    def test_derived_plan_change_also_fails(self):
        nc = stored_class()
        nc["spec"]["address_plan"] = {"overlay": 0.75, "fabric": 0.25}
        self.api.network_classes = [nc]
        self.input["address_plan_explicit"] = False
        self.assert_fails(
            "NetworkClass spec.address_plan cannot change after installation; see Replacing the NetworkClass"
        )

    def test_more_than_one_class_fails(self):
        self.api.network_classes = [stored_class(), stored_class(id="nc-2")]
        self.assert_fails("expected at most one NetworkClass, found 2")


class ValidationTest(unittest.TestCase):
    def setUp(self):
        self.input = copy.deepcopy(INPUT)

    def assert_invalid(self, message: str):
        with self.assertRaises(step.StepError) as ctx:
            step.validate(self.input)
        self.assertEqual(str(ctx.exception), message)

    def test_valid_input(self):
        step.validate(self.input)

    def test_removed_resolver_input_is_ignored(self):
        self.input["cudn_evpn_dns_resolvers"] = "dns.example.com"  # removed input
        step.validate(self.input)

    def test_plan_rules(self):
        cases = [
            ({"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.125}, "shares must sum to exactly 1 (got 0.875)"),
            (
                {"overlay": 0.3, "fabric": 0.5, "lb_vip": 0.2},
                ".overlay must be a multiple of 0.0625 from 0 to 1 (got 0.3)",
            ),
            (
                {"overlay": -0.25, "fabric": 1, "lb_vip": 0.25},
                ".overlay must be a multiple of 0.0625 from 0 to 1 (got -0.25)",
            ),
            (
                {"overlay": float("nan"), "fabric": 0.5, "lb_vip": 0.5},
                ".overlay must be a multiple of 0.0625 from 0 to 1 (got nan)",
            ),
            (
                {"overlay": 0, "fabric": 0.75, "lb_vip": 0.25},
                ".overlay must be greater than 0 exactly when global.networking.k8sManager is set",
            ),
            (
                {"overlay": 0.5, "fabric": 0, "lb_vip": 0.5},
                ".fabric must be greater than 0 when BMaaS or CaaS is enabled",
            ),
            ({"overlay": 0.5, "fabric": 0.5, "lb_vip": 0}, ".lbVip must be greater than 0 when CaaS is enabled"),
        ]
        for plan, suffix in cases:
            with self.subTest(plan=plan):
                self.input["address_plan"] = plan
                self.assert_invalid(step.PLAN_PATH + (" " if suffix.startswith("shares") else "") + suffix)

    def test_secondary_k8s_manager_rules(self):
        self.input["secondary_k8s_manager"] = "openperouter_evpn"
        step.validate(self.input)
        name = "global.networking.secondaryK8sManager"
        bmaas_only = {"vmaas": False, "bmaas": True, "caas": False}
        cases = [
            ({"provisioning_enabled": False}, "secondaryK8sManager needs provider networking enabled"),
            ({"k8s_manager": ""}, f"{name} needs global.networking.k8sManager (set cudn_evpn)"),
            (
                {"fabric_manager": "", "k8s_manager": "k8s_only"},
                f"{name} needs a Fabric Manager: the Kubernetes-only profile does not support it",
            ),
            ({"services": bmaas_only}, f"{name} needs VMaaS: set global.services.vmaas.enabled=true"),
        ]
        valid = self.input
        for changes, message in cases:
            with self.subTest(message=message):
                self.input = {**valid, **changes}
                self.assert_invalid(message)

    def test_prefix_limits(self):
        for plan, limit in [
            ({"overlay": 0, "fabric": 1, "lb_vip": 0}, 28),
            ({"overlay": 0.5, "fabric": 0.5, "lb_vip": 0}, 27),
            ({"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25}, 26),
            ({"overlay": 0.375, "fabric": 0.375, "lb_vip": 0.25}, 25),
            ({"overlay": 0.5625, "fabric": 0.1875, "lb_vip": 0.25}, 24),
        ]:
            with self.subTest(plan=plan):
                self.assertEqual(step.prefix_limit(plan), limit)

    def test_subnet_prefix_over_limit(self):
        self.input["defaults"]["subnet_ipv4_cidr"] = "10.200.0.0/27"
        self.assert_invalid(
            f"{step.DEFAULTS_PATH}.subnetIPv4CIDR prefix /27 is longer than the address plan's prefix limit /26"
        )

    def test_cidrs(self):
        self.input["defaults"]["virtual_network_ipv4_cidr"] = "10.200.0.1/16"
        self.assert_invalid(
            f"{step.DEFAULTS_PATH}.virtualNetworkIPv4CIDR must be a canonical IPv4 CIDR (host bits must be zero)"
        )
        self.input["defaults"]["virtual_network_ipv4_cidr"] = "10.201.0.0/16"
        self.assert_invalid(f"{step.DEFAULTS_PATH}.subnetIPv4CIDR must be inside virtualNetworkIPv4CIDR")

    def test_virtual_network_overlaps_excluded_range(self):
        self.input["excluded_ipv4_cidrs"] = ["192.0.2.0/24", "10.200.10.0/24"]
        self.assert_invalid(f"{step.EXCLUDED_PATH}[1] overlaps the default VirtualNetwork CIDR")

    def test_excluded_range_is_not_canonical(self):
        self.input["excluded_ipv4_cidrs"] = ["192.0.2.0/24", "10.200.10.1/24"]
        self.assert_invalid(f"{step.EXCLUDED_PATH}[1] must be a canonical IPv4 CIDR (host bits must be zero)")

    def test_pairs_reject_duplicates_and_bad_protocols(self):
        self.input["external_ip_protocol_ports"] = [
            {"protocol": "TCP", "port": 22},
            {"protocol": "TCP", "port": 22},
        ]
        self.assert_invalid(
            f"{step.PAIRS_PATH} must not repeat a protocol and port pair: TCP/22 appears at [0] and [1]"
        )
        self.input["external_ip_protocol_ports"] = [{"protocol": "SCTP", "port": 22}]
        self.assert_invalid(f"{step.PAIRS_PATH}[0].protocol must be TCP or UDP")

    def test_pairs_reject_out_of_range_ports(self):
        for port in (0, 65536, "22", 22.5, True):
            with self.subTest(port=port):
                self.input["external_ip_protocol_ports"] = [{"protocol": "TCP", "port": port}]
                self.assert_invalid(f"{step.PAIRS_PATH}[0].port must be an integer from 1 to 65535")

    def test_validation_errors_do_not_log_cidr_values(self):
        """Validation errors must not echo the customer's CIDR values."""
        # The step's log is collected on failure, so validation errors keep
        # the field and the constraint but never the customer's CIDR value.
        cases = [
            ("virtual_network_ipv4_cidr", "10.200.0.1/16", "defaults"),
            ("excluded_ipv4_cidrs", ["192.0.2.0/24", "10.200.10.0/24"], None),
        ]
        for field, value, parent in cases:
            with self.subTest(field=field):
                self.input = copy.deepcopy(INPUT)
                if parent:
                    self.input["defaults"][field] = value
                else:
                    self.input[field] = value
                with self.assertRaises(step.StepError) as ctx:
                    step.validate(self.input)
                message = str(ctx.exception)
                for cidr in ([value] if isinstance(value, str) else value):
                    self.assertNotIn(cidr, message)

    def test_rule_ports(self):
        self.input["defaults"]["ingress_rules"] = [
            {"protocol": "PROTOCOL_TCP", "ipv4_cidr": "0.0.0.0/0", "port_from": 80, "port_to": 79}
        ]
        self.assert_invalid(f"{step.DEFAULTS_PATH}.ingressRules[0]: portFrom (80) must be <= portTo (79)")


if __name__ == "__main__":
    unittest.main()
