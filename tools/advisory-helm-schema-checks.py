#!/usr/bin/env python3
"""Report-only Helm, schema, and workload-policy checks for OSAC."""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
from collections import Counter
from contextlib import redirect_stdout, suppress
from pathlib import Path
from textwrap import dedent
from typing import Any

import yaml
from yaml_input_preflight import preflight_manifest_tree

ROOT = Path(__file__).resolve().parents[1]
KUBECONFORM_VERSION = "0.8.0"
KUBECONFORM_URL = "https://github.com/yannh/kubeconform/releases/download/v0.8.0/kubeconform-linux-amd64.tar.gz"
KUBECONFORM_SHA256 = "9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883"
KUBELINTER_VERSION = "0.8.3"
KUBELINTER_URL = "https://github.com/stackrox/kube-linter/releases/download/v0.8.3/kube-linter-linux"
KUBELINTER_SHA256 = "618d299a3e2839c8ca9d86fce0db617be0fba41f0fecbbbfb7fbf1c04299fae1"
CHECKOV_VERSION = "3.4.14"
CHECKOV_IMAGE = (
    "docker.io/bridgecrew/checkov@sha256:"
    "88a33c2e04916457842d798cba680a7e1aaaec265235a272e2308a68d94caaee"
)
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
LOCAL_CRD_SCHEMA = str(
    ROOT / "tools/fixtures/kubeconform-schemas/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
)
KUBERNETES_CRD_SCHEMA_PATH = (
    ROOT / "tools/fixtures/kubeconform-schemas/apiextensions.k8s.io/customresourcedefinition_v1.json"
)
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


def component_charts(jobs: dict[str, Any], scratch: Path) -> list[dict[str, str]]:
    step = next(step for step in jobs["charts"]["steps"] if step.get("id") == "pick")
    output = scratch / "helm-chart-selection"
    env = {**os.environ, "CHANGED": "", "GITHUB_OUTPUT": str(output)}
    process = run_command(["bash", "-s"], cwd=ROOT, timeout=30, env=env, stdin=step["run"])
    if process.returncode:
        raise RuntimeError(f"Helm chart selection failed: {process.stdout.strip()}")
    for line in output.read_text(encoding="utf-8").splitlines():
        if line.startswith("lint="):
            charts = json.loads(line.removeprefix("lint="))
            if charts:
                return charts
    raise RuntimeError("The Helm workflow returned no component charts")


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
        lines = [
            "## Advisory Helm, schema, and workload-policy checks",
            "",
            "| Check | State | Time | Details |",
            "|---|---|---:|---|",
        ]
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
    env: dict[str, str] | None = None,
    merge_stderr: bool = True,
    stdin: str | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        command, cwd=cwd, env=env, input=stdin, text=True, stdout=subprocess.PIPE,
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


def install_workload_tools(cache: Path, report: Report) -> tuple[Path | None, str | None]:
    bin_dir = cache / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    kube_linter = bin_dir / "kube-linter"
    try:
        started = time.monotonic()
        verified_download(KUBELINTER_URL, KUBELINTER_SHA256, kube_linter)
        kube_linter.chmod(0o755)
        version = run_command([str(kube_linter), "version"], timeout=30)
        print_output("KubeLinter version", version.stdout)
        if version.returncode or KUBELINTER_VERSION not in version.stdout:
            raise RuntimeError("KubeLinter version verification failed")
        report.add("KubeLinter setup", "clean", f"verified v{KUBELINTER_VERSION}", time.monotonic() - started)
    except Exception as error:
        report.add("KubeLinter setup", "incomplete", str(error), time.monotonic() - started)
        kube_linter = None

    engine = shutil.which("docker") or shutil.which("podman")
    if not engine:
        report.add("Checkov setup", "incomplete", "Docker or Podman is required for the pinned Checkov image")
        return kube_linter, None

    started = time.monotonic()
    try:
        command, env = container_command(engine, ["run", "--rm", CHECKOV_IMAGE, "--version"])
        version = run_command(command, timeout=180, env=env)
        print_output("Checkov version", version.stdout)
        if version.returncode or CHECKOV_VERSION not in version.stdout:
            details = version.stdout.strip()[-500:] or f"container engine exited {version.returncode}"
            raise RuntimeError(f"pinned Checkov image setup/version check failed: {details}")
        report.add(
            "Checkov setup",
            "clean",
            f"{Path(engine).name}; verified v{CHECKOV_VERSION} image digest",
            time.monotonic() - started,
        )
    except Exception as error:
        report.add("Checkov setup", "incomplete", str(error), time.monotonic() - started)
        engine = None
    return kube_linter, engine


