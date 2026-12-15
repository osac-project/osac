import json
from pathlib import Path

import pytest
import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import lookup_loader
from ansible.template import Templar
from ansible_collections.osac.service.plugins.test.fulfillment_api_url import fulfillment_api_url


CONFIG_AS_CODE = (
    Path(__file__).resolve().parents[2]
    / "collections/ansible_collections/osac/config_as_code"
)
ISSUER_URL = "https://keycloak.example/realms/osac"
API_URL = "https://fulfillment.example:8001"
CREDENTIAL_NAME = "test-prefix-fulfillment-secret-reader"
CLIENT_SECRET_FIXTURE = "fixture-client-secret"
FLASHBLADE_CREDENTIAL_NAME = "test-prefix-flashblade-admin"
FLASHBLADE_TOKEN_FIXTURE = "fixture-fb-api-token"
FLASHBLADE_URL = "https://flashblade.example"


@pytest.fixture
def controller_config(monkeypatch):
    monkeypatch.setitem(lookup_loader.aliases, "ansible.builtin.env", "env")
    monkeypatch.setenv("AAP_PREFIX", "test-prefix")
    monkeypatch.setenv("AAP_ORGANIZATION_NAME", "test-org")
    monkeypatch.delenv("OSAC_AAP_SECRET_READER_ISSUER_URL", raising=False)
    monkeypatch.delenv("OSAC_AAP_SECRET_READER_API_URL", raising=False)
    monkeypatch.delenv("OSAC_AAP_SECRET_READER_CLIENT_SECRET", raising=False)
    monkeypatch.delenv("PUREFB_API", raising=False)
    monkeypatch.delenv("PUREFB_URL", raising=False)

    config = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/defaults/main.yml").read_text()) or {}
    config.update(yaml.safe_load((CONFIG_AS_CODE / "playbooks/vars/config.yml").read_text()))
    config.update(yaml.safe_load((CONFIG_AS_CODE / "roles/aap/vars/controller.yml").read_text()))
    config["omit"] = "__omit__"

    return Templar(loader=DataLoader(), variables=config)


def test_registers_fulfillment_secret_reader_credential(controller_config, monkeypatch):
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_ISSUER_URL", ISSUER_URL)
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_API_URL", API_URL)
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_CLIENT_SECRET", CLIENT_SECRET_FIXTURE)

    [credential_type] = controller_config.template("{{ controller_credential_types }}")
    [credential] = controller_config.template("{{ controller_credentials }}")

    assert credential_type["name"] == CREDENTIAL_NAME
    assert credential_type["kind"] == "cloud"
    assert credential["name"] == CREDENTIAL_NAME
    assert credential["credential_type"] == CREDENTIAL_NAME
    assert credential["organization"] == "test-org"
    assert credential["update_secrets"] is True
    assert controller_config.template("{{ controller_configuration_credentials_secure_logging }}") is True
    assert credential["inputs"] == {
        "client_id": "osac-aap-secret-reader",
        "client_secret": CLIENT_SECRET_FIXTURE,
        "issuer_url": ISSUER_URL,
        "api_url": API_URL,
    }

    inputs = credential_type["inputs"]
    fields = {field["id"]: field for field in inputs["fields"]}
    assert set(inputs["required"]) == set(fields) == set(credential["inputs"])
    assert all(field["type"] == "string" for field in fields.values())
    assert fields["client_secret"]["secret"] is True

    # Controller's credential-types role restores the split opening braces.
    injectors = json.loads(credential_type["injectors"].replace("{  {", "{{"))
    assert injectors == {
        "file": {"template": "{{ client_secret }}"},
        "env": {
            "OSAC_FULFILLMENT_CLIENT_SECRET_FILE": "{{ tower.filename }}",
            "OSAC_FULFILLMENT_CLIENT_ID": "{{ client_id }}",
            "OSAC_FULFILLMENT_ISSUER_URL": "{{ issuer_url }}",
            "OSAC_FULFILLMENT_INTERNAL_API_URL": "{{ api_url }}",
            "OSAC_FULFILLMENT_CA_FILE": "/etc/ca-bundle/bundle.pem",
        },
    }


