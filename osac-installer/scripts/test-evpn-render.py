#!/usr/bin/env python3
"""Verify the EVPN installer values contract renders as expected."""

from __future__ import annotations

import contextlib
import copy
import hashlib
import importlib.util
import json
import os
import pathlib
import subprocess
import sys
import tempfile
from collections.abc import Callable, Iterator
from typing import Any

import yaml


ROOT = pathlib.Path(__file__).resolve().parents[1]
DEPS_CHART = ROOT / "charts/osac-deps"
INFRA_CHART = ROOT / "charts/osac-infra"
HOOK_SCRIPT = INFRA_CHART / "files/hooks/configure-evpn.sh"
ROLE_FILTERS = ROOT.parent / (
    "osac-aap/collections/ansible_collections/osac/templates/plugins/filter/"
    "openperouter_evpn.py"
)


def render(release: str, chart: pathlib.Path, *args: str) -> list[dict[str, Any]]:
    """Render a chart with helm template and return its objects."""
    result = subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            release,
            str(chart),
            "--namespace",
            "osac-infra",
            *args,
        ],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode:
        raise RuntimeError(f"Helm render failed: {result.stderr}")
    return [
        item
        for item in yaml.safe_load_all(result.stdout)
        if isinstance(item, dict)
    ]


def expect_render_failure(chart: pathlib.Path, values_file: pathlib.Path) -> None:
    """Assert that the chart rejects the supplied values."""
    result = render_failure_result(chart, values_file)
    assert result.returncode != 0, "invalid EVPN values unexpectedly rendered"


def render_failure_result(
    chart: pathlib.Path, values_file: pathlib.Path
) -> subprocess.CompletedProcess[str]:
    """Run helm template and return the failed result."""
    return subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "osac-infra",
            str(chart),
            "--namespace",
            "osac-infra",
            "--values",
            str(values_file),
        ],
        capture_output=True,
        text=True,
        check=False,
    )


def named(
    resources: list[dict[str, Any]], kind: str, name: str
) -> dict[str, Any]:
    """Return the single rendered resource with the given kind and name."""
    matches = [
        item
        for item in resources
        if item.get("kind") == kind and item.get("metadata", {}).get("name") == name
    ]
    assert len(matches) == 1, f"expected one {kind}/{name}, got {len(matches)}"
    return matches[0]


def absent(resources: list[dict[str, Any]], kind: str, name: str) -> None:
    """Assert that the given resource was not rendered."""
    assert not any(
        item.get("kind") == kind and item.get("metadata", {}).get("name") == name
        for item in resources
    ), f"unexpected {kind}/{name} resource"


def config_data(resources: list[dict[str, Any]]) -> dict[str, str]:
    """Return the EVPN configuration ConfigMap data."""
    return named(resources, "ConfigMap", "osac-infra-evpn-config")["data"]


def granted_verbs(
    rules: list[dict[str, Any]], api_group: str, resource: str
) -> set[str]:
    """Return the verbs granted for an API group and resource."""
    return {
        verb
        for rule in rules
        if (api_group in rule["apiGroups"] or "*" in rule["apiGroups"])
        and (resource in rule["resources"] or "*" in rule["resources"])
        for verb in rule["verbs"]
    }


def parse_documents(value: str) -> list[dict[str, Any]]:
    """Parse a multi-document YAML string into objects."""
    return [item for item in yaml.safe_load_all(value) if isinstance(item, dict)]


def write_values(directory: pathlib.Path, name: str, values: dict[str, Any]) -> pathlib.Path:
    """Write values to a YAML file and return its path."""
    path = directory / name
    path.write_text(yaml.safe_dump(values, sort_keys=False), encoding="utf-8")
    return path


def node(
    name: str,
    vtep_ip: str,
    uplinks: list[dict[str, Any]],
    asn: int | None = None,
) -> dict[str, Any]:
    """Build one evpn.nodes entry."""
    value: dict[str, Any] = {"name": name, "vtepIP": vtep_ip, "uplinks": uplinks}
    if asn is not None:
        value["asn"] = asn
    return value


def uplink(
    interface: str,
    peer_address: str | None,
    peer_asn: int = 4200300002,
    address: str | None = None,
    unnumbered: bool = False,
    role: str | None = None,
) -> dict[str, Any]:
    """Build one evpn.nodes[].uplinks entry."""
    value: dict[str, Any] = {
        "interface": interface,
        "peerASN": peer_asn,
    }
    if peer_address is not None:
        value["peerAddress"] = peer_address
    if address is not None:
        value["address"] = address
    if unnumbered:
        value["unnumbered"] = True
    if role is not None:
        value["role"] = role
    return value


def bgp_global_lines(raw_config: str) -> list[str]:
    """Return the raw `router bgp` lines before the first address family."""
    section = raw_config.split("router bgp ", 1)[1].split("address-family", 1)[0]
    return [line.strip() for line in section.splitlines()[1:] if line.strip()]


def base_values(nodes: list[dict[str, Any]]) -> dict[str, Any]:
    """Build a minimal valid EVPN values document."""
    return {
        "evpn": {
            "enabled": True,
            "nmstate": {"install": True, "channel": "stable"},
            "configureClusterNetwork": True,
            "vtepCIDR": "10.200.255.0/24",
            "bgp": {
                "asn": 4209999999,
                "acceptPrefixes": ["10.200.0.0/16"],
                "waitForEstablished": True,
                "timeoutSeconds": 900,
            },
            "nodes": nodes,
        }
    }


def test_defaults() -> None:
    """EVPN disabled renders no EVPN resources."""
    deps = render("osac-deps", DEPS_CHART)
    infra = render("osac-infra", INFRA_CHART)
    assert not any(
        item.get("metadata", {}).get("namespace") == "openshift-nmstate"
        for item in deps
    ), "disabled EVPN must not render NMState operator resources"
    absent(infra, "ConfigMap", "osac-infra-evpn-config")
    absent(infra, "Job", "osac-infra-configure-evpn")


def test_granted_verbs_aggregates_rules_and_wildcards() -> None:
    """Wildcard rules contribute grants for every resource."""
    rules = [
        {"apiGroups": ["nmstate.io"], "resources": ["nmstates"], "verbs": ["get"]},
        {"apiGroups": ["*"], "resources": ["*"], "verbs": ["watch"]},
    ]
    assert granted_verbs(rules, "nmstate.io", "nmstates") == {"get", "watch"}


def test_readiness_uses_operator_labels() -> None:
    """Readiness checks use the operator's own label selectors."""
    script = HOOK_SCRIPT.read_text(encoding="utf-8")
    assert '-l "app=frr-k8s,component=frr-k8s"' in script
    assert (
        "-l 'operators.coreos.com/kubernetes-nmstate-operator.openshift-nmstate'"
        in script
    )