def container_command(engine: str, arguments: list[str]) -> tuple[list[str], dict[str, str] | None]:
    if Path(engine).name != "podman":
        return [engine, *arguments], None
    state = Path(os.environ.get("RUNNER_TEMP", "/tmp")) / "osac-advisory-helm-schema" / "podman"
    runtime = state / "runtime"
    runtime.mkdir(parents=True, exist_ok=True)
    runtime.chmod(0o700)
    for name in ("storage", "runroot", "tmp"):
        (state / name).mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env["XDG_RUNTIME_DIR"] = str(runtime)
    return [
        engine,
        "--root", str(state / "storage"),
        "--runroot", str(state / "runroot"),
        "--tmpdir", str(state / "tmp"),
        *arguments,
    ], env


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


def checkov_command(engine: str, target: Path) -> tuple[list[str], dict[str, str] | None]:
    mount_mode = "ro,Z" if Path(engine).name == "podman" else "ro"
    coverage_script = (ROOT / "tools/checkov-manifest-coverage.py").read_text(encoding="utf-8")
    return container_command(engine, [
        "run", "--rm", "--entrypoint", "python3",
        "--volume", f"{target.resolve()}:/osac-manifests:{mount_mode}",
        "--workdir", "/tmp",
        CHECKOV_IMAGE,
        "-c", coverage_script, "/osac-manifests",
    ])


def run_checkov(engine: str, target: Path) -> tuple[int, dict[str, Any], dict[str, Any], list[str]]:
    command, env = checkov_command(engine, target)
    process = run_command(command, timeout=900, env=env, merge_stderr=False)
    stderr = process.stderr or ""
    if stderr.strip():
        print_output("Checkov diagnostics", stderr)
    diagnostics = [line for line in stderr.splitlines() if "Kubernetes skipping " in line]
    prefix = "OSAC_CHECKOV_COVERAGE="
    coverage_lines = [line for line in process.stdout.splitlines() if line.startswith(prefix)]
    if len(coverage_lines) != 1:
        raise RuntimeError("Checkov did not report original manifest coverage")
    coverage = json.loads(coverage_lines[0].removeprefix(prefix))
    output = process.stdout.replace(coverage_lines[0], "", 1)
    return process.returncode, parse_json_output(output, "Checkov"), coverage, diagnostics


def complete_checkov_coverage(coverage: dict[str, Any]) -> bool:
    return (
        coverage["expected"] > 0
        and coverage["expected"] == coverage["matched"]
        and coverage["graph_expected"] > 0
        and coverage["graph_expected"] == coverage["graph_matched"]
        and not any(coverage[key] for key in ("missing", "unexpected", "rejected"))
        and not any(coverage[key] for key in ("graph_missing", "unsupported"))
    )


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


def checkov_failures(report_data: dict[str, Any]) -> list[dict[str, Any]]:
    results = report_data.get("results", {})
    if not isinstance(results, dict):
        return []
    failed = results.get("failed_checks", [])
    return failed if isinstance(failed, list) else []


def valid_checkov_report(report_data: dict[str, Any]) -> bool:
    results = report_data.get("results")
    summary = report_data.get("summary")
    if not isinstance(summary, dict) or not isinstance(results, dict):
        return False
    if report_data.get("check_type") != "kubernetes":
        return False
    count = summary.get("resource_count")
    if type(count) is not int or count < 0:
        return False
    for key in ("passed", "failed", "skipped", "parsing_errors"):
        entries = results.get(key if key == "parsing_errors" else f"{key}_checks")
        if not isinstance(entries, list) or type(summary.get(key)) is not int or summary[key] != len(entries):
            return False
    return True


