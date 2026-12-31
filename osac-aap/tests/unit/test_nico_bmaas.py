import base64
import json
import sys
from pathlib import Path

import pytest
import yaml


FIXTURE = Path(__file__).resolve().parents[1] / "integration/fixtures/nico"
sys.path.insert(0, str(FIXTURE))

from fake_nico import (  # noqa: E402
    API_PATH, BMI_UID, CHECKSUM, CLAIM_LABEL, IMAGE_URL, MACHINE, OTHER_SITE, SITE, TEMPLATE, TENANT, VPC,
    FakeKube, bare_metal_instance, claimed_machine, definition, expected_payload, flat_vpc, instance,
    run_preparation, run_provisioning, serve_nico, site_association,
)


MACHINE_PATH = f"{API_PATH}/machine"
TEMPLATE_PATH = f"{API_PATH}/ipxe-template"
OS_PATH = f"{API_PATH}/operating-system"
INSTANCE_PATH = f"{API_PATH}/instance"
VPC_PATH = f"{API_PATH}/vpc"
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
    provider_owned = definition(expected_payload(), tenantId=None, infrastructureProviderId="provider")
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
    assert os_id == nico.definitions[0]["id"]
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


@pytest.mark.parametrize("overrides", [
    {},
    {"ipxeTemplateParameters": [{"name": "image_sha", "value": "0" * 64}]},
    {"siteAssociations": [site_association(OTHER_SITE, "Synced")]},
])
def test_rechecks_the_definition_after_a_name_conflict(tmp_path, nico, overrides):
    existing = definition(expected_payload(), **overrides)
    nico.concurrent_definition = existing

    result, os_id = run_preparation(tmp_path / "job", nico)

    if overrides:
        assert_failed(result, os_id, "Verify the Operating System definition")
    else:
        assert result.returncode == 0, result.stdout
        assert os_id == existing["id"]
    assert nico.writes == [("POST", OS_PATH, {}, expected_payload())]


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


def test_encodes_reserved_characters_in_oauth_credentials(tmp_path, nico):
    nico.secret += "/ +:&="
    Path(nico.environment["NVIDIA_NICO_CLIENT_SECRET_FILE"]).write_text(nico.secret, encoding="utf-8")
    result, os_id = run_preparation(tmp_path / "job", nico)
    assert result.returncode == 0, result.stdout
    assert os_id == nico.definitions[0]["id"]
    assert nico.secret not in result.stdout


def test_failed_token_exchange_keeps_the_provider_response_out_of_logs(tmp_path, nico):
    result, os_id = run_preparation(tmp_path / "job", nico, environment={"NVIDIA_NICO_CLIENT_ID": "wrong-client"})
    assert_failed(result, os_id, "Verify the worker token exchange")
    assert [call[1] for call in nico.calls] == ["/oauth/token"]
    assert all(value not in result.stdout for value in (nico.secret, nico.token, nico.error_detail))


@pytest.fixture
def provisioning(tmp_path):
    kube = FakeKube()
    with serve_nico(tmp_path / "provider", kube) as provider:
        yield provider, kube


def instance_posts(nico):
    return [body for method, path, _, body in nico.writes if method == "POST" and path == INSTANCE_PATH]


@pytest.mark.parametrize("user_data", [
    None, "", '{"ignition":{"version":"3.4.0"}}', '#!/bin/sh\necho pass-through\n',
    ' {"ignition":{"version":"3.2.0"},"passwd":{"users":[{"name":"core","sshAuthorizedKeys":["caller-key"]}]}}\n\n',
    "#cloud-config\nssh_authorized_keys:\n  - caller-key\nwrite_files:\n  - content: '{{ literal }} é'\n\n",
])
def test_provisions_the_claimed_machine_with_opaque_user_data(tmp_path, provisioning, user_data):
    nico, kube = provisioning
    params = {"vpcId": "ignore-tenant-vpc", "tenantId": "ignore-tenant-id"}
    if user_data is not None:
        params["userDataSecret"] = "boot-data"
        kube.add_secret("boot-data", {"userdata": base64.b64encode(user_data.encode()).decode()})
    kube.bmi = bare_metal_instance(params)
    nico.vpcs = [
        flat_vpc(id="wrong-site", siteId=OTHER_SITE), flat_vpc(id="wrong-tenant", tenantId="another-tenant"),
        *[flat_vpc(id=f"other-{i}", name=f"osac-provisioning-{i}") for i in range(98)],
        flat_vpc(),
    ]
    nico.instance_statuses = ["Provisioning", "Ready"]

    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)

    assert result.returncode == 0, result.stdout
    expected = {
        "name": f"osac-bmi-{BMI_UID}", "machineId": MACHINE, "tenantId": TENANT, "vpcId": VPC,
        "operatingSystemId": nico.definitions[0]["id"], "autoNetwork": True, "interfaces": [],
        "machineLabelSelector": {CLAIM_LABEL: BMI_UID}, "labels": {CLAIM_LABEL: BMI_UID}, "phoneHomeEnabled": False,
    }
    if user_data is not None:
        expected["userData"] = user_data
    assert instance_posts(nico) == [expected]
    queries = [query for _, path, query, _ in nico.calls if path == VPC_PATH]
    assert [query["pageNumber"] for query in queries] == [["1"], ["2"]]
    assert all(query["siteId"] == [SITE] for query in queries)
    assert sum(method == "GET" and path.startswith(f"{INSTANCE_PATH}/") for method, path, _, _ in nico.calls) >= 2
    assert all(protected not in result.stdout for protected in (nico.secret, nico.token, "caller-key"))
    if user_data is None:
        assert not any("/secrets" in path for _, path in kube.calls)