def test_job_deadline_covers_bgp_wait() -> None:
    """The hook deadline covers every per-peer BGP wait."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.3")])]
    )
    values["evpn"]["bgp"]["timeoutSeconds"] = 3600
    with tempfile.TemporaryDirectory(prefix="evpn-deadline-") as temp:
        values_file = write_values(pathlib.Path(temp), "deadline.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    job = named(infra, "Job", "osac-infra-configure-evpn")
    assert job["spec"]["activeDeadlineSeconds"] == 7200


def test_prune_listing_failure_is_fatal() -> None:
    """A failed prune listing aborts the hook before any deletion."""
    with tempfile.TemporaryDirectory(prefix="evpn-prune-") as temp:
        directory = pathlib.Path(temp)
        config_dir = directory / "config"
        bin_dir = directory / "bin"
        config_dir.mkdir()
        bin_dir.mkdir()

        (config_dir / "settings.env").write_text(
            "CONFIGURE_CLUSTER_NETWORK=false\n"
            "WAIT_FOR_ESTABLISHED=false\n"
            "BGP_TIMEOUT_SECONDS=60\n",
            encoding="utf-8",
        )
        (config_dir / "nodes.txt").write_text("worker-0\n", encoding="utf-8")
        (config_dir / "peers.txt").write_text("", encoding="utf-8")
        for filename in (
            "cluster-network-patch.json",
            "nmstate.yaml",
            "nncp.yaml",
            "vtep.yaml",
            "frr.yaml",
            "routeadvertisements.yaml",
        ):
            (config_dir / filename).write_text("", encoding="utf-8")

        oc_log = directory / "oc.log"
        mock_oc = bin_dir / "oc"
        mock_oc.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "printf '%s\\n' \"$*\" >> \"${MOCK_OC_LOG}\"\n"
            "case \"${1:-} ${2:-}\" in\n"
            "  'get network.operator.openshift.io') echo OVNKubernetes ;;\n"
            "  'get pods') echo True ;;\n"
            "  'get csv') echo Succeeded ;;\n"
            "  'get vtep.k8s.ovn.org')\n"
            "    if [[ \"${5:-}\" == *reason* ]]; then echo Allocated; else echo True; fi\n"
            "    ;;\n"
            "  'get nncp')\n"
            "    if [[ \"${4:-}\" == osac.openshift.io/evpn=true ]]; then\n"
            "      echo nncp/osac-evpn-stale\n"
            "      echo 'simulated list failure' >&2\n"
            "      exit 1\n"
            "    fi\n"
            "    ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        mock_oc.chmod(0o755)

        env = os.environ.copy()
        env["CONFIG_DIR"] = str(config_dir)
        env["MOCK_OC_LOG"] = str(oc_log)
        env["PATH"] = f"{bin_dir}{os.pathsep}{env['PATH']}"
        result = subprocess.run(
            ["bash", str(HOOK_SCRIPT)],
            capture_output=True,
            text=True,
            env=env,
            check=False,
            timeout=30,
        )

        calls = oc_log.read_text(encoding="utf-8").splitlines()
        assert result.returncode != 0, "hook must fail when pruning list fails"
        assert "Failed to list NNCP resources for pruning" in result.stderr, (
            result.stderr
        )
        assert not any(call.startswith("delete ") for call in calls)


def test_bgp_wait_requires_bfd_and_redacts_identifiers() -> None:
    """The BGP readiness wait requires BFD Up and logs no identifiers."""
    node_hostname = "worker-0.internal.example.com"
    peer_ip = "169.254.133.1"
    for bfd_status, expected_success in (("Up", True), ("Down", False)):
        with tempfile.TemporaryDirectory(prefix="evpn-bfd-wait-") as temp:
            directory = pathlib.Path(temp)
            config_dir = directory / "config"
            bin_dir = directory / "bin"
            config_dir.mkdir()
            bin_dir.mkdir()

            (config_dir / "settings.env").write_text(
                "CONFIGURE_CLUSTER_NETWORK=false\n"
                "WAIT_FOR_ESTABLISHED=true\n"
                "WAIT_FOR_BFD=true\n"
                "BGP_TIMEOUT_SECONDS=0\n",
                encoding="utf-8",
            )
            (config_dir / "nodes.txt").write_text(
                node_hostname + "\n", encoding="utf-8"
            )
            (config_dir / "peers.txt").write_text(
                f"{node_hostname} {peer_ip}\n", encoding="utf-8"
            )
            for filename in (
                "cluster-network-patch.json",
                "nmstate.yaml",
                "nncp.yaml",
                "vtep.yaml",
                "frr.yaml",
                "routeadvertisements.yaml",
            ):
                (config_dir / filename).write_text("", encoding="utf-8")

            mock_oc = bin_dir / "oc"
            mock_oc.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "case \"${1:-} ${2:-}\" in\n"
                "  'get network.operator.openshift.io') echo OVNKubernetes ;;\n"
                "  'get pods') echo True ;;\n"
                "  'get csv') echo Succeeded ;;\n"
                "  'get vtep.k8s.ovn.org')\n"
                "    if [[ \"${5:-}\" == *reason* ]]; then echo Allocated; "
                "else echo True; fi\n"
                "    ;;\n"
                "  'get bgpsessionstates.frrk8s.metallb.io')\n"
                f"    echo 'Established {bfd_status}' ;;\n"
                "esac\n",
                encoding="utf-8",
            )
            mock_oc.chmod(0o755)

            env = os.environ.copy()
            env["CONFIG_DIR"] = str(config_dir)
            env["PATH"] = f"{bin_dir}{os.pathsep}{env['PATH']}"
            result = subprocess.run(
                ["bash", str(HOOK_SCRIPT)],
                capture_output=True,
                text=True,
                env=env,
                check=False,
                timeout=30,
            )

            output = result.stdout + result.stderr
            assert (result.returncode == 0) is expected_success, result.stderr
            assert node_hostname not in output, (
                "the hook logged the node hostname"
            )
            assert peer_ip not in output, "the hook logged the peer address"
            if not expected_success:
                assert (
                    "Timed out waiting for BGP session for peers.txt entry 1"
                    in result.stderr
                )
                assert "Established Down" in output


def test_nncp_failure_redacts_node_name() -> None:
    """An NNCP readiness failure names the entry, not the node."""
    node_hostname = "worker-0.internal.example.com"
    with tempfile.TemporaryDirectory(prefix="evpn-nncp-wait-") as temp:
        directory = pathlib.Path(temp)
        config_dir = directory / "config"
        bin_dir = directory / "bin"
        config_dir.mkdir()
        bin_dir.mkdir()

        (config_dir / "settings.env").write_text(
            "CONFIGURE_CLUSTER_NETWORK=false\n"
            "WAIT_FOR_ESTABLISHED=false\n"
            "BGP_TIMEOUT_SECONDS=0\n",
            encoding="utf-8",
        )
        (config_dir / "nodes.txt").write_text(
            node_hostname + "\n", encoding="utf-8"
        )
        (config_dir / "peers.txt").write_text("", encoding="utf-8")
        for filename in (
            "cluster-network-patch.json",
            "nmstate.yaml",
            "nncp.yaml",
            "vtep.yaml",
            "frr.yaml",
            "routeadvertisements.yaml",
        ):
            (config_dir / filename).write_text("", encoding="utf-8")

        mock_oc = bin_dir / "oc"
        mock_oc.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "case \"${1:-} ${2:-}\" in\n"
            "  'get network.operator.openshift.io') echo OVNKubernetes ;;\n"
            "  'get pods') echo True ;;\n"
            "  'get csv') echo Succeeded ;;\n"
            "  'get vtep.k8s.ovn.org')\n"
            "    if [[ \"${5:-}\" == *reason* ]]; then echo Allocated; "
            "else echo True; fi\n"
            "    ;;\n"
            "  'wait nncp/osac-evpn-'*)\n"
            f"    echo 'timed out waiting for {node_hostname}' >&2; exit 1 ;;\n"
            "  'get nncp/osac-evpn-'*) echo 'Available=False/Error' ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        mock_oc.chmod(0o755)

        env = os.environ.copy()
        env["CONFIG_DIR"] = str(config_dir)
        env["PATH"] = f"{bin_dir}{os.pathsep}{env['PATH']}"
        result = subprocess.run(
            ["bash", str(HOOK_SCRIPT)],
            capture_output=True,
            text=True,
            env=env,
            check=False,
            timeout=30,
        )

        output = result.stdout + result.stderr
        assert result.returncode != 0, "the hook must fail when NNCP is not ready"
        assert "nodes.txt entry 1" in result.stderr
        assert node_hostname not in output, "the hook logged the node hostname"
        assert "Available=False" in output


def test_single_node() -> None:
    """A single numbered peer renders the full EVPN setup."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink(
                        "ens6",
                        "169.254.133.3",
                        address="169.254.133.2/31",
                    )
                ],
            )
        ]
    )
    with tempfile.TemporaryDirectory(prefix="evpn-values-") as temp:
        values_file = write_values(pathlib.Path(temp), "single.yaml", values)
        deps = render("osac-deps", DEPS_CHART, "--values", str(values_file))
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    subscription = named(deps, "Subscription", "kubernetes-nmstate-operator")
    assert subscription["metadata"]["namespace"] == "openshift-nmstate"
    named(infra, "ConfigMap", "osac-infra-evpn-config")
    job = named(infra, "Job", "osac-infra-configure-evpn")
    assert job["metadata"]["annotations"]["helm.sh/hook-weight"] == "30"
    frr_namespace = named(infra, "Namespace", "openshift-frr-k8s")
    assert frr_namespace["metadata"]["annotations"][
        "helm.sh/resource-policy"
    ] == "keep"
    for kind in ("ServiceAccount", "ClusterRole", "ClusterRoleBinding"):
        resource = named(infra, kind, "osac-infra-configure-evpn")
        annotations = resource["metadata"].get("annotations", {})
        assert annotations.get("helm.sh/hook-weight") == "30"
        assert "helm.sh/hook" not in annotations, (
            f"{kind} must be Helm-managed so uninstall removes the EVPN permissions"
        )

    scoped_rbac = (
        ("Role", "osac-infra-configure-evpn-nmstate", "openshift-nmstate"),
        ("RoleBinding", "osac-infra-configure-evpn-nmstate", "openshift-nmstate"),
        ("Role", "osac-infra-configure-evpn-frr", "openshift-frr-k8s"),
        ("RoleBinding", "osac-infra-configure-evpn-frr", "openshift-frr-k8s"),
    )
    for kind, name, namespace in scoped_rbac:
        resource = named(infra, kind, name)
        assert resource["metadata"]["namespace"] == namespace
        annotations = resource["metadata"].get("annotations", {})
        assert annotations.get("helm.sh/hook-weight") == "30"
        assert "helm.sh/hook" not in annotations, (
            f"{kind}/{name} must be Helm-managed for uninstall cleanup"
        )

    cluster_role = named(infra, "ClusterRole", "osac-infra-configure-evpn")
    cluster_rules = cluster_role["rules"]
    assert granted_verbs(
        cluster_rules, "apiextensions.k8s.io", "customresourcedefinitions"
    ) == {"get", "list", "watch"}
    assert granted_verbs(cluster_rules, "nmstate.io", "nmstates") == {
        "get", "list", "watch", "create", "patch"
    }
    assert granted_verbs(
        cluster_rules, "nmstate.io", "nodenetworkconfigurationpolicies"
    ) == {"get", "list", "watch", "create", "patch", "delete"}

    for api_group, resource in (
        ("", "pods"),
        ("operators.coreos.com", "clusterserviceversions"),
        ("frrk8s.metallb.io", "frrconfigurations"),
        ("frrk8s.metallb.io", "bgpsessionstates"),
    ):
        assert not granted_verbs(cluster_rules, api_group, resource), (
            f"{resource} permissions must be namespaced"
        )

    for api_group, resource in (
        ("k8s.ovn.org", "vteps"),
        ("k8s.ovn.org", "routeadvertisements"),
    ):
        assert "list" not in granted_verbs(cluster_rules, api_group, resource), (
            f"the hook must not list unrelated {resource} resources"
        )

    data = config_data(infra)
    nncp = named(parse_documents(data["nncp.yaml"]), "NodeNetworkConfigurationPolicy", "osac-evpn-worker-0")
    interfaces = nncp["spec"]["desiredState"]["interfaces"]
    ethernet = next(interface for interface in interfaces if interface["name"] == "ens6")
    assert ethernet["ipv4"]["address"] == [{"ip": "169.254.133.2", "prefix-length": 31}]
    vtep_interface = next(interface for interface in interfaces if interface["name"] == "evpn-vtep0")
    assert vtep_interface["ipv4"]["address"] == [{"ip": "10.200.255.1", "prefix-length": 32}]

    vtep = named(parse_documents(data["vtep.yaml"]), "VTEP", "tenant-vtep")
    assert vtep["spec"]["cidrs"] == ["10.200.255.0/24"]
    route_advertisements = named(
        parse_documents(data["routeadvertisements.yaml"]), "RouteAdvertisements", "osac-evpn"
    )
    selector = route_advertisements["spec"]["networkSelectors"][0][
        "clusterUserDefinedNetworkSelector"
    ]["networkSelector"]["matchLabels"]
    assert selector == {"evpn": "true"}

    frr = parse_documents(data["frr.yaml"])
    underlay = named(frr, "FRRConfiguration", "osac-evpn-worker-0")
    router = underlay["spec"]["bgp"]["routers"][0]
    assert router["asn"] == 4209999999 and isinstance(router["asn"], int)
    assert "sourceaddress" in router["neighbors"][0]
    assert "ebgpMultiHop" not in router["neighbors"][0], (
        "numbered underlay peers are directly connected; multihop would force "
        "BFD into multihop mode"
    )
    assert "bfdProfiles" not in underlay["spec"]["bgp"]
    assert "bfdProfile" not in router["neighbors"][0]
    assert "WAIT_FOR_BFD=false" in data["settings.env"]
    assert "e+09" not in str(infra), "large ASNs must not render as float notation"
    assert data["peers.txt"].splitlines() == ["worker-0 169.254.133.3"]
    raw = named(frr, "FRRConfiguration", "osac-evpn-raw-worker-0")
    assert "neighbor 169.254.133.3 disable-connected-check" in bgp_global_lines(
        raw["spec"]["raw"]["rawConfig"]
    ), (
        "a numbered peer must resolve through the uplink's kernel prefix route; "
        "without this bgpd waits for a connected route zebra may never create"
    )


