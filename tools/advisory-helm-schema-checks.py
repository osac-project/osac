#!/usr/bin/env python3
"""Report-only Helm render and strict Kubeconform checks for OSAC."""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
from collections import Counter
from pathlib import Path
from typing import Any

import yaml

ROOT = Path(__file__).resolve().parents[1]
INSTALLER = ROOT / "osac-installer"
KUBECONFORM_VERSION = "0.8.0"
KUBECONFORM_URL = "https://github.com/yannh/kubeconform/releases/download/v0.8.0/kubeconform-linux-amd64.tar.gz"
KUBECONFORM_SHA256 = "9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883"
KUBERNETES_SCHEMA = (
    "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/"
    "9680ca44334f09af1a899226a45d7ec49946998c/"
    "{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/"
    "{{.ResourceKind}}{{.KindSuffix}}.json"
)
OPENSHIFT_KUBERNETES_FALLBACK_SCHEMA = (
    "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/"
    "9680ca44334f09af1a899226a45d7ec49946998c/"
    "v1.30.0-standalone-strict/{{.ResourceKind}}{{.KindSuffix}}.json"
)
CRD_SCHEMA = (
    "https://raw.githubusercontent.com/datreeio/CRDs-catalog/"
    "d2e317b7e8745be8edec578f8fab731be1a4a345/"
    "{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
)
OPENSHIFT_SCHEMA_ASSETS = {
    "route-route-v1.json": (
        "https://openshiftjsonschema.dev/v4.17.0-standalone-strict/route-route-v1.json",
        "0fc3a2b26268d6e9e9a9ef36823a15cb30b58f4cb9286232d20cb4c83b7d8f63",
    ),
    "securitycontextconstraints-security-v1.json": (
        "https://openshiftjsonschema.dev/v4.17.0-standalone-strict/securitycontextconstraints-security-v1.json",
        "39b5b6babdd2294a7c5f5d657561b3c736e4d428c702fa75ca70dc9da3acc06b",
    ),
}
KUBERNETES_HANDOFF_GVKS = ("route.openshift.io/v1/Route", "security.openshift.io/v1/SecurityContextConstraints")
KUBERNETES_HANDOFF_RESOURCES = {
    ("route.openshift.io/v1", "Route"),
    ("security.openshift.io/v1", "SecurityContextConstraints"),
}
KUBECONFORM_STATUSES = {"statusValid", "statusInvalid", "statusError", "statusSkipped"}
COMPONENT_CHARTS = [
    ("osac-operator", "operator-crds", None),
    ("osac-operator", "operator", None),
    ("bare-metal-fulfillment-operator", "operator-crds", None),
    ("bare-metal-fulfillment-operator", "operator", None),
    ("fulfillment-service", "service", "ci-values.yaml"),
    ("osac-aap", "aap", None),
    ("osac-csi-driver", "csi-driver", None),
    ("osac-csi-driver", "csi-backends", "ci-values.yaml"),
    ("osac-metering", "osac-metering", None),
]


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def atomic_write(destination: Path, data: bytes, mode: int | None = None) -> None:
    destination.parent.mkdir(parents=True, exist_ok=True)
    temporary = destination.with_name(f"{destination.name}.tmp-{os.getpid()}")
    temporary.write_bytes(data)
    if mode is not None:
        temporary.chmod(mode)
    temporary.replace(destination)


def verified_download(url: str, expected_sha: str, destination: Path) -> bytes:
    if destination.exists():
        data = destination.read_bytes()
        if sha256(data) == expected_sha:
            return data
        destination.unlink()
    request = urllib.request.Request(url, headers={"User-Agent": "osac-advisory-helm-schema"})
    with urllib.request.urlopen(request, timeout=90) as response:
        data = response.read()
    actual_sha = sha256(data)
    if actual_sha != expected_sha:
        raise RuntimeError(f"SHA-256 mismatch for {url}: expected {expected_sha}, got {actual_sha}")
    atomic_write(destination, data)
    return data