CLOUD = {"format": "cloud-config"}
IGNITION = {"format": "ignition", "version": "3.5.0"}
KEY = "ssh-ed25519 registered example"


@pytest.mark.parametrize("declaration", [CLOUD, IGNITION])
def test_delivers_a_registered_key_without_a_secret(tmp_path, provisioning, declaration):
    nico, kube = provisioning
    kube.bmi = bare_metal_instance({"imageFirstBoot": declaration, "sshPublicKey": KEY})
    nico.templates[SITE].append({
        "id": "ignition-template", "name": "qcow-ignition",
        "requiredParams": ["image_url", "image_sha", "ignition_url"],
    })

    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)
    assert result.returncode == 0, result.stdout
    assert KEY not in result.stdout
    [request] = instance_posts(nico)
    [definition] = nico.definitions
    if declaration == CLOUD:
        assert yaml.safe_load(request["userData"]) == {"ssh_authorized_keys": [KEY]}
        assert definition["ipxeTemplateId"] == TEMPLATE
    else:
        assert json.loads(request["userData"])["passwd"]["users"] == [{"name": "core", "sshAuthorizedKeys": [KEY]}]
        assert definition["ipxeTemplateId"] == "ignition-template"
        assert definition["ipxeTemplateParameters"][-1] == {
            "name": "ignition_url", "value": "${tenant-cloudinit-url}/user-data",
        }
    assert "sshKeyGroupIds" not in request


def test_merges_literal_ignition_data_without_rewriting_the_secret(tmp_path, provisioning):
    nico, kube = provisioning
    nico.templates[SITE].append({
        "id": "ignition-template", "name": "qcow-ignition",
        "requiredParams": ["image_url", "image_sha", "ignition_url"],
    })
    data = {"ignition": {"version": "3.5.0"}, "passwd": {"users": [
        {"name": "core", "sshAuthorizedKeys": ["caller-key"], "gecos": "{{ literal }} é"},
    ]}}
    original = base64.b64encode(json.dumps(data).encode()).decode()
    kube.add_secret("boot", {"userdata": original})
    kube.bmi = bare_metal_instance({"userDataSecret": "boot", "sshPublicKey": KEY, "imageFirstBoot": IGNITION})
    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)

    assert result.returncode == 0, result.stdout
    [request] = instance_posts(nico)
    data["passwd"]["users"][0]["sshAuthorizedKeys"].append(KEY)
    assert json.loads(request["userData"]) == data
    [secret] = kube.secrets.values()
    assert secret["data"]["userdata"] == original
    assert all(value not in result.stdout for value in (KEY, "caller-key", original))


@pytest.mark.parametrize("declaration, reason", [
    ({}, "first-boot format"),
    ({"format": "ignition", "version": "3.0.0"}, "first-boot format"),
    (IGNITION, "Ignition delivery"),
])
def test_rejects_unsupported_guest_key_delivery(tmp_path, provisioning, declaration, reason):
    nico, kube = provisioning
    kube.bmi = bare_metal_instance({"imageFirstBoot": declaration, "sshPublicKey": KEY})
    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)
    assert result.returncode != 0
    assert reason in result.stdout and KEY not in result.stdout
    assert not nico.definitions and not instance_posts(nico)


def test_requires_user_data_projected_for_the_current_bmi(tmp_path, provisioning):
    nico, kube = provisioning
    kube.add_secret("other-boot", {"userdata": "eA=="}, owner=SECOND_BMI)
    kube.bmi = bare_metal_instance({"userDataSecret": "other-boot"})
    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)
    assert result.returncode != 0
    assert not nico.definitions and not instance_posts(nico)