def checkov_scan_state(
    code: int,
    data: dict[str, Any],
    coverage: dict[str, Any],
    loader_skips: list[str],
    inputs_complete: bool,
    fixture_verified: bool,
    input_preflight_complete: bool,
) -> str:
    if not valid_checkov_report(data):
        return "incomplete"
    if not inputs_complete or not fixture_verified or not input_preflight_complete:
        return "incomplete"
    parsing_errors = data["results"]["parsing_errors"]
    if (
        not complete_checkov_coverage(coverage)
        or coverage["graph_resource_count"] != data["summary"]["resource_count"]
        or parsing_errors
        or loader_skips
    ):
        return "incomplete"
    failures = checkov_failures(data)
    expected_code = 1 if failures else 0
    if code != expected_code:
        return "incomplete"
    return "findings" if failures else "clean"


def kube_linter_rejection_messages(output: str) -> list[str]:
    return [
        line.strip()
        for line in output.splitlines()
        if re.search(
            r"failed-to-load-object|failed to (?:load|parse|decode)|"
            r"(?:error|failed) (?:while )?unmarshaling|invalid resource",
            line,
            re.IGNORECASE,
        )
    ]


def kube_linter_finding_count(output: str) -> int | None:
    match = re.search(r"found\s+(\d+)\s+lint errors?", output, re.IGNORECASE)
    if match:
        return int(match.group(1))
    if any(line.strip() == "No lint errors found!" for line in output.splitlines()):
        return 0
    return None


def relative_path(raw_path: str, base: Path) -> str:
    raw_path = raw_path.replace("/osac-manifests/", "")
    try:
        return str(Path(raw_path).resolve().relative_to(base.resolve()))
    except (OSError, ValueError):
        return raw_path


def finding_breakdown(output: str, manifests: Path) -> tuple[Counter[str], Counter[str]]:
    rules: Counter[str] = Counter()
    files: Counter[str] = Counter()
    for line in output.splitlines():
        marker = "(check: "
        if marker not in line:
            continue
        path = relative_path(line.split(":", 1)[0], manifests)
        check = line.split(marker, 1)[1].split(",", 1)[0]
        rules[check] += 1
        files[path] += 1
    return rules, files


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
        report.add(
            "Partial custom-resource schema coverage fixture", "incomplete", str(error), time.monotonic() - started
        )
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
    statuses[partial_name] = schemas_ready and check_partial_schema_coverage_fixture(
        kubeconform, scratch, cache, report
    )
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


BAD_WORKLOAD = """apiVersion: v1
kind: Pod
metadata:
  name: advisory-known-bad
spec:
  containers:
    - name: app
      image: nginx:latest
"""