class Report:
    def __init__(self, summary_path: Path | None) -> None:
        self.items: list[dict[str, Any]] = []
        self.summary_path = summary_path

    def add(self, name: str, state: str, detail: str, seconds: float | None = None) -> None:
        self.items.append({"name": name, "state": state, "detail": detail, "seconds": seconds})
        duration = f" ({seconds:.2f}s)" if seconds is not None else ""
        print(f"[{state.upper()}] {name}{duration}: {detail}", flush=True)

    def write_summary(self) -> None:
        lines = ["## Advisory Helm and schema checks", "", "| Check | State | Time | Details |", "|---|---|---:|---|"]
        for item in self.items:
            seconds = "—" if item["seconds"] is None else f"{item['seconds']:.2f}s"
            detail = str(item["detail"]).replace("|", "\\|").replace("\n", " ")
            lines.append(f"| {item['name']} | **{item['state'].upper()}** | {seconds} | {detail} |")
        if self.summary_path:
            try:
                self.summary_path.parent.mkdir(parents=True, exist_ok=True)
                with self.summary_path.open("a", encoding="utf-8") as handle:
                    handle.write("\n".join(lines) + "\n")
            except OSError as error:
                print(f"Could not write workflow summary: {error}", file=sys.stderr)


def run_command(command: list[str], cwd: Path | None = None, timeout: int = 900) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        command, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=timeout, check=False
    )


def print_output(title: str, output: str) -> None:
    print(f"--- {title} ---", flush=True)
    print(output.rstrip() if output else "(no output)", flush=True)


def prepare_openshift_schemas(cache: Path, report: Report) -> Path | None:
    started = time.monotonic()
    schema_dir = cache / "openshift-v4.17.0-standalone-strict"
    try:
        schema_dir.mkdir(parents=True, exist_ok=True)
        for filename, (url, expected_sha) in OPENSHIFT_SCHEMA_ASSETS.items():
            content = verified_download(url, expected_sha, cache / "schema-downloads" / filename)
            atomic_write(schema_dir / filename, content)
        report.add(
            "OpenShift 4.17 schemas",
            "clean",
            "downloaded and SHA-256 verified Route and SecurityContextConstraints schemas",
            time.monotonic() - started,
        )
        return schema_dir
    except Exception as error:
        report.add("OpenShift 4.17 schemas", "incomplete", str(error), time.monotonic() - started)
        return None


def openshift_schema_template(schema_dir: Path) -> str:
    return str(schema_dir / "{{.ResourceKind}}{{.KindSuffix}}.json")


def install_kubeconform(cache: Path, report: Report) -> Path | None:
    started = time.monotonic()
    destination = cache / "bin" / "kubeconform"
    try:
        archive_bytes = verified_download(KUBECONFORM_URL, KUBECONFORM_SHA256, cache / "kubeconform.tar.gz")
        destination.parent.mkdir(parents=True, exist_ok=True)
        executable: bytes
        with tarfile.open(fileobj=io.BytesIO(archive_bytes), mode="r:gz") as archive:
            member = next(item for item in archive.getmembers() if Path(item.name).name == "kubeconform")
            stream = archive.extractfile(member)
            if stream is None:
                raise RuntimeError("Kubeconform release archive has no executable")
            executable = stream.read()
        atomic_write(destination, executable, mode=0o755)
        version = run_command([str(destination), "-v"], timeout=30)
        print_output("Kubeconform version", version.stdout)
        if version.returncode or KUBECONFORM_VERSION not in version.stdout:
            raise RuntimeError(f"Kubeconform version verification failed: {version.stdout.strip()}")
        report.add("Kubeconform setup", "clean", f"verified v{KUBECONFORM_VERSION}", time.monotonic() - started)
        return destination
    except Exception as error:
        report.add("Kubeconform setup", "incomplete", str(error), time.monotonic() - started)
        return None


def parse_json_output(output: str, tool_name: str) -> dict[str, Any]:
    try:
        start = output.index("{")
        result = json.loads(output[start:])
        if not isinstance(result, dict):
            raise ValueError("JSON report is not an object")
        return result
    except (ValueError, json.JSONDecodeError) as error:
        excerpt = output.strip()[-500:] or "(no output)"
        raise RuntimeError(f"{tool_name} did not produce valid JSON: {error}; output: {excerpt}") from error


