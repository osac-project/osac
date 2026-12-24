#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["jsonschema==4.23.0", "pyyaml==6.0.2"]
# ///
"""Offline Helm render checks for the install preflight work.

Everything here runs `helm template` with no cluster. Checks that need a live
API server live in test-preflight-kind.py; test-preflight-harness.py checks
that suite's harness with mocks.

Run: uv run --script scripts/test-preflight-render.py
"""

from __future__ import annotations

import json
import os
import pathlib
import re
import subprocess
import tarfile
import tempfile

import jsonschema
import yaml

from _render import hook_weight, select_one

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
CHART = INSTALLER / "charts/osac"
CSI_CHART = INSTALLER.parent / "osac-csi-driver/charts/csi-driver"

# Hook Jobs of the osac release. Rendering needs the feature flags below, the
# same ones test-fulfillment-trust-render.py uses to bring every hook in.
OSAC_HOOK_JOBS = {
    "osac-db-init",
    "osac-publish-templates",
    "fulfillment-create-hub",
    "create-network-class",
    "register-local-storage",
    "seed-cluster-versions",
    "osac-aap-bootstrap",
    "osac-aap-create-token",
}
# Replaced by the render-time preflight engine; it must not come back.
RETIRED_HOOK_JOBS = {"osac-pre-install-validate"}
# Both Jobs must end before Helm's own 40m --timeout from the install guide.
CSI_DEADLINES = {
    "csi-driver-fulfillment-trust-bootstrap": 1800,
    "csi-driver-fulfillment-trust-cleanup": 600,
}
HELM_WAIT_SECONDS = 40 * 60
CATALOG = CHART / "files/preflight/catalog.yaml"
SCHEMA = CHART / "files/preflight/report.schema.json"
ENGINE = CHART / "templates/preflight/_engine.tpl"


def helm_template(*args: str) -> list[str]:
    manifest = subprocess.run(
        ["helm", "template", *args], check=True, capture_output=True, text=True
    ).stdout
    return [doc for doc in manifest.split("\n---\n") if doc.strip()]


def render_osac(*extra: str, values: str = "ci/default-values.yaml") -> list[str]:
    return helm_template(
        "osac",
        str(CHART),
        "--values",
        str(CHART / values),
        "--set",
        "global.osacDeploymentId=ci/osac",
        "--set-string",
        "global.clusterDomain=example.com",
        "--set",
        "lvms.enabled=true",
        "--set",
        "hubAccess.enabled=true",
        "--set",
        "clusterVersions.enabled=true",
        "--set",
        "aap.instanceGroups.publishTemplates.enabled=true",
        *extra,
    )


def render_csi() -> list[str]:
    return helm_template(
        "csi-driver",
        str(CSI_CHART),
        "--set",
        "namespace=osac-csi",
        "--set",
        "global.fulfillmentTrust.enabled=true",
        "--set",
        "global.fulfillmentTrust.clusterOrderUID=ci-order",
        "--set",
        "global.fulfillmentTrust.tenant=ci-tenant",
        "--set",
        "global.fulfillmentTrust.admission.image.tag=v0.0.0-ci",
        "--set",
        "controller.fulfillment.configMap.name=osac-csi-fulfillment-config",
        "--set",
        "controller.fulfillment.credentials.secretName=osac-csi-driver-credentials",
        "--set",
        "controller.fulfillment.allowStub=false",
    )


def seed_hook_command(*extra: str, values: str = "../../values/dev/instance.yaml") -> str:
    """Return the rendered seed-cluster-versions shell command."""
    docs = render_osac(
        "--set", "service.internalHostname=fulfillment-internal-api.test",
        "--set", "service.externalHostname=fulfillment.test",
        "--set", "service.mcp.externalHostname=mcp.osac.localhost",
        values=values,
        *extra,
    )
    job = select_one(
        docs,
        lambda doc: "name: seed-cluster-versions" in doc,
        "seed-cluster-versions Job",
    )
    parsed = yaml.safe_load(job)
    commands = parsed["spec"]["template"]["spec"]["containers"][0]["command"]
    return next(command for command in commands if "get_fulfillment_access_token" in command)


