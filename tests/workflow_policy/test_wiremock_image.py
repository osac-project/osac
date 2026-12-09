"""Contracts for WireMock image resolution and trusted publication."""

import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
from urllib.error import HTTPError, URLError

import pytest
import yaml
from _workflow_selector import evaluate_selector

ROOT = Path(__file__).resolve().parents[2]
SOURCE = ROOT / "bare-metal-fulfillment-operator/test/wiremock/image.py"
RECIPE = ROOT / "bare-metal-fulfillment-operator/Containerfile.wiremock"
WORKFLOWS = ROOT / ".github/workflows"
KEY = "a" * 64
SHA = "b" * 40
MANIFEST = b'{"schemaVersion":2,"config":{"digest":"sha256:' + b"c" * 64 + b'"},"layers":[]}'
DIGEST = "sha256:" + hashlib.sha256(MANIFEST).hexdigest()
MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"


@pytest.fixture
def resolver():
    spec = importlib.util.spec_from_file_location("wiremock_image", SOURCE)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class Response(io.BytesIO):
    def __init__(self, body, headers=None):
        super().__init__(body)
        self.headers = headers or {}


def stub_registry(monkeypatch, resolver, manifest):
    def urlopen(url, *, timeout):
        if "auth?" in url.full_url:
            return Response(b'{"token":"test-token"}')
        assert url.full_url == f"https://quay.io/v2/osac-project/wiremock/manifests/{KEY}"
        assert url.get_header("Authorization") == "Bearer test-token"
        if isinstance(manifest, Exception):
            raise manifest
        return manifest

    monkeypatch.setattr(resolver, "urlopen", urlopen)


def test_resolves_the_requested_tag_to_the_validated_manifest_digest(monkeypatch, resolver):
    stub_registry(monkeypatch, resolver, Response(MANIFEST, {
        "Docker-Content-Digest": DIGEST,
        "Content-Type": MANIFEST_TYPE,
    }))
    assert resolver.lookup(KEY) == f"quay.io/osac-project/wiremock@{DIGEST}"


@pytest.mark.parametrize(("status", "code", "miss"), [
    (404, "MANIFEST_UNKNOWN", True),
    (404, "NAME_UNKNOWN", False),
    (401, "UNAUTHORIZED", False),
    (429, "TOOMANYREQUESTS", False),
    (503, "UNAVAILABLE", False),
])
def test_only_an_explicit_manifest_404_is_a_miss(monkeypatch, resolver, status, code, miss):
    body = io.BytesIO(json.dumps({"errors": [{"code": code}]}).encode())
    stub_registry(monkeypatch, resolver, HTTPError("", status, "", {}, body))
    if miss:
        assert resolver.lookup(KEY) is None
    else:
        with pytest.raises(resolver.RegistryError):
            resolver.lookup(KEY)


def test_network_and_incorrect_digest_fail_closed(monkeypatch, resolver):
    for response in (
        URLError("timeout"),
        Response(MANIFEST, {"Docker-Content-Digest": "sha256:" + KEY, "Content-Type": MANIFEST_TYPE}),
    ):
        stub_registry(monkeypatch, resolver, response)
        with pytest.raises(resolver.RegistryError):
            resolver.lookup(KEY)


def test_auth_failure_cannot_trigger_a_build(monkeypatch, resolver):
    def denied(url, *, timeout):
        assert "auth?" in url.full_url
        raise HTTPError("", 404, "", {}, io.BytesIO(b'{"errors":[{"code":"MANIFEST_UNKNOWN"}]}'))

    monkeypatch.setattr(resolver, "urlopen", denied)
    with pytest.raises(resolver.RegistryError):
        resolver.lookup(KEY)