def run_kubeconform(
    binary: Path,
    manifests: Path,
    schema: str,
    version: str,
    cache: Path,
    handoff_gvks: tuple[str, ...] = (),
    fallback_schemas: tuple[str, ...] = (),
) -> tuple[int, dict[str, Any], str]:
    cache.mkdir(parents=True, exist_ok=True)
    command = [
        str(binary),
        "-strict",
        "-summary",
        "-verbose",
        "-output",
        "json",
        "-kubernetes-version",
        version,
        "-schema-location",
        schema,
    ]
    for fallback_schema in (*fallback_schemas, CRD_SCHEMA):
        command.extend(["-schema-location", fallback_schema])
    command.extend(["-cache", str(cache)])
    if handoff_gvks:
        command.extend(["-skip", ",".join(handoff_gvks)])
    command.append(str(manifests))
    process = run_command(command, timeout=900)
    return process.returncode, parse_json_output(process.stdout, "Kubeconform"), process.stdout


def result_resources(data: dict[str, Any]) -> list[dict[str, Any]]:
    resources = data.get("resources")
    if not isinstance(resources, list):
        return []
    # Kubeconform emits these verbose records for empty YAML documents without
    # counting them in its summary. Exclude only those exact empty records.
    return [
        item
        for item in resources
        if not (
            isinstance(item, dict)
            and isinstance(item.get("filename"), str)
            and all(item.get(key) == "" for key in ("kind", "name", "version", "status", "msg"))
            and "validationErrors" not in item
        )
    ]


def valid_kubeconform_report(data: dict[str, Any]) -> bool:
    summary = data.get("summary")
    resources = result_resources(data)
    if not isinstance(summary, dict) or not resources:
        return False
    required = ("valid", "invalid", "errors", "skipped")
    if any(type(summary.get(key)) is not int or summary[key] < 0 for key in required):
        return False
    if any(
        not isinstance(item, dict)
        or not isinstance(item.get("filename"), str)
        or not isinstance(item.get("kind"), str)
        or not isinstance(item.get("version"), str)
        or item.get("status") not in KUBECONFORM_STATUSES
        for item in resources
    ):
        return False
    counts = Counter(item["status"] for item in resources)
    return (
        counts["statusValid"] == summary["valid"]
        and counts["statusInvalid"] == summary["invalid"]
        and counts["statusError"] == summary["errors"]
        and counts["statusSkipped"] == summary["skipped"]
        and sum(summary[key] for key in required) == len(resources)
    )


def count_manifest_objects(manifests: Path) -> tuple[int, int]:
    files = sorted(path for path in manifests.rglob("*.yaml") if path.is_file())
    count = 0
    for path in files:
        with path.open(encoding="utf-8") as stream:
            for document in yaml.safe_load_all(stream):
                if document is None:
                    continue
                if not isinstance(document, dict):
                    raise ValueError(f"{path.relative_to(manifests)} contains a non-object YAML document")
                if document.get("apiVersion") and document.get("kind"):
                    count += 1
    return len(files), count


def write_fixture(directory: Path, filename: str, content: str) -> Path:
    path = directory / filename
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")
    return path


CLEAN_CONFIGMAP = """apiVersion: v1
kind: ConfigMap
metadata:
  name: advisory-clean-fixture
  namespace: advisory-fixtures
data:
  mode: clean
"""
BAD_DEPLOYMENT = """apiVersion: apps/v1
kind: Deployment
metadata:
  name: advisory-bad-schema
spec:
  replicas: not-an-integer
  selector:
    matchLabels:
      app: advisory-bad-schema
  template:
    metadata:
      labels:
        app: advisory-bad-schema
    spec:
      containers:
        - name: app
          image: nginx:1.27
"""
BAD_CONFIGMAP = """apiVersion: v1
kind: ConfigMap
metadata:
  name: advisory-bad-configmap
data:
  mode: 42
"""
ROUTE = """apiVersion: route.openshift.io/v1
kind: Route
metadata:
  name: advisory-route-fixture
spec:
  to:
    kind: Service
    name: advisory-service
  port:
    targetPort: http
  tls:
    termination: edge
"""
BAD_ROUTE = """apiVersion: route.openshift.io/v1
kind: Route
metadata:
  name: advisory-route-fixture
spec:
  host: 42
  to:
    kind: Service
    name: advisory-service
  port:
    targetPort: http
  tls:
    termination: edge
"""
SERVICE_MONITOR = """apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: advisory-servicemonitor-fixture
spec:
  selector:
    matchLabels:
      app: advisory-fixture
  endpoints:
    - port: metrics
      path: /metrics
      interval: 60s
"""
BAD_SERVICE_MONITOR = SERVICE_MONITOR.replace(
    "      interval: 60s", "      interval: 60s\n  sampleLimit: not-an-integer"
)