def test_omits_reader_credentials_without_a_fulfillment_issuer(controller_config):
    assert controller_config.template("{{ controller_credential_types }}") == []
    assert controller_config.template("{{ controller_credentials }}") == []


def test_flashblade_admin_is_off_by_default_even_with_pure_env(controller_config, monkeypatch):
    monkeypatch.setenv("PUREFB_API", FLASHBLADE_TOKEN_FIXTURE)
    monkeypatch.setenv("PUREFB_URL", FLASHBLADE_URL)

    assert controller_config.template("{{ aap_flashblade_admin_enabled }}") is False
    assert all(
        item["name"] != FLASHBLADE_CREDENTIAL_NAME
        for item in controller_config.template("{{ controller_credential_types }}")
    )
    assert all(
        item["name"] != FLASHBLADE_CREDENTIAL_NAME
        for item in controller_config.template("{{ controller_credentials }}")
    )


def test_registers_flashblade_admin_credential(controller_config, monkeypatch):
    monkeypatch.setenv("PUREFB_API", FLASHBLADE_TOKEN_FIXTURE)
    monkeypatch.setenv("PUREFB_URL", FLASHBLADE_URL)
    controller_config.available_variables["aap_flashblade_admin_enabled"] = True

    credential_types = controller_config.template("{{ controller_credential_types }}")
    credentials = controller_config.template("{{ controller_credentials }}")
    [credential_type] = [item for item in credential_types if item["name"] == FLASHBLADE_CREDENTIAL_NAME]
    [credential] = [item for item in credentials if item["name"] == FLASHBLADE_CREDENTIAL_NAME]

    assert credential_type["kind"] == "cloud"
    assert credential["credential_type"] == FLASHBLADE_CREDENTIAL_NAME
    assert credential["organization"] == "test-org"
    assert credential["update_secrets"] is True
    assert credential["inputs"] == {
        "api_token": FLASHBLADE_TOKEN_FIXTURE,
        "fb_url": FLASHBLADE_URL,
    }

    inputs = credential_type["inputs"]
    fields = {field["id"]: field for field in inputs["fields"]}
    assert set(inputs["required"]) == set(fields) == set(credential["inputs"])
    assert all(field["type"] == "string" for field in fields.values())
    assert fields["api_token"]["secret"] is True

    # Controller's credential-types role restores the split opening braces.
    injectors = json.loads(credential_type["injectors"].replace("{  {", "{{"))
    assert injectors == {
        "env": {
            "PUREFB_API": "{{ api_token }}",
            "PUREFB_URL": "{{ fb_url }}",
        }
    }


def test_flashblade_admin_credential_is_bound_only_to_realm_provisioning(controller_config, monkeypatch):
    monkeypatch.setenv("PUREFB_API", FLASHBLADE_TOKEN_FIXTURE)
    monkeypatch.setenv("PUREFB_URL", FLASHBLADE_URL)
    controller_config.available_variables["aap_flashblade_admin_enabled"] = True

    templates = controller_config.template("{{ controller_templates }}")
    [template] = [item for item in templates if item["name"] == "test-prefix-provision-pure-realms"]
    assert template["playbook"] == "osac-aap/playbook_osac_provision_pure_realms.yml"
    assert template["credentials"] == [FLASHBLADE_CREDENTIAL_NAME]

    bound = [item["name"] for item in templates if item.get("credentials") == [FLASHBLADE_CREDENTIAL_NAME]]
    assert bound == ["test-prefix-provision-pure-realms"]


