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