def check_schema_fixture(
    name: str,
    binary: Path,
    fixture_root: Path,
    clean_content: str,
    bad_content: str,
    schema: str,
    version: str,
    cache: Path,
    report: Report,
    fallback_schemas: tuple[str, ...] = (),
) -> bool:
    started = time.monotonic()
    try:
        clean = write_fixture(fixture_root / "clean", "manifest.yaml", "---\n# Empty document\n---\n" + clean_content)
        bad = write_fixture(fixture_root / "bad", "manifest.yaml", bad_content)
        clean_rc, clean_data, clean_output = run_kubeconform(
            binary, clean.parent, schema, version, cache, fallback_schemas=fallback_schemas
        )
        bad_rc, bad_data, bad_output = run_kubeconform(
            binary, bad.parent, schema, version, cache, fallback_schemas=fallback_schemas
        )
        print_output(f"{name} clean fixture", clean_output)
        print_output(f"{name} known-bad fixture", bad_output)
        clean_summary = clean_data.get("summary", {})
        bad_summary = bad_data.get("summary", {})
        passed = (
            valid_kubeconform_report(clean_data)
            and valid_kubeconform_report(bad_data)
            and clean_rc == 0
            and clean_summary.get("valid") == 1
            and clean_summary.get("invalid") == 0
            and clean_summary.get("errors") == 0
            and bad_rc != 0
            and bad_summary.get("invalid", 0) >= 1
            and bad_summary.get("errors") == 0
        )
        report.add(
            f"{name} fixture",
            "clean" if passed else "incomplete",
            "clean resource accepted and known-bad field rejected" if passed else "fixture expectations were not met",
            time.monotonic() - started,
        )
        return passed
    except Exception as error:
        report.add(f"{name} fixture", "incomplete", str(error), time.monotonic() - started)
        return False


def check_handoff_fixture(binary: Path, root: Path, cache: Path, report: Report) -> bool:
    started = time.monotonic()
    try:
        fixture = write_fixture(root, "handoff.yaml", CLEAN_CONFIGMAP + "---\n" + ROUTE)
        code, data, output = run_kubeconform(
            binary, fixture.parent, KUBERNETES_SCHEMA, "1.30.0", cache, KUBERNETES_HANDOFF_GVKS
        )
        print_output("Kubernetes-to-OpenShift handoff fixture", output)
        resources = result_resources(data)
        handoffs = {
            (item.get("version"), item.get("kind")) for item in resources if item.get("status") == "statusSkipped"
        }
        summary = data.get("summary", {})
        passed = (
            code == 0
            and valid_kubeconform_report(data)
            and summary.get("valid") == 1
            and summary.get("invalid") == 0
            and summary.get("errors") == 0
            and summary.get("skipped") == 1
            and handoffs == {("route.openshift.io/v1", "Route")}
        )
        report.add(
            "Kubernetes-to-OpenShift handoff fixture",
            "clean" if passed else "incomplete",
            "only Route was handed to the OpenShift pass"
            if passed
            else "fixture did not prove the exact API group/version/kind handoff",
            time.monotonic() - started,
        )
        return passed
    except Exception as error:
        report.add("Kubernetes-to-OpenShift handoff fixture", "incomplete", str(error), time.monotonic() - started)
        return False