def test_flashblade_opt_out_detaches_the_realm_template_credential():
    """The dispatcher omits an empty list, so opt-out needs an explicit clear."""
    tasks = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/tasks/main.yml").read_text())
    [detach] = [
        task for task in tasks
        if task["name"] == "Detach the FlashBlade admin credential when the template is disabled"
    ]
    module = detach["ansible.controller.job_template"]
    assert module["name"] == "{{ aap_prefix }}-provision-pure-realms"
    assert module["credentials"] == []
    assert detach["when"] == [
        "not (aap_flashblade_admin_enabled | bool)",
        "(_aap_flashblade_template_lookup.json.count | default(0) | int) > 0",
    ]

    [lookup] = [
        task for task in tasks
        if task["name"] == "Look up the FlashBlade realm job template when the flag is disabled"
    ]
    assert lookup["when"] == "not (aap_flashblade_admin_enabled | bool)"
    assert lookup["register"] == "_aap_flashblade_template_lookup"
    lookup_uri = lookup["ansible.builtin.uri"]
    assert "provision-pure-realms" in lookup_uri["url"]
    # The lookup matches ansible.controller's route selection instead of
    # assuming the direct-AWX prefix.
    assert "_aap_flashblade_api_prefix" in lookup_uri["url"]
    assert lookup_uri["headers"] == "{{ _aap_flashblade_lookup_headers }}"
    assert lookup_uri["force_basic_auth"] == "{{ (_aap_flashblade_lookup_headers | length) == 0 }}"

    [auth] = [
        task for task in tasks
        if task["name"] == "Set the FlashBlade realm lookup authentication"
    ]
    headers = auth["ansible.builtin.set_fact"]["_aap_flashblade_lookup_headers"]
    assert "Authorization" in headers
    assert "aap_token" in headers

    [root] = [
        task for task in tasks
        if task["name"] == "Read the automation controller API root to learn its route prefix"
    ]
    assert root["ansible.builtin.uri"]["url"] == "{{ aap_hostname | regex_replace('/+$', '') }}/api/"


@pytest.mark.parametrize(
    ("api_root", "expected"),
    [
        ({"apis": {"controller": {"path": "/api/controller/v2/"}}}, "/api/controller/v2"),
        ({"apis": {"awx": {"path": "/api/v2/"}}}, "/api/v2"),
        ({"available_versions": {"v2": "/api/v2/"}}, "/api/v2"),
        ({}, "/api/v2"),
    ],
)
def test_flashblade_lookup_uses_the_deployment_controller_route(
    controller_config, monkeypatch, api_root, expected
):
    """AAP gateways and direct AWX deployments expose different route prefixes."""
    monkeypatch.delenv("CONTROLLER_OPTIONAL_API_URLPATTERN_PREFIX", raising=False)
    tasks = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/tasks/main.yml").read_text())
    [select] = [
        task for task in tasks
        if task["name"] == "Select the automation controller API prefix"
    ]
    expression = select["ansible.builtin.set_fact"]["_aap_flashblade_api_prefix"]

    templar = Templar(
        loader=DataLoader(),
        variables={**controller_config.available_variables, "_aap_api_root": {"json": api_root}},
    )
    assert templar.template(expression) == expected


@pytest.mark.parametrize(
    ("url", "accepted"),
    [
        (API_URL, True),
        ("https://[2001:db8::1]:8001/", True),
        ("https://fulfillment.example/route", False),
        ("https://fulfillment.example?query=1", False),
        ("https://fulfillment.example#", False),
        ("https://user@fulfillment.example", False),
        ("https://fulfillment.example:invalid", False),
        ("https://fulfillment.example:65536", False),
        ("https://fulfillment example", False),
        ("http://fulfillment.example", False),
        ("", False),
    ],
)
def test_bootstrap_requires_fulfillment_api_listener_root(controller_config, monkeypatch, url, accepted):
    controller_config.environment.tests["osac.service.fulfillment_api_url"] = fulfillment_api_url
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_API_URL", url)
    tasks = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/tasks/main.yml").read_text())
    [validation] = [task for task in tasks if task["name"] == "Validate Fulfillment Secret reader configuration"]
    conditions = validation["block"][1]["ansible.builtin.assert"]["that"]
    [condition] = [condition for condition in conditions if "aap_fulfillment_reader_api_url" in condition]
    assert controller_config.template("{{ " + condition + " }}") is accepted