def write_mock_curl(directory: pathlib.Path) -> pathlib.Path:
    """Write a curl double that models fresh and upgrade ClusterVersion states."""
    path = directory / "curl"
    path.write_text(
        """#!/usr/bin/env python3
import json
import os
import sys

args = sys.argv[1:]
method = "GET"
if "-X" in args:
    method = args[args.index("-X") + 1].upper()
elif "--request" in args:
    method = args[args.index("--request") + 1].upper()

url = next(arg for arg in args if arg.startswith("http"))
payload = None
if "--data-binary" in args:
    payload = json.loads(args[args.index("--data-binary") + 1])
elif "-d" in args:
    payload = json.loads(args[args.index("-d") + 1])

output = None
if "-o" in args:
    output = args[args.index("-o") + 1]

headers = []
for index, arg in enumerate(args):
    if arg in ("-H", "--header"):
        headers.append(args[index + 1])

state = os.environ["SEED_TEST_STATE"]
status = 200
body = {}
if "/protocol/openid-connect/token" in url:
    body = {"access_token": "test-token"}
elif url.endswith("/disk_images"):
    if state == "fresh":
        body = {"id": "disk-1"}
    else:
        status = 409
        body = {"code": 6}
elif url.endswith("/cluster_versions"):
    if method == "POST":
        if state == "fresh":
            body = {"id": "cv-1"}
        else:
            status = 409
            body = {"code": 6}
    elif method == "GET":
        if state == "lookup_empty":
            body = {"items": []}
        else:
            item = {
                "id": "cv-1",
                "metadata": {"name": "4-22-0", "version": 7},
                "spec": {
                    "enabled": True,
                    "is_default": True,
                    "state": "CLUSTER_VERSION_STATE_ACTIVE",
                    "version": "4.22.0",
                    "image": "quay.io/openshift-release-dev/ocp-release:4.22.0-multi",
                },
            }
            if state == "valid":
                item["spec"]["disk_image"] = {"id": "disk-1", "name": "rhcos-4-22"}
            elif state == "disabled":
                item["spec"]["enabled"] = False
            elif state == "obsolete":
                item["spec"]["state"] = "CLUSTER_VERSION_STATE_OBSOLETE"
            body = {"items": [item]}
elif "/cluster_versions/" in url and method == "PATCH":
    if state == "patch_fail":
        status = 500
        body = {"code": 13}
    else:
        body = {"id": "cv-1"}

if url.startswith("https://fulfillment-internal-api:8001/api/private/v1/") and not any(
    header == "Authorization: Bearer test-token" for header in headers
):
    status = 401
    body = {"code": 16}

with open(os.environ["SEED_TEST_CALLS"], "a") as stream:
    stream.write(json.dumps({"method": method, "payload": payload, "url": url}) + chr(10))

if output:
    with open(output, "w") as stream:
        json.dump(body, stream)

if "-w" in args:
    print(status, end="")
else:
    print(json.dumps(body))
""",
        encoding="utf-8",
    )
    path.chmod(0o755)
    return path


def run_seed_hook(state: str) -> tuple[subprocess.CompletedProcess[str], list[dict[str, object]]]:
    """Run the rendered seed hook against the mock Fulfillment API."""
    with tempfile.TemporaryDirectory() as temporary:
        directory = pathlib.Path(temporary)
        write_mock_curl(directory)
        secret = directory / "client-secret"
        secret.write_text("test-secret", encoding="utf-8")
        calls = directory / "calls.jsonl"
        calls.write_text("", encoding="utf-8")
        command = seed_hook_command().replace(
            "/tmp/seed-response.json", str(directory / "seed-response.json")
        )
        env = {
            **os.environ,
            "PATH": f"{directory}:{os.environ['PATH']}",
            "SEED_TEST_CALLS": str(calls),
            "SEED_TEST_STATE": state,
            "FULFILLMENT_ISSUER_URL": "https://keycloak.example.com/realms/osac",
            "FULFILLMENT_CLIENT_ID": "test-client",
            "FULFILLMENT_CLIENT_SECRET_FILE": str(secret),
        }
        result = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", command],
            env=env,
            capture_output=True,
            text=True,
            timeout=10,
        )
        logged_calls = [json.loads(line) for line in calls.read_text(encoding="utf-8").splitlines()]
        return result, logged_calls