def run_fixtures(
    helm: str | None,
    kubeconform: Path | None,
    openshift_schema: Path | None,
    scratch: Path,
    cache: Path,
    report: Report,
) -> dict[str, bool]:
    statuses: dict[str, bool] = {}
    fixture_root = scratch / "fixtures"

    if helm:
        started = time.monotonic()
        try:
            with tempfile.TemporaryDirectory(prefix="advisory-helm-fixture-") as temp:
                chart = Path(temp)
                write_fixture(chart, "Chart.yaml", "apiVersion: v2\nname: advisory-bad-fixture\nversion: 0.1.0\n")
                write_fixture(
                    chart, "templates/broken.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ broken\n"
                )
                result = run_command([helm, "lint", str(chart)], timeout=120)
                print_output("Helm known-bad chart fixture", result.stdout)
                passed = result.returncode != 0 and "failed" in result.stdout.lower()
            statuses["helm"] = passed
            report.add(
                "Helm known-bad fixture",
                "clean" if passed else "incomplete",
                "lint rejected a chart with a malformed template"
                if passed
                else "Helm lint did not reject the malformed template",
                time.monotonic() - started,
            )
        except Exception as error:
            statuses["helm"] = False
            report.add("Helm known-bad fixture", "incomplete", str(error), time.monotonic() - started)
    else:
        statuses["helm"] = False
        report.add("Helm known-bad fixture", "incomplete", "Helm is unavailable")

    if not kubeconform:
        for name in ("Kubernetes", "OpenShift", "OpenShift Kubernetes fallback", "CRD", "handoff"):
            statuses[name] = False
            report.add(f"Kubeconform {name} fixture", "incomplete", "pinned Kubeconform is unavailable")
        return statuses

    statuses["Kubernetes"] = check_schema_fixture(
        "Kubeconform Kubernetes",
        kubeconform,
        fixture_root / "kubernetes",
        CLEAN_CONFIGMAP,
        BAD_DEPLOYMENT,
        KUBERNETES_SCHEMA,
        "1.30.0",
        cache,
        report,
    )
    statuses["CRD"] = check_schema_fixture(
        "Kubeconform CRD",
        kubeconform,
        fixture_root / "crd",
        SERVICE_MONITOR,
        BAD_SERVICE_MONITOR,
        KUBERNETES_SCHEMA,
        "1.30.0",
        cache,
        report,
    )
    statuses["handoff"] = check_handoff_fixture(kubeconform, fixture_root / "handoff", cache, report)

    if openshift_schema:
        template = openshift_schema_template(openshift_schema)
        fallback = (OPENSHIFT_KUBERNETES_FALLBACK_SCHEMA,)
        statuses["OpenShift"] = check_schema_fixture(
            "Kubeconform OpenShift",
            kubeconform,
            fixture_root / "openshift",
            ROUTE,
            BAD_ROUTE,
            template,
            "4.17.0",
            cache,
            report,
            fallback_schemas=fallback,
        )
        statuses["OpenShift Kubernetes fallback"] = check_schema_fixture(
            "Kubeconform OpenShift Kubernetes fallback",
            kubeconform,
            fixture_root / "openshift-fallback",
            CLEAN_CONFIGMAP,
            BAD_CONFIGMAP,
            template,
            "4.17.0",
            cache,
            report,
            fallback_schemas=fallback,
        )
    else:
        for name in ("OpenShift", "OpenShift Kubernetes fallback"):
            statuses[name] = False
            report.add(f"Kubeconform {name} fixture", "incomplete", "verified OpenShift schemas unavailable")
    return statuses


def render_chart(helm: str, chart: Path, name: str, destination: Path, values: Path | None = None) -> bool:
    command = [helm, "template", name, str(chart)]
    if values:
        command.extend(["--values", str(values)])
    process = run_command(command, cwd=ROOT, timeout=300)
    if process.returncode:
        print_output(f"helm template {name} failed", process.stdout)
        return False
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(process.stdout, encoding="utf-8")
    if not process.stdout.strip():
        print(f"helm template {name} produced no resources", flush=True)
        return False
    return True