def run_workload_fixtures(
    kube_linter: Path | None,
    checkov_engine: str | None,
    scratch: Path,
    report: Report,
) -> dict[str, bool]:
    statuses: dict[str, bool] = {}
    clean = write_fixture(scratch / "kube-linter-clean", "configmap.yaml", CLEAN_CONFIGMAP)
    bad = write_fixture(scratch / "kube-linter-bad", "pod.yaml", BAD_WORKLOAD)

    if kube_linter:
        started = time.monotonic()
        try:
            clean_result = run_command(
                [str(kube_linter), "lint", "--fail-on-invalid-resource", str(clean.parent)], timeout=120
            )
            bad_result = run_command(
                [str(kube_linter), "lint", "--fail-on-invalid-resource", str(bad.parent)], timeout=120
            )
            invalid = write_fixture(
                scratch / "kube-linter-invalid",
                "manifest.yaml",
                BAD_WORKLOAD + "  nodeSelector: 123\n",
            )
            invalid_result = run_command(
                [str(kube_linter), "lint", "--fail-on-invalid-resource", str(invalid.parent)], timeout=120
            )
            print_output("KubeLinter clean fixture", clean_result.stdout)
            print_output("KubeLinter known-bad fixture", bad_result.stdout)
            print_output("KubeLinter invalid-resource fixture", invalid_result.stdout)
            clean_verified = (
                clean_result.returncode == 0
                and kube_linter_finding_count(clean_result.stdout) == 0
                and not kube_linter_rejection_messages(clean_result.stdout)
                and bad_result.returncode != 0
                and (kube_linter_finding_count(bad_result.stdout) or 0) > 0
                and not kube_linter_rejection_messages(bad_result.stdout)
            )
            invalid_verified = (
                invalid_result.returncode != 0 and bool(kube_linter_rejection_messages(invalid_result.stdout))
            )
            statuses["kube-linter"] = clean_verified and invalid_verified
            report.add(
                "KubeLinter fixtures",
                "clean" if statuses["kube-linter"] else "incomplete",
                "clean, known-bad, and invalid-resource behavior verified"
                if statuses["kube-linter"] else "one or more KubeLinter fixture expectations failed",
                time.monotonic() - started,
            )
        except Exception as error:
            statuses["kube-linter"] = False
            report.add("KubeLinter fixtures", "incomplete", str(error), time.monotonic() - started)
    else:
        statuses["kube-linter"] = False
        report.add("KubeLinter fixtures", "incomplete", "pinned KubeLinter is unavailable")

    if checkov_engine:
        started = time.monotonic()
        try:
            def production_report_is_incomplete(
                fixture_name: str,
                manifests: Path,
                preflight_complete: bool,
                scan_result: tuple[int, dict[str, Any], dict[str, Any], list[str]],
            ) -> bool:
                fixture_report = Report(None)
                report_checkov(
                    checkov_engine,
                    manifests,
                    fixture_report,
                    inputs_complete=True,
                    input_preflight_complete=preflight_complete,
                    fixture_verified=True,
                    scan_result=scan_result,
                )
                state = fixture_report.items[-1]["state"] if fixture_report.items else "missing"
                print(f"{fixture_name} production report state: {state.upper()}")
                return state == "incomplete"

            clean_rc, clean_data, clean_coverage, clean_skips = run_checkov(checkov_engine, clean.parent)
            deployment = write_fixture(
                scratch / "checkov-deployment",
                "deployment.yaml",
                BAD_DEPLOYMENT.replace("not-an-integer", "1"),
            )
            bad_rc, bad_data, bad_coverage, bad_skips = run_checkov(checkov_engine, deployment.parent)
            mixed = write_fixture(
                scratch / "checkov-mixed",
                "configmaps.yaml",
                CLEAN_CONFIGMAP + "---\n" + CLEAN_CONFIGMAP.replace("advisory-clean-fixture", "'invalid#name'"),
            )
            write_fixture(mixed.parent, "rejected.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: [\n")
            _, mixed_data, mixed_coverage, _ = run_checkov(checkov_engine, mixed.parent)
            generated = write_fixture(
                scratch / "checkov-generated-name",
                "generated-configmap.yaml",
                CLEAN_CONFIGMAP
                + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n"
                "  generateName: advisory-generated-fixture-\n",
            )
            generated_rc, generated_data, generated_coverage, generated_skips = run_checkov(
                checkov_engine, generated.parent
            )
            generated_preflight_files, generated_preflight_issues = preflight_manifest_tree(generated.parent)
            duplicate = write_fixture(
                scratch / "checkov-duplicate-keys",
                "configmap.yaml",
                "apiVersion: v1\nkind: ConfigMap\nmetadata:\n"
                "  name: advisory-duplicate-first\n"
                "  name: advisory-duplicate-second\n"
                "  namespace: advisory-fixtures\ndata:\n  mode: clean\n",
            )
            duplicate_files, duplicate_issues = preflight_manifest_tree(duplicate.parent)
            duplicate_rc, duplicate_data, duplicate_coverage, duplicate_skips = run_checkov(
                checkov_engine, duplicate.parent
            )

            for title, data in (
                ("Checkov clean fixture", clean_data),
                ("Checkov Deployment findings fixture", bad_data),
                ("Checkov mixed-input fixture", mixed_data),
                ("Checkov graph-dropped input fixture", generated_data),
                ("Checkov duplicate-key input fixture", duplicate_data),
            ):
                print_output(title, json.dumps(data.get("summary", {}), indent=2))
            for title, coverage in (
                ("Checkov mixed-input coverage", mixed_coverage),
                ("Checkov graph-dropped input coverage", generated_coverage),
                ("Checkov duplicate-key input coverage", duplicate_coverage),
            ):
                print_output(title, json.dumps(coverage, indent=2))

            clean_verified = (
                clean_rc == 0
                and valid_checkov_report(clean_data)
                and not checkov_failures(clean_data)
                and not clean_skips
                and complete_checkov_coverage(clean_coverage)
                and clean_coverage["graph_resource_count"] == clean_data["summary"]["resource_count"]
            )
            bad_verified = (
                bad_rc == 1
                and valid_checkov_report(bad_data)
                and bool(checkov_failures(bad_data))
                and not bad_skips
                and complete_checkov_coverage(bad_coverage)
                and bad_coverage["graph_resource_count"] == bad_data["summary"]["resource_count"]
                and bad_data["summary"]["resource_count"] > bad_coverage["matched"] == 1
            )
            mixed_incomplete = (
                valid_checkov_report(mixed_data)
                and mixed_coverage["matched"] == 1
                and len(mixed_coverage["missing"]) == 1
                and bool(mixed_coverage["rejected"])
                and not complete_checkov_coverage(mixed_coverage)
            )
            graph_drop_incomplete = (
                generated_rc == 0
                and not generated_skips
                and valid_checkov_report(generated_data)
                and not checkov_failures(generated_data)
                and generated_data["summary"]["resource_count"] == generated_coverage["graph_resource_count"] == 1
                and generated_coverage["expected"] == generated_coverage["matched"] == 2
                and generated_coverage["graph_expected"] == 2
                and generated_coverage["graph_matched"] == 1
                and len(generated_coverage["graph_missing"]) == 1
                and not complete_checkov_coverage(generated_coverage)
            )
            generated_preflight_complete = generated_preflight_files > 0 and not generated_preflight_issues
            graph_drop_report_incomplete = generated_preflight_complete and production_report_is_incomplete(
                "Checkov graph-dropped input",
                generated.parent,
                generated_preflight_complete,
                (generated_rc, generated_data, generated_coverage, generated_skips),
            )
            duplicate_collapsed_cleanly = (
                duplicate_rc == 0
                and not duplicate_skips
                and valid_checkov_report(duplicate_data)
                and not checkov_failures(duplicate_data)
                and not duplicate_data["results"]["parsing_errors"]
                and complete_checkov_coverage(duplicate_coverage)
                and duplicate_coverage["graph_resource_count"] == duplicate_data["summary"]["resource_count"]
            )
            duplicate_preflight_rejected = duplicate_files == 1 and any(
                "duplicate YAML key 'name'" in issue for issue in duplicate_issues
            )
            duplicate_preflight_complete = duplicate_files > 0 and not duplicate_issues
            duplicate_report_incomplete = production_report_is_incomplete(
                "Checkov duplicate-key input",
                duplicate.parent,
                duplicate_preflight_complete,
                (duplicate_rc, duplicate_data, duplicate_coverage, duplicate_skips),
            )
            duplicate_verified = (
                duplicate_preflight_rejected
                and duplicate_collapsed_cleanly
                and not duplicate_preflight_complete
                and duplicate_report_incomplete
            )
            statuses["checkov"] = (
                clean_verified and bad_verified and mixed_incomplete and graph_drop_incomplete
                and graph_drop_report_incomplete
            )
            statuses["checkov duplicate-key preflight"] = duplicate_verified
            report.add(
                "Checkov fixtures",
                "clean" if statuses["checkov"] else "incomplete",
                "clean, findings, rejected-input, and graph-dropped coverage reached the expected "
                "production report states"
                if statuses["checkov"] else "one or more Checkov coverage/report fixture expectations failed",
                time.monotonic() - started,
            )
            report.add(
                "Checkov duplicate-key preflight fixture",
                "clean" if duplicate_verified else "incomplete",
                "the production comparator reported INCOMPLETE from the real preflight result while Checkov returned "
                "an otherwise-clean scan"
                if duplicate_verified else "duplicate-key fixture did not prove incomplete status",
                time.monotonic() - started,
            )
        except Exception as error:
            statuses["checkov"] = False
            statuses["checkov duplicate-key preflight"] = False
            report.add("Checkov fixtures", "incomplete", str(error), time.monotonic() - started)
            report.add("Checkov duplicate-key preflight fixture", "incomplete", str(error), time.monotonic() - started)
    else:
        statuses["checkov"] = False
        statuses["checkov duplicate-key preflight"] = False
        report.add("Checkov fixtures", "incomplete", "pinned Checkov image is unavailable")
        report.add("Checkov duplicate-key preflight fixture", "incomplete", "pinned Checkov image is unavailable")
    return statuses