@pytest.mark.parametrize("vpcs", [
    [], [flat_vpc(), flat_vpc(id="duplicate")], [flat_vpc(siteId=OTHER_SITE)],
    [flat_vpc(networkVirtualizationType=None)], [flat_vpc(networkVirtualizationType="FNN")],
    [flat_vpc(networkVirtualizationType="ETHERNET_VIRTUALIZER")],
])
def test_requires_one_flat_vpc_for_the_machine_site_and_tenant(tmp_path, provisioning, vpcs):
    nico, _ = provisioning
    nico.vpcs = vpcs

    result = run_provisioning(tmp_path / "job", nico)

    assert result.returncode != 0, result.stdout
    assert "Verify the site's Flat VPC" in result.stdout
    assert instance_posts(nico) == []


@pytest.mark.parametrize("reference, data, namespace", [
    ("absent", None, "nico-test"), ("boot-data", {"other": "AA=="}, "nico-test"),
    ("boot-data", {"userdata": "not!base64"}, "nico-test"),
    ("boot-data", {"userdata": "/w=="}, "nico-test"),
    ("boot-data", {"userdata": "YQ=="}, "other-namespace"),
    ("other-namespace/boot-data", {"userdata": "YQ=="}, "other-namespace"),
])
def test_rejects_invalid_or_foreign_user_data_secrets(tmp_path, provisioning, reference, data, namespace):
    nico, kube = provisioning
    if data is not None:
        kube.add_secret("boot-data", data, namespace=namespace)
    kube.bmi = bare_metal_instance({"userDataSecret": reference})

    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)

    assert result.returncode != 0, result.stdout
    assert instance_posts(nico) == []
    assert not any("/namespaces/other-namespace/" in path for _, path in kube.calls)


@pytest.mark.parametrize("overrides", [
    {}, {"labels": {CLAIM_LABEL: SECOND_BMI}}, {"machineId": "foreign-machine"},
    {"tenantId": "other-tenant"}, {"siteId": OTHER_SITE},
])
def test_resumes_only_an_instance_owned_by_the_bmi(tmp_path, provisioning, overrides):
    nico, kube = provisioning
    existing = instance(**overrides)
    nico.instances[existing["id"]] = existing
    nico.machines[0]["instanceId"] = existing["id"]
    kube.bmi = bare_metal_instance({"userDataSecret": "unavailable", "imageURL": "invalid"})
    nico.vpcs = []

    result = run_provisioning(tmp_path / "job", nico, resource=kube.bmi)

    assert (result.returncode == 0) == (not overrides), result.stdout
    assert instance_posts(nico) == []
    assert all(path not in {VPC_PATH, OS_PATH} for _, path, _, _ in nico.calls)
    assert not any("/secrets" in path for _, path in kube.calls)


@pytest.mark.parametrize("outcome", ["conflict", "lost", "unknown"])
def test_rechecks_provider_association_after_an_uncertain_create(tmp_path, provisioning, outcome):
    nico, kube = provisioning
    nico.instance_create_outcome = outcome

    result = run_provisioning(tmp_path / "job", nico, readiness_timeout=4)

    assert (result.returncode == 0) == (outcome != "unknown"), result.stdout
    assert len(instance_posts(nico)) == 1
    assert kube.bmi["metadata"]["annotations"]["osac.openshift.io/nico-create-attempt"] == MACHINE
    assert nico.machines[0]["labels"][CLAIM_LABEL] == kube.bmi["metadata"]["uid"]
    assert nico.error_detail not in result.stdout


def test_recovers_after_transient_machine_reads_following_a_lost_response(tmp_path, provisioning):
    nico, _ = provisioning
    nico.instance_create_outcome = "lost"
    nico.machine_recovery_failures = [503, None]

    result = run_provisioning(tmp_path / "job", nico, readiness_timeout=30)

    assert result.returncode == 0, result.stdout
    assert nico.machine_recovery_failures == []
    assert len(instance_posts(nico)) == 1


def test_renews_the_session_during_instance_readiness_polling(tmp_path, provisioning):
    nico, _ = provisioning
    nico.add_instance(instance())
    nico.token_lifetimes = [4]
    nico.instance_statuses = ["Provisioning"] * 3 + ["Ready"]

    result = run_provisioning(tmp_path / "job", nico, readiness_timeout=30)

    assert result.returncode == 0, result.stdout
    assert sum(path == "/oauth/token" for _, path, _, _ in nico.calls) == 2
    assert not nico.instance_statuses
    assert instance_posts(nico) == []


@pytest.mark.parametrize("status", ["Error", "Provisioning"])
def test_fails_if_an_owned_instance_does_not_become_ready(tmp_path, provisioning, status):
    nico, _ = provisioning
    nico.add_instance(instance(status=status))

    result = run_provisioning(tmp_path / "job", nico, readiness_timeout=3)

    assert result.returncode != 0, result.stdout
    expected_failure = "reports an error" if status == "Error" else "reached Ready before the deadline"
    assert expected_failure in result.stdout
    assert instance_posts(nico) == []