def render_installer(helm: str, manifest_root: Path) -> bool:
    successful = True
    ci_values = INSTALLER / "charts/osac/ci"
    for value_file in sorted(ci_values.glob("*-values.yaml")):
        name = f"installer-ci-{value_file.stem.removesuffix('-values')}"
        ok = render_chart(
            helm, INSTALLER / "charts/osac", "osac", manifest_root / "installer" / f"{name}.yaml", value_file
        )
        print(f"[{'OK' if ok else 'FAILED'}] {name}", flush=True)
        successful = successful and ok

    def render_profile(profile: str, stem: str, values: list[str], sets: list[tuple[str, str]]) -> bool:
        command = [helm, "template", stem, "charts/osac", *values]
        for flag, value in sets:
            command.extend([flag, value])
        process = run_command(command, cwd=INSTALLER, timeout=600)
        if process.returncode or not process.stdout.strip():
            print_output(f"helm template installer profile {profile} ({stem}) failed", process.stdout)
            return False
        target = manifest_root / "installer" / f"profile-{profile}-{stem}.yaml"
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(process.stdout, encoding="utf-8")
        print(f"Rendered installer profile {profile} ({stem})", flush=True)
        return True

    for directory in sorted(path for path in (INSTALLER / "values").glob("*/") if path.is_dir()):
        profile = directory.name
        base = "bmaas-ci" if profile == "bmaas-netbox-ci" else ""
        infra_values: list[str] = []
        instance_values: list[str] = []
        if base:
            infra_values.extend(["--values", f"values/{base}/infra.yaml"])
            instance_values.extend(["--values", f"values/{base}/instance.yaml"])
        if (directory / "infra.yaml").is_file():
            infra_values.extend(["--values", f"values/{profile}/infra.yaml"])
            for stem, chart in (("osac-deps", "charts/osac-deps"), ("osac-infra", "charts/osac-infra")):
                process = run_command([helm, "template", stem, chart, *infra_values], cwd=INSTALLER, timeout=600)
                if process.returncode or not process.stdout.strip():
                    successful = False
                    print_output(f"helm template installer profile {profile} ({stem}) failed", process.stdout)
                else:
                    target = manifest_root / "installer" / f"profile-{profile}-{stem}.yaml"
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.write_text(process.stdout, encoding="utf-8")
                    print(f"Rendered installer profile {profile} ({stem})", flush=True)
        if (directory / "instance.yaml").is_file():
            instance_values.extend(["--values", f"values/{profile}/instance.yaml"])
            sets = [
                ("--set", "service.externalHostname=fulfillment-api.example.com"),
                ("--set", "service.internalHostname=fulfillment-internal-api.example.com"),
                ("--set", "global.clusterDomain=example.com"),
                ("--set-string", "global.osacDeploymentId=ci/osac"),
                ("--set", "ui.auth.oidcIssuerURL=https://keycloak-keycloak.example.com/realms/osac"),
            ]
            if profile == "bmaas-netbox-ci":
                sets.append(("--set", "bmf.netbox.tokenValue=ci-render-placeholder"))
            if profile in {"caas-ci", "full-ci"}:
                sets.extend(
                    [
                        (
                            "--set",
                            "aap.instanceGroups.clusterFulfillment.config.EXTERNAL_ACCESS_BASE_DOMAIN=example.com",
                        ),
                        (
                            "--set",
                            "aap.instanceGroups.clusterFulfillment.config.HOSTED_CLUSTER_BASE_DOMAIN=example.com",
                        ),
                    ]
                )
            if not render_profile(profile, "osac", instance_values, sets):
                successful = False
    return successful