def render_chart(
    helm: str,
    chart: Path,
    name: str,
    destination: Path,
    values: Path | None = None,
) -> bool:
    command = [helm, "template", name, str(chart)]
    if values:
        command.extend(["--values", str(values)])
    try:
        process = run_command(command, cwd=ROOT, timeout=300, merge_stderr=False)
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


def render_installer(helm: str, manifest_root: Path, jobs: dict[str, Any]) -> bool:
    destination = manifest_root / "installer"
    destination.mkdir(parents=True, exist_ok=True)
    steps = {step.get("name"): step for step in jobs["helm-lint-installer"]["steps"]}
    # Run the existing Helm steps with their values and flags intact. Capture
    # each render on its own so shell messages and Helm stderr stay in the log.
    capture = dedent("""\
        advisory_helm="$1"
        advisory_destination="$2"
        unset profile f
        render_status=0
        helm() {
          local name
          if [[ -n "${profile:-}" ]]; then
            name="profile-${profile}-$2"
          else
            local values_file="${f##*/}"
            name="installer-ci-${values_file%-values.yaml}"
          fi
          local output="$advisory_destination/$name.yaml"
          local temporary
          temporary="$(mktemp "$output.XXXXXX.tmp")" || return 1
          if "$advisory_helm" "$@" > "$temporary" && [[ -s "$temporary" ]] && mv -- "$temporary" "$output"; then
            echo "[OK] $name"
          else
            echo "[FAILED] $name" >&2
            rm -f -- "$temporary"
            render_status=1
          fi
        }
    """)

    successful = True
    for name, pattern in (
        ("Template with CI values", "installer-ci-*.yaml"),
        ("Template with environment values", "profile-*.yaml"),
    ):
        try:
            step = steps[name]
            with subprocess.Popen(
                ["bash", "-s", "--", helm, str(destination)],
                cwd=ROOT / step["working-directory"],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
                start_new_session=True,
            ) as process:
                try:
                    output, _ = process.communicate(
                        f'{capture}\n{step["run"]}\nexit "$render_status"\n', timeout=600
                    )
                except subprocess.TimeoutExpired:
                    # Bash starts Helm children that can outlive the shell.
                    with suppress(ProcessLookupError):
                        os.killpg(process.pid, signal.SIGKILL)
                    process.communicate()
                    raise
        except (KeyError, OSError, subprocess.TimeoutExpired) as error:
            print(f"{name} did not complete: {error}", flush=True)
            successful = False
            continue
        print_output(name, output)
        if process.returncode or not any(destination.glob(pattern)):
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