def test_multiple_nodes() -> None:
    """Multiple nodes render one NNCP and underlay FRRConfiguration each."""
    values = base_values(
        [
            node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.1")]),
            node(
                "worker-1",
                "10.200.255.2",
                [uplink("ens6", "169.254.134.1"), uplink("ens7", "169.254.135.1")],
                asn=4209999998,
            ),
        ]
    )
    with tempfile.TemporaryDirectory(prefix="evpn-values-") as temp:
        values_file = write_values(pathlib.Path(temp), "multiple.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    job = named(infra, "Job", "osac-infra-configure-evpn")
    assert job["spec"]["activeDeadlineSeconds"] == 6300

    data = config_data(infra)
    nncps = parse_documents(data["nncp.yaml"])
    assert {item["metadata"]["name"] for item in nncps} == {
        "osac-evpn-worker-0",
        "osac-evpn-worker-1",
    }
    frr = parse_documents(data["frr.yaml"])
    second = named(frr, "FRRConfiguration", "osac-evpn-worker-1")
    assert second["spec"]["bgp"]["routers"][0]["asn"] == 4209999998
    raw = named(frr, "FRRConfiguration", "osac-evpn-raw-worker-1")
    raw_config = raw["spec"]["raw"]["rawConfig"]
    assert "bgp bestpath as-path multipath-relax" not in raw_config
    assert "maximum-paths 16" not in raw_config
    assert "neighbor 169.254.134.1 activate" in raw_config
    assert "neighbor 169.254.135.1 activate" in raw_config
    assert bgp_global_lines(raw_config) == [
        "neighbor 169.254.134.1 disable-connected-check",
        "neighbor 169.254.135.1 disable-connected-check",
    ]
    assert len(data["peers.txt"].splitlines()) == 3


def test_active_active_bgp() -> None:
    """Render equal-cost connected routes with IPv4 multipath."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink(
                        "ens6",
                        "169.254.133.1",
                        address="169.254.133.0/31",
                    ),
                    uplink(
                        "ens7",
                        "169.254.134.1",
                        address="169.254.134.2/30",
                    ),
                ],
            )
        ]
    )
    values["evpn"]["bgp"]["activeActive"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-values-") as temp:
        values_file = write_values(pathlib.Path(temp), "active-active.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    data = config_data(infra)
    nncp = named(
        parse_documents(data["nncp.yaml"]),
        "NodeNetworkConfigurationPolicy",
        "osac-evpn-worker-0",
    )
    interfaces = {
        interface["name"]: interface
        for interface in nncp["spec"]["desiredState"]["interfaces"]
    }
    assert interfaces["ens6"]["ipv4"]["prefix-route-metric"] == 100
    assert interfaces["ens7"]["ipv4"]["prefix-route-metric"] == 100
    # The connected route to each peer has metric 100. A matching "absent"
    # route would make NMState delete it, and FRR then has no path to the peer.
    assert "routes" not in nncp["spec"]["desiredState"]

    raw = named(
        parse_documents(config_data(infra)["frr.yaml"]),
        "FRRConfiguration",
        "osac-evpn-raw-worker-0",
    )
    raw_config = raw["spec"]["raw"]["rawConfig"]
    assert "bgp bestpath as-path multipath-relax" in raw_config
    ipv4_af = raw_config.split("address-family ipv4 unicast\n", 1)[1].split(
        "exit-address-family", 1
    )[0]
    assert "maximum-paths 16" in ipv4_af
    assert "address-family l2vpn evpn" in raw_config
    assert "neighbor 169.254.133.1 activate" in raw_config
    assert "neighbor 169.254.134.1 activate" in raw_config
    assert "route-map EVPN-" not in raw_config


def test_non_active_active_resets_connected_route_metric() -> None:
    """Restore NMState's default metric and keep the connected routes."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens6", "169.254.133.1", address="169.254.133.0/31"),
                    uplink("ens7", "169.254.134.1", address="169.254.134.2/30"),
                ],
            )
        ]
    )
    with tempfile.TemporaryDirectory(prefix="evpn-metric-route-cleanup-") as temp:
        values_file = write_values(pathlib.Path(temp), "inactive.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    nncp = named(
        parse_documents(config_data(infra)["nncp.yaml"]),
        "NodeNetworkConfigurationPolicy",
        "osac-evpn-worker-0",
    )
    interfaces = {
        interface["name"]: interface
        for interface in nncp["spec"]["desiredState"]["interfaces"]
    }
    assert interfaces["ens6"]["ipv4"]["prefix-route-metric"] == -1
    assert interfaces["ens7"]["ipv4"]["prefix-route-metric"] == -1
    # The connected route to each peer has metric 100. A matching "absent"
    # route would make NMState delete it, and FRR then has no path to the peer.
    assert "routes" not in nncp["spec"]["desiredState"]