def report_kubeconform(
    name: str,
    binary: Path,
    manifests: Path,
    schema: str,
    version: str,
    cache: Path,
    report: Report,
    handoff_gvks: tuple[str, ...] = (),
    fallback_schemas: tuple[str, ...] = (),
    inputs_complete: bool = True,
    fixtures_complete: bool = True,
) -> None:
    started = time.monotonic()
    try:
        code, data, _output = run_kubeconform(binary, manifests, schema, version, cache, handoff_gvks, fallback_schemas)
        summary = data.get("summary", {})
        resources = result_resources(data)
        files, input_objects = count_manifest_objects(manifests)
        invalid, errors, skipped = (summary.get(key, 0) for key in ("invalid", "errors", "skipped"))
        expected_skipped = (
            [
                item
                for item in resources
                if item.get("status") == "statusSkipped"
                and (item.get("version"), item.get("kind")) in KUBERNETES_HANDOFF_RESOURCES
            ]
            if name.endswith("Kubernetes 1.30")
            else []
        )
        unexpected_skips = skipped != len(expected_skipped)
        failures = [item for item in resources if item.get("status") in {"statusInvalid", "statusError"}]
        visible = dict(data)
        visible["resources"] = [item for item in resources if item.get("status") != "statusValid"]
        print_output(f"{name} findings", json.dumps(visible, indent=2))
        print(f"{name}: input coverage: {input_objects} Kubernetes object(s) in {files} file(s)")
        per_file: Counter[str] = Counter()
        for item in failures:
            raw = Path(str(item.get("filename", "unknown")))
            try:
                shown = raw.resolve().relative_to(manifests.resolve()).as_posix()
            except ValueError:
                shown = raw.name
            per_file[shown] += 1
        for filename, count in sorted(per_file.items()):
            print(f"{name}: {filename}: {count} invalid/error resource(s)")
        for item in expected_skipped:
            print(f"{name}: explicitly handed {item.get('version')}/{item.get('kind')} to OpenShift schema pass")

        if not valid_kubeconform_report(data):
            state, detail = "incomplete", "Kubeconform report is empty, malformed, or inconsistent with summary"
        elif len(resources) != input_objects:
            state = "incomplete"
            detail = (
                f"Kubeconform reported {len(resources)} resource(s) for {input_objects} parsed objects in {files} files"
            )
        elif errors or unexpected_skips or (code and not invalid):
            state = "incomplete"
            detail = (
                f"{summary['valid']} valid, {invalid} invalid, {errors} errors, {skipped} skipped; "
                "inspect schema/tool output"
            )
        elif invalid:
            state = "findings"
            detail = (
                f"{summary['valid']} valid, {invalid} invalid, {errors} errors, "
                f"{len(expected_skipped)} OpenShift handoff(s)"
            )
        else:
            state = "clean"
            detail = (
                f"{summary['valid']} valid; no invalid resources or schema errors; {len(expected_skipped)} handoff(s)"
            )
        if not inputs_complete or not fixtures_complete:
            state = "incomplete"
            reasons = []
            if not inputs_complete:
                reasons.append("one or more expected Helm renders are missing")
            if not fixtures_complete:
                reasons.append("a known-clean/known-bad schema fixture did not verify")
            detail = f"PARTIAL/UNVERIFIED; underlying result: {detail}; " + "; ".join(reasons)
        report.add(name, state, detail, time.monotonic() - started)
    except Exception as error:
        report.add(name, "incomplete", str(error), time.monotonic() - started)


def check_ui_chart(helm: str, manifests: Path, report: Report) -> bool:
    started = time.monotonic()
    chart = ROOT / "osac-ui/charts/ui"
    values = ROOT / "tools/fixtures/osac-ui-chart-ci-values.yaml"
    lint = run_command([helm, "lint", str(chart), "--values", str(values)], cwd=ROOT, timeout=300)
    print_output("Direct osac-ui chart lint", lint.stdout)
    if lint.returncode:
        summary = re.search(r"\d+\s+chart\(s\) linted,\s*(\d+)\s+chart\(s\) failed", lint.stdout)
        state = "findings" if summary and int(summary.group(1)) else "incomplete"
        report.add(
            "Direct osac-ui chart lint",
            state,
            f"helm lint reported {summary.group(1)} failed chart(s)"
            if summary and int(summary.group(1))
            else f"helm lint exited {lint.returncode} without a chart-finding summary",
            time.monotonic() - started,
        )
    else:
        report.add("Direct osac-ui chart lint", "clean", "helm lint passed", time.monotonic() - started)
    rendered = render_chart(helm, chart, "osac-ui", manifests / "components" / "osac-ui-ui.yaml", values)
    report.add(
        "Render osac-ui/charts/ui",
        "clean" if rendered else "incomplete",
        "rendered with the same CI values fixture used by helm lint"
        if rendered
        else "helm template failed or produced no resources",
        time.monotonic() - started,
    )
    return rendered