def report_kube_linter(
    binary: Path,
    manifests: Path,
    report: Report,
    inputs_complete: bool,
    input_preflight_complete: bool,
    fixture_verified: bool,
) -> None:
    started = time.monotonic()
    try:
        process = run_command(
            [str(binary), "lint", "--fail-on-invalid-resource", str(manifests)], timeout=900
        )
        print_output("KubeLinter findings", process.stdout)
        rules, files = finding_breakdown(process.stdout, manifests)
        input_files, input_objects = count_manifest_objects(manifests)
        for check, count in sorted(rules.items()):
            print(f"KubeLinter rule {check}: {count}")
        for filename, count in sorted(files.items()):
            print(f"KubeLinter file {filename}: {count}")
        count = kube_linter_finding_count(process.stdout)
        rejections = kube_linter_rejection_messages(process.stdout)
        for message in rejections:
            print(f"KubeLinter rejected/parse diagnostic: {message}")
        print(f"KubeLinter: input coverage: {input_objects} Kubernetes object(s) in {input_files} file(s)")
        if not input_files or not input_objects:
            state, detail = "incomplete", "no rendered Kubernetes objects were supplied to KubeLinter"
        elif not input_preflight_complete:
            state, detail = "incomplete", "shared preflight rejected malformed or duplicate-key component YAML"
        elif rejections:
            state, detail = "incomplete", f"{len(rejections)} load/rejection diagnostic(s)"
        elif count is None:
            state, detail = "incomplete", f"KubeLinter exited {process.returncode} without a recognized summary"
        elif process.returncode != (1 if count else 0):
            state, detail = "incomplete", f"KubeLinter exited {process.returncode} after reporting {count} finding(s)"
        else:
            state = "findings" if count else "clean"
            detail = f"{count} finding(s) in {input_objects} object(s) across {input_files} file(s)"
        if not inputs_complete or not fixture_verified:
            state = "incomplete"
            reasons = []
            if not inputs_complete:
                reasons.append("one or more expected component renders are missing")
            if not fixture_verified:
                reasons.append("the KubeLinter fixture did not verify behavior")
            detail = f"PARTIAL/UNVERIFIED; observed result: {detail}; " + "; ".join(reasons)
        report.add("KubeLinter", state, detail, time.monotonic() - started)
    except Exception as error:
        report.add("KubeLinter", "incomplete", str(error), time.monotonic() - started)


