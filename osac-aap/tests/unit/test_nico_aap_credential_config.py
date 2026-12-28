import json
from pathlib import Path
import subprocess

import pytest
import yaml


CONFIG_AS_CODE = (
    Path(__file__).resolve().parents[2]
    / "collections/ansible_collections/osac/config_as_code"
)
NICO_CREDENTIAL_NAME = "test-prefix-nico"
READER_CREDENTIAL_NAME = "test-prefix-fulfillment-secret-reader"


def set_nico_environment(monkeypatch):
    monkeypatch.setenv("OSAC_AAP_NICO_ENABLED", "true")
    monkeypatch.setenv("OSAC_AAP_NICO_API_URL", "https://nico.example.com")
    monkeypatch.setenv("OSAC_AAP_NICO_ORG", "osac")
    monkeypatch.setenv("OSAC_AAP_NICO_TOKEN_URL", "https://idp.example.com/token")
    monkeypatch.setenv("OSAC_AAP_NICO_CLIENT_ID", "osac-nico")
    monkeypatch.setenv("OSAC_AAP_NICO_CLIENT_SECRET", "fixture-client-secret")


@pytest.mark.parametrize(
    ("env_var", "variable"),
    [
        ("OSAC_AAP_NICO_API_URL", "aap_nico_api_url"),
        ("OSAC_AAP_NICO_TOKEN_URL", "aap_nico_token_url"),
    ],
)
@pytest.mark.parametrize(
    ("url", "accepted"),
    [
        ("https://nico.example.com/token", True),
        ("http://nico.example.com/token", False),
        ("https:///token", False),
    ],
)
def test_config_as_code_requires_nico_https_endpoints(controller_config, monkeypatch, env_var, variable, url, accepted):
    set_nico_environment(monkeypatch)
    monkeypatch.setenv(env_var, url)

    tasks = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/tasks/main.yml").read_text())
    [validation] = [task for task in tasks if task["name"] == "Validate NICo credential configuration"]
    conditions = validation["block"][1]["ansible.builtin.assert"]["that"]
    endpoint_conditions = [condition for condition in conditions if condition.startswith(f"{variable} ")]

    assert endpoint_conditions
    assert all(controller_config.template("{{ " + condition + " }}") for condition in endpoint_conditions) is accepted


def test_registers_nico_credential(controller_config, monkeypatch):
    set_nico_environment(monkeypatch)

    [credential_type] = [
        item
        for item in controller_config.template("{{ controller_credential_types }}")
        if item["name"] == NICO_CREDENTIAL_NAME
    ]
    [credential] = [
        item
        for item in controller_config.template("{{ controller_credentials }}")
        if item["name"] == NICO_CREDENTIAL_NAME
    ]

    assert credential_type["kind"] == "cloud"
    assert credential["organization"] == "test-org"
    assert credential["credential_type"] == NICO_CREDENTIAL_NAME
    assert credential["update_secrets"] is True
    assert credential["inputs"] == {
        "api_url": "https://nico.example.com",
        "organization": "osac",
        "token_url": "https://idp.example.com/token",
        "client_id": "osac-nico",
        "client_secret": "fixture-client-secret",
    }

    inputs = credential_type["inputs"]
    fields = {field["id"]: field for field in inputs["fields"]}
    assert set(inputs["required"]) == set(fields) == set(credential["inputs"])
    assert all(field["type"] == "string" for field in fields.values())
    assert fields["client_secret"]["secret"] is True

    injectors = json.loads(credential_type["injectors"].replace("{  {", "{{"))
    assert injectors == {
        "file": {"template": "{{ client_secret }}"},
        "env": {
            "NVIDIA_NICO_API_URL": "{{ api_url }}",
            "NVIDIA_NICO_ORG": "{{ organization }}",
            "NVIDIA_NICO_TOKEN_URL": "{{ token_url }}",
            "NVIDIA_NICO_CLIENT_ID": "{{ client_id }}",
            "NVIDIA_NICO_CLIENT_SECRET_FILE": "{{ tower.filename }}",
        },
    }


def test_nico_credential_is_bound_to_bare_metal_lifecycle_templates(controller_config, monkeypatch):
    set_nico_environment(monkeypatch)
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_ISSUER_URL", "https://keycloak.example/realms/osac")
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_API_URL", "https://fulfillment.example:8001")
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_CLIENT_SECRET", "reader-client-secret")

    templates = controller_config.template("{{ controller_templates }}")
    by_name = {template["name"]: template for template in templates}

    for action in ("create", "delete"):
        template = by_name[f"test-prefix-{action}-bare-metal-instance"]
        assert template["credentials"] == [NICO_CREDENTIAL_NAME]
        assert template["instance_groups"] == ["test-prefix-bare-metal-fulfillment-ig"]
        assert template["prevent_instance_group_fallback"] is True
        assert template["ask_credential_on_launch"] is False
    assert by_name["test-prefix-create-compute-instance"]["credentials"] == [READER_CREDENTIAL_NAME]
    assert [
        name
        for name, template in by_name.items()
        if NICO_CREDENTIAL_NAME in template.get("credentials", [])
    ] == [
        "test-prefix-create-bare-metal-instance",
        "test-prefix-delete-bare-metal-instance",
    ]


