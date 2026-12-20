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
from contextlib import redirect_stdout
from pathlib import Path
from typing import Any

import yaml
from installer_profile_renders import profile_renders
from yaml_input_preflight import preflight_manifest_tree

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
AAP_SCHEMA_PATH = ROOT / "tools/fixtures/kubeconform-schemas/aap.ansible.com/ansibleautomationplatform_v1alpha1.json"
AAP_SCHEMA_SHA256 = "3ca652153cd5ba8d648888f10bc0aac740fb69c42c5c75f5b41d99541f33d0bc"
LOCAL_CRD_SCHEMA = str(ROOT / "tools/fixtures/kubeconform-schemas/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json")
KUBERNETES_CRD_SCHEMA_PATH = ROOT / "tools/fixtures/kubeconform-schemas/apiextensions.k8s.io/customresourcedefinition_v1.json"
KUBERNETES_CRD_SCHEMA_SHA256 = "144de9d2165754442935587697cd7eb162f3e0104543c9cc5f1cd1a178b859db"
LOCAL_SCHEMA_COVERAGE_LIMITATION = (
    "the pinned CustomResourceDefinition and AnsibleAutomationPlatform schemas are partial field overlays; "
    "they do not establish complete API validation"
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


def component_charts() -> list[dict[str, str]]:
    workflow = yaml.safe_load((ROOT / ".github/workflows/helm-lint.yaml").read_text(encoding="utf-8"))
    return json.loads(workflow["env"]["OSAC_COMPONENT_CHARTS_JSON"])


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def verify_schema_assets(report: Report) -> bool:
    started = time.monotonic()
    try:
        for path, expected_sha in (
            (AAP_SCHEMA_PATH, AAP_SCHEMA_SHA256),
            (KUBERNETES_CRD_SCHEMA_PATH, KUBERNETES_CRD_SCHEMA_SHA256),
        ):
            actual = sha256(path.read_bytes())
            if actual != expected_sha:
                raise RuntimeError(f"SHA-256 mismatch for {path.name}: expected {expected_sha}, got {actual}")
        report.add(
            "Pinned local schema assets",
            "clean",
            "apiextensions.k8s.io/v1 and aap.ansible.com/v1alpha1 schema asset SHA-256 digests verified",
            time.monotonic() - started,
        )
        report.add(
            "Local custom-resource schema coverage",
            "partial",
            LOCAL_SCHEMA_COVERAGE_LIMITATION,
        )
        return True
    except Exception as error:
        report.add("Pinned local schema assets", "incomplete", str(error), time.monotonic() - started)
        return False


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


def run_command(
    command: list[str],
    cwd: Path | None = None,
    timeout: int = 900,
    *,
    merge_stderr: bool = True,
    stdin: str | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        command, cwd=cwd, input=stdin, text=True, stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT if merge_stderr else subprocess.PIPE, timeout=timeout, check=False,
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
    manifests: Path | str,
    schema: str,
    version: str,
    cache: Path,
    handoff_gvks: tuple[str, ...] = (),
    fallback_schemas: tuple[str, ...] = (),
) -> tuple[int, dict[str, Any], str]:
    """Validate rendered files from a path or fixture YAML from standard input."""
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
        LOCAL_CRD_SCHEMA,
        "-schema-location",
        schema,
    ]
    for fallback_schema in (*fallback_schemas, CRD_SCHEMA):
        command.extend(["-schema-location", fallback_schema])
    command.extend(["-cache", str(cache)])
    if handoff_gvks:
        command.extend(["-skip", ",".join(handoff_gvks)])
    if isinstance(manifests, Path):
        command.append(str(manifests))
    stdin = manifests if isinstance(manifests, str) else None
    process = run_command(command, timeout=900, stdin=stdin)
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
        try:
            with path.open(encoding="utf-8") as stream:
                for document in yaml.safe_load_all(stream):
                    if document is None:
                        continue
                    if not isinstance(document, dict):
                        raise ValueError(f"{path.relative_to(manifests)} contains a non-object YAML document")
                    if document.get("apiVersion") and document.get("kind"):
                        count += 1
        except (OSError, OverflowError, TypeError, ValueError, yaml.YAMLError) as error:
            # The shared preflight records the file-level diagnostic. Keep
            # counting later files so each schema pass can still report its
            # result without erasing earlier rows from the advisory summary.
            print(f"Could not count YAML objects in {path.relative_to(manifests)}: {error}", flush=True)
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
CUSTOM_RESOURCE_DEFINITION = """apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.advisory.example.com
spec:
  group: advisory.example.com
  scope: Namespaced
  names:
    plural: widgets
    singular: widget
    kind: Widget
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            displayName:
              type: string
            tags:
              type: array
              items:
                type: string
          additionalProperties: false
          required:
            - displayName
"""
BAD_CUSTOM_RESOURCE_DEFINITION = CUSTOM_RESOURCE_DEFINITION.replace("scope: Namespaced", "scope: Namespace")
BAD_CRD_REQUIRED_FIELD = CUSTOM_RESOURCE_DEFINITION.replace(
    "          required:\n            - displayName", "          required: true"
)
BAD_CRD_NESTED_SCHEMA = CUSTOM_RESOURCE_DEFINITION.replace(
    "            displayName:\n              type: string",
    "            displayName:\n              required: true",
)
BAD_CRD_CONVERSION = CUSTOM_RESOURCE_DEFINITION.replace("  versions:", "  conversion:\n    strategy: 42\n  versions:")
# The API additionally validates schema type names, beyond the OpenAPI field type.
PARTIAL_SCHEMA_CRD_TYPE = CUSTOM_RESOURCE_DEFINITION.replace("          type: object", "          type: unknown")
ANSIBLE_AUTOMATION_PLATFORM = """apiVersion: aap.ansible.com/v1alpha1
kind: AnsibleAutomationPlatform
metadata:
  name: advisory-aap-fixture
spec:
  api:
    replicas: 1
  redis:
    replicas: 1
  controller:
    disabled: false
  eda:
    disabled: true
  hub:
    disabled: true
  lightspeed:
    disabled: true
  image_pull_policy: IfNotPresent
  no_log: true
  redis_mode: standalone
  route_tls_termination_mechanism: Edge
"""
BAD_ANSIBLE_AUTOMATION_PLATFORM = ANSIBLE_AUTOMATION_PLATFORM.replace("no_log: true", 'no_log: "true"')
BAD_AAP_API_REPLICAS = ANSIBLE_AUTOMATION_PLATFORM.replace(
    "  api:\n    replicas: 1", '  api:\n    replicas: "1"'
)
BAD_AAP_REDIS_REPLICAS = ANSIBLE_AUTOMATION_PLATFORM.replace(
    "  redis:\n    replicas: 1", '  redis:\n    replicas: "1"'
)
AAP_DATABASE_REFERENCE = ANSIBLE_AUTOMATION_PLATFORM.replace(
    "  controller:\n", "  database:\n    database_secret: example-db-settings\n  controller:\n"
)
BAD_AAP_DATABASE_REFERENCE = AAP_DATABASE_REFERENCE.replace(
    "database_secret: example-db-settings", "database_secret: {name: example-db-settings}"
)
PARTIAL_SCHEMA_AAP_RESOURCES = ANSIBLE_AUTOMATION_PLATFORM.replace(
    "  api:\n    replicas: 1", "  api:\n    replicas: 1\n    resource_requirements: not-an-object"
)


