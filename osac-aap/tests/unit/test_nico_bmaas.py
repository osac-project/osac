import sys
from pathlib import Path

import pytest


FIXTURE = Path(__file__).resolve().parents[1] / "integration/fixtures/nico"
sys.path.insert(0, str(FIXTURE))

from fake_nico import (  # noqa: E402
    API_PATH, BMI_UID, CHECKSUM, CLAIM_LABEL, IMAGE_URL, MACHINE, OTHER_SITE, SITE, TEMPLATE,
    claimed_machine, definition, expected_payload, run_preparation, serve_nico, site_association,
)


MACHINE_PATH = f"{API_PATH}/machine"
TEMPLATE_PATH = f"{API_PATH}/ipxe-template"
OS_PATH = f"{API_PATH}/operating-system"
SECOND_BMI = "8fe47930-9a2b-43cd-b548-5b4c64533670"


@pytest.fixture
def nico(tmp_path):
    with serve_nico(tmp_path / "provider") as provider:
        yield provider


def assert_failed(result, os_id, message):
    assert result.returncode != 0, result.stdout
    assert message in result.stdout, result.stdout
    assert os_id is None


def test_prepares_the_selected_image_at_the_claimed_site(tmp_path, nico):
    nico.machines.insert(0, claimed_machine(f"{MACHINE}-similar"))
    nico.templates[SITE].insert(0, {"id": "different-template", "name": "qcow-image-dev"})
    nico.poll_associations = [
        [site_association(OTHER_SITE, "Synced")],
        [site_association(OTHER_SITE, "Synced"), site_association(SITE, "Syncing")],
        [site_association(SITE, "Synced")],
    ]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == nico.definitions[0]["id"]
    assert [(method, path) for method, path, _, _ in nico.calls[:4]] == [
        ("POST", "/oauth/token"), ("GET", MACHINE_PATH), ("GET", TEMPLATE_PATH), ("GET", OS_PATH),
    ]
    assert nico.calls[1][2] == {"id": [MACHINE]}
    assert nico.calls[2][2]["siteId"] == [SITE]
    assert nico.writes == [("POST", OS_PATH, {}, expected_payload())]
    assert sum(path == OS_PATH for _, path, _, _ in nico.calls) == 5


@pytest.mark.parametrize("params", [
    {}, {"imageURL": "oci://registry.example.test/os", "imageChecksum": CHECKSUM},
    {"imageURL": "https:///os.qcow2", "imageChecksum": CHECKSUM},
    {"imageURL": IMAGE_URL, "imageChecksum": CHECKSUM + "0"},
    {"imageURL": IMAGE_URL, "imageChecksum": "q" * 64},
])
def test_rejects_invalid_image_inputs_before_provider_calls(tmp_path, nico, params):
    result, os_id = run_preparation(tmp_path / "job", nico, params=params)
    assert_failed(result, os_id, "Invalid bare-metal image or Machine claim inputs")
    assert nico.calls == []


@pytest.mark.parametrize("machines", [
    [], [claimed_machine(f"{MACHINE}-similar")], [claimed_machine(), claimed_machine()],
    [{"id": MACHINE, "siteId": SITE, "labels": {}}],
    [claimed_machine(uid=SECOND_BMI)], [{"id": MACHINE, "labels": {CLAIM_LABEL: BMI_UID}}],
])
def test_rejects_missing_or_ambiguous_claims(tmp_path, nico, machines):
    nico.machines = machines
    result, os_id = run_preparation(tmp_path / "job", nico)
    assert_failed(result, os_id, "Verify the claimed Machine")
    assert [call[1] for call in nico.calls] == ["/oauth/token", MACHINE_PATH]


@pytest.mark.parametrize("site_templates", [[], [{"id": TEMPLATE, "name": "qcow-image"}] * 2])
def test_requires_one_exact_template_at_the_machine_site(tmp_path, nico, site_templates):
    nico.templates = {SITE: site_templates, OTHER_SITE: [{"id": TEMPLATE, "name": "qcow-image"}]}
    result, os_id = run_preparation(tmp_path / "job", nico)
    assert_failed(result, os_id, "Verify the site image template")
    assert nico.calls[-1][2]["siteId"] == [SITE]
    assert nico.writes == []


@pytest.mark.parametrize("associations, reads", [
    ([site_association(SITE, "Error")], 1),
    ([site_association(SITE, "Deleting")], 1),
    ([site_association(SITE, "Synced")] * 2, 1),
    ([site_association(SITE, "Syncing")], 3),
])
def test_unusable_site_sync_fails(tmp_path, nico, associations, reads):
    nico.poll_associations = [associations] * 3
    result, os_id = run_preparation(tmp_path / "job", nico)
    assert_failed(result, os_id, "Verify the Operating System site association is synced")
    assert sum(path == OS_PATH for _, path, _, _ in nico.calls) == reads + 2


@pytest.mark.parametrize("status", [None, 429, 503])
def test_retries_a_transient_site_poll_failure(tmp_path, nico, status):
    nico.poll_failures[1] = [status]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == nico.definitions[0]["id"]
    polls = [query for _, path, query, _ in nico.calls if path == OS_PATH and "siteId" in query]
    assert [query["pageNumber"] for query in polls] == [["1"], ["1"]]


def test_stops_after_a_permanent_failure_on_a_later_site_poll_page(tmp_path, nico):
    payload = expected_payload()
    nico.definitions = [definition(payload, name=f"other-{i}-{payload['name']}") for i in range(200)]
    nico.definitions.append(definition(payload))
    nico.poll_failures[2] = [403]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert_failed(result, os_id, "NICo poll status: 403")
    polls = [query for _, path, query, _ in nico.calls if path == OS_PATH and "siteId" in query]
    assert [query["pageNumber"] for query in polls] == [["1"], ["2"]]
    assert all(value not in result.stdout for value in (nico.secret, nico.token, nico.error_detail))