def render_and_validate(
    helm: str | None,
    kubeconform: Path | None,
    openshift_schema: Path | None,
    scratch: Path,
    cache: Path,
    report: Report,
    fixture_status: dict[str, bool],
) -> None:
    if not helm:
        report.add("Helm render", "incomplete", "Helm is not available on PATH")
        report.add("Kubeconform", "incomplete", "no chart renders were produced")
        return

    started = time.monotonic()
    manifests = scratch / "rendered"
    component_manifests = manifests / "components"
    renders_ok = check_ui_chart(helm, component_manifests, report)

    for component, chart, values_filename in COMPONENT_CHARTS:
        chart_dir = ROOT / component / "charts" / chart
        values = chart_dir / values_filename if values_filename else None
        slug = f"{component.replace('/', '-')}-{chart}"
        rendered = render_chart(helm, chart_dir, slug, component_manifests / f"{slug}.yaml", values)
        print(f"[{'OK' if rendered else 'FAILED'}] {component}/charts/{chart}", flush=True)
        renders_ok = renders_ok and rendered

    installer_ok = render_installer(helm, manifests)
    renders_ok = renders_ok and installer_ok
    component_files, component_objects = count_manifest_objects(component_manifests)
    all_files, all_objects = count_manifest_objects(manifests)
    report.add(
        "Helm render set",
        "clean" if renders_ok else "incomplete",
        f"{component_files} component/UI file(s), {component_objects} objects; "
        f"{all_files} total file(s), {all_objects} total objects",
        time.monotonic() - started,
    )

    fixtures = all(fixture_status.values())
    schema_cache = cache / "schema-cache"
    if kubeconform and all_objects:
        report_kubeconform(
            "Kubeconform Kubernetes 1.30",
            kubeconform,
            manifests,
            KUBERNETES_SCHEMA,
            "1.30.0",
            schema_cache,
            report,
            handoff_gvks=KUBERNETES_HANDOFF_GVKS,
            inputs_complete=renders_ok,
            fixtures_complete=all(fixture_status.get(key, False) for key in ("Kubernetes", "CRD", "handoff")),
        )
        if openshift_schema:
            report_kubeconform(
                "Kubeconform OpenShift 4.17",
                kubeconform,
                manifests,
                openshift_schema_template(openshift_schema),
                "4.17.0",
                schema_cache,
                report,
                fallback_schemas=(OPENSHIFT_KUBERNETES_FALLBACK_SCHEMA,),
                inputs_complete=renders_ok,
                fixtures_complete=all(
                    fixture_status.get(key, False) for key in ("OpenShift", "OpenShift Kubernetes fallback")
                ),
            )
        else:
            report.add("Kubeconform OpenShift 4.17", "incomplete", "verified OpenShift schemas are unavailable")
    else:
        report.add("Kubeconform", "incomplete", "pinned tool unavailable or no parsed Helm resources")
    if not fixtures:
        report.add("Kubeconform fixture gate", "incomplete", "one or more fixture checks were not verified")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--self-test-only",
        action="store_true",
        help="run known-good and known-bad Helm/schema fixtures without rendering repository charts",
    )
    args = parser.parse_args()
    runner_temp = Path(os.environ.get("RUNNER_TEMP", "/tmp"))
    cache = runner_temp / "osac-advisory-helm-schema"
    cache.mkdir(parents=True, exist_ok=True)
    summary = Path(os.environ["GITHUB_STEP_SUMMARY"]) if os.environ.get("GITHUB_STEP_SUMMARY") else None
    report = Report(summary)
    helm = shutil.which("helm")
    kubeconform = install_kubeconform(cache, report)
    openshift_schema = prepare_openshift_schemas(cache, report)
    fixture_status = run_fixtures(helm, kubeconform, openshift_schema, cache / "tests", cache / "schema-cache", report)
    if not args.self_test_only:
        render_and_validate(
            helm, kubeconform, openshift_schema, cache / f"run-{int(time.time())}", cache, report, fixture_status
        )
    report.write_summary()
    # The advisory workflow exposes results without changing the required CI conclusion.
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as error:
        summary = Path(os.environ["GITHUB_STEP_SUMMARY"]) if os.environ.get("GITHUB_STEP_SUMMARY") else None
        report = Report(summary)
        report.add("Advisory Helm/schema runner", "incomplete", f"unexpected runner failure: {error}")
        report.write_summary()
        print(f"Advisory Helm/schema runner incomplete: {error}", file=sys.stderr)
        sys.exit(0)