def check_cluster_version_upgrade() -> None:
    """Seeding must repair only a missing DiskImage on upgrade."""
    result, calls = run_seed_hook("fresh")
    assert result.returncode == 0, result.stderr
    methods = [(call["method"], call["url"]) for call in calls]
    assert ("POST", "https://fulfillment-internal-api:8001/api/private/v1/disk_images") in methods
    assert ("POST", "https://fulfillment-internal-api:8001/api/private/v1/cluster_versions") in methods
    assert not any(call["method"] == "PATCH" for call in calls)

    result, calls = run_seed_hook("missing")
    assert result.returncode == 0, result.stderr
    patches = [call for call in calls if call["method"] == "PATCH"]
    assert len(patches) == 1, calls
    assert patches[0]["url"].startswith(
        "https://fulfillment-internal-api:8001/api/private/v1/cluster_versions/cv-1?"
    ), patches[0]
    assert "update_mask=spec.disk_image" in patches[0]["url"], patches[0]
    assert "lock=true" in patches[0]["url"], patches[0]
    assert patches[0]["payload"] == {
        "id": "cv-1",
        "metadata": {"version": 7},
        "spec": {"disk_image": {"name": "rhcos-4-22", "shared": True}},
    }, patches[0]

    result, calls = run_seed_hook("valid")
    assert result.returncode == 0, result.stderr
    assert not any(call["method"] == "PATCH" for call in calls)

    for state in ("disabled", "obsolete", "lookup_empty", "patch_fail"):
        result, calls = run_seed_hook(state)
        assert result.returncode != 0, f"{state}: expected failure"
        if state != "patch_fail":
            assert not any(call["method"] == "PATCH" for call in calls), state


def hook_jobs(docs: list[str]) -> dict[str, str]:
    """Return the rendered Job documents that are Helm hooks, by name."""
    jobs = {}
    for doc in docs:
        if not re.search(r"(?m)^kind: Job$", doc):
            continue
        if not re.search(r'(?m)^    "helm\.sh/hook": ', doc):
            continue
        name = re.search(r"(?m)^  name: (\S+)$", doc)
        assert name, f"hook Job without a name:\n{doc}"
        jobs[name.group(1).strip('"')] = doc
    return jobs


def has_log_policy(job: str) -> bool:
    return bool(
        re.search(r'(?m)^    "helm\.sh/hook-output-log-policy": hook-failed$', job)
    )


def check_profile_cluster_versions() -> None:
    """Each rollout profile seeds exactly the supported 4.22 ClusterVersion."""
    for profile in ("dev/instance.yaml", "caas-ci/instance.yaml", "full-ci/instance.yaml"):
        values = yaml.safe_load((INSTALLER / "values" / profile).read_text(encoding="utf-8"))
        assert values["clusterVersions"]["enabled"] is True, profile
        versions = values["clusterVersions"]["versions"]
        assert len(versions) == 1, f"{profile}: expected one ClusterVersion, got {len(versions)}"
        version = versions[0]
        assert version["version"] == "4.22.0", profile
        assert version["default"] is True, profile
        assert version["image"] == (
            "quay.io/openshift-release-dev/ocp-release:4.22.0-multi"
        ), profile
        disk_image = version["diskImage"]
        assert disk_image["name"] == "rhcos-4-22", profile
        assert disk_image["sourceType"] == "SOURCE_TYPE_HTTP_URL", profile
        assert disk_image["sourceRef"] == (
            "https://quay.io/v2/osac-project/rhcos/blobs/"
            "sha256:40897bbf43c79cabaf2b44c6b4f8aa5042aa7ded13c1972abe107ffc57dcff73"
        ), profile
        assert disk_image["sha256Digest"] == (
            "40897bbf43c79cabaf2b44c6b4f8aa5042aa7ded13c1972abe107ffc57dcff73"
        ), profile


def check_non_default_version_without_disk_image() -> None:
    """A non-default ClusterVersion may omit a DiskImage and still render."""
    with tempfile.TemporaryDirectory() as temporary:
        values = pathlib.Path(temporary) / "no-disk-image.yaml"
        values.write_text(
            """clusterVersions:
  enabled: true
  versions:
  - version: "4.21.0"
    image: "quay.io/openshift-release-dev/ocp-release:4.21.0-multi"
""",
            encoding="utf-8",
        )
        command = seed_hook_command("--values", str(values))
        assert "create_resource cluster_versions" in command
        assert "upsert_cluster_version \\" not in command


