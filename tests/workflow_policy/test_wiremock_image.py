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


@pytest.mark.parametrize(("unit", "runs", "owner"), [
    (False, 0, None),
    (True, 0, "unit"),
    (False, 1, "netbox"),
    (False, 3, "netbox"),
    (True, 3, "unit"),
])
def test_ci_assigns_one_envtest_owner(unit, runs, owner, tmp_path):
    ci = yaml.safe_load((WORKFLOWS / "ci.yml").read_text())["jobs"]
    bmf = "it-bare-metal-fulfillment-operator"
    filter_name = "build-bare-metal-fulfillment-operator"
    changed = "|" + "|".join(name for name, enabled in ((filter_name, unit), (bmf, runs)) if enabled) + "|"
    (tmp_path / ".github").mkdir()
    (tmp_path / ".github/ci-tests.yml").write_text(json.dumps([
        {"id": "BMF", "kind": bmf, "filters": [bmf], "pr_repetitions": runs or 1},
    ]))
    output = tmp_path / "plan"
    plan_step = next(step for step in ci["plan"]["steps"] if step.get("id") == "tests")
    subprocess.run(["bash", "-e", "-c", plan_step["run"]], cwd=tmp_path, env={
        **os.environ, "CHANGED": changed, "GITHUB_EVENT_NAME": "pull_request",
        "GITHUB_OUTPUT": str(output), "GITHUB_STEP_SUMMARY": str(tmp_path / "summary"),
    }, check=True)
    plan = dict(line.split("=", 1) for line in output.read_text().splitlines())
    entries = json.loads(plan["bmf_tests"])
    assert len(entries) == runs

    def selected(expression, repeat=None):
        contains = f"contains(needs.plan.outputs.changed, '|{filter_name}|')"
        expression = expression.replace(f"!{contains}", f"'{unit}' == 'False'").replace(contains, f"'{unit}' == 'True'")
        expression = expression.replace("!cancelled()", "('run' == 'run')").replace(" == 1", " == '1'")
        return evaluate_selector(expression, {
            "needs.plan.result": "success", "needs.plan.outputs.bmf_tests": plan["bmf_tests"],
            "matrix.repeat": str(repeat or ""), "null": "",
        }) == "True"

    build = ci[filter_name]
    integration = ci["bmf-tests"]
    assert [name for name, job in ci.items() if job.get("uses", "").endswith("/wiremock-image.yml")] == ["wiremock"]
    assert selected(ci["wiremock"]["if"]) is bool(unit or runs)
    assert selected(build["if"]) is unit
    assert selected(build["with"]["build_image"]) is (not runs)
    assert selected(integration["if"]) is bool(runs)
    owners = ["unit"] * unit + [
        "netbox" for entry in entries if selected(integration["with"]["bmf_envtest"], entry.get("repeat"))
    ]
    assert owners == ([owner] if owner else [])
    for job in (build, integration):
        assert "wiremock" in job["needs"]
        for key, output_name in (("wiremock_image", "image"), ("wiremock_artifact_id", "artifact")):
            assert f"needs.wiremock.outputs.{output_name}" in job["with"][key]
    inventory = yaml.safe_load((WORKFLOWS / "bmf-integration-tests.yml").read_text())["jobs"]["test"]
    assert inventory["needs"] == "images"
    for suite, image in (("bmf", ""), ("bmf-netbox", DIGEST)):
        assert evaluate_selector(inventory["with"]["wiremock_image"], {
            "matrix.suite": suite, "inputs.wiremock_image": DIGEST,
        }) == image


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


@pytest.mark.parametrize(("suite", "assigned", "legacy", "expected"), [
    ("bmf-netbox", True, False, True),
    ("bmf-netbox", False, False, False),
    ("bmf", True, False, False),
    ("", True, False, True),
    ("", True, True, False),
])
def test_integration_executes_envtest_only_for_the_assigned_job(suite, assigned, legacy, expected):
    steps = yaml.safe_load((WORKFLOWS / "tests.yml").read_text())["jobs"]["run"]["steps"]
    step, = [step for step in steps if "make test CONTAINER_TOOL=docker" in step.get("run", "")]
    assert (evaluate_selector(step["if"], {
        "inputs.kind": "it-bare-metal-fulfillment-operator", "inputs.bmf_suite": suite,
        "inputs.wiremock_legacy": str(legacy), "inputs.bmf_envtest": str(assigned), "true": "True",
        "inputs.wiremock_image": DIGEST,
    }) == "True") is expected