def test_active_active_numbered_uplink_requires_address() -> None:
    """Numbered active-active peers need the prefix for an equal-cost route."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.1")])]
    )
    values["evpn"]["bgp"]["activeActive"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-active-active-address-") as temp:
        values_file = write_values(pathlib.Path(temp), "missing-address.yaml", values)
        result = render_failure_result(INFRA_CHART, values_file)

    assert result.returncode != 0, "active-active numbered uplink without address rendered"
    assert "requires address when activeActive is enabled" in result.stderr


def test_unnumbered_active_active_bgp() -> None:
    """RFC 5549 peers rely on the frr-k8s generated IPv4 unicast filters."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens6", None, unnumbered=True)])]
    )
    values["evpn"]["bgp"]["activeActive"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-unnumbered-active-active-") as temp:
        values_file = write_values(pathlib.Path(temp), "unnumbered.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    nncp = named(
        parse_documents(config_data(infra)["nncp.yaml"]),
        "NodeNetworkConfigurationPolicy",
        "osac-evpn-worker-0",
    )
    assert "routes" not in nncp["spec"]["desiredState"]

    raw = named(
        parse_documents(config_data(infra)["frr.yaml"]),
        "FRRConfiguration",
        "osac-evpn-raw-worker-0",
    )
    raw_config = raw["spec"]["raw"]["rawConfig"]
    ipv4_af = raw_config.split("address-family ipv4 unicast\n", 1)[1].split(
        "exit-address-family", 1
    )[0]
    assert "maximum-paths 16" in ipv4_af
    assert "route-map" not in raw_config
    assert "ipv6 prefix-list" not in raw_config


def test_active_backup_bgp() -> None:
    """Active-backup renders role-based IPv4 unicast and EVPN policy."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens5f1", "169.254.133.3", role="backup"),
                    uplink("ens5f0", "169.254.133.1", role="active"),
                ],
            )
        ]
    )
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-active-backup-") as temp:
        values_file = write_values(pathlib.Path(temp), "active-backup.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    raw = named(
        parse_documents(config_data(infra)["frr.yaml"]),
        "FRRConfiguration",
        "osac-evpn-raw-worker-0",
    )
    raw_config = raw["spec"]["raw"]["rawConfig"]
    assert (
        "ip prefix-list EVPN-REMOTE-VTEPS seq 1 "
        "permit 10.200.0.0/16 ge 32 le 32" in raw_config
    )
    assert "ip prefix-list EVPN-LOCAL-VTEP" not in raw_config
    assert "set local-preference 200" in raw_config
    assert "set local-preference 100" in raw_config

    # EVPN route-maps apply to every route and never match on a prefix.
    active_in = raw_config.split(
        "route-map EVPN-ACTIVE-IN permit 10\n", 1
    )[1].split("route-map EVPN-ACTIVE-OUT permit 10", 1)[0]
    backup_in = raw_config.split(
        "route-map EVPN-BACKUP-IN permit 10\n", 1
    )[1].split("route-map EVPN-BACKUP-OUT permit 10", 1)[0]
    backup_out = raw_config.split(
        "route-map EVPN-BACKUP-OUT permit 10\n", 1
    )[1].split("route-map ", 1)[0]
    assert "set local-preference 200" in active_in
    assert "set local-preference 100" in backup_in
    assert "description EVPN active uplink inbound" in active_in
    assert "description EVPN backup uplink inbound" in backup_in
    assert "description EVPN backup uplink outbound" in backup_out
    assert "set local-preference" not in backup_out
    assert "set as-path prepend 4209999999 4209999999 4209999999" in backup_out
    assert "match " not in active_in
    assert "match " not in backup_in
    assert "match " not in backup_out

    active_out = raw_config.split(
        "route-map EVPN-ACTIVE-OUT permit 10\n", 1
    )[1].split("route-map ", 1)[0]
    assert "description EVPN active uplink outbound" in active_out
    assert "match " not in active_out
    assert "set " not in active_out

    # frr-k8s always attaches its own <peer>-in/-out maps in address-family
    # ipv4 unicast and its rendered config wins over the raw block, so the
    # active/backup precedence is merged into those generated maps.
    ipv4_active_in = raw_config.split(
        "route-map 169.254.133.1-in permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    ipv4_backup_in = raw_config.split(
        "route-map 169.254.133.3-in permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    ipv4_backup_out = raw_config.split(
        "route-map 169.254.133.3-out permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    assert "description EVPN active uplink IPv4 unicast inbound" in ipv4_active_in
    assert "match ip address prefix-list EVPN-REMOTE-VTEPS" in ipv4_active_in
    assert "set local-preference 200" in ipv4_active_in
    assert "description EVPN backup uplink IPv4 unicast inbound" in ipv4_backup_in
    assert "match ip address prefix-list EVPN-REMOTE-VTEPS" in ipv4_backup_in
    assert "set local-preference 100" in ipv4_backup_in
    assert (
        "match ip address prefix-list 169.254.133.3-allowed-ipv4"
        in ipv4_backup_out
    )
    assert (
        "set as-path prepend 4209999999 4209999999 4209999999" in ipv4_backup_out
    )
    assert "route-map 169.254.133.1-out permit 1" not in raw_config
    assert "EVPN-IPV4" not in raw_config
    assert "address-family ipv4 unicast" not in raw_config
    assert "fe80::/10" not in raw_config

    l2vpn_af = raw_config.split("address-family l2vpn evpn\n", 1)[1].split(
        "exit-address-family", 1
    )[0]

    assert (
        "neighbor 169.254.133.3 route-map "
        "EVPN-BACKUP-IN in" in l2vpn_af
    )
    assert (
        "neighbor 169.254.133.1 route-map "
        "EVPN-ACTIVE-IN in" in l2vpn_af
    )
    assert (
        "neighbor 169.254.133.3 route-map "
        "EVPN-BACKUP-OUT out" in l2vpn_af
    )
    assert (
        "neighbor 169.254.133.1 route-map "
        "EVPN-ACTIVE-OUT out" in l2vpn_af
    )
    assert "-IPV4-" not in l2vpn_af


def test_unnumbered_active_backup_bgp() -> None:
    """Unnumbered active-backup uses interface-named route-maps."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens5f0", None, unnumbered=True, role="active"),
                    uplink("ens5f1", None, unnumbered=True, role="backup"),
                ],
            )
        ]
    )
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-unnumbered-active-backup-") as temp:
        values_file = write_values(pathlib.Path(temp), "unnumbered.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    raw = named(
        parse_documents(config_data(infra)["frr.yaml"]),
        "FRRConfiguration",
        "osac-evpn-raw-worker-0",
    )
    raw_config = raw["spec"]["raw"]["rawConfig"]
    assert "ipv6 prefix-list" not in raw_config
    assert "fe80::/10" not in raw_config
    active_in = raw_config.split(
        "route-map ens5f0-in permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    backup_in = raw_config.split(
        "route-map ens5f1-in permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    backup_out = raw_config.split(
        "route-map ens5f1-out permit 1\n", 1
    )[1].split("route-map ", 1)[0]
    assert "match ip address prefix-list EVPN-REMOTE-VTEPS" in active_in
    assert "set local-preference 200" in active_in
    assert "match ip address prefix-list EVPN-REMOTE-VTEPS" in backup_in
    assert "set local-preference 100" in backup_in
    assert "match ip address prefix-list ens5f1-allowed-ipv4" in backup_out
    assert "set as-path prepend 4209999999 4209999999 4209999999" in backup_out
    assert "route-map ens5f0-out permit 1" not in raw_config
    assert "EVPN-IPV4" not in raw_config
    assert "address-family ipv4 unicast" not in raw_config
    assert "neighbor ens5f0 route-map EVPN-ACTIVE-IN in" in raw_config
    assert "neighbor ens5f0 route-map EVPN-ACTIVE-OUT out" in raw_config
    assert "neighbor ens5f1 route-map EVPN-BACKUP-IN in" in raw_config
    assert "neighbor ens5f1 route-map EVPN-BACKUP-OUT out" in raw_config


def test_active_backup_requires_l2vpn_enabled() -> None:
    """Active-backup requires EVPN to be enabled."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens5f0", "169.254.133.1")])]
    )
    values["evpn"]["enabled"] = False
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-active-backup-disabled-") as temp:
        values_file = write_values(pathlib.Path(temp), "disabled.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    absent(infra, "ConfigMap", "osac-infra-evpn-config")
    absent(infra, "Job", "osac-infra-configure-evpn")


def test_active_backup_requires_two_uplinks() -> None:
    """Active-backup needs at least two uplinks per node."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens5f0", "169.254.133.1")])]
    )
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-active-backup-single-uplink-") as temp:
        values_file = write_values(pathlib.Path(temp), "single-uplink.yaml", values)
        expect_render_failure(INFRA_CHART, values_file)


def test_active_backup_requires_explicit_uplink_roles() -> None:
    """Every uplink needs an explicit role in active-backup mode."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens5f0", "169.254.133.1"),
                    uplink("ens5f1", "169.254.133.3", role="backup"),
                ],
            )
        ]
    )
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-active-backup-missing-role-") as temp:
        values_file = write_values(pathlib.Path(temp), "missing-role.yaml", values)
        expect_render_failure(INFRA_CHART, values_file)


def test_active_backup_requires_one_active_and_one_backup() -> None:
    """Active-backup needs exactly one active and one backup uplink."""
    for roles in (["backup", "backup"], ["active", "active"]):
        values = base_values(
            [
                node(
                    "worker-0",
                    "10.200.255.1",
                    [
                        uplink("ens5f0", "169.254.133.1", role=roles[0]),
                        uplink("ens5f1", "169.254.133.3", role=roles[1]),
                    ],
                )
            ]
        )
        values["evpn"]["bgp"]["activeBackup"] = True
        with tempfile.TemporaryDirectory(prefix="evpn-active-backup-role-count-") as temp:
            values_file = write_values(pathlib.Path(temp), "invalid-roles.yaml", values)
            expect_render_failure(INFRA_CHART, values_file)


def test_active_backup_is_mutually_exclusive_with_active_active() -> None:
    """Reject both modes even when the active-backup uplinks are valid."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens5f0", "169.254.133.1", role="active"),
                    uplink("ens5f1", "169.254.133.3", role="backup"),
                ],
            )
        ]
    )
    values["evpn"]["bgp"]["activeActive"] = True
    values["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-bgp-modes-") as temp:
        values_file = write_values(pathlib.Path(temp), "conflicting-modes.yaml", values)
        expect_render_failure(INFRA_CHART, values_file)