def check_schema_fixture(
    name: str,
    binary: Path,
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
        clean_stream = "---\n# Empty document\n---\n" + clean_content
        clean_rc, clean_data, clean_output = run_kubeconform(
            binary, clean_stream, schema, version, cache, fallback_schemas=fallback_schemas
        )
        bad_rc, bad_data, bad_output = run_kubeconform(
            binary, bad_content, schema, version, cache, fallback_schemas=fallback_schemas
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


def check_yaml_scalar_construction_fixture(scratch: Path, report: Report) -> bool:
    started = time.monotonic()
    try:
        scratch.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="advisory-yaml-scalar-fixture-", dir=scratch) as temporary:
            fixture_root = Path(temporary)
            invalid_inputs = fixture_root / "invalid-inputs"
            write_fixture(
                invalid_inputs,
                "00-invalid-date.yaml",
                "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: invalid-date\ndata:\n  created: 2024-13-01\n",
            )
            write_fixture(
                invalid_inputs,
                "10-later-duplicate.yaml",
                "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: first\n  name: second\n",
            )
            files, issues = preflight_manifest_tree(invalid_inputs)
            date_diagnostic = any(
                "00-invalid-date.yaml" in issue and "invalid YAML value" in issue for issue in issues
            )
            later_file_scanned = any(
                "10-later-duplicate.yaml" in issue and "duplicate YAML key 'name'" in issue for issue in issues
            )

            duplicate_manifest = invalid_inputs / "10-later-duplicate.yaml"
            payload = {
                "resources": [
                    {
                        "filename": str(duplicate_manifest.resolve()),
                        "kind": "ConfigMap",
                        "name": "advisory-clean-fixture",
                        "version": "v1",
                        "status": "statusValid",
                        "msg": "",
                    }
                ],
                "summary": {"valid": 1, "invalid": 0, "errors": 0, "skipped": 0},
            }
            fake_kubeconform = write_fixture(
                fixture_root,
                "kubeconform-fixture",
                f"#!/usr/bin/env python3\nprint({json.dumps(json.dumps(payload))})\n",
            )
            fake_kubeconform.chmod(0o755)

            fixture_report = Report(None)
            fixture_report.add("Earlier report row", "clean", "fixture")
            for platform, version in (("Kubernetes", "1.30.0"), ("OpenShift", "4.17.0")):
                report_kubeconform(
                    f"{platform} scalar-construction fixture", fake_kubeconform, invalid_inputs,
                    "unused-schema-location", version, fixture_root / "schema-cache", fixture_report,
                    input_preflight_complete=False, schema_coverage_complete=True,
                )

            passed = (
                files == 2 and date_diagnostic and later_file_scanned
                and count_manifest_objects(invalid_inputs) == (2, 1)
                and [item["state"] for item in fixture_report.items] == ["clean", "incomplete", "incomplete"]
            )
            detail = "malformed scalar diagnosed, later file counted, and both schema passes reported INCOMPLETE"
        report.add(
            "YAML scalar construction fixture",
            "clean" if passed else "incomplete",
            detail if passed else f"fixture expectations failed: {detail}",
            time.monotonic() - started,
        )
        return passed
    except Exception as error:
        report.add("YAML scalar construction fixture", "incomplete", str(error), time.monotonic() - started)
        return False


def check_partial_schema_coverage_fixture(
    kubeconform: Path,
    scratch: Path,
    cache: Path,
    report: Report,
) -> bool:
    started = time.monotonic()
    try:
        with tempfile.TemporaryDirectory(prefix="advisory-partial-schema-fixture-", dir=scratch) as temp:
            manifests = Path(temp) / "manifests"
            fixture = write_fixture(
                manifests,
                "partial-overlays.yaml",
                PARTIAL_SCHEMA_CRD_TYPE + "---\n" + PARTIAL_SCHEMA_AAP_RESOURCES,
            )
            fixture_report = Report(None)
            report_kubeconform(
                "Kubeconform partial custom-resource schema fixture",
                kubeconform,
                fixture.parent,
                KUBERNETES_SCHEMA,
                "1.30.0",
                cache,
                fixture_report,
                inputs_complete=True,
                input_preflight_complete=True,
                fixtures_complete=True,
                schema_coverage_complete=False,
            )
            item = fixture_report.items[-1] if fixture_report.items else {}
            state = item.get("state", "missing")
            detail = str(item.get("detail", ""))
            passed = (
                state == "incomplete"
                and "underlying result: 2 valid" in detail
                and LOCAL_SCHEMA_COVERAGE_LIMITATION in detail
            )
        report.add(
            "Partial custom-resource schema coverage fixture",
            "clean" if passed else "incomplete",
            "Kubeconform accepts both known overlay gaps, and the production report remains INCOMPLETE"
            if passed
            else f"expected an underlying clean scan downgraded to INCOMPLETE; state={state}; detail={detail}",
            time.monotonic() - started,
        )
        return passed
    except Exception as error:
        report.add("Partial custom-resource schema coverage fixture", "incomplete", str(error), time.monotonic() - started)
        return False


def run_fixtures(
    helm: str | None,
    kubeconform: Path | None,
    openshift_schema: Path | None,
    scratch: Path,
    cache: Path,
    report: Report,
    schemas_ready: bool,
) -> dict[str, bool]:
    statuses: dict[str, bool] = {}
    fixture_root = scratch / "fixtures"
    with tempfile.TemporaryDirectory(prefix="advisory-yaml-preflight-fixture-") as temp:
        fixture_dir = Path(temp)
        write_fixture(fixture_dir, "duplicate.yaml", "data:\n  name: first\n  name: overwritten\n")
        write_fixture(fixture_dir, "resolved-duplicate.yaml", "data:\n  1: first\n  01: overwritten\n")
        write_fixture(
            fixture_dir,
            "repeated-merge.yaml",
            "base: &base {name: first}\nitem:\n  <<: *base\n  <<: *base\n",
        )
        write_fixture(
            fixture_dir,
            "single-merge.yaml",
            "base: &base {name: first}\nitem:\n  <<: *base\n  namespace: fixture\n",
        )
        duplicate_files, duplicate_issues = preflight_manifest_tree(fixture_dir)
    duplicate_rejected = (
        duplicate_files == 4
        and any("duplicate YAML key 'name'" in issue for issue in duplicate_issues)
        and any("duplicate YAML key '01'" in issue for issue in duplicate_issues)
        and any("repeated YAML merge directive" in issue for issue in duplicate_issues)
        and not any("single-merge.yaml" in issue for issue in duplicate_issues)
    )
    print_output("Duplicate YAML key preflight fixtures", "\n".join(duplicate_issues) or "no duplicate key detected")
    statuses["duplicate YAML keys"] = duplicate_rejected
    report.add(
        "Duplicate YAML key preflight fixtures",
        "clean" if duplicate_rejected else "incomplete",
        "raw and loader-resolved scalar duplicates and repeated merge directives rejected; single merge accepted"
        if duplicate_rejected
        else "shared preflight did not match all duplicate-key fixture expectations",
    )
    statuses["YAML scalar construction"] = check_yaml_scalar_construction_fixture(scratch, report)
    statuses["Helm stdout/stderr separation"] = check_helm_render_stderr_fixture(scratch, report)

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

    standard_cases = (
        ("Kubernetes", CLEAN_CONFIGMAP, BAD_DEPLOYMENT),
        ("CRD", SERVICE_MONITOR, BAD_SERVICE_MONITOR),
    )
    local_cases = (
        ("Kubernetes CustomResourceDefinition", CUSTOM_RESOURCE_DEFINITION, BAD_CUSTOM_RESOURCE_DEFINITION),
        ("Kubernetes CRD required field", CUSTOM_RESOURCE_DEFINITION, BAD_CRD_REQUIRED_FIELD),
        ("Kubernetes CRD nested schema", CUSTOM_RESOURCE_DEFINITION, BAD_CRD_NESTED_SCHEMA),
        ("Kubernetes CRD conversion strategy", CUSTOM_RESOURCE_DEFINITION, BAD_CRD_CONVERSION),
        ("AnsibleAutomationPlatform", ANSIBLE_AUTOMATION_PLATFORM, BAD_ANSIBLE_AUTOMATION_PLATFORM),
        ("AnsibleAutomationPlatform API replicas", ANSIBLE_AUTOMATION_PLATFORM, BAD_AAP_API_REPLICAS),
        ("AnsibleAutomationPlatform Redis replicas", ANSIBLE_AUTOMATION_PLATFORM, BAD_AAP_REDIS_REPLICAS),
        ("AnsibleAutomationPlatform database secret", AAP_DATABASE_REFERENCE, BAD_AAP_DATABASE_REFERENCE),
    )
    openshift_cases = (
        ("OpenShift", ROUTE, BAD_ROUTE),
        ("OpenShift Kubernetes fallback", CLEAN_CONFIGMAP, BAD_CONFIGMAP),
    )
    if not kubeconform:
        for name, _, _ in (*standard_cases, *local_cases, *openshift_cases):
            statuses[name] = False
            report.add(f"Kubeconform {name} fixture", "incomplete", "pinned Kubeconform is unavailable")
        for name in ("handoff", "Partial custom-resource schema coverage"):
            statuses[name] = False
            report.add(f"{name} fixture", "incomplete", "pinned Kubeconform is unavailable")
        return statuses

    for cases, available in ((standard_cases, True), (local_cases, schemas_ready)):
        for name, clean, bad in cases:
            label = f"Kubeconform {name}"
            if available:
                statuses[name] = check_schema_fixture(
                    label, kubeconform, clean, bad, KUBERNETES_SCHEMA, "1.30.0", cache, report,
                )
            else:
                statuses[name] = False
                report.add(f"{label} fixture", "incomplete", "pinned local schema assets failed verification")

    partial_name = "Partial custom-resource schema coverage"
    statuses[partial_name] = schemas_ready and check_partial_schema_coverage_fixture(kubeconform, scratch, cache, report)
    if not schemas_ready:
        report.add(f"{partial_name} fixture", "incomplete", "pinned local schema assets failed verification")
    statuses["handoff"] = check_handoff_fixture(kubeconform, fixture_root / "handoff", cache, report)

    for name, clean, bad in openshift_cases:
        label = f"Kubeconform {name}"
        if openshift_schema:
            statuses[name] = check_schema_fixture(
                label, kubeconform, clean, bad,
                openshift_schema_template(openshift_schema), "4.17.0", cache, report,
                fallback_schemas=(OPENSHIFT_KUBERNETES_FALLBACK_SCHEMA,),
            )
        else:
            statuses[name] = False
            report.add(f"{label} fixture", "incomplete", "verified OpenShift schemas unavailable")
    return statuses


def render_chart(
    helm: str,
    chart: Path,
    name: str,
    destination: Path,
    values: Path | None = None,
    *,
    cwd: Path = ROOT,
    extra_args: list[str] | None = None,
    timeout: int = 300,
) -> bool:
    command = [helm, "template", name, str(chart)]
    if extra_args:
        command.extend(extra_args)
    if values:
        command.extend(["--values", str(values)])
    try:
        process = run_command(command, cwd=cwd, timeout=timeout, merge_stderr=False)
    except (OSError, subprocess.TimeoutExpired) as error:
        print(f"helm template {name} did not complete: {error}", flush=True)
        return False
    if process.stderr:
        print_output(f"helm template {name} diagnostics (stderr)", process.stderr)
    if process.returncode:
        print_output(f"helm template {name} failed", process.stdout)
        return False
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(process.stdout, encoding="utf-8")
    if not process.stdout.strip():
        print(f"helm template {name} produced no resources", flush=True)
        return False
    return True


def check_helm_render_stderr_fixture(scratch: Path, report: Report) -> bool:
    started = time.monotonic()
    try:
        scratch.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="advisory-helm-stream-fixture-", dir=scratch) as temporary:
            fixture_root = Path(temporary)
            destination = fixture_root / "rendered" / "fixture.yaml"
            fake_helm = write_fixture(
                fixture_root,
                "helm-fixture",
                "#!/usr/bin/env python3\n"
                "import sys\n"
                f"sys.stdout.write({json.dumps(CLEAN_CONFIGMAP)})\n"
                "sys.stderr.write('warning: fixture diagnostic\\n')\n",
            )
            fake_helm.chmod(0o755)
            captured = io.StringIO()
            with redirect_stdout(captured):
                rendered = render_chart(str(fake_helm), fixture_root / "chart", "fixture", destination)
            logged = captured.getvalue()
            manifest = destination.read_text(encoding="utf-8") if destination.exists() else ""
            passed = (
                rendered
                and manifest == CLEAN_CONFIGMAP
                and "warning: fixture diagnostic" in logged
                and "warning: fixture diagnostic" not in manifest
            )
        report.add(
            "Helm stdout/stderr separation fixture",
            "clean" if passed else "incomplete",
            "stderr warning was logged separately and excluded from rendered YAML"
            if passed
            else "Helm stderr contaminated the rendered manifest or was not logged",
            time.monotonic() - started,
        )
        return passed
    except Exception as error:
        report.add(
            "Helm stdout/stderr separation fixture", "incomplete", str(error), time.monotonic() - started
        )
        return False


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

    for render in profile_renders(INSTALLER):
        ok = render_chart(
            helm,
            Path(render.chart),
            render.release,
            manifest_root / "installer" / f"profile-{render.profile}-{render.release}.yaml",
            cwd=INSTALLER,
            extra_args=list(render.args),
            timeout=600,
        )
        if not ok:
            successful = False
        else:
            print(f"Rendered installer profile {render.profile} ({render.release})", flush=True)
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
    input_preflight_complete: bool = True,
    fixtures_complete: bool = True,
    schema_coverage_complete: bool = False,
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
        if not inputs_complete or not input_preflight_complete or not fixtures_complete or not schema_coverage_complete:
            state = "incomplete"
            reasons = []
            if not inputs_complete:
                reasons.append("one or more expected Helm renders are missing")
            if not input_preflight_complete:
                reasons.append("one or more rendered YAML files failed the shared duplicate-key/parse preflight")
            if not fixtures_complete:
                reasons.append("a known-clean/known-bad schema fixture did not verify")
            if not schema_coverage_complete:
                reasons.append(LOCAL_SCHEMA_COVERAGE_LIMITATION)
            detail = f"PARTIAL/UNVERIFIED; underlying result: {detail}; " + "; ".join(reasons)
        report.add(name, state, detail, time.monotonic() - started)
    except Exception as error:
        report.add(name, "incomplete", str(error), time.monotonic() - started)