@pytest.mark.parametrize("change", ["uid", "deleting", "claim"])
def test_rechecks_the_live_bmi_after_preparation(tmp_path, provisioning, change):
    nico, kube = provisioning
    snapshot = bare_metal_instance()

    def change_bmi():
        if change == "uid":
            kube.bmi["metadata"]["uid"] = SECOND_BMI
        elif change == "deleting":
            kube.bmi["metadata"]["deletionTimestamp"] = "2026-12-23T00:00:00Z"
        else:
            kube.bmi["spec"]["externalHostID"] = "new-claim"

    nico.before_os_create = change_bmi

    result = run_provisioning(tmp_path / "job", nico, resource=snapshot)

    assert result.returncode != 0, result.stdout
    assert "still holds the Machine claim" in result.stdout
    assert len(nico.definitions) == 1
    assert instance_posts(nico) == []


def test_nico_rejects_a_claim_change_after_the_final_machine_read(tmp_path, provisioning):
    nico, kube = provisioning

    def change_claim():
        nico.machines[0]["labels"][CLAIM_LABEL] = SECOND_BMI

    nico.before_instance_create = change_claim

    result = run_provisioning(tmp_path / "job", nico)

    assert result.returncode != 0, result.stdout
    assert len(instance_posts(nico)) == 1
    assert not nico.instances
    assert "osac.openshift.io/nico-create-attempt" not in kube.bmi["metadata"]["annotations"]


@pytest.mark.parametrize("status", [400, 401, 403, 404, 412, 422, 429])
def test_retries_only_after_nico_explicitly_rejects_create(tmp_path, provisioning, status):
    nico, kube = provisioning
    nico.instance_create_outcome = status

    rejected = run_provisioning(tmp_path / "blocked", nico, readiness_timeout=3)

    assert rejected.returncode != 0
    assert "NICo rejected the create request" in rejected.stdout
    assert f"HTTP {status}" in rejected.stdout
    assert nico.error_detail not in rejected.stdout
    assert "osac.openshift.io/nico-create-attempt" not in kube.bmi["metadata"]["annotations"]
    assert not nico.instances
    assert len(instance_posts(nico)) == 1

    nico.instance_create_outcome = None
    retry = run_provisioning(tmp_path / "retry", nico)
    assert retry.returncode == 0, retry.stdout
    assert len(instance_posts(nico)) == 2
    assert len(nico.instances) == 1


def test_rejection_does_not_clear_a_replaced_create_attempt(tmp_path, provisioning):
    nico, kube = provisioning
    nico.instance_create_outcome = 400

    def replace_attempt():
        kube.bmi["metadata"]["annotations"]["osac.openshift.io/nico-create-attempt"] = "replacement-machine"

    nico.before_instance_create = replace_attempt
    result = run_provisioning(tmp_path / "job", nico, readiness_timeout=3)

    assert result.returncode != 0
    assert kube.bmi["metadata"]["annotations"]["osac.openshift.io/nico-create-attempt"] == "replacement-machine"
    assert len(instance_posts(nico)) == 1


@pytest.mark.parametrize("status", [500, 503])
def test_does_not_retry_after_a_server_error_create_response(tmp_path, provisioning, status):
    nico, kube = provisioning
    nico.instance_create_outcome = status

    failed = run_provisioning(tmp_path / "failed", nico, readiness_timeout=3)
    retry = run_provisioning(tmp_path / "retry", nico, readiness_timeout=3)

    assert failed.returncode != 0
    assert f"HTTP {status}" in failed.stdout
    assert retry.returncode != 0
    assert len(instance_posts(nico)) == 1
    assert not nico.instances
    assert kube.bmi["metadata"]["annotations"]["osac.openshift.io/nico-create-attempt"] == MACHINE


def test_retry_does_not_resend_a_create_with_no_visible_result(tmp_path, provisioning):
    nico, kube = provisioning
    nico.instance_create_outcome = "lost"
    nico.withhold_instance_association = True

    for job in ("first", "retry"):
        result = run_provisioning(tmp_path / job, nico, readiness_timeout=3)
        assert result.returncode != 0
        assert len(instance_posts(nico)) == 1
        assert kube.bmi["metadata"]["annotations"]["osac.openshift.io/tenant"] == "fixture"

    [allocation] = nico.instances.values()
    nico.withhold_instance_association = False
    nico.add_instance(allocation)
    resumed = run_provisioning(tmp_path / "resume", nico)
    assert resumed.returncode == 0, resumed.stdout
    assert len(instance_posts(nico)) == 1