@pytest.mark.parametrize(("legacy", "image", "netbox"), [
    (False, f"quay.io/osac-project/wiremock@{DIGEST}", True),
    (True, "", True),
    (False, "", False),
])
def test_combined_bmf_runs_metal3_and_reports_unavailable_netbox(legacy, image, netbox, tmp_path):
    steps = yaml.safe_load((WORKFLOWS / "tests.yml").read_text())["jobs"]["run"]["steps"]
    suite = next(step for step in steps if "BMF_NETBOX_TEST" in step.get("env", {}))
    failure = next(step for step in steps if step.get("name") == "Fail if combined BMF tests could not run NetBox")
    values = {
        "inputs.kind": "it-bare-metal-fulfillment-operator", "inputs.bmf_suite": "",
        "inputs.wiremock_image": image, "inputs.wiremock_legacy": str(legacy), "true": "True",
        "inputs.bmf_envtest": "True",
    }
    for name, expected in (
        ("Verify the prepared WireMock image", bool(image)),
        ("Run BMF envtest", bool(image)),
        ("Test BMF NetBox Secret lookup", netbox),
    ):
        guard = next(step["if"] for step in steps if step.get("name") == name)
        assert (evaluate_selector(guard, values) == "True") is expected
    assert steps.index(suite) < steps.index(failure)
    assert evaluate_selector(suite["if"], values) == "True"
    selected = evaluate_selector(suite["env"]["BMF_NETBOX_TEST"], values) == "True"
    assert selected is netbox
    make = tmp_path / "make"
    make.write_text('#!/bin/bash\nprintf "%s %s\\n" "$BMF_NETBOX_TEST" "${!#}"\n')
    make.chmod(0o755)
    run = subprocess.run(["bash", "-e", "-c", suite["run"]], check=True, capture_output=True, text=True, env={
        **os.environ, "PATH": f"{tmp_path}:{os.environ['PATH']}",
        "BMF_SUITE": "bmf", "BMF_NETBOX_TEST": str(selected).lower(),
    })
    assert run.stdout.strip() == f"{str(netbox).lower()} SUITE=bmf"
    fail = evaluate_selector(failure["if"].replace("!cancelled()", "('run' == 'run')"), values) == "True"
    assert fail is (not netbox)
    if fail:
        result = subprocess.run(["bash", "-e", "-c", failure["run"]], capture_output=True, text=True)
        assert result.returncode == 1
        assert "WireMock preparation did not supply an image for NetBox" in result.stdout


@pytest.mark.parametrize(("owner", "result"), [
    (owner, result)
    for owner in ("build-bare-metal-fulfillment-operator", "bmf-tests", "wiremock", "tests")
    for result in ("success", "failure", "skipped")
] + [("none", "skipped")])
def test_required_ci_checks_selected_owner(owner, result, tmp_path):
    jobs = yaml.safe_load((WORKFLOWS / "ci.yml").read_text())["jobs"]
    ci = jobs["CI"]
    assert owner == "none" or owner in ci["needs"]
    build = "build-bare-metal-fulfillment-operator"
    outputs = {
        "changed": f"|{build}|" if owner == build else "||",
        "bmf_tests": "[{}]" if owner in ("bmf-tests", "wiremock") else "[]",
        "tests": "[{}]" if owner == "tests" else "[]",
    }
    results = {
        "plan": {"result": "success", "outputs": outputs},
        "tests": {"result": "skipped"},
        build: {"result": "skipped"},
        "bmf-tests": {"result": "success" if outputs["bmf_tests"] != "[]" else "skipped"},
        "wiremock": {"result": "success" if owner not in ("tests", "none") else "skipped"},
    }
    if owner != "none":
        results[owner]["result"] = result
    run = subprocess.run(["bash", "-e", "-c", ci["steps"][0]["run"]], env={
        **os.environ,
        "GITHUB_STEP_SUMMARY": str(tmp_path / "summary"),
        "RESULTS": json.dumps(results),
    }, check=False, capture_output=True, text=True)
    assert (run.returncode == 0) is (result == "success" or owner == "none")
    if result == "skipped" and owner != "none":
        assert "Selected test runs were skipped" in run.stdout


@pytest.mark.parametrize(("historical", "has_test", "expect_test"), [
    (True, False, False),
    (True, True, True),
    (False, False, True),
])
def test_policy_command_supports_historical_checkouts(historical, has_test, expect_test, tmp_path):
    steps = yaml.safe_load((WORKFLOWS / "tests.yml").read_text())["jobs"]["run"]["steps"]
    step = next(step for step in steps if step.get("name") == "Test E2E workflow selection and coverage contracts")
    env = {"inputs.commit": "old" if historical else SHA, "github.sha": SHA}
    assert (evaluate_selector(step["env"]["HISTORICAL"], env) == "True") is historical
    tests = tmp_path / "tests/workflow_policy"
    tests.mkdir(parents=True)
    if has_test:
        (tests / Path(__file__).name).touch()
    uv = tmp_path / "uv"
    uv.write_text('#!/bin/bash\nprintf "%s\\n" "$@"\n')
    uv.chmod(0o755)
    result = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=tmp_path, env={
        **os.environ, "PATH": f"{tmp_path}:{os.environ['PATH']}", "HISTORICAL": str(historical).lower(),
    }, check=True, capture_output=True, text=True)
    selected = [argument for argument in result.stdout.splitlines() if argument.startswith("tests/workflow_policy/")]
    expected = ["test_caas_full_variant.py", "test_caas_ci_suite_policy.py", "test_maas_e2e_wiring.py"]
    if expect_test:
        expected.append(Path(__file__).name)
    assert selected == [f"tests/workflow_policy/{name}" for name in expected]