def check_ui_chart(helm: str, manifests: Path, report: Report) -> bool:
    started = time.monotonic()
    chart = ROOT / "osac-ui/charts/ui"
    values = ROOT / "tools/fixtures/osac-ui-chart-ci-values.yaml"
    try:
        lint = run_command([helm, "lint", str(chart), "--values", str(values)], cwd=ROOT, timeout=300)
    except (OSError, subprocess.TimeoutExpired) as error:
        report.add("Direct osac-ui chart lint", "incomplete", str(error), time.monotonic() - started)
    else:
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
    rendered = render_chart(helm, chart, "osac-ui", manifests / "osac-ui-ui.yaml", values)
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

    for chart in component_charts():
        component = chart["component"]
        chart_name = chart["chart"]
        values_filename = chart.get("values-file")
        chart_dir = ROOT / component / "charts" / chart_name
        values = chart_dir / values_filename if values_filename else None
        slug = f"{component.replace('/', '-')}-{chart_name}"
        rendered = render_chart(helm, chart_dir, slug, component_manifests / f"{slug}.yaml", values)
        print(f"[{'OK' if rendered else 'FAILED'}] {component}/charts/{chart_name}", flush=True)
        renders_ok = renders_ok and rendered

    installer_ok = render_installer(helm, manifests)
    renders_ok = renders_ok and installer_ok
    preflight_files, preflight_issues = preflight_manifest_tree(manifests)
    for issue in preflight_issues:
        print(f"Rendered YAML preflight: {issue}", flush=True)
    input_preflight_complete = preflight_files > 0 and not preflight_issues
    report.add(
        "Rendered YAML input preflight",
        "clean" if input_preflight_complete else "incomplete",
        f"checked {preflight_files} YAML/JSON file(s); {len(preflight_issues)} malformed or duplicate-key issue(s)",
    )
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
    common_fixtures = (
        "Kubernetes CustomResourceDefinition", "Kubernetes CRD required field",
        "Kubernetes CRD nested schema", "Kubernetes CRD conversion strategy",
        "AnsibleAutomationPlatform", "AnsibleAutomationPlatform API replicas",
        "AnsibleAutomationPlatform Redis replicas", "AnsibleAutomationPlatform database secret",
        "Partial custom-resource schema coverage", "duplicate YAML keys",
        "YAML scalar construction", "Helm stdout/stderr separation",
    )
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
            input_preflight_complete=input_preflight_complete,
            fixtures_complete=all(
                fixture_status.get(key, False)
                for key in (*common_fixtures, "Kubernetes", "CRD", "handoff")
            ),
            schema_coverage_complete=False,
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
                input_preflight_complete=input_preflight_complete,
                fixtures_complete=all(
                    fixture_status.get(key, False)
                    for key in (*common_fixtures, "OpenShift", "OpenShift Kubernetes fallback")
                ),
                schema_coverage_complete=False,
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
    summary = Path(os.environ["GITHUB_STEP_SUMMARY"]) if os.environ.get("GITHUB_STEP_SUMMARY") else None
    report = Report(summary)
    try:
        with tempfile.TemporaryDirectory(
            prefix="osac-advisory-helm-schema-", dir=os.environ.get("RUNNER_TEMP") or None
        ) as workspace:
            scratch = Path(workspace)
            cache = scratch / "cache"
            helm = shutil.which("helm")
            kubeconform = install_kubeconform(cache, report)
            openshift_schema = prepare_openshift_schemas(cache, report)
            schemas_ready = verify_schema_assets(report)
            fixture_status = run_fixtures(
                helm, kubeconform, openshift_schema, scratch / "tests", cache / "schema-cache", report, schemas_ready
            )
            if not args.self_test_only:
                render_and_validate(helm, kubeconform, openshift_schema, scratch, cache, report, fixture_status)
    except Exception as error:
        report.add("Advisory Helm/schema runner", "incomplete", f"unexpected runner failure: {error}")
    report.write_summary()
    return 0


if __name__ == "__main__":
    sys.exit(main())
