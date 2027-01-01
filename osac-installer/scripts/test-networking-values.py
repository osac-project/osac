#!/usr/bin/env python3
"""Render tests for the osac chart's networking values (global.networking).

Covers the values schema, the render-time validation messages, the NetworkClass
step input, the cudn_evpn registration, the ValidatingAdmissionPolicy, the
networking values the subcharts receive, and the operator's namespaced Service
RBAC.
"""

from __future__ import annotations

import json
import os
import pathlib
import secrets
import subprocess
import tempfile
import unittest
from typing import Any

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
CHART = INSTALLER / "charts/osac"
DEFAULT_VALUES = CHART / "ci/default-values.yaml"
HELM = os.environ.get("HELM_BIN", "helm")

PLAN_PATH = "global.networking.networkClass.addressPlan"
DEFAULTS_PATH = "global.networking.networkClass.defaults"


def services(vmaas: bool, bmaas: bool, caas: bool) -> dict:
    return {
        "global": {
            "services": {
                "vmaas": {"enabled": vmaas},
                "bmaas": {"enabled": bmaas},
                "caas": {"enabled": caas},
                "maas": {"enabled": caas},
            }
        }
    }


def networking(**values) -> dict:
    return {"global": {"networking": values}}


def merge(*overrides: dict) -> dict:
    result: dict = {}
    for override in overrides:
        _merge(result, override)
    return result


def _merge(dst: dict, src: dict) -> None:
    for key, value in src.items():
        if isinstance(value, dict) and isinstance(dst.get(key), dict):
            _merge(dst[key], value)
        else:
            dst[key] = value


def helm(*overrides: dict, args: tuple[str, ...] = ()) -> subprocess.CompletedProcess:
    with tempfile.NamedTemporaryFile("w", suffix=".json") as extra:
        json.dump(merge(*overrides), extra)
        extra.flush()
        return subprocess.run(
            [
                HELM,
                "template",
                "osac",
                str(CHART),
                "--namespace",
                "osac",
                "--values",
                str(DEFAULT_VALUES),
                "--values",
                extra.name,
                *args,
            ],
            capture_output=True,
            text=True,
        )