def test_key_changes_with_recipe_and_build_settings_but_not_fixtures(monkeypatch, resolver, tmp_path):
    recipe = tmp_path / RECIPE.name
    original = RECIPE.read_bytes()
    recipe.write_bytes(original)
    monkeypatch.setattr(resolver, "RECIPE", recipe)
    key = resolver.key()
    assert len(key) == 64 and int(key, 16)
    (tmp_path / "fixture.json").write_text("{}")
    assert resolver.key() == key
    for marker in (b"@sha256:", b"--checksum=sha256:"):
        prefix, separator, digest_and_rest = original.partition(marker)
        assert separator
        first_digit = b"1" if digest_and_rest.startswith(b"0") else b"0"
        recipe.write_bytes(prefix + separator + first_digit + digest_and_rest[1:])
        assert resolver.key() != key
    recipe.write_bytes(original)
    monkeypatch.setattr(resolver, "BUILD_OPTIONS", (*resolver.BUILD_OPTIONS, "--no-cache"))
    assert resolver.key() != key


@pytest.mark.parametrize(("reference", "valid"), [
    (f"localhost/wiremock:{KEY}", True),
    (f"quay.io/osac-project/wiremock@{DIGEST}", True),
    ("quay.io/osac-project/wiremock:latest", False),
])
def test_local_override_requires_an_exact_image(monkeypatch, resolver, reference, valid):
    def unexpected_request(*args, **kwargs):
        pytest.fail("Explicit overrides must skip Quay lookup")

    monkeypatch.setattr(resolver, "urlopen", unexpected_request)
    monkeypatch.setenv("WIREMOCK_IMAGE", reference)
    if valid:
        assert resolver.resolve(KEY) == reference
    else:
        with pytest.raises(ValueError, match="must be a Quay WireMock digest"):
            resolver.resolve(KEY)


@pytest.mark.parametrize(("repo", "ref", "event", "commit", "miss", "expected"), [
    ("osac-project/osac", "refs/heads/main", "push", "", "true", True),
    ("osac-project/osac", "refs/heads/main", "schedule", SHA, "true", True),
    ("osac-project/osac", "refs/heads/main", "workflow_dispatch", SHA, "true", True),
    ("osac-project/osac", "refs/heads/main", "workflow_dispatch", "other", "true", False),
    ("osac-project/osac", "refs/heads/main", "pull_request", "", "true", False),
    ("osac-project/osac", "refs/heads/main", "pull_request_target", "", "true", False),
    ("osac-project/osac", "refs/heads/main", "merge_group", "", "true", False),
    ("fork/osac", "refs/heads/main", "push", "", "true", False),
    ("fork/osac", "refs/heads/main", "push", SHA, "true", False),
    ("osac-project/osac", "refs/heads/topic", "push", "", "true", False),
    ("osac-project/osac", "refs/heads/main", "push", "", "false", False),
])
def test_only_a_miss_on_trusted_main_may_publish(repo, ref, event, commit, miss, expected):
    publisher = yaml.safe_load((WORKFLOWS / "wiremock-image.yml").read_text())["jobs"]["publish"]
    result = evaluate_selector(publisher["if"], {
        "github.repository": repo,
        "github.ref": ref,
        "github.event_name": event,
        "inputs.commit": commit,
        "github.sha": SHA,
        "needs.prepare.outputs.publish": miss,
    })
    assert (result == "True") is expected
    assert publisher["environment"] == "wiremock-test-image"
    assert publisher["concurrency"]["cancel-in-progress"] is False
    assert publisher["concurrency"]["queue"] == "max"