def test_uplink_without_address() -> None:
    """An uplink without a CIDR leaves the interface unconfigured."""
    values = base_values([node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.1")])])
    with tempfile.TemporaryDirectory(prefix="evpn-values-") as temp:
        values_file = write_values(pathlib.Path(temp), "no-address.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    data = config_data(infra)
    nncp = named(parse_documents(data["nncp.yaml"]), "NodeNetworkConfigurationPolicy", "osac-evpn-worker-0")
    interfaces = nncp["spec"]["desiredState"]["interfaces"]
    assert all(interface["name"] != "ens6" for interface in interfaces)
    underlay = named(parse_documents(data["frr.yaml"]), "FRRConfiguration", "osac-evpn-worker-0")
    assert "sourceaddress" not in underlay["spec"]["bgp"]["routers"][0]["neighbors"][0]
    raw = named(parse_documents(data["frr.yaml"]), "FRRConfiguration", "osac-evpn-raw-worker-0")
    assert "neighbor 169.254.133.1 disable-connected-check" in bgp_global_lines(
        raw["spec"]["raw"]["rawConfig"]
    ), "a pre-configured uplink address is still a numbered peer"


def test_unnumbered_uplink() -> None:
    """An unnumbered uplink renders an interface-based neighbor."""
    values = base_values(
        [node("worker-0", "10.200.255.1", [uplink("ens6", None, unnumbered=True)])]
    )
    with tempfile.TemporaryDirectory(prefix="evpn-unnumbered-") as temp:
        values_file = write_values(pathlib.Path(temp), "unnumbered.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    data = config_data(infra)
    assert data["peers.txt"].splitlines() == ["worker-0 ens6"]
    nncp = named(parse_documents(data["nncp.yaml"]), "NodeNetworkConfigurationPolicy", "osac-evpn-worker-0")
    ethernet = next(item for item in nncp["spec"]["desiredState"]["interfaces"] if item["name"] == "ens6")
    assert ethernet["ipv4"] == {"enabled": False}
    assert ethernet["ipv6"] == {"enabled": True, "dhcp": False, "autoconf": False}

    underlay = named(parse_documents(data["frr.yaml"]), "FRRConfiguration", "osac-evpn-worker-0")
    neighbor = underlay["spec"]["bgp"]["routers"][0]["neighbors"][0]
    assert neighbor["interface"] == "ens6"
    assert "address" not in neighbor
    assert "ebgpMultiHop" not in neighbor
    assert "sourceaddress" not in neighbor
    raw = named(parse_documents(data["frr.yaml"]), "FRRConfiguration", "osac-evpn-raw-worker-0")
    raw_config = raw["spec"]["raw"]["rawConfig"]
    assert "neighbor ens6 activate" in raw_config
    assert "disable-connected-check" not in raw_config
    assert "ipv6 prefix-list" not in raw_config
    assert "route-map" not in raw_config


def test_bfd_profile_is_single_hop() -> None:
    """BFD attaches to directly connected peers without multihop."""
    values = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [
                    uplink("ens6", "169.254.133.1", address="169.254.133.2/31"),
                    uplink("ens7", None, peer_asn=4200300003, unnumbered=True),
                ],
            )
        ]
    )
    values["evpn"]["bgp"].update(
        {
            "bfdProfile": "evpn-underlay",
            "bfdReceiveInterval": 150,
            "bfdTransmitInterval": 200,
            "bfdDetectMultiplier": 4,
        }
    )
    with tempfile.TemporaryDirectory(prefix="evpn-bfd-") as temp:
        values_file = write_values(pathlib.Path(temp), "bfd.yaml", values)
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    data = config_data(infra)
    assert "WAIT_FOR_BFD=true" in data["settings.env"]
    underlay = named(
        parse_documents(data["frr.yaml"]), "FRRConfiguration", "osac-evpn-worker-0"
    )
    bgp = underlay["spec"]["bgp"]
    assert bgp["bfdProfiles"] == [
        {
            "name": "evpn-underlay",
            "receiveInterval": 150,
            "transmitInterval": 200,
            "detectMultiplier": 4,
        }
    ]
    numbered, unnumbered = bgp["routers"][0]["neighbors"]
    assert numbered["address"] == "169.254.133.1"
    assert numbered["bfdProfile"] == "evpn-underlay"
    assert "ebgpMultiHop" not in numbered
    assert unnumbered["interface"] == "ens7"
    assert unnumbered["bfdProfile"] == "evpn-underlay"
    assert "ebgpMultiHop" not in unnumbered


def test_uplinks_reject_duplicate_interface() -> None:
    """A physical interface may not serve two uplinks."""
    # Interface identity is independent of peer identity. A numbered and an
    # unnumbered uplink, or two numbered uplinks, must not share a physical
    # interface: NMState keeps the last entry for a name, so the earlier
    # interface entry (and the addressing its BGP peer needs) is dropped.
    duplicate_interface = [
        (
            "numbered-then-unnumbered.yaml",
            base_values(
                [
                    node(
                        "worker-0",
                        "10.200.255.1",
                        [
                            uplink("ens6", "169.254.133.1"),
                            uplink("ens6", None, peer_asn=4200300003, unnumbered=True),
                        ],
                    )
                ]
            ),
        ),
        (
            "unnumbered-then-numbered.yaml",
            base_values(
                [
                    node(
                        "worker-0",
                        "10.200.255.1",
                        [
                            uplink("ens6", None, peer_asn=4200300003, unnumbered=True),
                            uplink("ens6", "169.254.133.1"),
                        ],
                    )
                ]
            ),
        ),
        (
            "two-numbered.yaml",
            base_values(
                [
                    node(
                        "worker-0",
                        "10.200.255.1",
                        [
                            uplink("ens6", "169.254.133.1"),
                            uplink("ens6", "169.254.134.1", peer_asn=4200300003),
                        ],
                    )
                ]
            ),
        ),
    ]
    with tempfile.TemporaryDirectory(prefix="evpn-duplicate-interface-") as temp:
        directory = pathlib.Path(temp)
        for name, values in duplicate_interface:
            values_file = write_values(directory, name, values)
            result = render_failure_result(INFRA_CHART, values_file)
            assert result.returncode != 0, (
                f"{name}: duplicate interface unexpectedly rendered"
            )
            assert "duplicate interface in uplink index" in result.stderr, (
                f"{name}: the failure did not identify the duplicate uplink"
            )


def test_nmstate_install_disabled() -> None:
    """A preinstalled NMState operator skips the subscription."""
    values = base_values([node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.1")])])
    values["evpn"]["nmstate"]["install"] = False
    with tempfile.TemporaryDirectory(prefix="evpn-values-") as temp:
        values_file = write_values(pathlib.Path(temp), "no-subscription.yaml", values)
        deps = render("osac-deps", DEPS_CHART, "--values", str(values_file))
        infra = render("osac-infra", INFRA_CHART, "--values", str(values_file))

    absent(deps, "Subscription", "kubernetes-nmstate-operator")
    named(infra, "Job", "osac-infra-configure-evpn")


def test_invalid_values() -> None:
    """Schema and template validation reject invalid values."""
    valid_node = node("worker-0", "10.200.255.1", [uplink("ens6", "169.254.133.1")])
    invalid: list[dict[str, Any]] = []

    empty_vtep = base_values([valid_node])
    empty_vtep["evpn"]["vtepCIDR"] = ""
    invalid.append(empty_vtep)

    no_nodes = base_values([])
    invalid.append(no_nodes)

    duplicate_vtep = base_values(
        [
            valid_node,
            node("worker-1", "10.200.255.1", [uplink("ens7", "169.254.134.1")]),
        ]
    )
    invalid.append(duplicate_vtep)

    duplicate_name = base_values(
        [
            valid_node,
            node("worker-0", "10.200.255.2", [uplink("ens7", "169.254.134.1")]),
        ]
    )
    invalid.append(duplicate_name)

    duplicate_peer = base_values(
        [
            node(
                "worker-0",
                "10.200.255.1",
                [uplink("ens6", "169.254.133.1"), uplink("ens7", "169.254.133.1")],
            )
        ]
    )
    invalid.append(duplicate_peer)

    invalid_asn = base_values([valid_node])
    invalid_asn["evpn"]["bgp"]["asn"] = 4294967295
    invalid.append(invalid_asn)

    missing_peer_asn = base_values(
        [node("worker-0", "10.200.255.1", [{"interface": "ens6", "peerAddress": "169.254.133.1"}])]
    )
    invalid.append(missing_peer_asn)

    invalid_bfd = base_values([valid_node])
    invalid_bfd["evpn"]["bgp"]["bfdProfile"] = "evpn-underlay"
    invalid_bfd["evpn"]["bgp"]["bfdReceiveInterval"] = 5
    invalid.append(invalid_bfd)

    with tempfile.TemporaryDirectory(prefix="evpn-invalid-") as temp:
        directory = pathlib.Path(temp)
        for index, values in enumerate(invalid):
            values_file = write_values(directory, f"invalid-{index}.yaml", values)
            expect_render_failure(INFRA_CHART, values_file)


def test_validation_errors_do_not_log_node_names() -> None:
    """Validation errors identify entries by index, never by node name."""
    # Validation errors must not echo node names or peer addresses: they can
    # be internal hostnames or router IPs, and a failed render's error text
    # ends up in installer logs. peerAddress must be IPv4 to pass the chart
    # schema, so the render reaches the template's own duplicate checks.
    node_hostname = "worker-0.internal.example.com"
    second_hostname = "worker-1.internal.example.com"
    peer_ip = "10.11.12.1"
    second_peer_ip = "10.11.12.2"
    vtep_ip = "10.200.255.1"
    duplicate_name = base_values(
        [
            node(node_hostname, "10.200.255.1", [uplink("ens6", peer_ip)]),
            node(node_hostname, "10.200.255.2", [uplink("ens7", second_peer_ip)]),
        ]
    )
    duplicate_peer = base_values(
        [
            node(
                node_hostname,
                "10.200.255.1",
                [uplink("ens6", peer_ip), uplink("ens7", peer_ip)],
            )
        ]
    )
    duplicate_vtep = base_values(
        [
            node(node_hostname, vtep_ip, [uplink("ens6", peer_ip)]),
            node(second_hostname, vtep_ip, [uplink("ens7", second_peer_ip)]),
        ]
    )
    missing_role = base_values(
        [
            node(
                node_hostname,
                "10.200.255.1",
                [
                    uplink("ens5f0", peer_ip),
                    uplink("ens5f1", second_peer_ip, role="backup"),
                ],
            )
        ]
    )
    missing_role["evpn"]["bgp"]["activeBackup"] = True
    two_active = base_values(
        [
            node(
                node_hostname,
                "10.200.255.1",
                [
                    uplink("ens5f0", peer_ip, role="active"),
                    uplink("ens5f1", second_peer_ip, role="active"),
                ],
            )
        ]
    )
    two_active["evpn"]["bgp"]["activeBackup"] = True
    with tempfile.TemporaryDirectory(prefix="evpn-nolog-") as temp:
        directory = pathlib.Path(temp)
        for name, values, expected in (
            ("duplicate-name.yaml", duplicate_name, "duplicate node name"),
            ("duplicate-peer.yaml", duplicate_peer, "duplicate peerAddress"),
            ("duplicate-vtep.yaml", duplicate_vtep, "duplicate vtepIP"),
            ("missing-role.yaml", missing_role, "must set role"),
            ("two-active.yaml", two_active, "exactly one active uplink"),
        ):
            values_file = write_values(directory, name, values)
            result = render_failure_result(INFRA_CHART, values_file)
            assert result.returncode != 0, (
                f"{name}: invalid EVPN values unexpectedly rendered"
            )
            for identifier in (
                node_hostname,
                second_hostname,
                peer_ip,
                second_peer_ip,
                vtep_ip,
                "ens5f0",
                "ens5f1",
            ):
                assert identifier not in result.stderr, (
                    f"{name}: the failure logged {identifier}"
                )
            assert expected in result.stderr, f"{name}: no {expected} message"


# The Underlay an administrator writes by hand to prepare a cluster without the
# installer. The chart must render the same object for the same values.
REFERENCE_UNDERLAY = """
apiVersion: network.openperouter.io/v1alpha1
kind: Underlay
metadata:
  name: osac-secondary-{name}
  namespace: openperouter-system
  labels:
    osac.openshift.io/evpn: "true"
spec:
  nodeSelector:
    matchLabels:
      kubernetes.io/hostname: {name}
  asn: 4209999999
  routerIDCIDR: 10.200.254.0/24
  interfaces:
    - type: CNIDevice
      cniDevice:
        type: RawConfig
        interfaceName: ul-{hash}
        rawConfig:
          cniVersion: "1.0.0"
          name: openpe-underlay
          plugins:
            - type: macvlan
              master: {interface}
              mode: bridge
              ipam:
                type: static
                addresses:
                  - address: {address}
  neighbors:
    - address: {peerAddress}
      asn: {peerASN}
      addressFamilies:
        - type: ipv4unicast
        - type: evpn
  tunnelEndpoint:
    cidrs:
      - 10.200.254.0/24
"""


def reference_underlay(name: str, link: dict[str, Any]) -> dict[str, Any]:
    """Fill the reference Underlay with one node's secondaryUplinks entry."""
    digest = hashlib.sha256(
        f"{link['interface']}/{link['address']}".encode()
    ).hexdigest()
    return yaml.safe_load(
        REFERENCE_UNDERLAY.format(name=name, hash=digest[:8], **link)
    )


def secondary_values(count: int = 2) -> dict[str, Any]:
    """Build values that prepare every node for both EVPN endpoints."""
    nodes = []
    for index in range(count):
        entry = node(
            f"worker-{index}.internal.example.com",
            f"10.200.255.{index + 1}",
            [
                uplink(
                    "ens6",
                    f"169.254.133.{2 * index}",
                    address=f"169.254.133.{2 * index + 1}/31",
                )
            ],
        )
        entry["secondaryUplinks"] = [
            uplink(
                "ens8",
                f"169.254.134.{2 * index}",
                peer_asn=4200300001,
                address=f"169.254.134.{2 * index + 1}/31",
            )
        ]
        nodes.append(entry)
    values = base_values(nodes)
    values["evpn"]["secondaryVtepCIDR"] = "10.200.254.0/24"
    values["evpn"]["configureClusterNetwork"] = False
    values["evpn"]["bgp"]["waitForEstablished"] = False
    return values


def without_secondary(values: dict[str, Any]) -> dict[str, Any]:
    """Return the values with everything of the secondary endpoint removed."""
    result = copy.deepcopy(values)
    del result["evpn"]["secondaryVtepCIDR"]
    for entry in result["evpn"]["nodes"]:
        del entry["secondaryUplinks"]
    return result


def render_infra(values: dict[str, Any]) -> list[dict[str, Any]]:
    """Render the infra chart with the values."""
    with tempfile.TemporaryDirectory(prefix="evpn-secondary-") as temp:
        values_file = write_values(pathlib.Path(temp), "values.yaml", values)
        return render("osac-infra", INFRA_CHART, "--values", str(values_file))


def test_secondary_uplinks_render_the_reference_underlays() -> None:
    """Every node gets the Underlay of the reference manifests."""
    values = secondary_values()
    infra = render_infra(values)
    data = config_data(infra)

    assert parse_documents(data["underlay.yaml"]) == [
        reference_underlay(entry["name"], entry["secondaryUplinks"][0])
        for entry in values["evpn"]["nodes"]
    ]
    assert not any(
        item["metadata"].get("namespace") == "openperouter-system"
        for item in infra
    ), "Helm fails on a cluster without the OpenPERouter namespace"


def test_secondary_uplinks_leave_the_primary_endpoint_unchanged() -> None:
    """The secondary values add the Underlays and one device per node policy."""
    values = secondary_values()
    both = render_infra(values)
    primary = render_infra(without_secondary(values))
    both_data, primary_data = config_data(both), config_data(primary)

    assert primary_data["underlay.yaml"] == ""
    policies = parse_documents(both_data["nncp.yaml"])
    for policy in policies:
        interfaces = policy["spec"]["desiredState"]["interfaces"]
        device = next(item for item in interfaces if item["name"] == "ens8")
        assert device == {
            "name": "ens8",
            "type": "ethernet",
            "state": "up",
            "ipv4": {"enabled": False},
            "ipv6": {"enabled": False},
        }
        interfaces.remove(device)
    assert policies == parse_documents(primary_data["nncp.yaml"])
    settings = both_data["settings.env"].splitlines()
    settings[settings.index("SECONDARY_VTEP_CIDR=10.200.254.0/24")] = (
        "SECONDARY_VTEP_CIDR="
    )
    assert settings == primary_data["settings.env"].splitlines()

    # The Job also gets the time that the waits for OpenPERouter can take.
    both_job = named(both, "Job", "osac-infra-configure-evpn")
    primary_job = named(primary, "Job", "osac-infra-configure-evpn")
    assert both_job["spec"].pop("activeDeadlineSeconds") == 5400
    assert primary_job["spec"].pop("activeDeadlineSeconds") == 3600
    for key in ("nncp.yaml", "settings.env", "underlay.yaml"):
        del both_data[key], primary_data[key]
    assert both == primary


def invalid_secondary_values() -> list[tuple[str, dict[str, Any]]]:
    """Return each rejected change of the values with its message."""
    cases = []

    def reject(message: str) -> tuple[dict[str, Any], dict[str, Any]]:
        values = secondary_values()
        cases.append((message, values))
        return values["evpn"], values["evpn"]["nodes"][1]

    evpn, _ = reject("evpn.secondaryVtepCIDR: needs evpn.enabled")
    evpn["enabled"] = False
    evpn, _ = reject("evpn.secondaryVtepCIDR: must differ from evpn.vtepCIDR")
    evpn["secondaryVtepCIDR"] = evpn["vtepCIDR"]
    evpn, _ = reject(
        "evpn.nodes: node index 0 has secondaryUplinks but"
        " evpn.secondaryVtepCIDR is empty"
    )
    evpn["secondaryVtepCIDR"] = ""
    exactly_one = (
        "evpn.nodes: node index 1 needs exactly one secondaryUplinks entry"
    )
    _, entry = reject(exactly_one)
    del entry["secondaryUplinks"]
    _, entry = reject(exactly_one)
    entry["secondaryUplinks"].append(
        uplink("ens9", "169.254.135.0", address="169.254.135.1/31")
    )
    for field in ("interface", "address", "peerAddress", "peerASN"):
        _, entry = reject(
            f"evpn.nodes: node index 1 secondaryUplinks entry requires {field}"
        )
        del entry["secondaryUplinks"][0][field]
    _, entry = reject(
        "evpn.nodes: node index 1 has its secondaryUplinks interface in uplinks"
    )
    entry["secondaryUplinks"][0]["interface"] = entry["uplinks"][0]["interface"]
    _, entry = reject(
        "evpn.nodes: node index 1 asn must equal evpn.bgp.asn when"
        " evpn.secondaryVtepCIDR is set"
    )
    entry["asn"] = 4209999998
    return cases


def test_invalid_secondary_values_name_the_setting() -> None:
    """A rejected value is named by setting and index, also by the installer."""
    with tempfile.TemporaryDirectory(prefix="evpn-secondary-invalid-") as temp:
        for number, (message, values) in enumerate(invalid_secondary_values()):
            values_file = write_values(
                pathlib.Path(temp), f"invalid-{number}.yaml", values
            )
            result = render_failure_result(INFRA_CHART, values_file)
            assert result.returncode != 0, f"rendered in spite of: {message}"
            assert message in result.stderr, result.stderr

            configured = {
                str(value)
                for entry in values["evpn"]["nodes"]
                for link in [
                    entry,
                    *entry["uplinks"],
                    *entry.get("secondaryUplinks", []),
                ]
                for value in link.values()
                if not isinstance(value, list)
            } | {values["evpn"]["vtepCIDR"], "10.200.254.0/24"}
            for value in configured:
                assert value not in result.stderr, f"{message}: printed {value}"

            filtered = subprocess.run(
                ["bash", "-c", 'source "$1"; offline_render_error "$2"', "bash",
                 str(ROOT / "scripts/lib.sh"), result.stderr],
                capture_output=True,
                text=True,
                check=True,
            )
            assert filtered.stderr.splitlines()[1:] == [message], filtered.stderr


def test_secondary_uplinks_schema() -> None:
    """The schema rejects malformed secondary values."""
    changes = (
        {"interface": "a-name-that-is-too-long"},
        {"address": "169.254.134.1"},
        {"peerAddress": "leaf-0"},
        {"peerASN": 0},
        {"unnumbered": True},
    )
    with tempfile.TemporaryDirectory(prefix="evpn-secondary-schema-") as temp:
        directory = pathlib.Path(temp)
        for number, change in enumerate(changes):
            values = secondary_values()
            values["evpn"]["nodes"][0]["secondaryUplinks"][0].update(change)
            result = render_failure_result(
                INFRA_CHART, write_values(directory, f"{number}.yaml", values)
            )
            path = result.stderr.replace("/", ".")
            assert "evpn.nodes.0.secondaryUplinks.0" in path, result.stderr
        values = secondary_values()
        values["evpn"]["secondaryVtepCIDR"] = "10.200.254.0"
        result = render_failure_result(
            INFRA_CHART, write_values(directory, "cidr.yaml", values)
        )
        path = result.stderr.replace("/", ".")
        assert "evpn.secondaryVtepCIDR'" in path or (
            "evpn.secondaryVtepCIDR:" in path
        ), result.stderr


def test_secondary_permissions() -> None:
    """The hook's ClusterRole covers the Underlays and their status."""
    # Without the secondary values too: clearing them deletes the Underlays.
    for values in (secondary_values(), without_secondary(secondary_values())):
        infra = render_infra(values)
        rules = named(infra, "ClusterRole", "osac-infra-configure-evpn")["rules"]
        group = "network.openperouter.io"
        assert granted_verbs(rules, group, "underlays") == {
            "get", "list", "create", "patch", "delete"
        }
        assert granted_verbs(rules, group, "routernodeconfigurationstatuses") == {
            "get", "list"
        }
        assert granted_verbs(rules, "", "nodes") == {"get", "list"}


# A stub `oc` that keeps the applied objects in a file between calls.
FAKE_OC = '''import json, os, pathlib, sys

path = pathlib.Path(os.environ["FAKE_OC_STATE"])
state = json.loads(path.read_text())
args = sys.argv[1:]
if args[0] == "--kubeconfig":
    args = args[2:]
with open(f"{path}.calls", "a") as calls:
    print(*args, file=calls)
objects = state["objects"]


def finish(output="", error="", code=0):
    if verb in ("apply", "delete"):
        path.write_text(json.dumps(state))
    print(output, end="")
    print(error, end="", file=sys.stderr)
    sys.exit(code)


def option(name):
    return args[args.index(name) + 1] if name in args else ""


def documents():
    import yaml

    source = option("-f")
    text = sys.stdin.read() if source == "-" else pathlib.Path(source).read_text()
    return [item for item in yaml.safe_load_all(text) if item]


verb, target = args[0], args[1] if len(args) > 1 else ""
if verb == "apply":
    for item in documents():
        name = item["metadata"]["name"]
        if item["kind"] == "Underlay":
            if state["refusals"]:
                state["refusals"] -= 1
                finish(error="Error from server (InternalError): Internal error "
                             'occurred: failed calling webhook "underlay": connection '
                             "refused", code=1)
            if state["denied"] == name:
                finish(error=f'admission webhook "underlay" denied the request: {name}', code=1)
        key = f"{item['kind'].lower()}/{name}"
        if objects.get(key) != item:
            state["changes"].append(key)
        objects[key] = item
        if item["kind"] == "Underlay":
            finish(f"underlay.network.openperouter.io/{name} configured\\n")
elif verb == "delete":
    key = args[-1].replace(".network.openperouter.io", "")
    state["changes"].append(f"delete {key}")
    del objects[key]
elif verb == "create" and option("-f"):
    finish(json.dumps(documents()[0]))
elif verb == "create":
    finish(json.dumps({"kind": args[1], "metadata": {"name": args[2]}}))
elif verb == "get" and target == "crd":
    if "network.openperouter.io" in args[2] and not state["served"]:
        ignored = "--ignore-not-found" in args
        finish(error="" if ignored else "NotFound", code=0 if ignored else 1)
    finish(f"crd/{args[2]}\\n")
elif verb == "get" and target.startswith("network.operator"):
    finish("OVNKubernetes")
elif verb == "get" and target == "pods":
    finish("True\\n")
elif verb == "get" and target == "csv":
    finish("Succeeded\\n")
elif verb == "get" and target.startswith("vtep"):
    finish("Allocated" if "reason" in args[-1] else "True")
elif verb == "get" and target == "node":
    finish(code=0 if args[2] in state["cluster_nodes"] else 1)
elif verb == "get" and option("-o") == "json":
    if state["unreadable"] == target.split(".")[0]:
        finish(error="connection refused", code=1)
    found = {
        "nodes": state["vm_nodes"],
        "underlays": [o for k, o in objects.items() if k.startswith("underlay/")],
        "routernodeconfigurationstatuses": state["statuses"],
    }[target.split(".")[0]]
    finish(json.dumps({"items": found}))
elif verb == "get" and option("-l") == "osac.openshift.io/evpn=true":
    kinds = {
        "nncp": "nodenetworkconfigurationpolicy",
        "frrconfigurations": "frrconfiguration",
        "underlays.network.openperouter.io": "underlay",
    }
    suffix = ".network.openperouter.io" if "." in target else ""
    finish("".join(
        f"{kinds[target]}{suffix}/{key.split('/', 1)[1]}\\n"
        for key, item in objects.items()
        if key.startswith(kinds[target] + "/")
        and item["metadata"].get("labels", {}).get("osac.openshift.io/evpn") == "true"
    ))
finish()
'''


def router_status(name: str, reason: str = "", failed: tuple[str, ...] = ()) -> dict[str, Any]:
    """Build a RouterNodeConfigurationStatus; a reason makes it not Ready."""
    return {
        "metadata": {"name": name},
        "status": {
            "conditions": [
                {
                    "type": "Ready",
                    "status": "False" if reason else "True",
                    "reason": reason or "ConfigurationSuccessful",
                    "message": f"interface ens8 on {name}",
                }
            ],
            "failedResources": [{"kind": kind, "name": name} for kind in failed],
        },
    }


class Cluster:
    """A VM-hosting cluster behind the stub `oc`, prepared by the real script."""

    def __init__(self, directory: pathlib.Path, node_count: int = 3) -> None:
        self.bin = directory / "bin"
        self.config = directory / "config"
        self.bin.mkdir()
        self.config.mkdir()
        self.state_file = directory / "state.json"
        for name, text in (
            ("oc", f"#!{sys.executable} -S\n{FAKE_OC}"),
            ("sleep", "#!/bin/sh\n"),
        ):
            (self.bin / name).write_text(text, encoding="utf-8")
            (self.bin / name).chmod(0o755)
        names = [f"worker-{index}.internal.example.com" for index in range(node_count)]
        self.state: dict[str, Any] = {
            "objects": {},
            "cluster_nodes": names,
            "vm_nodes": [
                {"metadata": {"name": name, "labels": {"kubernetes.io/hostname": name}}}
                for name in names
            ],
            "statuses": [router_status(name) for name in names],
            "served": True,
            "refusals": 0,
            "denied": "",
            "unreadable": "",
            "changes": [],
        }
        self.calls: list[str] = []

    def remove_node(self, index: int) -> None:
        """Take a node out of the cluster."""
        for key in ("cluster_nodes", "vm_nodes", "statuses"):
            del self.state[key][index]

    def underlays(self) -> dict[str, Any]:
        """Return the specs of the Underlays by node name."""
        return {
            key.removeprefix("underlay/osac-secondary-"): item["spec"]
            for key, item in self.state["objects"].items()
            if key.startswith("underlay/")
        }

    def execute(
        self, command: list[str], timeout_seconds: int = 0, **env: str
    ) -> subprocess.CompletedProcess[str]:
        """Run a script against the cluster and read back what it changed."""
        self.state["changes"] = []
        self.state_file.write_text(json.dumps(self.state), encoding="utf-8")
        calls_file = pathlib.Path(f"{self.state_file}.calls")
        calls_file.write_text("", encoding="utf-8")
        result = subprocess.run(
            command,
            capture_output=True,
            text=True,
            check=False,
            timeout=60,
            env={
                **os.environ,
                "PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}",
                "FAKE_OC_STATE": str(self.state_file),
                "PYTHONPATH": str(pathlib.Path(yaml.__file__).parents[1]),
                "OPENPEROUTER_TIMEOUT_SECONDS": str(timeout_seconds),
                **env,
            },
        )
        self.state = json.loads(self.state_file.read_text(encoding="utf-8"))
        self.calls = calls_file.read_text(encoding="utf-8").splitlines()
        return result

    def configure(
        self, values: dict[str, Any], timeout_seconds: int = 0
    ) -> subprocess.CompletedProcess[str]:
        """Run the hook script with the rendered values."""
        for key, text in config_data(render_infra(values)).items():
            (self.config / key).write_text(text, encoding="utf-8")
        return self.execute(
            ["bash", str(HOOK_SCRIPT)], timeout_seconds, CONFIG_DIR=str(self.config)
        )

    def prepared(self, values: dict[str, Any]) -> list[str]:
        """Run the hook script, which must succeed, and return its changes."""
        result = self.configure(values)
        assert result.returncode == 0, result.stderr
        return self.state["changes"]


def node_the_role_rejects(hub: Cluster) -> str:
    """Return the node that fails the openperouter_evpn role's underlay check."""
    spec = importlib.util.spec_from_file_location("openperouter_evpn", ROLE_FILTERS)
    assert spec is not None and spec.loader is not None
    role = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(role)
    return role._node_without_underlay(
        {
            "nodes": hub.state["vm_nodes"],
            "underlays": [
                item
                for key, item in hub.state["objects"].items()
                if key.startswith("underlay/")
            ],
            "statuses": hub.state["statuses"],
        }
    )


@contextlib.contextmanager
def cluster(node_count: int = 3) -> Iterator[Cluster]:
    """Yield a cluster in a temporary directory."""
    with tempfile.TemporaryDirectory(prefix="evpn-cluster-") as temp:
        yield Cluster(pathlib.Path(temp), node_count)


def test_job_follows_the_secondary_values() -> None:
    """Each change of the values changes only the Underlays it concerns."""
    names = [f"worker-{index}.internal.example.com" for index in range(3)]
    underlays = [f"underlay/osac-secondary-{name}" for name in names]
    with cluster() as hub:
        foreign = {
            "kind": "Underlay",
            "metadata": {"name": "admin"},
            "spec": {"nodeSelector": {"matchLabels": {"role": "other"}}},
        }
        hub.state["objects"]["underlay/admin"] = foreign
        values = secondary_values(2)
        hub.remove_node(2)
        assert hub.prepared(values)[-2:] == underlays[:2]
        order = [
            call for call in hub.calls
            if call.startswith("wait nncp/") or call == "apply -f -"
        ]
        assert order[:2] == [
            f"wait nncp/osac-evpn-{name} --for=condition=Available --timeout=900s"
            for name in names[:2]
        ], "a macvlan needs its device up first"

        assert hub.prepared(values) == [], "a rerun must change nothing"

        name = names[2]
        hub.state["cluster_nodes"].append(name)
        hub.state["vm_nodes"].append(
            {"metadata": {"name": name, "labels": {"kubernetes.io/hostname": name}}}
        )
        hub.state["statuses"].append(router_status(name))
        values = secondary_values(3)
        policy = "nodenetworkconfigurationpolicy/osac-evpn-"
        assert hub.prepared(values) == [
            f"{policy}{name}",
            f"frrconfiguration/osac-evpn-{name}",
            f"frrconfiguration/osac-evpn-raw-{name}",
            underlays[2],
        ]

        def interface() -> str:
            spec = hub.underlays()[names[1]]
            return spec["interfaces"][0]["cniDevice"]["interfaceName"]

        link = values["evpn"]["nodes"][1]["secondaryUplinks"][0]
        first = interface()
        link["address"] = "169.254.134.33/31"
        assert hub.prepared(values) == [underlays[1]]
        second = interface()
        assert second != first
        link["peerASN"] = 4200300009
        assert hub.prepared(values) == [underlays[1]]
        assert interface() == second
        assert hub.underlays()[names[1]]["neighbors"][0]["asn"] == 4200300009

        hub.remove_node(2)
        del values["evpn"]["nodes"][2]
        assert hub.prepared(values) == [
            f"delete {policy}{name}",
            f"delete frrconfiguration/osac-evpn-{name}",
            f"delete frrconfiguration/osac-evpn-raw-{name}",
            f"delete {underlays[2]}",
        ]
        assert set(hub.underlays()) == {names[0], names[1], "underlay/admin"}

        primary = without_secondary(values)
        assert hub.prepared(primary) == [
            f"{policy}{names[0]}",
            f"{policy}{names[1]}",
            f"delete {underlays[0]}",
            f"delete {underlays[1]}",
        ]
        assert not any("routernode" in call for call in hub.calls), (
            "nothing is left to wait for"
        )
        assert hub.state["objects"]["underlay/admin"] == foreign


def test_job_without_openperouter() -> None:
    """Only a set secondaryVtepCIDR needs OpenPERouter."""
    with cluster(2) as hub:
        hub.state["served"] = False
        result = hub.configure(secondary_values())
        assert result.returncode != 0
        assert "OpenPERouter" in result.stderr, result.stderr
        assert hub.underlays() == {}
        hub.prepared(without_secondary(secondary_values()))


def test_job_rejects_overlapping_vtep_ranges() -> None:
    """Overlapping ranges fail before the first change."""
    for cidr in ("10.200.255.128/25", "10.200.0.0/16"):
        with cluster(2) as hub:
            values = secondary_values()
            values["evpn"]["configureClusterNetwork"] = True
            values["evpn"]["secondaryVtepCIDR"] = cidr
            result = hub.configure(values)
            assert result.returncode != 0
            assert "evpn.secondaryVtepCIDR and evpn.vtepCIDR overlap" in result.stderr
            assert cidr not in result.stderr
            assert all(call.startswith("get ") for call in hub.calls)


def test_job_reports_failed_underlays_by_index() -> None:
    """A node without a working underlay fails the job, named by its index."""
    values = secondary_values()
    name = "worker-1.internal.example.com"

    def no_status(hub: Cluster) -> None:
        del hub.state["statuses"][1]

    def other_hostname(hub: Cluster) -> None:
        hub.state["vm_nodes"][1]["metadata"]["labels"] = {
            "kubernetes.io/hostname": "worker-1"
        }

    def reports(*status: Any) -> Callable[[Cluster], None]:
        def change(hub: Cluster) -> None:
            hub.state["statuses"][1] = router_status(name, *status)
        return change

    cases = (
        ("reports a failed underlay", reports("UnderlayFailed", ("L2VNI",))),
        ("reports a failed underlay", reports("ConfigurationFailed")),
        ("reports a failed underlay", reports("ConfigurationFailed", ("Underlay",))),
        ("reports no status", no_status),
        ("no Underlay selects the node", other_hostname),
    )
    for message, change in cases:
        with cluster(2) as hub:
            change(hub)
            result = hub.configure(values)
            output = result.stdout + result.stderr
            assert result.returncode != 0, f"succeeded in spite of: {message}"
            assert "evpn.nodes: node index 1: " in result.stderr, result.stderr
            assert message in result.stderr, result.stderr
            assert "node index 0" not in result.stderr
            assert "OpenPERouter" in result.stderr
            assert node_the_role_rejects(hub) == name, f"the role accepts: {message}"
            assert name not in output, "the job printed the node name"
            assert "ens8" not in output, "the job printed OpenPERouter's message"

    # A failed VNI is a problem of its VirtualNetwork or Subnet.
    with cluster(2) as hub:
        reports("ConfigurationFailed", ("L2VNI",))(hub)
        hub.prepared(values)
        assert node_the_role_rejects(hub) == ""

    with cluster(2) as hub:
        hub.state["unreadable"] = "routernodeconfigurationstatuses"
        assert hub.configure(values).returncode != 0, "an unread status passed"


def test_job_reports_a_missing_vm_node() -> None:
    """A VM-capable node that is not in evpn.nodes is reported unnamed."""
    with cluster(3) as hub:
        result = hub.configure(secondary_values(2))
        assert result.returncode != 0
        assert "evpn.nodes: a VM-capable node is missing" in result.stderr
        assert "oc get nodes -l kubevirt.io/schedulable=true" in result.stderr
        assert "worker-2" not in result.stdout + result.stderr
        name = "worker-2.internal.example.com"
        assert node_the_role_rejects(hub) == name

        # An Underlay of the administrator serves the node as well.
        hub.state["objects"]["underlay/admin"] = {
            "kind": "Underlay",
            "metadata": {"name": "admin"},
            "spec": {
                "nodeSelector": {
                    "matchExpressions": [
                        {
                            "key": "kubernetes.io/hostname",
                            "operator": "In",
                            "values": [name],
                        },
                        {"key": "zone", "operator": "NotIn", "values": ["b"]},
                        {"key": "kubernetes.io/hostname", "operator": "Exists"},
                        {"key": "retired", "operator": "DoesNotExist"},
                    ]
                }
            },
        }
        hub.prepared(secondary_values(2))
        assert node_the_role_rejects(hub) == ""


def test_job_repeats_an_apply_the_webhook_did_not_answer() -> None:
    """A webhook that is not up yet delays the job; a rejection fails it."""
    with cluster(2) as hub:
        hub.state["refusals"] = 3
        result = hub.configure(secondary_values(), timeout_seconds=30)
        assert result.returncode == 0, result.stderr
        assert len(hub.underlays()) == 2

    with cluster(2) as hub:
        hub.state["refusals"] = 1
        result = hub.configure(secondary_values())
        assert result.returncode != 0
        assert "OpenPERouter's admission webhook" in result.stderr, result.stderr

    name = "worker-1.internal.example.com"
    with cluster(2) as hub:
        hub.state["denied"] = f"osac-secondary-{name}"
        result = hub.configure(secondary_values(), timeout_seconds=30)
        assert result.returncode != 0
        assert (
            "evpn.nodes: node index 1: the OpenPERouter Underlay could not be applied"
            in result.stderr
        ), result.stderr
        assert name not in result.stdout + result.stderr


def test_remote_cluster_gets_the_same_underlays() -> None:
    """The remote cluster script applies the Underlays of the chart."""
    values = secondary_values()
    with cluster(2) as remote, tempfile.TemporaryDirectory() as temp:
        result = remote.execute(
            ["bash", str(ROOT / "scripts/setup-remote-cluster.sh"), "prepare"],
            REMOTE_KUBECONFIG="/remote",
            SKIP_PREREQUISITES="true",
            EVPN_VALUES=str(write_values(pathlib.Path(temp), "evpn.yaml", values)),
        )
        assert result.returncode == 0, result.stderr
        assert remote.underlays() == {
            entry["name"]: reference_underlay(
                entry["name"], entry["secondaryUplinks"][0]
            )["spec"]
            for entry in values["evpn"]["nodes"]
        }

        values["evpn"]["nodes"][1]["secondaryUplinks"][0]["address"] = "10.9.8.7"
        result = remote.execute(
            ["bash", str(ROOT / "scripts/setup-remote-cluster.sh"), "prepare"],
            REMOTE_KUBECONFIG="/remote",
            SKIP_PREREQUISITES="true",
            EVPN_VALUES=str(write_values(pathlib.Path(temp), "evpn.yaml", values)),
        )
        assert result.returncode != 0
        assert "secondaryUplinks" in result.stderr, result.stderr
        assert "10.9.8.7" not in result.stdout + result.stderr


def main() -> None:
    """Run every EVPN render contract test."""
    test_defaults()
    test_granted_verbs_aggregates_rules_and_wildcards()
    test_readiness_uses_operator_labels()
    test_job_deadline_covers_bgp_wait()
    test_prune_listing_failure_is_fatal()
    test_bgp_wait_requires_bfd_and_redacts_identifiers()
    test_nncp_failure_redacts_node_name()
    test_single_node()
    test_multiple_nodes()
    test_active_active_bgp()
    test_non_active_active_resets_connected_route_metric()
    test_active_active_numbered_uplink_requires_address()
    test_unnumbered_active_active_bgp()
    test_active_backup_bgp()
    test_unnumbered_active_backup_bgp()
    test_active_backup_requires_l2vpn_enabled()
    test_active_backup_requires_two_uplinks()
    test_active_backup_requires_explicit_uplink_roles()
    test_active_backup_requires_one_active_and_one_backup()
    test_active_backup_is_mutually_exclusive_with_active_active()
    test_uplink_without_address()
    test_unnumbered_uplink()
    test_bfd_profile_is_single_hop()
    test_uplinks_reject_duplicate_interface()
    test_nmstate_install_disabled()
    test_invalid_values()
    test_validation_errors_do_not_log_node_names()
    test_secondary_uplinks_render_the_reference_underlays()
    test_secondary_uplinks_leave_the_primary_endpoint_unchanged()
    test_invalid_secondary_values_name_the_setting()
    test_secondary_uplinks_schema()
    test_secondary_permissions()
    test_job_follows_the_secondary_values()
    test_job_without_openperouter()
    test_job_rejects_overlapping_vtep_ranges()
    test_job_reports_failed_underlays_by_index()
    test_job_reports_a_missing_vm_node()
    test_job_repeats_an_apply_the_webhook_did_not_answer()
    test_remote_cluster_gets_the_same_underlays()
    print("EVPN host networking Helm render contract passed.")


if __name__ == "__main__":
    main()