def check_cluster_version_hook_gating() -> None:
    """ClusterVersion seeding requires both CaaS and the seed flag."""
    cases = [
        (True, True, True),
        (False, True, False),
        (True, False, False),
        (False, False, False),
    ]
    for caas_enabled, seed_enabled, expected in cases:
        extra: list[str] = []
        if not caas_enabled:
            extra.extend(("--set", "global.services.caas.enabled=false"))
        if not seed_enabled:
            extra.extend(("--set", "clusterVersions.enabled=false"))

        jobs = hook_jobs(render_osac(*extra))
        assert ("seed-cluster-versions" in jobs) is expected, (
            f"caas={caas_enabled}, seed={seed_enabled}: unexpected seed-cluster-versions render"
        )
        assert "osac-publish-templates" in jobs, (
            f"caas={caas_enabled}, seed={seed_enabled}: publishing hook disappeared"
        )
        if expected:
            assert hook_weight(jobs["seed-cluster-versions"], "seed-cluster-versions") < hook_weight(
                jobs["osac-publish-templates"], "osac-publish-templates"
            ), "seed-cluster-versions must run before osac-publish-templates"

    disabled_publishing = hook_jobs(
        render_osac("--set", "aap.instanceGroups.publishTemplates.enabled=false")
    )
    assert "seed-cluster-versions" in disabled_publishing, (
        "seed-cluster-versions must not depend on template publishing"
    )
    assert "osac-publish-templates" not in disabled_publishing, (
        "osac-publish-templates must be disabled by publishTemplates.enabled=false"
    )


def check_hook_log_policy() -> None:
    """A failed hook must print its pod log; Helm only does so with the policy."""
    osac = hook_jobs(render_osac())
    missing = OSAC_HOOK_JOBS - osac.keys()
    assert not missing, f"expected hook Jobs not rendered: {sorted(missing)}"
    assert not RETIRED_HOOK_JOBS & osac.keys(), "shell pre-install hook is rendered again"
    for name, job in osac.items():
        assert has_log_policy(job), f"{name}: missing hook-output-log-policy: hook-failed"

    csi = hook_jobs(render_csi())
    assert csi.keys() == CSI_DEADLINES.keys(), f"unexpected CSI hook Jobs: {sorted(csi)}"
    for name, job in csi.items():
        assert has_log_policy(job), f"{name}: missing hook-output-log-policy: hook-failed"


def check_csi_hook_deadlines() -> None:
    """A stuck CSI hook must fail on its own before Helm's --timeout expires."""
    for name, job in hook_jobs(render_csi()).items():
        match = re.search(r"(?m)^  activeDeadlineSeconds: (\d+)$", job)
        assert match, f"{name}: no activeDeadlineSeconds"
        deadline = int(match.group(1))
        assert deadline == CSI_DEADLINES[name], f"{name}: deadline {deadline}"
        assert deadline < HELM_WAIT_SECONDS, f"{name}: deadline not below Helm's wait"


def offline_report(*extra: str, values: str = "ci/default-values.yaml") -> dict:
    """The report ConfigMap of an offline render, parsed."""
    for doc in render_osac(*extra, values=values):
        parsed = yaml.safe_load(doc)
        if parsed and parsed["kind"] == "ConfigMap" and parsed["metadata"]["name"].endswith("-preflight-report"):
            return json.loads(parsed["data"]["render.json"])
    raise AssertionError("no preflight report ConfigMap rendered")


def check_report_schema() -> None:
    """The report validates against the published schema, offline and with checks skipped."""
    schema = json.loads(SCHEMA.read_text(encoding="utf-8"))
    jsonschema.Draft202012Validator.check_schema(schema)
    validator = jsonschema.Draft202012Validator(schema, format_checker=jsonschema.FormatChecker())
    for extra in ((), ("--set", "validation.enabled=false"), ("--set", "preflight.mode=strict")):
        validator.validate(offline_report(*extra))
    for values in sorted(p.name for p in (CHART / "ci").glob("*-values.yaml")):
        validator.validate(offline_report(values=f"ci/{values}"))