@pytest.mark.parametrize(("job", "trusted", "lookup", "outputs"), [
    ("prepare", "false", f"quay.io/osac-project/wiremock@{DIGEST}", {"image": f"quay.io/osac-project/wiremock@{DIGEST}"}),
    ("prepare", "false", "miss", {"miss": "true"}),
    ("prepare", "true", "miss", {"publish": "true"}),
    ("publish", "true", f"quay.io/osac-project/wiremock@{DIGEST}", {"image": f"quay.io/osac-project/wiremock@{DIGEST}"}),
    ("publish", "true", "miss", {"miss": "true"}),
    ("prepare", "false", "error", None),
    ("publish", "true", "error", None),
])
def test_workflow_lookup_routes_hits_misses_and_errors(job, trusted, lookup, outputs, tmp_path):
    workflow = yaml.safe_load((WORKFLOWS / "wiremock-image.yml").read_text())
    step = next(step for step in workflow["jobs"][job]["steps"] if step.get("id") == "lookup")
    python = tmp_path / "python3"
    python.write_text(
        '#!/bin/bash\n'
        'case "$2" in\n'
        '    key) echo "$EXPECTED_KEY";;\n'
        '    lookup) [[ "$LOOKUP" != error ]] && echo "$LOOKUP";;\n'
        '    *) exit 2;;\n'
        'esac\n'
    )
    python.chmod(0o755)
    output = tmp_path / "output"
    output.touch()
    result = subprocess.run(["bash", "-e", "-c", step["run"]], env={
        **os.environ,
        "PATH": f"{tmp_path}:{os.environ['PATH']}",
        "GITHUB_OUTPUT": str(output),
        "GITHUB_REF": "refs/heads/main",
        "HISTORICAL": "false",
        "TRUSTED": trusted,
        "EXPECTED_KEY": KEY,
        "LOOKUP": lookup,
    }, check=False, capture_output=True, text=True)
    if outputs is None:
        assert result.returncode != 0
        assert output.read_text() == ""
    else:
        assert result.returncode == 0, result.stderr
        values = dict(line.split("=", 1) for line in output.read_text().splitlines())
        if job == "prepare":
            assert values.pop("key") == KEY
        assert values == outputs


@pytest.mark.parametrize(("unit", "integration", "selected"), [
    (False, False, False),
    (True, False, True),
    (False, True, True),
    (True, True, True),
])
def test_ci_selects_one_wiremock_producer_for_the_bmf_consumers(unit, integration, selected):
    ci = yaml.safe_load((WORKFLOWS / "ci.yml").read_text())["jobs"]
    bmf = ci["bmf-tests"]
    selector = bmf["if"].replace(
        "contains(needs.plan.outputs.changed, '|build-bare-metal-fulfillment-operator|')",
        f"'{unit}' == 'True'",
    )
    plan = {"needs.plan.outputs.bmf_test": "{}" if integration else "null"}
    assert (evaluate_selector(selector, plan) == "True") is selected
    jobs = yaml.safe_load((WORKFLOWS / Path(bmf["uses"]).name).read_text())["jobs"]
    assert [name for name, job in jobs.items() if job.get("uses", "").endswith("/wiremock-image.yml")] == ["wiremock"]
    assert jobs["metal3"]["needs"] == "images"
    for consumer in ("unit", "netbox"):
        assert "wiremock" in jobs[consumer]["needs"]
        assert jobs[consumer]["with"]["wiremock_image"] == "${{ needs.wiremock.outputs.image }}"
        assert jobs[consumer]["with"]["wiremock_artifact_id"] == "${{ needs.wiremock.outputs.artifact }}"


@pytest.mark.parametrize(("event", "local_prepare"), [
    ("push", True),
    ("workflow_dispatch", True),
    ("pull_request", False),
    ("merge_group", False),
])
def test_standalone_bmf_calls_the_resolver_for_its_event_commit(event, local_prepare):
    jobs = yaml.safe_load((WORKFLOWS / "build-bmf-image.yaml").read_text())["jobs"]
    prepare = jobs["wiremock"]
    assert (evaluate_selector(prepare["if"], {"github.event_name": event}) == "True") is local_prepare
    assert prepare["uses"].endswith("/wiremock-image.yml")
    assert prepare["with"]["commit"] == "${{ github.sha }}"
    assert jobs["test"]["needs"] == "wiremock"