def render(*overrides: dict, args: tuple[str, ...] = ()) -> list[dict[str, Any]]:
    result = helm(*overrides, args=args)
    if result.returncode != 0:
        raise AssertionError(f"render failed: {result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def find(docs: list[dict], kind: str, name: str) -> dict:
    for doc in docs:
        if doc.get("kind") == kind and doc["metadata"]["name"] == name:
            return doc
    raise AssertionError(f"{kind}/{name} not rendered")


def container_env(doc: dict, container: str | None = None) -> dict[str, str]:
    containers = doc["spec"]["template"]["spec"]["containers"]
    c = next(c for c in containers if container is None or c["name"] == container)
    return {e["name"]: e.get("value") for e in c.get("env", [])}


def fulfillment_args(docs: list[dict]) -> list[str]:
    args: list[str] = []
    for doc in docs:
        if doc["kind"] == "Deployment" and doc["metadata"]["name"].startswith(
            "fulfillment-"
        ):
            for container in doc["spec"]["template"]["spec"]["containers"]:
                args.extend(container.get("args") or [])
                args.extend(container.get("command") or [])
    return args


def step_input(docs: list[dict]) -> dict:
    return json.loads(container_env(find(docs, "Job", "create-network-class"))["NETWORK_CLASS_STEP_INPUT"])


class RenderFailureCase(unittest.TestCase):
    def assert_fails(self, message: str, *overrides: dict, args: tuple[str, ...] = ()):
        result = helm(*overrides, args=args)
        self.assertNotEqual(result.returncode, 0, f"rendered, expected failure containing {message!r}")
        if message == "missing properties":
            # Helm 3: "missing properties 'fabric', 'lbVip'"; Helm 4: "<name> is required".
            for name in ("fabric", "lbVip"):
                self.assertTrue(
                    f"'{name}'" in result.stderr or f"{name} is required" in result.stderr,
                    f"expected {name} to be reported missing in {result.stderr!r}",
                )
        elif message.startswith("/"):
            # Helm 3 reports dotted paths; Helm 4 reports JSON pointers.
            dotted_path = message.lstrip("/").replace("/", ".")
            self.assertTrue(
                message in result.stderr or dotted_path in result.stderr,
                f"expected {message!r} or {dotted_path!r} in {result.stderr!r}",
            )
        else:
            self.assertIn(message, result.stderr)


class RemovedKeysTest(RenderFailureCase):
    def test_removed_keys_are_rejected(self):
        cases = {
            "global.networking.netris": networking(netris={"controllerUrl": "https://netris.example.com"}),
            "global.networking.networkClass.enabled": networking(networkClass={"enabled": True}),
            "top-level networkClass": {"networkClass": {"enabled": True}},
            "global.expertOverrides": {"global": {"expertOverrides": {"aap": True}}},
            "operator.controllers.networkingProvisioning": {
                "operator": {"controllers": {"networkingProvisioning": False}}
            },
            "defaults.enableNatGateway": networking(networkClass={"defaults": {"enableNatGateway": True}}),
            "global.networking.profile": networking(profile="kubernetesOnly"),
        }
        for name, override in cases.items():
            with self.subTest(name):
                self.assert_fails("schema", override)


class ManagerRulesTest(RenderFailureCase):
    def test_fabric_manager_is_required_outside_the_kubernetes_only_profile(self):
        self.assert_fails(
            "global.networking.fabricManager is required unless the installation is Kubernetes-only",
            networking(fabricManager=""),
        )
        self.assert_fails("/global/networking/fabricManager", networking(fabricManager="Netris"))

    def test_k8s_manager_values(self):
        self.assert_fails("/global/networking/k8sManager", networking(k8sManager="cudn_net"))

    def test_vmaas_needs_k8s_manager(self):
        self.assert_fails(
            "global.networking.k8sManager is required when VMaaS is enabled (set cudn_evpn)", networking(k8sManager="")
        )

    def test_at_least_one_service_is_required(self):
        self.assert_fails("/global/services", services(False, False, False), networking(k8sManager="cudn_evpn"))

    def test_provisioning_needs_network_fulfillment(self):
        self.assert_fails(
            "global.networking.provisioningEnabled requires aap.instanceGroups.networkFulfillment.enabled=true",
            {"aap": {"instanceGroups": {"networkFulfillment": {"enabled": False}}}},
        )
        render(
            networking(provisioningEnabled=False),
            {"aap": {"instanceGroups": {"networkFulfillment": {"enabled": False}}}},
        )


class ManagerPairAndPortPairsTest(RenderFailureCase):
    def test_defaults_use_a_fabric_manager_and_carry_no_pairs(self):
        inp = step_input(render())
        self.assertEqual(inp["fabric_manager"], "netris")
        self.assertEqual(inp["k8s_manager"], "cudn_evpn")
        self.assertEqual(inp["external_ip_protocol_ports"], [])

    def test_a_fabric_manager_is_required(self):
        self.assert_fails(
            "global.networking.fabricManager is required unless the installation is Kubernetes-only",
            networking(fabricManager=""),
            services(True, False, False),
        )

    def test_k8s_only_requires_an_empty_fabric_manager(self):
        self.assert_fails(
            "global.networking.k8sManager: k8s_only is the Kubernetes-only profile and requires an "
            "empty global.networking.fabricManager",
            networking(k8sManager="k8s_only"),
            services(True, False, False),
        )

    def test_the_kubernetes_only_section_applies_only_to_the_profile(self):
        self.assert_fails(
            "global.networking.kubernetesOnly applies only to the Kubernetes-only profile",
            networking(kubernetesOnly={"externalIPProtocolPorts": [{"protocol": "TCP", "port": 22}]}),
            services(True, False, False),
        )

    def test_kubernetes_only_pairs_must_not_be_empty(self):
        self.assert_fails(
            "/global/networking/kubernetesOnly/externalIPProtocolPorts",
            networking(kubernetesOnly={"externalIPProtocolPorts": []}),
        )

    def test_kubernetes_only_pairs_must_be_unique(self):
        self.assert_fails(
            "/global/networking/kubernetesOnly/externalIPProtocolPorts",
            networking(
                kubernetesOnly={
                    "externalIPProtocolPorts": [
                        {"protocol": "TCP", "port": 22},
                        {"protocol": "TCP", "port": 22},
                    ]
                }
            ),
        )

    def test_kubernetes_only_pairs_reject_unsupported_protocols(self):
        self.assert_fails(
            "/global/networking/kubernetesOnly/externalIPProtocolPorts/0/protocol",
            networking(kubernetesOnly={"externalIPProtocolPorts": [{"protocol": "SCTP", "port": 22}]}),
        )

    def test_kubernetes_only_pairs_reject_ports_outside_the_range(self):
        for port in (0, 65536):
            with self.subTest(port=port):
                self.assert_fails(
                    "/global/networking/kubernetesOnly/externalIPProtocolPorts/0/port",
                    networking(
                        kubernetesOnly={"externalIPProtocolPorts": [{"protocol": "TCP", "port": port}]}
                    ),
                )


class AddressPlanTest(RenderFailureCase):
    @staticmethod
    def plan(overlay, fabric, lb_vip) -> dict:
        return networking(networkClass={"addressPlan": {"overlay": overlay, "fabric": fabric, "lbVip": lb_vip}})

    def test_partial_plan(self):
        self.assert_fails("missing properties", networking(networkClass={"addressPlan": {"overlay": 0.5}}))

    def test_share_values(self):
        for overlay in (0.3, -0.25, 1.25):
            with self.subTest(overlay=overlay):
                self.assert_fails("/global/networking/networkClass/addressPlan/overlay", self.plan(overlay, 0.5, 0.25))

    def test_rules(self):
        cases = [
            ((0.5, 0.25, 0.125), f"{PLAN_PATH} shares must sum to exactly 1 (got 0.875)"),
            (
                (0, 0.75, 0.25),
                f"{PLAN_PATH}.overlay must be greater than 0 exactly when global.networking.k8sManager is set",
            ),
            ((0.5, 0, 0.5), f"{PLAN_PATH}.fabric must be greater than 0 when BMaaS or CaaS is enabled"),
            ((0.5, 0.5, 0), f"{PLAN_PATH}.lbVip must be greater than 0 when CaaS is enabled"),
        ]
        for plan, message in cases:
            with self.subTest(plan=plan):
                self.assert_fails(message, self.plan(*plan))

    def test_overlay_without_k8s_manager(self):
        self.assert_fails(
            f"{PLAN_PATH}.overlay must be greater than 0 exactly when global.networking.k8sManager is set",
            services(vmaas=False, bmaas=True, caas=False),
            networking(k8sManager=""),
            self.plan(0.5, 0.5, 0),
        )

    def test_derived_plans(self):
        cases = [
            ((True, True, True), "cudn_evpn", (0.5, 0.25, 0.25)),
            ((True, True, False), "cudn_evpn", (0.5, 0.5, 0)),
            ((True, False, False), "cudn_evpn", (0.75, 0.25, 0)),
            ((False, True, True), "cudn_evpn", (0.5, 0.25, 0.25)),
            ((False, True, False), "cudn_evpn", (0.5, 0.5, 0)),
            ((False, True, True), "", (0, 0.75, 0.25)),
            ((False, True, False), "", (0, 1, 0)),
        ]
        for enabled, k8s_manager, plan in cases:
            with self.subTest(services=enabled, k8s_manager=k8s_manager):
                inp = step_input(render(services(*enabled), networking(k8sManager=k8s_manager)))
                self.assertEqual(inp["address_plan"], {"overlay": plan[0], "fabric": plan[1], "lb_vip": plan[2]})
                self.assertFalse(inp["address_plan_explicit"])

    def test_prefix_limits(self):
        cases = [
            # (plan, services, limit)
            ((0.5625, 0.1875, 0.25), (True, True, True), 24),
            ((0.375, 0.375, 0.25), (True, True, True), 25),
            ((0.5, 0.25, 0.25), (True, True, True), 26),
            ((0.5, 0.5, 0), (True, True, False), 27),
        ]
        for plan, enabled, limit in cases:
            with self.subTest(limit=limit):
                values = (services(*enabled), self.plan(*plan))
                ok = networking(networkClass={"defaults": {"subnetIPv4CIDR": f"10.200.0.0/{limit}"}})
                render(*values, ok)
                too_long = networking(networkClass={"defaults": {"subnetIPv4CIDR": f"10.200.0.0/{limit + 1}"}})
                self.assert_fails(
                    f"{DEFAULTS_PATH}.subnetIPv4CIDR prefix /{limit + 1} is longer than "
                    f"the address plan's prefix limit /{limit}",
                    *values,
                    too_long,
                )
        # No k8sManager and BMaaS only: plan 0/1/0, limit /28.
        bmaas_only = (services(False, True, False), networking(k8sManager=""))
        render(*bmaas_only, networking(networkClass={"defaults": {"subnetIPv4CIDR": "10.200.0.0/28"}}))
        self.assert_fails(
            f"{DEFAULTS_PATH}.subnetIPv4CIDR prefix /29 is longer than the address plan's prefix limit /28",
            *bmaas_only,
            networking(networkClass={"defaults": {"subnetIPv4CIDR": "10.200.0.0/29"}}),
        )

    def test_explicit_plan_reaches_step(self):
        inp = step_input(render(self.plan(0.5, 0.25, 0.25)))
        self.assertEqual(inp["address_plan"], {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25})
        self.assertTrue(inp["address_plan_explicit"])


def vmaas_only() -> dict:
    """VMaaS alone: no service of the Kubernetes-only profile keeps a Fabric share."""
    return services(True, False, False)


class KubernetesOnlyProfileTest(RenderFailureCase):
    """An empty fabricManager with k8sManager k8s_only selects the profile."""

    @staticmethod
    def profile(**values) -> dict:
        # Build the values from fresh dicts: merge() shares the subdicts of its
        # arguments, so a module-level constant would carry state between tests.
        return merge(vmaas_only(), networking(fabricManager="", k8sManager="k8s_only"), networking(**values))

    def test_registration_is_the_only_manager(self):
        docs = render(self.profile())
        registration = find(docs, "ConfigMap", "osac-network-k8s-manager-k8s-only")
        self.assertEqual(registration["metadata"]["labels"]["osac.openshift.io/network-k8s-manager"], "true")
        self.assertIs(registration["immutable"], True)
        self.assertEqual(
            registration["data"],
            {
                "name": "k8s_only",
                "ansible_role": "osac.templates.k8s_only",
                "fabric_manager_required": "false",
                "egress_guard_required": "true",
            },
        )
        names = {doc["metadata"]["name"] for doc in docs if doc["kind"] == "ConfigMap"}
        self.assertNotIn("osac-network-k8s-manager-cudn-evpn", names)
        self.assertNotIn("osac-network-fabric-manager-netris", names)
        self.assertNotIn("osac-network-fabric-manager-agentless-net", names)
        registrations = [
            doc for doc in docs
            if doc["kind"] == "ConfigMap" and (doc.get("data") or {}).get("name") == "k8s_only"
        ]
        self.assertEqual(len(registrations), 1)

    def test_step_input_carries_the_vmaas_only_plan_and_the_default_pairs(self):
        inp = step_input(render(self.profile()))
        self.assertEqual(inp["fabric_manager"], "")
        self.assertEqual(inp["k8s_manager"], "k8s_only")
        self.assertEqual(inp["external_ip_protocol_ports"], [{"protocol": "TCP", "port": 22}])
        self.assertEqual(inp["address_plan"], {"overlay": 1, "fabric": 0, "lb_vip": 0})
        self.assertFalse(inp["address_plan_explicit"])

    def test_explicit_pairs_reach_the_step(self):
        inp = step_input(
            render(self.profile(kubernetesOnly={"externalIPProtocolPorts": [{"protocol": "UDP", "port": 53}]}))
        )
        self.assertEqual(inp["external_ip_protocol_ports"], [{"protocol": "UDP", "port": 53}])

    def test_bmaas_and_caas_are_rejected(self):
        cases = [
            (
                services(True, True, False),
                "the Kubernetes-only profile does not support BMaaS: set global.services.bmaas.enabled=false",
            ),
            (
                services(True, False, True),
                "the Kubernetes-only profile does not support CaaS: set global.services.caas.enabled=false",
            ),
        ]
        for enabled, message in cases:
            with self.subTest(message=message):
                self.assert_fails(
                    message, merge(enabled, networking(fabricManager="", k8sManager="k8s_only"))
                )

    def test_provisioning_must_stay_enabled(self):
        self.assert_fails(
            "the Kubernetes-only profile requires global.networking.provisioningEnabled=true",
            self.profile(provisioningEnabled=False),
        )

    def test_cudn_evpn_needs_a_fabric_manager(self):
        self.assert_fails(
            "global.networking.fabricManager is required unless the installation is Kubernetes-only",
            merge(vmaas_only(), networking(fabricManager="", k8sManager="cudn_evpn")),
        )


class DefaultsTest(RenderFailureCase):
    @staticmethod
    def defaults(**values) -> dict:
        return networking(networkClass={"defaults": values})

    def test_cidrs(self):
        self.assert_fails(
            f"{DEFAULTS_PATH}.virtualNetworkIPv4CIDR must be a canonical IPv4 CIDR (host bits must be zero)",
            self.defaults(virtualNetworkIPv4CIDR="10.200.0.1/16"),
        )
        self.assert_fails(
            f"{DEFAULTS_PATH}.subnetIPv4CIDR must be inside virtualNetworkIPv4CIDR",
            self.defaults(subnetIPv4CIDR="10.201.0.0/20"),
        )
        self.assert_fails(
            "/global/networking/networkClass/defaults/subnetIPv4CIDR", self.defaults(subnetIPv4CIDR="10.200.0.0")
        )

    def test_cidr_error_does_not_log_the_value(self):
        """The canonical-CIDR failure message must not echo the value."""
        # The render error reaches the terminal and the CI logs, so the
        # message keeps the field and the constraint but never the
        # customer's CIDR value.
        result = helm(self.defaults(virtualNetworkIPv4CIDR="10.200.0.1/16"))
        self.assertNotEqual(result.returncode, 0, "non-canonical CIDR rendered")
        self.assertIn(
            f"{DEFAULTS_PATH}.virtualNetworkIPv4CIDR must be a canonical IPv4 CIDR",
            result.stderr,
        )
        self.assertNotIn("10.200.0.1/16", result.stderr)

    def test_rule_shapes(self):
        cases = {
            "ipv4Cidr required": {"protocol": "PROTOCOL_ALL"},
            "tcp needs ports": {"protocol": "PROTOCOL_TCP", "ipv4Cidr": "0.0.0.0/0"},
            "icmp has no ports": {"protocol": "PROTOCOL_ICMP", "ipv4Cidr": "0.0.0.0/0", "portFrom": 1, "portTo": 1},
            "all has no ports": {"protocol": "PROTOCOL_ALL", "ipv4Cidr": "0.0.0.0/0", "portFrom": 1, "portTo": 1},
            "protocol enum": {"protocol": "TCP", "ipv4Cidr": "0.0.0.0/0", "portFrom": 1, "portTo": 1},
            "unknown key": {"protocol": "PROTOCOL_ALL", "ipv4Cidr": "0.0.0.0/0", "ipv6Cidr": "::/0"},
        }
        for name, rule in cases.items():
            with self.subTest(name):
                self.assert_fails(
                    "/global/networking/networkClass/defaults/ingressRules/0", self.defaults(ingressRules=[rule])
                )

    def test_port_order(self):
        self.assert_fails(
            f"{DEFAULTS_PATH}.egressRules[0]: portFrom (80) must be <= portTo (79)",
            self.defaults(
                egressRules=[{"protocol": "PROTOCOL_UDP", "ipv4Cidr": "0.0.0.0/0", "portFrom": 80, "portTo": 79}]
            ),
        )

    def test_icmp_default_rule_fails_with_cudn_evpn(self):
        icmp = {"protocol": "PROTOCOL_ICMP", "ipv4Cidr": "10.0.0.0/8"}
        enabled = {"aap": {"instanceGroups": {"networkFulfillment": {"enabled": True}}}}
        for field in ("ingressRules", "egressRules"):
            with self.subTest(field):
                self.assert_fails(
                    f"{DEFAULTS_PATH}.{field}[0]: PROTOCOL_ICMP needs the security_group_icmp capability, "
                    "which cudn_evpn does not declare; use PROTOCOL_ALL",
                    networking(provisioningEnabled=True, k8sManager="cudn_evpn"),
                    self.defaults(**{field: [icmp]}),
                    enabled,
                )

    def test_icmp_default_rule_renders_without_cudn_evpn(self):
        render(
            services(False, True, False),
            networking(provisioningEnabled=True, k8sManager=""),
            self.defaults(ingressRules=[{"protocol": "PROTOCOL_ICMP", "ipv4Cidr": "10.0.0.0/8"}]),
            {"aap": {"instanceGroups": {"networkFulfillment": {"enabled": True}}}},
        )

    def test_icmp_default_rule_renders_with_provisioning_disabled(self):
        render(
            networking(provisioningEnabled=False, k8sManager="cudn_evpn"),
            self.defaults(ingressRules=[{"protocol": "PROTOCOL_ICMP", "ipv4Cidr": "10.0.0.0/8"}]),
        )

    def test_step_input(self):
        docs = render(
            networking(
                excludedIpv4Cidrs=["192.0.2.0/24"],
                networkClass={
                    "defaults": {
                        "ingressRules": [
                            {"protocol": "PROTOCOL_TCP", "ipv4Cidr": "0.0.0.0/0", "portFrom": 22, "portTo": 22}
                        ]
                    },
                    "eastWestCapabilities": {"supportsEastWestEthernet": True},
                },
            ),
        )
        self.assertEqual(
            step_input(docs),
            {
                "fabric_manager": "netris",
                "k8s_manager": "cudn_evpn",
                "external_ip_protocol_ports": [],
                "defaults": {
                    "virtual_network_ipv4_cidr": "10.200.0.0/16",
                    "subnet_ipv4_cidr": "10.200.0.0/20",
                    "ingress_rules": [
                        {"protocol": "PROTOCOL_TCP", "ipv4_cidr": "0.0.0.0/0", "port_from": 22, "port_to": 22}
                    ],
                    "egress_rules": [{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
                },
                "east_west_capabilities": {"supports_east_west_ethernet": True},
                "address_plan": {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25},
                "address_plan_explicit": False,
                "services": {"vmaas": True, "bmaas": True, "caas": True},
                "excluded_ipv4_cidrs": ["192.0.2.0/24"],
                "provisioning_enabled": True,
            },
        )
        step_cm = find(docs, "ConfigMap", "network-class-step")
        self.assertIn("def run(", step_cm["data"]["network-class-step.py"])

    def test_step_input_ignores_the_removed_resolver_setting(self):
        removed = "CUDN_EVPN_DNS_RESOLVERS"  # removed with the per-resource DNS
        config = {"aap": {"instanceGroups": {"networkFulfillment": {"config": {removed: "192.0.2.53"}}}}}
        self.assertEqual(step_input(render(config)), step_input(render()))

    def test_step_absent_without_fulfillment(self):
        docs = render({"service": {"enabled": False}})
        kinds = {(d["kind"], d["metadata"]["name"]) for d in docs}
        self.assertNotIn(("Job", "create-network-class"), kinds)
        self.assertNotIn(("ValidatingAdmissionPolicy", "osac-osac-managed-resources"), kinds)


class ManifestsTest(unittest.TestCase):
    def test_disabling_operator_manager_registration_keeps_installer_managers(self):
        docs = render({"operator": {"networkManagers": {"enabled": False}}})
        cudn_registration = find(docs, "ConfigMap", "osac-network-k8s-manager-cudn-evpn")
        self.assertEqual(cudn_registration["data"]["name"], "cudn_evpn")
        netris_registration = find(docs, "ConfigMap", "osac-network-fabric-manager-netris")
        self.assertEqual(netris_registration["data"]["name"], "netris")
        for doc in docs:
            labels = doc.get("metadata", {}).get("labels") or {}
            if doc["metadata"]["name"] != "osac-network-fabric-manager-netris":
                self.assertNotIn("osac.openshift.io/network-fabric-manager", labels, doc["metadata"]["name"])
            if doc["metadata"]["name"] != "osac-network-k8s-manager-cudn-evpn":
                self.assertNotIn("osac.openshift.io/network-k8s-manager", labels, doc["metadata"]["name"])

    def test_cudn_evpn_registration_is_contract_format(self):
        docs = render(networking(k8sManager="cudn_evpn"))
        registration = find(docs, "ConfigMap", "osac-network-k8s-manager-cudn-evpn")
        self.assertEqual(registration["metadata"]["namespace"], "osac")
        self.assertEqual(registration["metadata"]["labels"]["osac.openshift.io/network-k8s-manager"], "true")
        self.assertNotIn("osac.openshift.io/network-fabric-manager", registration["metadata"]["labels"])
        self.assertIs(registration["immutable"], True)
        self.assertEqual(
            registration["data"],
            {"name": "cudn_evpn", "ansible_role": "osac.templates.cudn_evpn", "network_type": "evpn"},
        )
        registrations = [
            doc for doc in docs
            if doc["kind"] == "ConfigMap"
            and (doc["metadata"].get("labels") or {}).get("osac.openshift.io/network-k8s-manager") == "true"
            and (doc.get("data") or {}).get("name") == "cudn_evpn"
        ]
        self.assertEqual(len(registrations), 1)

    def test_no_cudn_evpn_registration_without_the_k8s_manager(self):
        docs = render(services(False, True, False), networking(k8sManager=""))
        names = {doc["metadata"]["name"] for doc in docs if doc["kind"] == "ConfigMap"}
        self.assertNotIn("osac-network-k8s-manager-cudn-evpn", names)

    def test_netris_registration_is_contract_format(self):
        docs = render(networking(fabricManager="netris", k8sManager="cudn_evpn"))
        registration = find(docs, "ConfigMap", "osac-network-fabric-manager-netris")
        self.assertEqual(registration["metadata"]["namespace"], "osac")
        self.assertEqual(registration["metadata"]["labels"]["osac.openshift.io/network-fabric-manager"], "true")
        self.assertNotIn("osac.openshift.io/network-k8s-manager", registration["metadata"]["labels"])
        self.assertIs(registration["immutable"], True)
        self.assertEqual(
            registration["data"],
            {
                "name": "netris",
                "description": (
                    "Netris SDN controller for physical fabric management. Provides EVPN "
                    "networking and Ethernet east-west connectivity for bare-metal servers."
                ),
                "ansible_role": "osac.templates.netris",
                "network_types": "evpn",
                "capabilities": "eastWestEthernet,security_group_icmp,security_group_physical_noop",
            },
        )
        registrations = [
            doc for doc in docs
            if doc["kind"] == "ConfigMap"
            and (doc["metadata"].get("labels") or {}).get("osac.openshift.io/network-fabric-manager") == "true"
            and (doc.get("data") or {}).get("name") == "netris"
        ]
        self.assertEqual(len(registrations), 1)

    def test_no_netris_registration_for_another_fabric_manager(self):
        docs = render(networking(fabricManager="test_fabric", k8sManager="cudn_evpn"))
        names = {doc["metadata"]["name"] for doc in docs if doc["kind"] == "ConfigMap"}
        self.assertNotIn("osac-network-fabric-manager-netris", names)

    def test_agentless_registration_is_contract_format_and_unique(self):
        docs = render(
            services(False, True, False),
            networking(
                fabricManager="agentless_net",
                k8sManager="",
                agentlessNet={"transitPoolCidr": "100.64.0.0/16"},
            ),
            {"operator": {"networkManagers": {"enabled": False}}},
        )
        registration = find(
            docs, "ConfigMap", "osac-network-fabric-manager-agentless-net"
        )
        self.assertEqual(registration["metadata"]["namespace"], "osac")
        self.assertEqual(
            registration["metadata"]["labels"]["osac.openshift.io/network-fabric-manager"],
            "true",
        )
        self.assertNotIn("osac.openshift.io/network-k8s-manager", registration["metadata"]["labels"])
        self.assertIs(registration["immutable"], True)
        self.assertEqual(
            registration["data"],
            {
                "name": "agentless_net",
                "ansible_role": "osac.templates.agentless_net",
                "capabilities": "security_group_icmp,security_group_physical_noop",
            },
        )
        registrations = [
            doc for doc in docs
            if doc.get("kind") == "ConfigMap"
            and (doc.get("data") or {}).get("name") == "agentless_net"
        ]
        self.assertEqual(len(registrations), 1)
        self.assertFalse(
            any(
                doc.get("kind") == "ConfigMap"
                and (doc.get("metadata", {}).get("labels") or {}).get(
                    "osac.openshift.io/network-k8s-manager"
                ) == "true"
                for doc in docs
            )
        )

    def test_no_agentless_registration_for_another_fabric_manager(self):
        docs = render(networking(fabricManager="netris", k8sManager="cudn_evpn"))
        names = {doc["metadata"]["name"] for doc in docs if doc.get("kind") == "ConfigMap"}
        self.assertNotIn("osac-network-fabric-manager-agentless-net", names)

    def test_admission_policy(self):
        docs = render()
        policy = find(docs, "ValidatingAdmissionPolicy", "osac-osac-managed-resources")
        binding = find(docs, "ValidatingAdmissionPolicyBinding", "osac-osac-managed-resources")
        operator_sa = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "osac-operator")
        bmf_sa = next(d for d in docs if d["kind"] == "Deployment" and "bmf" in d["metadata"]["name"])
        identities = policy["spec"]["variables"][0]["expression"]
        for sa in (
            "hub-access",
            operator_sa["spec"]["template"]["spec"]["serviceAccountName"],
            bmf_sa["spec"]["template"]["spec"]["serviceAccountName"],
            # AAP job pods remove the finalizers their delete playbooks own.
            "osac-sa",
        ):
            self.assertIn(f'"system:serviceaccount:osac:{sa}"', identities)
        self.assertEqual(
            policy["spec"]["validations"][0]["message"],
            "OSAC manages this resource; change it through the fulfillment API",
        )
        resources = policy["spec"]["matchConstraints"]["resourceRules"][0]["resources"]
        networking_resources = (
            "networkclasses",
            "externalippools",
            "virtualnetworks",
            "subnets",
            "securitygroups",
            "externalips",
            "externalipattachments",
            "natgateways",
            "fabricdomains",
            "networkattachments",
        )
        expected_resources = [
            resource
            for name in networking_resources
            for resource in (name, f"{name}/status")
        ]
        self.assertEqual(resources, expected_resources)
        validations = policy["spec"]["validations"]
        self.assertEqual(
            validations[1]["message"],
            "osac.openshift.io/vm-cluster is immutable after creation",
        )
        self.assertEqual(validations[1]["reason"], "Forbidden")
        self.assertIn("vmTargetUnchanged", validations[1]["expression"])
        variables = {v["name"]: v["expression"] for v in policy["spec"]["variables"]}
        for kind in ("virtualnetworks", "subnets", "securitygroups", "networkattachments"):
            self.assertIn(kind, variables["vmTargetKind"])
        for expression in ("vmTargetBeforeSet", "vmTargetAfterSet"):
            self.assertIn("osac.openshift.io/vm-cluster", variables[expression])
        self.assertIn("request.operation == 'UPDATE'", variables["vmTargetBeforeSet"])
        self.assertEqual(binding["spec"]["policyName"], policy["metadata"]["name"])
        self.assertEqual(binding["spec"]["validationActions"], ["Deny"])
        self.assertEqual(
            binding["spec"]["matchResources"]["namespaceSelector"]["matchLabels"],
            {"kubernetes.io/metadata.name": "osac"},
        )

    def test_admission_policy_follows_service_account_overrides(self):
        docs = render(
            {
                "operator": {"serviceAccount": {"name": "custom-operator"}},
                "bmf": {"serviceAccount": {"name": "custom-bmf"}},
            }
        )
        identities = find(docs, "ValidatingAdmissionPolicy", "osac-osac-managed-resources")["spec"]["variables"][0][
            "expression"
        ]
        self.assertIn('"system:serviceaccount:osac:custom-operator"', identities)
        self.assertIn('"system:serviceaccount:osac:custom-bmf"', identities)

    def test_networking_service_rbac(self):
        """Service mutations reach the operator only in its release namespace."""
        for name, overrides, expected_account in (
            ("defaults", {}, "osac-operator"),
            (
                "service account overrides",
                {
                    "operator": {"serviceAccount": {"name": "custom-operator"}},
                    "bmf": {"serviceAccount": {"name": "custom-bmf"}},
                },
                "custom-operator",
            ),
        ):
            with self.subTest(name):
                docs = render(overrides)
                deployment = find(docs, "Deployment", "osac-operator")
                account = deployment["spec"]["template"]["spec"]["serviceAccountName"]
                self.assertEqual(account, expected_account)

                networking_namespace = next(
                    (
                        env
                        for container in deployment["spec"]["template"]["spec"]["containers"]
                        for env in container.get("env", [])
                        if env["name"] == "OSAC_NETWORKING_NAMESPACE"
                    ),
                    None,
                )
                self.assertIsNotNone(
                    networking_namespace, "operator Deployment lacks OSAC_NETWORKING_NAMESPACE"
                )
                self.assertEqual(
                    networking_namespace["valueFrom"]["fieldRef"]["fieldPath"], "metadata.namespace"
                )

                binding = find(docs, "RoleBinding", "osac-operator-networking-services")
                self.assertEqual(binding["metadata"]["namespace"], "osac")
                self.assertEqual(binding["roleRef"]["apiGroup"], "rbac.authorization.k8s.io")
                self.assertEqual(binding["roleRef"]["kind"], "Role")
                role = find(docs, "Role", binding["roleRef"]["name"])
                self.assertEqual(role["metadata"]["namespace"], "osac")
                self.assertEqual(
                    binding["subjects"],
                    [{"kind": "ServiceAccount", "name": account, "namespace": "osac"}],
                )
                referring = [
                    doc
                    for doc in docs
                    if doc["kind"] == "RoleBinding"
                    and doc["metadata"].get("namespace") == "osac"
                    and doc.get("roleRef", {}).get("name") == role["metadata"]["name"]
                ]
                self.assertEqual(len(referring), 1, referring)

                self.assertEqual(len(role["rules"]), 1)
                rule = role["rules"][0]
                self.assertEqual(rule["apiGroups"], [""])
                self.assertEqual(rule["resources"], ["services"])
                self.assertEqual(set(rule["verbs"]), {"create", "patch", "delete"})
                self.assertNotIn("resourceNames", rule)

                manager_binding = find(docs, "ClusterRoleBinding", "osac-operator-manager")
                self.assertEqual(manager_binding["roleRef"]["kind"], "ClusterRole")
                self.assertEqual(
                    manager_binding["subjects"],
                    [{"kind": "ServiceAccount", "name": account, "namespace": "osac"}],
                )
                manager_role = find(docs, "ClusterRole", manager_binding["roleRef"]["name"])
                # Match rules that can reach core Services, including wildcard
                # subresource selectors: RBAC matches "*/status" for a
                # services/status request.
                service_rules = [
                    r
                    for r in manager_role["rules"]
                    if ("*" in r.get("apiGroups", []) or "" in r.get("apiGroups", []))
                    and any(
                        resource == "*"
                        or resource == "services"
                        or resource.startswith(("services/", "*/"))
                        for resource in r.get("resources", [])
                    )
                ]
                # No matching rule may carry a write verb, not even a
                # resourceNames-restricted one.
                all_verbs = {verb for r in service_rules for verb in r["verbs"]}
                self.assertEqual(all_verbs, {"get", "list", "watch"})
                # The unrestricted rules that name the parent resource alone
                # must cover every read verb: a resourceNames-restricted rule
                # or a subresource-only rule grants no ordinary reads.
                unrestricted = [
                    r
                    for r in service_rules
                    if "resourceNames" not in r
                    and any(resource in ("*", "services") for resource in r.get("resources", []))
                ]
                read_verbs = {verb for r in unrestricted for verb in r["verbs"]}
                self.assertEqual(read_verbs, {"get", "list", "watch"})
                self.assertEqual(
                    read_verbs | set(rule["verbs"]),
                    {"get", "list", "watch", "create", "patch", "delete"},
                )

        # The render helper pins namespace osac, so render the operator chart
        # directly in a different namespace to catch hard-coded namespaces.
        operator_chart = INSTALLER.parent / "osac-operator" / "charts" / "operator"
        result = subprocess.run(
            [HELM, "template", "osac", str(operator_chart), "--namespace", "osac-rbac-check"],
            capture_output=True,
            text=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
        operators = [
            doc
            for doc in docs
            if doc["kind"] == "Deployment"
            and any(
                env["name"] == "OSAC_NETWORKING_NAMESPACE"
                for container in doc["spec"]["template"]["spec"]["containers"]
                for env in container.get("env", [])
            )
        ]
        self.assertEqual(len(operators), 1)
        account = operators[0]["spec"]["template"]["spec"]["serviceAccountName"]
        operator_bindings = [
            doc
            for doc in docs
            if doc["kind"] == "ClusterRoleBinding"
            and any(
                subject.get("kind") == "ServiceAccount" and subject.get("name") == account
                for subject in doc.get("subjects", [])
            )
        ]
        self.assertGreater(len(operator_bindings), 0)
        for binding in operator_bindings:
            with self.subTest(binding=binding["metadata"]["name"]):
                for subject in binding["subjects"]:
                    if subject.get("name") == account:
                        self.assertEqual(subject.get("namespace"), "osac-rbac-check")
        bindings = [
            doc
            for doc in docs
            if doc["kind"] == "RoleBinding" and doc["metadata"]["name"].endswith("-networking-services")
        ]
        self.assertEqual(len(bindings), 1)
        binding = bindings[0]
        self.assertEqual(binding["metadata"]["namespace"], "osac-rbac-check")
        self.assertEqual(
            binding["subjects"],
            [{"kind": "ServiceAccount", "name": account, "namespace": "osac-rbac-check"}],
        )
        role = find(docs, "Role", binding["roleRef"]["name"])
        self.assertEqual(role["metadata"]["namespace"], "osac-rbac-check")

    def test_hub_access_can_manage_network_classes(self):
        docs = render({"hubAccess": {"enabled": True}})
        role = find(docs, "ClusterRole", "osac-hub-access")
        self.assertIn("networkclasses", role["rules"][0]["resources"])
        self.assertIn("create", role["rules"][0]["verbs"])


class AapSettingsTest(unittest.TestCase):
    def test_caas_base_domains_must_match_before_render(self):
        result = helm(
            {
                "global": {"services": {"caas": {"enabled": True}}},
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "config": {
                                "EXTERNAL_ACCESS_BASE_DOMAIN": "public.example.test",
                                "HOSTED_CLUSTER_BASE_DOMAIN": "hosted.example.test",
                            }
                        }
                    }
                },
            }
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("EXTERNAL_ACCESS_BASE_DOMAIN and HOSTED_CLUSTER_BASE_DOMAIN", result.stderr)
        self.assertIn("must match when set", result.stderr)

    def test_caas_base_domains_may_be_unset_but_not_half_set(self):
        # Both empty keeps the playbook defaults: the shipped caas-ci and
        # full-ci profiles rely on that and patch the real domain into the
        # cluster-fulfillment ConfigMap after install.
        unset = helm(
            {
                "global": {"services": {"caas": {"enabled": True}}},
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "config": {},
                        }
                    }
                },
            }
        )
        self.assertEqual(unset.returncode, 0, unset.stderr)

        half_set = helm(
            {
                "global": {"services": {"caas": {"enabled": True}}},
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "config": {"EXTERNAL_ACCESS_BASE_DOMAIN": "example.test"},
                        }
                    }
                },
            }
        )
        self.assertNotEqual(half_set.returncode, 0)
        self.assertIn("must match when set", half_set.stderr)

    def test_caas_base_domain_check_skipped_without_cluster_fulfillment(self):
        docs = render(
            {
                "global": {"services": {"caas": {"enabled": True}}},
                "aap": {"instanceGroups": {"clusterFulfillment": {"enabled": False}}},
            }
        )
        self.assertTrue(docs)

    def test_caas_dns_upgrade_guard_uses_running_fulfillment_and_config(self):
        docs = render(
            {
                "global": {"services": {"caas": {"enabled": True}}},
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "config": {
                                "EXTERNAL_ACCESS_BASE_DOMAIN": "clusters.example.test",
                                "HOSTED_CLUSTER_BASE_DOMAIN": "clusters.example.test",
                                "DNS_ZONE": "example.test",
                                "DNS_CLASS": "dns.route53.dns",
                            },
                        }
                    }
                },
            }
        )
        job = find(docs, "Job", "osac-caas-dns-guard")
        self.assertEqual(job["metadata"]["annotations"]["helm.sh/hook"], "pre-upgrade,pre-rollback")
        self.assertEqual(job["spec"]["template"]["spec"]["serviceAccountName"], "osac-caas-dns-guard")
        role = find(docs, "Role", "osac-caas-dns-guard")
        self.assertEqual(role["rules"], [{
            "apiGroups": [""],
            "resources": ["configmaps"],
            "resourceNames": ["cluster-fulfillment-ig"],
            "verbs": ["get"],
        }])
        container = job["spec"]["template"]["spec"]["containers"][0]
        external_domain = next(
            entry["value"] for entry in container["env"] if entry["name"] == "EXTERNAL_ACCESS_BASE_DOMAIN"
        )
        self.assertEqual(external_domain, "clusters.example.test")
        script = find(docs, "ConfigMap", "osac-caas-dns-guard-script")["data"]["validate-caas-dns-settings.py"]
        self.assertIn("/api/private/v1/clusters", script)
        self.assertIn("/api/fulfillment/v1/capabilities", script)

    def test_network_fulfillment_settings_written_verbatim(self):
        ca = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
        docs = render(
            networking(fabricManager="test_fabric"),
            {
                "aap": {
                    "instanceGroups": {
                        "networkFulfillment": {
                            "config": {"ACME_FABRIC_URL": "https://fabric.example.com", "ACME_FABRIC_CA": ca},
                            "secret": {"ACME_FABRIC_TOKEN": "s3cr3t"},
                        }
                    }
                }
            }
        )
        cm = find(docs, "ConfigMap", "network-fulfillment-ig")
        self.assertEqual(cm["data"], {"ACME_FABRIC_URL": "https://fabric.example.com", "ACME_FABRIC_CA": ca})
        secret = find(docs, "Secret", "network-fulfillment-ig")
        self.assertEqual(set(secret["data"]), {"ACME_FABRIC_TOKEN"})
        for doc in docs:
            if doc["kind"] in ("ConfigMap", "Secret"):
                self.assertFalse(
                    any(key.startswith("NETRIS_") for key in (doc.get("data") or {})),
                    f"{doc['kind']}/{doc['metadata']['name']} has derived NETRIS_ settings",
                )

    def test_network_fulfillment_netris_settings_are_written_verbatim(self):
        fixture_netris_password = secrets.token_urlsafe(32)
        config = {
            "NETRIS_CONTROLLER_URL": "https://netris.example.com",
            "NETRIS_VALIDATE_CERTS": "false",
        }
        docs = render(
            networking(fabricManager="netris"),
            {
                "aap": {
                    "instanceGroups": {
                        "networkFulfillment": {
                            "config": config,
                            "secret": {"NETRIS_PASSWORD": fixture_netris_password},
                        }
                    }
                }
            },
        )
        cm = find(docs, "ConfigMap", "network-fulfillment-ig")
        self.assertEqual(cm["data"], config)
        secret = find(docs, "Secret", "network-fulfillment-ig")
        self.assertEqual(set(secret["data"]), {"NETRIS_PASSWORD"})

    def test_netris_manager_settings_reach_network_fulfillment_only(self):
        """Keep manager configuration and credentials on the network worker."""
        fixture_netris_password = secrets.token_urlsafe(32)
        docs = render(
            networking(fabricManager="netris"),
            {
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "config": {
                                "DNS_CLASS": "dns.route53.dns",
                                "EXTERNAL_ACCESS_BASE_DOMAIN": "example.com",
                                "HOSTED_CLUSTER_BASE_DOMAIN": "example.com",
                            },
                        },
                        "networkFulfillment": {
                            "config": {
                                "NETRIS_CONTROLLER_URL": "https://netris.example.com",
                                "NETRIS_VALIDATE_CERTS": "false",
                                "NETRIS_CA_CONFIGMAP": "customer.netris-ca",
                                "NETRIS_USERNAME": "netris",
                                "NETRIS_SITE_ID": "5",
                                "NETRIS_TENANT_ID": "1",
                                "NETRIS_MGMT_VPC_ID": "4",
                                "NETRIS_RESOURCE_CLASS_MAP": '{"fc430": {}}',
                            },
                            "secret": {"NETRIS_PASSWORD": fixture_netris_password},
                        },
                    }
                }
            },
        )
        config_as_code = find(docs, "Secret", "config-as-code-ig")["stringData"]
        self.assertEqual(config_as_code["NETRIS_CA_CONFIGMAP"], "customer.netris-ca")
        self.assertNotIn("NETRIS_CONTROLLER_URL", config_as_code)
        self.assertNotIn("NETRIS_VALIDATE_CERTS", config_as_code)

        network_config = find(docs, "ConfigMap", "network-fulfillment-ig")["data"]
        self.assertEqual(network_config["NETRIS_CONTROLLER_URL"], "https://netris.example.com")
        self.assertEqual(network_config["NETRIS_USERNAME"], "netris")
        self.assertEqual(network_config["NETRIS_SITE_ID"], "5")
        self.assertEqual(network_config["NETRIS_TENANT_ID"], "1")
        self.assertEqual(network_config["NETRIS_MGMT_VPC_ID"], "4")
        self.assertEqual(network_config["NETRIS_RESOURCE_CLASS_MAP"], '{"fc430": {}}')
        network_secret = find(docs, "Secret", "network-fulfillment-ig")
        self.assertEqual(set(network_secret["data"]), {"NETRIS_PASSWORD"})

        cluster = find(docs, "ConfigMap", "cluster-fulfillment-ig")["data"]
        self.assertNotIn("NETWORK_CLASS", cluster)
        self.assertNotIn("NETWORK_STEPS_COLLECTION", cluster)
        self.assertFalse(any(key.startswith("NETRIS_") for key in cluster))
        secret = find(docs, "Secret", "cluster-fulfillment-ig")
        self.assertFalse(any(key.startswith("NETRIS_") for key in (secret.get("data") or {})))

    def test_cluster_fulfillment_rejects_installation_owned_netris_settings(self):
        for key in (
            "NETRIS_CONTROLLER_URL",
            "NETRIS_VALIDATE_CERTS",
            "NETRIS_CA_PATH",
            "NETWORK_CLASS",
            "NETRIS_USERNAME",
            "NETRIS_SITE_ID",
            "NETRIS_TENANT_ID",
            "NETRIS_TENANT_NAME",
            "NETRIS_MGMT_VPC_ID",
            "NETRIS_MGMT_VPC_NAME",
            "NETRIS_RESOURCE_CLASS_MAP",
            "NETWORK_STEPS_COLLECTION",
        ):
            with self.subTest(key=key):
                result = helm(
                    {"aap": {"instanceGroups": {"clusterFulfillment": {"enabled": True, "config": {key: "x"}}}}}
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(key, result.stderr)

        fixture_netris_password = secrets.token_urlsafe(32)
        result = helm(
            {
                "aap": {
                    "instanceGroups": {
                        "clusterFulfillment": {
                            "enabled": True,
                            "secret": {"NETRIS_PASSWORD": fixture_netris_password},
                        }
                    }
                }
            }
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("NETRIS_PASSWORD", result.stderr)

    def test_invalid_netris_ca_configmap_name_fails(self):
        result = helm(
            {
                "aap": {
                    "instanceGroups": {
                        "networkFulfillment": {"config": {"NETRIS_CA_CONFIGMAP": ".customer-netris-ca"}}
                    }
                }
            }
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("NETRIS_CA_CONFIGMAP must be a ConfigMap name", result.stderr)

    def test_netris_connection_settings_are_validated_for_network_fulfillment(self):
        """Reject invalid Netris connection settings before rendering."""
        def nf_config(config: dict) -> dict:
            return {"aap": {"instanceGroups": {"networkFulfillment": {"config": config}}}}

        rejected = {
            "NETRIS_VALIDATE_CERTS": ["", "flase", "no"],
            "NETRIS_CONTROLLER_URL": ["http://netris.example.com", "https://netris.example.com/a b"],
        }
        messages = {
            "NETRIS_VALIDATE_CERTS": 'NETRIS_VALIDATE_CERTS must be "true" or "false"',
            "NETRIS_CONTROLLER_URL": "NETRIS_CONTROLLER_URL must be an https:// URL",
        }
        for key, values in rejected.items():
            for value in values:
                with self.subTest(key=key, value=value):
                    result = helm(nf_config({key: value}))
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(messages[key], result.stderr)
        docs = render(
            nf_config({"NETRIS_CONTROLLER_URL": "https://netris.example.com:8443/", "NETRIS_VALIDATE_CERTS": "True"})
        )
        config = find(docs, "ConfigMap", "network-fulfillment-ig")["data"]
        self.assertEqual(config["NETRIS_CONTROLLER_URL"], "https://netris.example.com:8443/")
        self.assertEqual(config["NETRIS_VALIDATE_CERTS"], "True")

    def test_setting_names(self):
        result = helm({"aap": {"instanceGroups": {"networkFulfillment": {"config": {"lower_case": "x"}}}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("lower_case", result.stderr)

    def test_schema_advertises_free_form_settings(self):
        schema = json.loads((CHART / "values.schema.json").read_text())
        nf = schema["properties"]["aap"]["properties"]["instanceGroups"]["properties"]["networkFulfillment"]
        self.assertIn("network-fulfillment-ig", nf["description"])
        settings = schema["$defs"]["managerSettings"]
        for key in ("config", "secret"):
            self.assertEqual(nf["properties"][key]["$ref"], "#/$defs/managerSettings")
        self.assertEqual(settings["additionalProperties"], {"type": "string"})
        self.assertNotIn("properties", settings)
        self.assertNotIn("aapNetrisConfig", schema["$defs"])


class SubchartPlumbingTest(unittest.TestCase):
    """Networking installation settings reach the operator, BMF and fulfillment service."""

    def test_generic_manager_registration_is_passed_to_operator_subchart(self):
        result = helm(
            networking(fabricManager="test_fabric"),
            {
                "operator": {
                    "networkManagers": {
                        "fabricManagers": {
                            "test_fabric": {
                                "enabled": True,
                                "description": "Contract test fabric manager",
                                "capabilities": ["ipv4"],
                            }
                        }
                    }
                }
            },
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
        config_map = find(docs, "ConfigMap", "osac-network-fabric-manager-test-fabric")
        self.assertEqual(config_map["data"]["name"], "test_fabric")
        self.assertEqual(config_map["data"]["capabilities"], "ipv4")

    @staticmethod
    def deployment_env(docs, name_part: str) -> dict:
        envs = {}
        for doc in docs:
            if doc["kind"] == "Deployment" and name_part in doc["metadata"]["name"]:
                for c in doc["spec"]["template"]["spec"]["containers"]:
                    envs.update({e["name"]: e.get("value") for e in c.get("env", [])})
        return envs

    def test_provisioning_enabled(self):
        for enabled in (True, False):
            with self.subTest(enabled=enabled):
                docs = render(
                    networking(provisioningEnabled=enabled, excludedIpv4Cidrs=["192.0.2.0/24", "198.51.100.0/24"])
                )
                value = str(enabled).lower()
                self.assertEqual(self.deployment_env(docs, "osac-operator").get("OSAC_PROVISIONING_ENABLED"), value)
                args = fulfillment_args(docs)
                self.assertIn(f"--networking-provisioning-enabled={value}", args)
                self.assertIn("--networking-excluded-ipv4-cidrs=192.0.2.0/24,198.51.100.0/24", args)


AGENTLESS_POOL = "100.64.0.0/16"


class AgentlessTransitPoolTest(RenderFailureCase):
    def agentless(self, **overrides) -> dict:
        values = {"fabricManager": "agentless_net", "k8sManager": "cudn_evpn"}
        values.update(overrides)
        return networking(**values)

    def test_pool_reaches_the_provider_fulfillment_and_network_class_step(self):
        docs = render(self.agentless(agentlessNet={"transitPoolCidr": AGENTLESS_POOL}))
        config = find(docs, "ConfigMap", "network-fulfillment-ig")
        self.assertEqual(config["data"]["AGENTLESS_NET_TRANSIT_POOL"], AGENTLESS_POOL)
        self.assertIn(
            f"--networking-excluded-ipv4-cidrs={AGENTLESS_POOL}",
            fulfillment_args(docs),
        )
        self.assertEqual(
            step_input(docs)["excluded_ipv4_cidrs"],
            step_input(render())["excluded_ipv4_cidrs"],
        )

    def test_pool_is_absent_for_another_fabric_manager(self):
        docs = render(networking(fabricManager="netris"))
        config = find(docs, "ConfigMap", "network-fulfillment-ig")
        self.assertNotIn("AGENTLESS_NET_TRANSIT_POOL", config.get("data") or {})
        self.assertFalse(
            any(AGENTLESS_POOL in arg for arg in fulfillment_args(docs))
        )

    def test_pool_is_optional_when_provisioning_is_disabled(self):
        docs = render(self.agentless(provisioningEnabled=False))
        config = find(docs, "ConfigMap", "network-fulfillment-ig")
        self.assertNotIn("AGENTLESS_NET_TRANSIT_POOL", config.get("data") or {})

    def test_pool_is_required_with_agentless_provisioning(self):
        self.assert_fails(
            "agentlessNet.transitPoolCidr is required",
            self.agentless(),
        )

    def test_pool_is_rejected_for_another_fabric_manager(self):
        self.assert_fails(
            "applies only when global.networking.fabricManager is agentless_net",
            networking(
                fabricManager="netris",
                agentlessNet={"transitPoolCidr": AGENTLESS_POOL},
            ),
        )

    def test_pool_must_be_canonical(self):
        self.assert_fails(
            "must be a canonical IPv4 CIDR",
            self.agentless(agentlessNet={"transitPoolCidr": "100.64.0.1/16"}),
        )

    def test_pool_must_cover_the_vlan_range(self):
        self.assert_fails(
            "must be /19 or shorter",
            self.agentless(agentlessNet={"transitPoolCidr": "100.64.0.0/20"}),
        )

    def test_pool_must_not_overlap_the_tenant_address_plan(self):
        self.assert_fails(
            "overlaps the tenant address plan",
            self.agentless(agentlessNet={"transitPoolCidr": "10.200.0.0/19"}),
        )

    def test_pool_must_not_overlap_excluded_ranges(self):
        self.assert_fails(
            "overlaps an entry of global.networking.excludedIpv4Cidrs",
            self.agentless(
                excludedIpv4Cidrs=["100.64.128.0/17"],
                agentlessNet={"transitPoolCidr": AGENTLESS_POOL},
            ),
        )

    def test_pool_cannot_be_set_on_the_network_instance_group(self):
        for key, message in (
            (
                "config",
                "AGENTLESS_NET_TRANSIT_POOL must not be set through "
                "aap.instanceGroups.networkFulfillment.config",
            ),
            (
                "secret",
                "AGENTLESS_NET_TRANSIT_POOL must not be set through "
                "aap.instanceGroups.networkFulfillment.secret",
            ),
        ):
            with self.subTest(key=key):
                self.assert_fails(
                    message,
                    self.agentless(agentlessNet={"transitPoolCidr": AGENTLESS_POOL}),
                    {
                        "aap": {
                            "instanceGroups": {
                                "networkFulfillment": {key: {"AGENTLESS_NET_TRANSIT_POOL": AGENTLESS_POOL}}
                            }
                        }
                    },
                )


LAB_OVERRIDES = {
    "global": {
        "clusterDomain": "example.com",
        "networking": {
            "excludedIpv4Cidrs": ["10.0.0.0/8", "192.168.16.0/20"],
            "networkClass": {
                "defaults": {"virtualNetworkIPv4CIDR": "192.168.101.0/24", "subnetIPv4CIDR": "192.168.101.0/24"}
            },
        },
    },
    "service": {"externalHostname": "api.example.com", "internalHostname": "internal-api.example.com"},
    "ui": {"auth": {"oidcIssuerURL": "https://keycloak.example.com/realms/osac"}},
    "aap": {
        "instanceGroups": {
            "clusterFulfillment": {
                "config": {
                    "EXTERNAL_ACCESS_BASE_DOMAIN": "example.com",
                    "HOSTED_CLUSTER_BASE_DOMAIN": "example.com",
                }
            },
            "networkFulfillment": {
                "config": {"NETRIS_CONTROLLER_URL": "https://netris.example.com", "NETRIS_SITE_ID": "1"},
                "secret": {"NETRIS_PASSWORD": secrets.token_urlsafe(32)},
            }
        }
    },
}


class NetrisOverlayTest(unittest.TestCase):
    """values/<profile>/netris.yaml on its base profile, with lab-shaped overrides."""

    def overlay_docs(self, profile: str) -> list[dict[str, Any]]:
        with tempfile.NamedTemporaryFile("w", suffix=".json") as lab:
            json.dump(LAB_OVERRIDES, lab)
            lab.flush()
            result = subprocess.run(
                [
                    HELM,
                    "template",
                    "osac",
                    str(CHART),
                    "--namespace",
                    "osac",
                    "--values",
                    str(INSTALLER / "values" / profile / "instance.yaml"),
                    "--values",
                    str(INSTALLER / "values" / profile / "netris.yaml"),
                    "--values",
                    lab.name,
                ],
                capture_output=True,
                text=True,
            )
        self.assertEqual(result.returncode, 0, result.stderr)
        return [doc for doc in yaml.safe_load_all(result.stdout) if doc]

    def test_overlays_select_the_managers_of_each_service(self):
        cases = {
            "vmaas-ci": ("cudn_evpn", {"overlay": 0.75, "fabric": 0.25, "lb_vip": 0}),
            "bmaas-ci": ("", {"overlay": 0, "fabric": 1, "lb_vip": 0}),
            "caas-ci": ("cudn_evpn", {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25}),
            "full-ci": ("cudn_evpn", {"overlay": 0.5, "fabric": 0.25, "lb_vip": 0.25}),
        }
        for profile, (k8s_manager, plan) in cases.items():
            with self.subTest(profile):
                docs = self.overlay_docs(profile)
                step = step_input(docs)
                self.assertEqual(step["fabric_manager"], "netris")
                self.assertEqual(step["k8s_manager"], k8s_manager)
                self.assertEqual(step["address_plan"], plan)
                self.assertIs(step["provisioning_enabled"], True)
                netris = find(docs, "ConfigMap", "osac-network-fabric-manager-netris")["data"]
                self.assertEqual(
                    netris["capabilities"],
                    "eastWestEthernet,security_group_icmp,security_group_physical_noop",
                )
                settings = find(docs, "ConfigMap", "network-fulfillment-ig")["data"]
                self.assertEqual(settings["NETRIS_VALIDATE_CERTS"], "false")
                if k8s_manager:
                    find(docs, "ConfigMap", "osac-network-k8s-manager-cudn-evpn")
                else:
                    # BMaaS keeps no Kubernetes Manager, so its ICMP rules stay valid.
                    names = {d["metadata"]["name"] for d in docs if d.get("kind") == "ConfigMap"}
                    self.assertNotIn("osac-network-k8s-manager-cudn-evpn", names)

    def test_netris_overlays_poll_aap_status_every_five_seconds(self):
        # An unparsable value silently falls back to 30s, so check the rendered variables, not just the values.
        cases = {
            "vmaas-ci": ["OSAC_AAP_STATUS_POLL_INTERVAL"],
            "bmaas-ci": ["OSAC_AAP_STATUS_POLL_INTERVAL", "OSAC_PROVISION_POLL_INTERVAL"],
            "caas-ci": ["OSAC_AAP_STATUS_POLL_INTERVAL", "OSAC_PROVISION_POLL_INTERVAL"],
        }
        for profile, names in cases.items():
            with self.subTest(profile=profile):
                rendered = {}
                for doc in self.overlay_docs(profile):
                    if doc.get("kind") != "Deployment":
                        continue
                    for container in doc["spec"]["template"]["spec"]["containers"]:
                        for env in container.get("env", []):
                            if env["name"] in names:
                                rendered[env["name"]] = env["value"]
                self.assertEqual(rendered, dict.fromkeys(names, "5s"))


if __name__ == "__main__":
    unittest.main()