def check_offline_never_blocks() -> None:
    """A render with no cluster access must not block: helm template and GitOps keep working."""
    report = offline_report()
    assert report["summary"]["blocking"] == 0, report["summary"]
    assert report["kubeVersion"] is None, "an offline render must not invent a Kubernetes version"
    assert report["generatedAt"].endswith("Z"), report["generatedAt"]
    for result in report["results"]:
        assert result["status"] in ("unknown", "skipped"), (result["id"], result["status"])


def check_catalog_matches_engine_and_schema() -> None:
    """Every catalog entry has a handler, valid references and values the schema allows."""
    catalog = yaml.safe_load(CATALOG.read_text(encoding="utf-8"))
    schema = json.loads(SCHEMA.read_text(encoding="utf-8"))
    result = schema["$defs"]["result"]["properties"]
    ids = [c["id"] for c in catalog]
    assert len(ids) == len(set(ids)), "duplicate check id"
    engine = ENGINE.read_text(encoding="utf-8")
    for check in catalog:
        assert f'define "osac.preflight.kind.{check["kind"]}"' in engine, f'{check["id"]}: no handler for {check["kind"]}'
        assert check["severity"] in result["severity"]["enum"], check["id"]
        assert check.get("severityUpgrade", check["severity"]) in result["severity"]["enum"], check["id"]
        assert check["category"] in result["category"]["enum"], check["id"]
        assert set(check["requiredFor"]) <= set(result["requiredFor"]["items"]["enum"]), check["id"]
        assert set(check.get("dependsOn", [])) <= set(ids), f'{check["id"]}: dependsOn names an unknown check'
        for field in ("title", "remediation", "docsURL"):
            assert check.get(field), f'{check["id"]}: missing {field}'
    offline = {r["id"] for r in offline_report()["results"]}
    assert offline == set(ids), f"report ids differ from the catalog: {offline ^ set(ids)}"


def check_values_are_closed() -> None:
    """preflight.* values are constrained by the chart schema, as the installer rules require."""
    for bad in ("preflight.mode=bogus", "preflight.skip.cert-issuer-ready=", "preflight.unknown=1"):
        proc = subprocess.run(
            ["helm", "template", "osac", str(CHART), "--values", str(CHART / "ci/default-values.yaml"), "--set", bad],
            capture_output=True,
            text=True,
        )
        assert proc.returncode != 0, f"{bad} was accepted"
        assert "values don't meet the specifications of the schema" in proc.stderr, (bad, proc.stderr)


PACKAGED = (
    "osac/files/preflight/catalog.yaml",
    "osac/files/preflight/report.schema.json",
    "osac/templates/preflight/_engine.tpl",
    "osac/templates/preflight/report.yaml",
)


def check_chart_archive_carries_the_preflight() -> None:
    """Clients install the packaged chart. A packaging rule must not drop the gate, and tests must not ship."""
    with tempfile.TemporaryDirectory() as out:
        subprocess.run(["helm", "package", str(CHART), "-d", out], check=True, capture_output=True, text=True)
        archive = next(pathlib.Path(out).glob("osac-*.tgz"))
        with tarfile.open(archive) as tar:
            names = tar.getnames()
        missing = [f for f in PACKAGED if f not in names]
        assert not missing, f"missing from the chart archive: {missing}"
        shipped = [n for n in names if n.startswith("osac/tests/")]
        assert not shipped, f"unit tests are packaged: {shipped[:3]}"
        manifest = subprocess.run(
            ["helm", "template", "osac", str(archive), "--values", str(CHART / "ci/default-values.yaml"),
             "-s", "templates/preflight/report.yaml"],
            check=True, capture_output=True, text=True,
        ).stdout
        assert "render.json" in manifest, "the archive renders no preflight report"


if __name__ == "__main__":
    check_hook_log_policy()
    check_cluster_version_hook_gating()
    check_profile_cluster_versions()
    check_non_default_version_without_disk_image()
    check_cluster_version_upgrade()
    check_csi_hook_deadlines()
    check_report_schema()
    check_offline_never_blocks()
    check_catalog_matches_engine_and_schema()
    check_values_are_closed()
    check_chart_archive_carries_the_preflight()
    print("Preflight render checks passed.")