@pytest.mark.parametrize(("image", "artifact", "success"), [
    (f"quay.io/osac-project/wiremock@{DIGEST}", "", True),
    (f"localhost/wiremock:{KEY}", "101", True),
    (f"localhost/wiremock:{KEY}", "", False),
    (f"quay.io/osac-project/wiremock@{DIGEST}", "101", False),
    ("", "", False),
])
def test_bmf_unit_step_passes_only_the_prepared_image_to_make(image, artifact, success, tmp_path):
    steps = yaml.safe_load((WORKFLOWS / "build-bmf-image.yaml").read_text())["jobs"]["test"]["steps"]
    download = next(step for step in steps if step.get("id") == "wiremock-download")
    assert download["with"]["artifact-ids"] == "${{ env.WIREMOCK_ARTIFACT_ID }}"
    assert any("Re-run all jobs" in step.get("run", "") and "steps.wiremock-download.outcome" in step["if"] for step in steps)
    run = next(step["run"] for step in steps if step.get("name") == "Run unit tests")
    for name, command in (("docker", 'printf "%s\\n" "$*"'), ("make", 'printf "make:%s\\n" "$WIREMOCK_IMAGE"')):
        executable = tmp_path / name
        executable.write_text(f"#!/bin/bash\n{command}\n")
        executable.chmod(0o755)
    result = subprocess.run(["bash", "-e", "-c", run], env={
        **os.environ,
        "PATH": f"{tmp_path}:{os.environ['PATH']}",
        "RUNNER_TEMP": str(tmp_path),
        "WIREMOCK_IMAGE": image,
        "WIREMOCK_ARTIFACT_ID": artifact,
    }, check=False, capture_output=True, text=True)
    assert (result.returncode == 0) is success
    assert (f"make:{image}" in result.stdout) is success
    assert ("load -i " in result.stdout) is (success and bool(artifact))


@pytest.mark.parametrize(("producer", "result", "runs"), [
    ("caller", "skipped", True),
    ("standalone", "success", True),
    ("standalone", "failure", False),
])
def test_bmf_unit_uses_only_the_selected_producers_outputs(producer, result, runs):
    job = yaml.safe_load((WORKFLOWS / "build-bmf-image.yaml").read_text())["jobs"]["test"]
    assert (evaluate_selector(
        job["if"].replace("!cancelled()", "('run' == 'run')"),
        {"needs.wiremock.result": result},
    ) == "True") is runs
    if runs:
        image = f"localhost/wiremock:{KEY}" if producer == "caller" else f"quay.io/osac-project/wiremock@{DIGEST}"
        values = {
            "inputs.wiremock_image": image if producer == "caller" else "",
            "inputs.wiremock_artifact_id": "101" if producer == "caller" else "",
            "needs.wiremock.outputs.image": image if producer == "standalone" else "",
            "needs.wiremock.outputs.artifact": "",
        }
        assert evaluate_selector(job["env"]["WIREMOCK_IMAGE"], values) == image
        assert evaluate_selector(job["env"]["WIREMOCK_ARTIFACT_ID"], values) == values["inputs.wiremock_artifact_id"]


@pytest.mark.parametrize(("selection", "result", "success"), [
    ("none", "skipped", True),
    ("matrix", "skipped", False),
    ("bmf-unit", "skipped", False),
    ("bmf-integration", "skipped", False),
    ("bmf-integration", "failure", False),
    ("bmf-unit", "success", True),
])
def test_required_ci_rejects_failed_or_skipped_selected_tests(selection, result, success, tmp_path):
    jobs = yaml.safe_load((WORKFLOWS / "ci.yml").read_text())["jobs"]
    ci = jobs["CI"]
    assert "bmf-tests" in ci["needs"]
    outputs = {
        "changed": "|build-bare-metal-fulfillment-operator|" if selection == "bmf-unit" else "||",
        "bmf_test": "{}" if selection == "bmf-integration" else "null",
        "tests": "[{}]" if selection == "matrix" else "[]",
    }
    results = {
        "plan": {"result": "success", "outputs": outputs},
        "tests": {"result": result if selection == "matrix" else "skipped"},
        "bmf-tests": {"result": result if selection.startswith("bmf-") else "skipped"},
    }
    run = subprocess.run(["bash", "-e", "-c", ci["steps"][0]["run"]], env={
        **os.environ,
        "GITHUB_STEP_SUMMARY": str(tmp_path / "summary"),
        "RESULTS": json.dumps(results),
    }, check=False, capture_output=True, text=True)
    assert (run.returncode == 0) is success
    if not success and result == "skipped":
        assert "Selected test runs were skipped" in run.stdout
