"""Run the NICo delete playbook against isolated Kubernetes and NICo endpoints."""

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "integration/fixtures/nico"))

from fake_nico import (  # noqa: E402
    API_PATH, BMI_UID, CLAIM_LABEL, CREATE_ATTEMPT, MACHINE, OTHER_SITE,
    FakeKube, definition, expected_payload, instance, run_cleanup, serve_nico,
)

DELETED_AT = "2026-12-14T00:00:00Z"


@pytest.fixture
def cleanup(tmp_path):
    kube = FakeKube()
    kube.bmi["metadata"]["deletionTimestamp"] = DELETED_AT
    with serve_nico(tmp_path / "server", kube=kube) as nico:
        nico.definitions = [definition(expected_payload())]
        yield nico, kube


def test_sanitizes_before_removing_only_the_owned_os(tmp_path, cleanup):
    nico, kube = cleanup
    kube.bmi["metadata"]["annotations"][CREATE_ATTEMPT] = MACHINE
    owned = nico.definitions[0]
    other = definition(expected_payload(), name=owned["name"] + "-other")
    published = definition(expected_payload(), tenantId=None, infrastructureProviderId="provider")
    nico.definitions.extend([other, published])
    target = instance(operatingSystemId=owned["id"])
    neighbor = instance(machineId="other")
    nico.add_instance(target)
    nico.add_instance(neighbor)
    nico.sanitize_states = ["InUse", "Cleaning", "Ready"]

    for job in ("delete", "retry"):
        result = run_cleanup(tmp_path / job, nico)
        assert result.returncode == 0, result.stdout
        assert nico.machines[0]["labels"] == {CLAIM_LABEL: BMI_UID}
        assert not nico.sanitize_states
        assert nico.instances == {neighbor["id"]: neighbor}
        assert nico.definitions == [other, published]
        assert CREATE_ATTEMPT not in kube.bmi["metadata"]["annotations"]
        assert [(method, path) for method, path, _, _ in nico.writes] == [
            ("DELETE", f"{API_PATH}/instance/{target['id']}"),
            ("DELETE", f"{API_PATH}/operating-system/{owned['id']}"),
        ]


@pytest.mark.parametrize("override", [
    {"machineId": "other"}, {"tenantId": "other"}, {"siteId": OTHER_SITE},
    {"labels": {}}, {"labels": {CLAIM_LABEL: "other"}},
])
def test_refuses_a_foreign_association(tmp_path, cleanup, override):
    nico, _ = cleanup
    target = instance(**override)
    nico.add_instance(target)
    nico.machines[0]["instanceId"] = target["id"]
    result = run_cleanup(tmp_path / "job", nico)
    assert result.returncode != 0
    assert "belongs to the BareMetalInstance" in result.stdout
    assert not nico.writes


@pytest.mark.parametrize("change", ["active", "claim", "unknown", "switched", "foreign-site", "ambiguous"])
def test_preserves_the_os_when_cleanup_is_unsafe(tmp_path, cleanup, change):
    nico, kube = cleanup
    if change == "active":
        del kube.bmi["metadata"]["deletionTimestamp"]
    elif change == "claim":
        nico.machines[0]["labels"][CLAIM_LABEL] = "other"
    elif change == "unknown":
        kube.bmi["metadata"]["annotations"][CREATE_ATTEMPT] = MACHINE
    elif change == "switched":
        kube.bmi["metadata"]["annotations"][CREATE_ATTEMPT] = "other"
    elif change == "foreign-site":
        nico.definitions[0]["siteAssociations"][0]["site"]["id"] = OTHER_SITE
    else:
        nico.definitions.append(definition(expected_payload()))
    result = run_cleanup(tmp_path / "job", nico, readiness_timeout=3)
    assert result.returncode != 0
    assert not nico.writes


def test_missing_tenant_id_cannot_authorize_deleting_a_published_os(tmp_path, cleanup):
    nico, _ = cleanup
    nico.tenant_id = None
    nico.definitions[0]["tenantId"] = None
    nico.definitions[0]["infrastructureProviderId"] = "provider"

    result = run_cleanup(tmp_path / "job", nico)

    assert result.returncode != 0
    assert not nico.writes


def test_timeout_during_sanitization_retains_the_os_until_retry(tmp_path, cleanup):
    nico, kube = cleanup
    kube.bmi["metadata"]["annotations"][CREATE_ATTEMPT] = MACHINE
    nico.add_instance(instance())
    nico.sanitize_states = ["Cleaning"] * 10
    failed = run_cleanup(tmp_path / "timeout", nico, readiness_timeout=3)
    assert failed.returncode != 0
    assert not nico.instances
    assert not nico.machines[0].get("instanceId")
    assert nico.machines[0]["status"] == "Cleaning"
    assert nico.definitions
    nico.sanitize_states = ["Ready"]
    retry = run_cleanup(tmp_path / "resume", nico)
    assert retry.returncode == 0, retry.stdout
    assert not nico.definitions


@pytest.mark.parametrize("state", ["os-only", "terminating", "missing-os", "published"])
def test_resumes_partial_cleanup(tmp_path, cleanup, state):
    nico, _ = cleanup
    if state == "terminating":
        nico.add_instance(instance(status="Terminating"))
        nico.sanitize_states = ["Ready"]
    elif state == "missing-os":
        nico.definitions = []
    elif state == "published":
        nico.definitions[0]["tenantId"] = None
        nico.definitions[0]["infrastructureProviderId"] = "provider"
    result = run_cleanup(tmp_path / "job", nico)
    assert result.returncode == 0, result.stdout
    assert len(nico.writes) == (1 if state in ["os-only", "terminating"] else 0)
    assert bool(nico.definitions) == (state == "published")


@pytest.mark.parametrize("status", [429, 503])
def test_waits_for_os_deletion_after_a_transient_read(tmp_path, cleanup, status):
    nico, _ = cleanup
    nico.os_read_failures = [status]
    nico.retry_after = 120
    path = f"{API_PATH}/operating-system/{nico.definitions[0]['id']}"

    result = run_cleanup(tmp_path / "job", nico, readiness_timeout=6 if status == 429 else 30)

    assert (result.returncode == 0) == (status == 503), result.stdout
    methods = [method for method, url, _, _ in nico.calls if url == path]
    assert methods == (["DELETE", "GET"] if status == 429 else ["DELETE", "GET", "GET"])
    assert nico.error_detail not in result.stdout