def report_checkov(
    engine: str,
    manifests: Path,
    report: Report,
    inputs_complete: bool,
    input_preflight_complete: bool,
    fixture_verified: bool,
    scan_result: tuple[int, dict[str, Any], dict[str, Any], list[str]] | None = None,
) -> None:
    started = time.monotonic()
    try:
        code, data, coverage, loader_skips = scan_result or run_checkov(engine, manifests)
        failures = checkov_failures(data)
        print(f"--- Checkov findings ({len(failures)}) ---")
        for item in failures:
            filename = relative_path(str(item.get("file_path", "unknown")), manifests)
            print(
                f"Checkov: {filename}: {item.get('check_id', 'unknown')}: "
                f"{item.get('check_name', 'unnamed check')} ({item.get('resource', 'unknown resource')})"
            )
        checks = Counter(str(item.get("check_id", "unknown")) for item in failures)
        files = Counter(relative_path(str(item.get("file_path", "unknown")), manifests) for item in failures)
        for check, count in sorted(checks.items()):
            print(f"Checkov rule {check}: {count}")
        for filename, count in sorted(files.items()):
            print(f"Checkov file {filename}: {count}")
        print_output("Checkov original manifest coverage", json.dumps(coverage, indent=2))
        state = checkov_scan_state(
            code,
            data,
            coverage,
            loader_skips,
            inputs_complete,
            fixture_verified,
            input_preflight_complete,
        )
        if not valid_checkov_report(data):
            detail = "Checkov did not produce a consistent Kubernetes results and coverage report"
        else:
            parsing_errors = data["results"]["parsing_errors"]
            for error in parsing_errors:
                print(f"Checkov parsing error: {error}")
            detail = (
                f"{len(failures)} finding(s) across {len(files)} file(s); "
                f"{coverage['matched']} of {coverage['expected']} readable input manifest(s) matched; "
                f"{coverage['graph_matched']} of {coverage['graph_expected']} source resource(s) survived "
                "Checkov graph filtering; "
                f"{data['summary']['resource_count']} graph resource(s) in Checkov's report and "
                f"{coverage['graph_resource_count']} in the coverage graph; "
                f"{len(coverage['missing'])} missing, {len(coverage['unexpected'])} unexpected, "
                f"{len(coverage['rejected'])} rejected input file(s), "
                f"{len(coverage['graph_missing'])} missing after graph filtering, "
                f"{len(coverage['unsupported'])} unsupported input(s); "
                f"{len(parsing_errors)} parsing error(s), {len(loader_skips)} Kubernetes loader skip warning(s)"
            )
            if not input_preflight_complete:
                detail += "; shared preflight rejected malformed or duplicate-key component YAML"
            if coverage["graph_resource_count"] != data["summary"]["resource_count"]:
                detail += "; Checkov report resource count did not match graph coverage"
            if not inputs_complete or not fixture_verified:
                detail += "; one or more renders or scanner fixtures are incomplete"
            if state == "incomplete" and code not in {0, 1}:
                detail += f"; Checkov exited unexpectedly with status {code}"
        report.add("Checkov comparator", state, detail, time.monotonic() - started)
    except Exception as error:
        report.add("Checkov comparator", "incomplete", str(error), time.monotonic() - started)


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
    kube_linter: Path | None,
    checkov_engine: str | None,
    scratch: Path,
    cache: Path,
    report: Report,
    fixture_status: dict[str, bool],
    workload_fixture_status: dict[str, bool],
) -> None:
    if not helm:
        report.add("Helm render", "incomplete", "Helm is not available on PATH")
        report.add("Kubeconform", "incomplete", "no chart renders were produced")
        report.add("KubeLinter", "incomplete", "no component renders were produced")
        report.add("Checkov comparator", "incomplete", "no component renders were produced")
        return

    started = time.monotonic()
    manifests = scratch / "rendered"
    component_manifests = manifests / "components"
    component_renders_ok = check_ui_chart(helm, component_manifests, report)
    workflow = yaml.safe_load((ROOT / ".github/workflows/helm-lint.yaml").read_text(encoding="utf-8"))
    jobs = workflow["jobs"]
    try:
        charts = component_charts(jobs, scratch)
    except (KeyError, OSError, RuntimeError, StopIteration, ValueError, subprocess.TimeoutExpired) as error:
        report.add("Helm chart selection", "incomplete", str(error))
        charts = []
        component_renders_ok = False
    renders_ok = component_renders_ok

    for chart in charts:
        component = chart["component"]
        chart_name = chart["chart"]
        values_filename = chart.get("values-file")
        chart_dir = ROOT / component / "charts" / chart_name
        values = chart_dir / values_filename if values_filename else None
        slug = f"{component.replace('/', '-')}-{chart_name}"
        rendered = render_chart(helm, chart_dir, slug, component_manifests / f"{slug}.yaml", values)
        print(f"[{'OK' if rendered else 'FAILED'}] {component}/charts/{chart_name}", flush=True)
        component_renders_ok = component_renders_ok and rendered
        renders_ok = renders_ok and rendered

    installer_ok = render_installer(helm, manifests, jobs)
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
    component_preflight_files, component_preflight_issues = preflight_manifest_tree(component_manifests)
    for issue in component_preflight_issues:
        print(f"Rendered component YAML preflight: {issue}", flush=True)
    component_preflight_complete = component_preflight_files > 0 and not component_preflight_issues
    report.add(
        "Rendered component YAML preflight",
        "clean" if component_preflight_complete else "incomplete",
        f"checked {component_preflight_files} YAML/JSON file(s); "
        f"{len(component_preflight_issues)} malformed or duplicate-key issue(s)",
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

    if kube_linter:
        report_kube_linter(
            kube_linter,
            component_manifests,
            report,
            component_renders_ok,
            component_preflight_complete,
            workload_fixture_status.get("kube-linter", False),
        )
    else:
        report.add("KubeLinter", "incomplete", "pinned KubeLinter is unavailable or component renders are missing")

    if checkov_engine:
        report_checkov(
            checkov_engine,
            component_manifests,
            report,
            component_renders_ok,
            component_preflight_complete,
            workload_fixture_status.get("checkov", False)
            and workload_fixture_status.get("checkov duplicate-key preflight", False),
        )
    else:
        report.add(
            "Checkov comparator", "incomplete", "pinned Checkov image is unavailable or component renders are missing"
        )


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--self-test-only",
        action="store_true",
        help="run clean and known-bad fixtures without rendering repository charts",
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
            kube_linter, checkov_engine = install_workload_tools(cache, report)
            openshift_schema = prepare_openshift_schemas(cache, report)
            schemas_ready = verify_schema_assets(report)
            fixture_status = run_fixtures(
                helm, kubeconform, openshift_schema, scratch / "tests", cache / "schema-cache", report, schemas_ready
            )
            workload_fixture_status = run_workload_fixtures(
                kube_linter, checkov_engine, scratch / "workload-fixtures", report
            )
            if not args.self_test_only:
                render_and_validate(
                    helm,
                    kubeconform,
                    openshift_schema,
                    kube_linter,
                    checkov_engine,
                    scratch,
                    cache,
                    report,
                    fixture_status,
                    workload_fixture_status,
                )
    except Exception as error:
        report.add("Advisory Helm/schema runner", "incomplete", f"unexpected runner failure: {error}")
    report.write_summary()
    return 0


if __name__ == "__main__":
    sys.exit(main())