def test_omits_nico_credential_and_attachments_when_disabled(controller_config, monkeypatch):
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_ISSUER_URL", "https://keycloak.example/realms/osac")
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_API_URL", "https://fulfillment.example:8001")
    monkeypatch.setenv("OSAC_AAP_SECRET_READER_CLIENT_SECRET", "reader-client-secret")

    assert all(
        item["name"] != NICO_CREDENTIAL_NAME
        for item in controller_config.template("{{ controller_credential_types }}")
    )
    assert all(
        item["name"] != NICO_CREDENTIAL_NAME
        for item in controller_config.template("{{ controller_credentials }}")
    )

    templates = controller_config.template("{{ controller_templates }}")
    by_name = {template["name"]: template for template in templates}
    assert by_name["test-prefix-create-compute-instance"]["credentials"] == [READER_CREDENTIAL_NAME]
    assert by_name["test-prefix-create-bare-metal-instance"]["credentials"] == []
    assert by_name["test-prefix-delete-bare-metal-instance"]["credentials"] == []


@pytest.mark.parametrize("retain_other", [True, False])
def test_disabling_nico_removes_existing_bindings(controller_config, retain_other):
    tasks = CONFIG_AS_CODE / "roles/aap/tasks"
    [cleanup] = [task for task in yaml.safe_load((tasks / "main.yml").read_text())
                 if task.get("ansible.builtin.include_tasks") == "detach_credential.yml"]
    bindings = controller_config.template(cleanup["loop"])
    jobs = [binding for binding in bindings if binding["credential"] == NICO_CREDENTIAL_NAME]
    assert [job["template"] for job in jobs] == ["create-bare-metal-instance", "delete-bare-metal-instance"]
    detach = yaml.safe_load((tasks / "detach_credential.yml").read_text())[-1]
    other = [{"id": 11, "name": "unrelated"}] if retain_other else []
    for binding in jobs:
        controller_config.available_variables.update(
            binding=binding,
            aap_managed_templates=[{"id": 4}],
            aap_bound_credentials=[{"id": 10, "name": NICO_CREDENTIAL_NAME}, *other],
        )
        for condition in [cleanup["when"], *detach["when"]]:
            assert controller_config.template("{{ " + condition + " }}")
        result = controller_config.template(detach["ansible.controller.job_template"]["credentials"])
        assert result == [item["id"] for item in other]


@pytest.fixture(scope="module")
def rendered_bootstrap():
    chart_path = Path(__file__).resolve().parents[2] / "charts/aap"
    result = subprocess.run(
        [
            "helm",
            "template",
            "aap-test",
            str(chart_path),
            "--show-only",
            "templates/bootstrap-job.yaml",
            "--show-only",
            "templates/config-as-code-secret.yaml",
            "--set",
            "configAsCode.nicoCredentialsSecretName=custom-nico-credentials",
        ],
        check=True,
        capture_output=True,
        text=True,
        timeout=300,
    )
    documents = list(yaml.safe_load_all(result.stdout))
    job = next(document for document in documents if document["kind"] == "Job")
    config_secret = next(document for document in documents if document["kind"] == "Secret")
    pod = job["spec"]["template"]["spec"]
    init = next(c for c in pod["initContainers"] if c["name"] == "bootstrap-state")
    return init, pod["containers"][0], config_secret


def test_bootstrap_and_scheduled_configuration_read_the_nico_secret(controller_config, monkeypatch, rendered_bootstrap):
    _, bootstrap, config_secret = rendered_bootstrap
    expected_secret = {
        "secretRef": {
            "name": "custom-nico-credentials",
            "optional": True,
        }
    }
    assert expected_secret in bootstrap["envFrom"]

    for name, value in config_secret["stringData"].items():
        monkeypatch.setenv(name, value)
    config_group = next(
        group
        for group in controller_config.available_variables["controller_instance_groups"]
        if group["name"] == "{{ aap_prefix }}-config-as-code-ig"
    )
    pod = yaml.safe_load(controller_config.template(config_group["pod_spec_override"]))
    assert pod["spec"]["containers"][0]["envFrom"] == [
        {"secretRef": {"name": config_secret["metadata"]["name"], "optional": True}},
        expected_secret,
    ]


def test_rotation_between_containers_applies_the_new_credential(rendered_bootstrap, tmp_path, monkeypatch):
    init, bootstrap, _ = rendered_bootstrap
    marker = tmp_path / "marker"
    marker.mkdir()
    manifest = tmp_path / "manifest"
    manifest.mkdir()
    archive = manifest / "license.zip"
    archive.write_text("fixture")
    monkeypatch.setenv("AAP_PROJECT_ARCHIVE_URI", archive.as_uri())
    monkeypatch.setenv("NAMESPACE", "test")
    monkeypatch.setenv("BOOTSTRAP_SKIP_WHEN_UNCHANGED", "true")
    set_nico_environment(monkeypatch)

    def run(script, state):
        script = script.replace("/state/", f"{state}/").replace("/marker/", f"{marker}/")
        script = script.replace("/var/secrets/config-as-code-manifest", str(manifest))
        stubs = 'oc() { echo "oc $*"; }\nansible-playbook() { echo configured; }\n'
        return subprocess.run(
            ["bash", "-c", stubs + script], check=True, capture_output=True, text=True, timeout=10
        ).stdout

    for attempt, changed in enumerate((True, False, True, False)):
        state = tmp_path / str(attempt)
        state.mkdir()
        run(init["command"][-1], state)
        if attempt == 2:
            monkeypatch.setenv("OSAC_AAP_NICO_CLIENT_SECRET", "rotated-fixture")
        output = run(bootstrap["args"][-1], state)
        assert ("configured" in output.splitlines()) is changed
        assert "rotated-fixture" not in output
        if changed:
            patch = json.loads(output.splitlines()[-1].split(" -p ")[1])
            (marker / "identity").write_text(patch["data"]["identity"])