def test_reports_the_last_transient_failure_after_exhausting_site_polls(tmp_path, nico):
    nico.poll_failures[1] = [429, 500, 503]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert_failed(result, os_id, "NICo poll status: 503")
    assert sum(path == OS_PATH and "siteId" in query for _, path, query, _ in nico.calls) == 3
    assert all(value not in result.stdout for value in (nico.secret, nico.token, nico.error_detail))


def test_reuses_a_definition_on_retry_and_isolates_equal_images(tmp_path, nico):
    first = run_preparation(tmp_path / "first", nico)
    repeat = run_preparation(tmp_path / "retry", nico)
    nico.machines = [claimed_machine("machine-second", SECOND_BMI)]
    second = run_preparation(tmp_path / "second", nico, machine="machine-second", uid=SECOND_BMI)

    for result, _ in (first, repeat, second):
        assert result.returncode == 0, result.stdout
    assert first[1] == repeat[1]
    assert second[1] != first[1]
    assert [call[3] for call in nico.writes] == [expected_payload(), expected_payload(SECOND_BMI)]


def test_reuses_a_definition_and_template_found_on_later_pages(tmp_path, nico):
    nico.templates[SITE][:0] = [{"id": f"template-{i}", "name": f"qcow-image-{i}"} for i in range(100)]
    payload = expected_payload()
    owned = definition(payload)
    nico.definitions = [definition(payload, name=f"other-{i}-{payload['name']}") for i in range(100)] + [owned]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == owned["id"]
    assert nico.writes == []


@pytest.mark.parametrize("pagination_header", [None, '{"pageSize": 100}'])
def test_rejects_an_incomplete_definition_lookup_before_creating(tmp_path, nico, pagination_header):
    payload = expected_payload()
    nico.definitions = [definition(payload, name=f"other-{i}-{payload['name']}") for i in range(100)]
    nico.definitions.append(definition(payload))
    nico.pagination_headers[OS_PATH] = pagination_header

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert_failed(result, os_id, "Verify NICo X-Pagination metadata")
    assert nico.writes == []


@pytest.mark.parametrize("overrides", [
    {"ipxeTemplateId": "foreign-template"}, {"allowOverride": False},
    {"siteAssociations": [site_association(OTHER_SITE, "Synced")]},
    {"ipxeTemplateParameters": [{"name": "image_sha", "value": "0" * 64}]},
])
def test_refuses_to_modify_a_conflicting_definition(tmp_path, nico, overrides):
    nico.definitions = [definition(expected_payload(), **overrides)]
    result, os_id = run_preparation(tmp_path / "job", nico)
    assert_failed(result, os_id, "Verify the Operating System definition")
    assert nico.writes == []


def test_reuses_a_provider_owned_definition(tmp_path, nico):
    provider_owned = definition(expected_payload(), tenantId=None)
    nico.definitions = [provider_owned]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == provider_owned["id"]
    assert nico.writes == []


def test_reuses_a_definition_with_reordered_parameters(tmp_path, nico):
    payload = expected_payload()
    existing = definition(payload, ipxeTemplateParameters=payload["ipxeTemplateParameters"][::-1])
    nico.definitions = [existing]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == existing["id"]
    assert nico.writes == []


def test_reuses_a_definition_when_the_name_has_multiple_matches(tmp_path, nico):
    nico.definitions = [definition(expected_payload()), definition(expected_payload())]
    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id in [item["id"] for item in nico.definitions]
    assert nico.writes == []


def test_reuses_the_definition_at_the_claimed_site(tmp_path, nico):
    payload = expected_payload()
    other_site = definition(payload, siteAssociations=[site_association(OTHER_SITE, "Synced")])
    claimed_site = definition(payload)
    nico.definitions = [other_site, claimed_site]

    result, os_id = run_preparation(tmp_path / "job", nico)

    assert result.returncode == 0, result.stdout
    assert os_id == claimed_site["id"]
    assert nico.writes == []


@pytest.mark.parametrize("outcome", ["after", "before"])
def test_create_failure_stops_preparation_and_a_later_job_can_reuse_a_definition(tmp_path, nico, outcome):
    nico.fail_create = outcome
    result, os_id = run_preparation(tmp_path / "first", nico)
    assert_failed(result, os_id, "Ensure the BMI Operating System is present")
    assert nico.writes == [("POST", OS_PATH, {}, expected_payload())]
    assert all(value not in result.stdout for value in (nico.secret, nico.token))

    if outcome == "after":
        retry, retry_id = run_preparation(tmp_path / "retry", nico)
        assert retry.returncode == 0, retry.stdout
        assert retry_id == nico.definitions[0]["id"]
        assert nico.writes == [("POST", OS_PATH, {}, expected_payload())]


def test_requires_the_protected_credential_before_contacting_nico(tmp_path, nico):
    result, os_id = run_preparation(tmp_path / "job", nico, environment={"NVIDIA_NICO_CLIENT_SECRET_FILE": ""})
    assert_failed(result, os_id, "NICo worker credentials are missing or invalid")
    assert nico.calls == []


def test_failed_token_exchange_keeps_the_provider_response_out_of_logs(tmp_path, nico):
    result, os_id = run_preparation(tmp_path / "job", nico, environment={"NVIDIA_NICO_CLIENT_ID": "wrong-client"})
    assert_failed(result, os_id, "Verify the worker token exchange")
    assert [call[1] for call in nico.calls] == ["/oauth/token"]
    assert all(value not in result.stdout for value in (nico.secret, nico.token, nico.error_detail))
