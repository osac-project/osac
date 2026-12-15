"""Unit and contract tests for the pure_storage provider role."""

import base64
import json
import secrets
from pathlib import Path

import yaml  # type: ignore[import-untyped]
from ansible.parsing.dataloader import DataLoader  # type: ignore[import-not-found]
from ansible.template import Templar  # type: ignore[import-not-found]

REPO_ROOT = Path(__file__).resolve().parents[2]


class _Redacted(str):
    """A string that compares, hashes, and encodes like its value but never
    prints it, so password-bearing test inputs stay out of assertion output."""

    def __repr__(self) -> str:
        return "'<redacted>'"


def _redacted_b64(value: str) -> str:
    """Return the base64 encoding of value, redacted in test output."""
    return _Redacted(base64.b64encode(str.encode(value)).decode("ascii"))


# Non-secret test credentials, generated per run so no credential-shaped
# literal lives in the test source.
FIXTURE_TOKEN = _Redacted(secrets.token_hex(16))
PURE_ROLE_DIR = (
    REPO_ROOT
    / "collections"
    / "ansible_collections"
    / "osac"
    / "templates"
    / "roles"
    / "pure_storage"
)


def _load_yaml(path: Path):
    """Parse and return the YAML document at the given path."""
    return yaml.safe_load(path.read_text(encoding="utf-8"))


def _find_task(tasks: list[dict], name: str) -> dict:
    """Return the first task whose name matches exactly, descending into
    block/rescue/always so callers need not know a task's nesting."""
    for task in tasks:
        if not isinstance(task, dict):
            continue
        if task.get("name") == name:
            return task
        for section in ("block", "rescue", "always"):
            nested = task.get(section)
            if not isinstance(nested, list):
                continue
            try:
                return _find_task(nested, name)
            except AssertionError:
                pass
    raise AssertionError(f"Task {name!r} not found")


def _render(expression, variables: dict):
    """Render a Jinja expression or data structure using Ansible's Templar."""
    templar = Templar(loader=DataLoader(), variables=variables)
    return templar.template(expression)


def _str_value_preserved(value: str) -> bool:
    """Report whether str() keeps the value intact, without returning it."""
    return str(value).strip() == value and len(str(value)) == len(value)


def _b64_round_trips(value: str) -> bool:
    """Report whether the redacted base64 decodes back to value, without returning it."""
    return base64.b64decode(_redacted_b64(value)).decode() == value


def test_fixture_token_is_redacted_in_output():
    """The fixture token behaves like its value but never prints it.

    Comparisons that would produce an unredacted string run inside helpers that
    return only a bool, so pytest's assertion output never shows the value.
    """
    assert repr(FIXTURE_TOKEN) == "'<redacted>'"
    assert repr({"api_token": FIXTURE_TOKEN}) == "{'api_token': '<redacted>'}"
    assert len(FIXTURE_TOKEN) == 32
    assert _str_value_preserved(FIXTURE_TOKEN)
    assert _render("{{ t | string | trim | length }}", {"t": FIXTURE_TOKEN}) == 32
    assert repr(_redacted_b64(FIXTURE_TOKEN)) == "'<redacted>'"
    assert _b64_round_trips(FIXTURE_TOKEN)


def test_pure_meta_declares_nfs_provider():
    """Verify meta/osac.yaml declares storage_provider, pure strategy, and NFS capabilities."""
    meta = _load_yaml(PURE_ROLE_DIR / "meta" / "osac.yaml")
    assert meta["template_type"] == "storage_provider"
    assert meta["implementation_strategy"] == "pure"
    assert meta["capabilities"]["supported_protocols"] == ["nfs"]
    assert "vmaas" in meta["capabilities"]["provisioning_targets"]


def test_pure_defaults_use_portworx_provisioner():
    """Verify defaults/main.yaml uses pxd.portworx.com provisioner."""
    defaults = _load_yaml(PURE_ROLE_DIR / "defaults" / "main.yaml")
    assert defaults["pure_storage_csi_provisioner"] == "pxd.portworx.com"
    assert defaults["pure_storage_nfs_server_suffix"] == "nfs-server"
    assert defaults["pure_storage_export_policy_suffix"] == "export-policy"
    assert defaults["pure_storage_nfs_version"] == "nfsvers=4.1"


def test_pure_credential_extraction_from_hub_secret():
    """Render credential extraction from hub Secret using Templar."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    # Find the credential extraction task
    extract_task = _find_task(
        tasks, "Extract Realm credentials and metadata from hub Secret"
    )

    # Create mock hub Secret with TEST-NET addresses
    hub_secret_data = {
        "api_token": _redacted_b64("test-realm-token"),
        "mgmt_endpoint": _redacted_b64("192.0.2.10"),
        "nfs_endpoint": _redacted_b64("192.0.2.20"),
        "nfs_server": _redacted_b64("test-realm::nfs-server"),
        "nfs_policy": _redacted_b64("test-realm::export-policy"),
        "realm_name": _redacted_b64("test-realm"),
    }

    variables = {
        "_pure_hub_secret": {
            "resources": [{"data": hub_secret_data}]
        }
    }

    # Render each extraction
    facts = extract_task["ansible.builtin.set_fact"]
    api_token = _render(facts["_pure_api_token"], variables)
    mgmt_endpoint = _render(facts["_pure_mgmt_endpoint"], variables)
    nfs_endpoint = _render(facts["_pure_nfs_endpoint"], variables)
    nfs_server = _render(facts["_pure_nfs_server"], variables)
    nfs_policy = _render(facts["_pure_nfs_policy"], variables)
    realm_name = _render(facts["_pure_realm_name"], variables)

    # Note: render() returns _Redacted objects, compare without decoding
    assert str(api_token) == "test-realm-token"
    assert mgmt_endpoint == "192.0.2.10"
    assert nfs_endpoint == "192.0.2.20"
    assert nfs_server == "test-realm::nfs-server"
    assert nfs_policy == "test-realm::export-policy"
    assert str(realm_name) == "test-realm"


def test_pure_realm_scoped_resource_names():
    """Verify Realm-scoped resource name formatting (<realm>::<resource>)."""
    # Test that nfs_server and nfs_policy use the realm::resource pattern
    realm_name = "test-realm-1"
    nfs_server_suffix = "nfs-server"
    export_policy_suffix = "export-policy"

    # Expected format from setup.yaml
    expected_nfs_server = f"{realm_name}::{nfs_server_suffix}"
    expected_nfs_policy = f"{realm_name}::{export_policy_suffix}"

    assert expected_nfs_server == "test-realm-1::nfs-server"
    assert expected_nfs_policy == "test-realm-1::export-policy"

    # Verify the pattern works with the template
    variables = {
        "realm_name": realm_name,
        "pure_storage_nfs_server_suffix": nfs_server_suffix,
        "pure_storage_export_policy_suffix": export_policy_suffix,
    }

    nfs_server = _render(
        "{{ realm_name }}::{{ pure_storage_nfs_server_suffix }}",
        variables
    )
    nfs_policy = _render(
        "{{ realm_name }}::{{ pure_storage_export_policy_suffix }}",
        variables
    )

    assert nfs_server == expected_nfs_server
    assert nfs_policy == expected_nfs_policy


def test_pure_storageclass_parameters():
    """Render OSAC CSI StorageClass routing parameters."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    # Find the StorageClass creation task
    sc_task = _find_task(tasks, "Create StorageClass per tier")

    # Test variables
    variables = {
        "pure_storage_nfs_version": "nfsvers=4.1",
        "tenant_name": "test-tenant",
        "_pure_backend_id": "be-test",
        "item": {"name": "default", "tier": "default", "protocol": "nfs"},
    }

    # Render OSAC CSI provisioner
    provisioner = _render(
        sc_task["kubernetes.core.k8s"]["definition"]["provisioner"],
        variables
    )
    assert provisioner == "csi.osac.openshift.io"

    # Render OSAC CSI routing parameters
    params = _render(
        sc_task["kubernetes.core.k8s"]["definition"]["parameters"],
        variables
    )

    assert params["tier"] == "default"
    assert params["tenant"] == "test-tenant"
    # external-provisioner treats an empty secret-name string as a specified,
    # invalid Secret, so the role must omit these keys entirely.
    for removed_key in (
        "csi.storage.k8s.io/provisioner-secret-name",
        "csi.storage.k8s.io/provisioner-secret-namespace",
        "csi.storage.k8s.io/controller-publish-secret-name",
        "csi.storage.k8s.io/controller-publish-secret-namespace",
        "csi.storage.k8s.io/node-stage-secret-name",
        "csi.storage.k8s.io/node-stage-secret-namespace",
        "csi.storage.k8s.io/node-publish-secret-name",
        "csi.storage.k8s.io/node-publish-secret-namespace",
    ):
        assert removed_key not in params

    # Render mount options
    mount_opts = _render(
        sc_task["kubernetes.core.k8s"]["definition"]["mountOptions"],
        variables
    )
    assert mount_opts == ["nfsvers=4.1", "tcp"]


def test_legacy_storageclass_scan_covers_partial_sets():
    """A legacy StorageClass is detected even when the expected set is incomplete."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml")
    removed = _find_task(
        tasks, "Record the StorageClass parameters this role no longer sets"
    )
    scan = _find_task(
        tasks, "Find StorageClasses that still carry the removed empty parameters"
    )
    assert "when" not in scan

    legacy = {
        "metadata": {"name": "pure-nfs-test-tenant-default"},
        "parameters": {
            "tier": "default",
            "csi.storage.k8s.io/provisioner-secret-name": "",
        },
    }
    current = {
        "metadata": {"name": "pure-nfs-test-tenant-fast"},
        "parameters": {"tier": "fast"},
    }
    found = _render(
        scan["ansible.builtin.set_fact"]["_pure_legacy_sc_names"],
        {
            "_pure_sc_checks": {"resources": [legacy, current]},
            "_pure_removed_sc_parameter_keys": removed["ansible.builtin.set_fact"][
                "_pure_removed_sc_parameter_keys"
            ],
        },
    )
    assert found == ["pure-nfs-test-tenant-default"]


def test_backend_qualified_allocation_is_adopted_for_the_same_backend():
    """An upgraded tenant reuses the Realm recorded under the old Secret name."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    task = _find_task(
        tasks, "Adopt the backend-qualified allocation owned by this tenant and backend"
    )
    conditions = task["when"]
    variables = {
        "_pure_existing_secret": {"resources": []},
        "_pure_legacy_existing_secret": {
            "resources": [
                {
                    "metadata": {
                        "labels": {
                            "osac.openshift.io/storage-backend-id": "be-test",
                            "osac.openshift.io/tenant": "acme",
                        }
                    }
                }
            ]
        },
        "_pure_backend_id": "be-test",
        "tenant_name": "acme",
    }
    assert all(_render("{{ " + condition + " }}", variables) for condition in conditions)

    # A same-named Secret that another tenant owns must never be adopted.
    variables["_pure_legacy_existing_secret"] = {
        "resources": [
            {
                "metadata": {
                    "labels": {
                        "osac.openshift.io/storage-backend-id": "be-test",
                        "osac.openshift.io/tenant": "acme-be-test",
                    }
                }
            }
        ]
    }
    assert not _render("{{ " + conditions[3] + " }}", variables)

    variables["_pure_legacy_existing_secret"] = {
        "resources": [
            {
                "metadata": {
                    "labels": {
                        "osac.openshift.io/storage-backend-id": "other",
                        "osac.openshift.io/tenant": "acme",
                    }
                }
            }
        ]
    }
    assert not _render("{{ " + conditions[2] + " }}", variables)


def test_backend_qualified_cleanup_deletes_only_the_owned_object():
    """The post-rename delete pins tenant, backend, and the read revision."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    task = _find_task(
        tasks, "Remove the owned backend-qualified allocation Secret after the rename"
    )
    variables = {
        "_pure_legacy_existing_secret": {
            "resources": [
                {
                    "metadata": {
                        "uid": "uid-1",
                        "labels": {
                            "osac.openshift.io/storage-backend-id": "be-test",
                            "osac.openshift.io/tenant": "acme",
                        },
                    }
                }
            ]
        },
        "_pure_backend_id": "be-test",
        "tenant_name": "acme",
    }
    assert all(_render("{{ " + condition + " }}", variables) for condition in task["when"])
    module = task["kubernetes.core.k8s"]
    assert module["delete_options"]["preconditions"]["uid"] == (
        "{{ _pure_legacy_existing_secret.resources[0].metadata.uid }}"
    )

    variables["_pure_legacy_existing_secret"]["resources"][0]["metadata"]["labels"][
        "osac.openshift.io/tenant"
    ] = "acme-be-test"
    assert not _render("{{ " + task["when"][2] + " }}", variables)


def test_teardown_removes_the_owned_pre_rename_allocation():
    """Teardown cleans a legacy copy a failed setup migration left behind."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "teardown_backend.yaml")
    lookups = {
        "_pure_teardown_config": {"resources": []},
        "_pure_teardown_legacy_config": {
            "resources": [
                {
                    "metadata": {
                        "uid": "uid-1",
                        "labels": {
                            "osac.openshift.io/storage-backend-id": "be-test",
                            "osac.openshift.io/tenant": "acme",
                        },
                    },
                    "data": {"realm_name": base64.b64encode(b"acme").decode()},
                }
            ]
        },
        "tenant_name": "acme",
        "_pure_backend_id": "be-test",
    }
    # Derive the ownership facts from the role itself rather than stubbing
    # them, so the selection below is exercised through the same chain the
    # playbook runs: no primary Secret, one legacy Secret this tenant owns.
    record = _find_task(tasks, "Record whether the primary hub Secret is owned by this tenant")
    owned = {
        name: _render(expression, lookups)
        for name, expression in record["ansible.builtin.set_fact"].items()
    }
    assert owned["_pure_teardown_primary_owned"] is False
    assert owned["_pure_teardown_legacy_owned"] is True

    select = _find_task(tasks, "Select the allocation Secret owned by this tenant and backend")
    rendered = _render(
        select["ansible.builtin.set_fact"]["_pure_teardown_allocation"],
        {**lookups, **owned},
    )
    assert rendered["metadata"]["uid"] == "uid-1"

    task = _find_task(
        tasks, "Delete the owned pre-rename allocation Secret from the hub cluster"
    )
    variables = {
        "_pure_teardown_legacy_config": {"resources": [{"metadata": {"uid": "uid-1",
            "labels": {
                "osac.openshift.io/storage-backend-id": "be-test",
                "osac.openshift.io/tenant": "acme",
            }}}]},
        "tenant_name": "acme",
        "_pure_backend_id": "be-test",
    }
    assert all(_render("{{ " + condition + " }}", variables) for condition in task["when"])
    module = task["kubernetes.core.k8s"]
    assert module["delete_options"]["preconditions"]["uid"] == (
        "{{ _pure_teardown_legacy_config.resources[0].metadata.uid }}"
    )

    variables["_pure_teardown_legacy_config"]["resources"][0]["metadata"]["labels"][
        "osac.openshift.io/tenant"
    ] = "acme-be-test"
    assert not _render("{{ " + task["when"][1] + " }}", variables)


def test_existing_allocation_endpoint_is_canonicalized():
    """:443 and a scheme name the same listener during re-onboarding."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    task = _find_task(tasks, "Read existing allocation from hub Secret")
    expression = task["ansible.builtin.set_fact"]["_pure_existing_config"]
    values = {
        "realm_name": base64.b64encode(b"acme").decode(),
        "nfs_server": base64.b64encode(b"acme::nfs").decode(),
        "nfs_policy": base64.b64encode(b"acme::policy").decode(),
        "api_token": base64.b64encode(b"token").decode(),
        "mgmt_endpoint": base64.b64encode(b"https://fb.example:443/").decode(),
        "nfs_endpoint": base64.b64encode(b"fb.example").decode(),
    }
    rendered = _render(
        expression, {"_pure_existing_secret": {"resources": [{"data": values}]}}
    )
    assert rendered["mgmt_endpoint"] == "fb.example"


def test_realm_selection_canonicalizes_the_pool_endpoint():
    """A pool Secret storing :443 still matches the backend endpoint."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    task = _find_task(tasks, "Find available Realms for this backend")
    expression = task["ansible.builtin.set_fact"]["_pure_available_realms"]
    pool_entry = {"realm_name": "acme", "secret_name": "pure-realm-acme"}
    rendered = _render(
        expression,
        {
            "_pure_realm_pool": [pool_entry],
            "_pure_claimed_realms": [],
            "_pure_all_realm_secrets": {
                "resources": [
                    {
                        "metadata": {"name": "pure-realm-acme"},
                        "data": {
                            "mgmt_endpoint": base64.b64encode(b"fb.example:443").decode()
                        },
                    }
                ]
            },
            "_pure_backend_endpoint": "fb.example",
        },
    )
    assert rendered == [pool_entry]


def test_token_refresh_accepts_an_equivalent_pool_endpoint():
    """Refreshing the token must not reject the same listener without :443."""
    tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    task = _find_task(tasks, "Fail when the pool credential now records another Realm or endpoint")
    conditions = task["ansible.builtin.assert"]["that"]
    variables = {
        "_pure_existing_pool_secret": {
            "resources": [
                {
                    "data": {
                        "realm_name": base64.b64encode(b"acme").decode(),
                        "mgmt_endpoint": base64.b64encode(b"https://fb.example:443").decode(),
                    }
                }
            ]
        },
        "_pure_realm_name": "acme",
        "_pure_mgmt_endpoint": "fb.example",
    }
    assert all(_render("{{ " + condition + " }}", variables) for condition in conditions)


def test_pure_csi_secret_format():
    """Verify CSI Secret format matches Pure driver requirements."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    # Find the CSI Secret creation task
    secret_task = _find_task(tasks, "Create pure.json Secret for CSI driver")

    # Test variables with TEST-NET addresses
    variables = {
        "_pure_mgmt_endpoint": "192.0.2.10",
        "_pure_nfs_endpoint": "192.0.2.20",
        "_pure_api_token": FIXTURE_TOKEN,
        "_pure_realm_name": "test-realm",
        "_pure_csi_secret_name": "pure-csi-secret-be-test",
        "tenant_namespace": "test-tenant-ns",
        "tenant_name": "test-tenant",
        "_pure_backend_id": "be-test",
    }

    # Render the stringData pure.json field
    rendered = _render(
        secret_task["kubernetes.core.k8s"]["definition"]["stringData"]["pure.json"],
        variables
    )

    # Templar native types turn JSON-shaped output into a dict on some
    # ansible-core versions and leave it a string on others.
    pure_json = rendered if isinstance(rendered, dict) else json.loads(rendered)

    # Verify structure
    assert "FlashBlades" in pure_json
    assert len(pure_json["FlashBlades"]) == 1

    fb = pure_json["FlashBlades"][0]
    assert fb["MgmtEndPoint"] == "192.0.2.10"
    assert fb["NFSEndPoint"] == "192.0.2.20"
    assert fb["Realm"] == "test-realm"
    # Token should be redacted in output but present in structure
    assert "APIToken" in fb
    assert fb["Realm"] == "test-realm"


def test_pure_storageclass_naming_convention():
    """Verify StorageClass names stay unambiguous for hyphenated tenant/tier pairs."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    entries_task = _find_task(tasks, "Build expected StorageClass entries per tier")

    test_cases = [
        {"tenant": "tenant-a", "tier": "default", "protocol": "nfs", "expected": "pure-nfs-tenant-a-default-e009ee5a"},
        {"tenant": "tenant-b", "tier": "fast", "protocol": "nfs", "expected": "pure-nfs-tenant-b-fast-1333857a"},
    ]

    for case in test_cases:
        entries = _render(
            entries_task["ansible.builtin.set_fact"]["_pure_expected_sc_entries"],
            {
                "tenant_name": case["tenant"],
                "_provider_tiers": [{"name": case["tier"], "protocol": case["protocol"]}],
            },
        )
        assert entries == [{"name": case["expected"], "tier": case["tier"]}]

    # Two different (tenant, tier) pairs that concatenate to the same string
    # must still produce different StorageClass names.
    names = []
    for tenant, tier in (("a-b", "c"), ("a", "b-c")):
        entries = _render(
            entries_task["ansible.builtin.set_fact"]["_pure_expected_sc_entries"],
            {"tenant_name": tenant, "_provider_tiers": [{"name": tier, "protocol": "nfs"}]},
        )
        names.append(entries[0]["name"])
    assert names[0] != names[1]


def test_pure_expected_storageclass_names():
    """Verify expected StorageClass name list generation."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    # Find the task that builds expected SC names
    sc_names_task = _find_task(tasks, "Build expected StorageClass entries per tier")

    # Test variables
    variables = {
        "tenant_name": "test-tenant",
        "_provider_tiers": [
            {"name": "default", "protocol": "nfs"},
            {"name": "fast", "protocol": "nfs"},
        ],
    }

    # Render the expected SC names list
    expected_names = _render(
        sc_names_task["ansible.builtin.set_fact"]["_pure_expected_sc_names"],
        variables
    )

    assert expected_names == [
        "pure-nfs-test-tenant-default-1d7f3ce4",
        "pure-nfs-test-tenant-fast-c6d3f690",
    ]
    entries = _render(
        sc_names_task["ansible.builtin.set_fact"]["_pure_expected_sc_entries"],
        variables
    )
    assert entries == [
        {"name": "pure-nfs-test-tenant-default-1d7f3ce4", "tier": "default"},
        {"name": "pure-nfs-test-tenant-fast-c6d3f690", "tier": "fast"},
    ]


def test_pure_csi_secret_name_format():
    """Verify CSI Secret naming convention."""
    ensure_sc_path = PURE_ROLE_DIR / "tasks" / "ensure_storage_class.yaml"
    tasks = _load_yaml(ensure_sc_path)

    # Find the task that sets CSI Secret name
    secret_name_task = _find_task(tasks, "Set the tenant- and backend-scoped CSI Secret name")

    # Test variables
    variables = {
        "tenant_name": "tenant-a",
        "_pure_backend_id": "be-pure",
    }

    # Render the secret name
    secret_name = _render(
        secret_name_task["ansible.builtin.set_fact"]["_pure_csi_secret_name"],
        variables
    )

    assert secret_name == "pure-csi-secret-4b466c8d35ad9d40"


def test_pure_export_policy_suffix():
    """Verify export policy suffix is 'export-policy' not 'nfs-export'."""
    defaults = _load_yaml(PURE_ROLE_DIR / "defaults" / "main.yaml")

    # This was a bug fix - ensure it stays correct
    assert defaults["pure_storage_export_policy_suffix"] == "export-policy"
    assert defaults["pure_storage_export_policy_suffix"] != "nfs-export"


def test_controller_identity_is_scoped_to_its_own_secret():
    """Each controller gets its own ServiceAccount, a resourceNames Role, and a
    per-tenant ClusterRoleBinding instead of a namespace-wide group grant."""
    setup_tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    variables = {
        "tenant_name": "tenant-a",
        "pure_storage_controller_service_account": "pure-vendor-sa",
        "pure_storage_controller_cluster_role": "osac-csi-backends-pure",
        "pure_storage_backends_namespace": "osac-csi-backends",
        "_pure_backend_id": "be-pure",
    }
    names_task = _find_task(
        setup_tasks, "Compute tenant hash for per-tenant controller resources"
    )
    for fact in ("_pure_tenant_hash", "_pure_controller_service_account",
                 "_pure_controller_secret_role",
                 "_pure_controller_cluster_role_binding"):
        variables[fact] = _render(
            names_task["ansible.builtin.set_fact"][fact], variables
        )

    service_account = _find_task(setup_tasks, "Create a ServiceAccount for the tenant controller")
    cluster_binding = _find_task(
        setup_tasks, "Bind the cluster-scoped ClusterRole to the tenant controller"
    )
    role = _find_task(setup_tasks, "Create a Secret-scoped Role for the tenant controller")
    binding = _find_task(setup_tasks, "Bind the Secret-scoped Role to the tenant controller")
    deployment = _find_task(setup_tasks, "Create Portworx controller Deployment for tenant")

    expected_account = _render(
        service_account["kubernetes.core.k8s"]["definition"]["metadata"]["name"], variables
    )
    assert expected_account == "pure-vendor-sa-80a707af7dc77ee1"

    # Cluster-scoped permissions go only to this tenant's ServiceAccount.
    crb = cluster_binding["kubernetes.core.k8s"]["definition"]
    assert crb["kind"] == "ClusterRoleBinding"
    assert _render(crb["metadata"]["name"], variables) == "pure-vendor-crb-80a707af7dc77ee1"
    crb_subject = crb["subjects"][0]
    assert crb_subject["kind"] == "ServiceAccount"
    assert _render(crb_subject["name"], variables) == expected_account
    assert _render(crb["roleRef"]["name"], variables) == "osac-csi-backends-pure"

    role_name = _render(role["kubernetes.core.k8s"]["definition"]["metadata"]["name"], variables)
    rule = role["kubernetes.core.k8s"]["definition"]["rules"][0]
    # resourceNames must name only this tenant's Secret.
    assert _render(rule["resourceNames"], variables) == [
        "px-pure-secret-80a707af7dc77ee1"
    ]
    assert rule["verbs"] == ["get", "list", "watch"]

    subject = binding["kubernetes.core.k8s"]["definition"]["subjects"][0]
    assert _render(subject["name"], variables) == expected_account
    assert _render(binding["kubernetes.core.k8s"]["definition"]["roleRef"]["name"], variables) == role_name

    assert _render(
        deployment["kubernetes.core.k8s"]["definition"]["spec"]["template"]["spec"][
            "serviceAccountName"
        ],
        variables,
    ) == expected_account


def test_teardown_removes_the_scoped_identity():
    """Backend teardown deletes the ServiceAccount and Secret-scoped RBAC."""
    teardown_tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "teardown_backend.yaml")
    delete = _find_task(teardown_tasks, "Remove the tenant's controller resources")
    variables = {
        "tenant_name": "tenant-a",
        "pure_storage_controller_service_account": "pure-vendor-sa",
        "_pure_tenant_hash": "80a707af7dc77ee1",
    }
    loop = _render(delete["loop"], variables)

    names = {(item["kind"], item["name"]) for item in loop}
    assert ("ServiceAccount", "pure-vendor-sa-80a707af7dc77ee1") in names
    assert ("Role", "pure-vendor-secrets-80a707af7dc77ee1") in names
    assert ("RoleBinding", "pure-vendor-secrets-80a707af7dc77ee1") in names

    cluster_binding_delete = _find_task(
        teardown_tasks, "Remove the tenant's controller ClusterRoleBinding"
    )
    k8s = cluster_binding_delete["kubernetes.core.k8s"]
    assert k8s["state"] == "absent"
    assert k8s["kind"] == "ClusterRoleBinding"
    assert _render(k8s["name"], variables) == "pure-vendor-crb-80a707af7dc77ee1"


def test_rollback_keeps_the_claim_when_cleanup_is_unconfirmed():
    """The rescue block releases the Realm claim only after confirming that the
    controller Pods stopped and the hub Secret is gone."""
    setup_tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")

    release = _find_task(
        setup_tasks, "Rollback - release the Realm claim Lease this run created"
    )
    assert release["when"] == [
        "not (_pure_secret_preexisting | default(true) | bool)",
        "_pure_realm_claim_created | default(false) | bool",
        "_pure_claimed_realm_lease_name | default('') | length > 0",
        "not (_pure_rollback_deployment_delete.failed | default(false))",
        "_pure_rollback_controller_pods_stopped | default(false) | bool",
        "_pure_rollback_hub_secret_absent | default(false) | bool",
    ]

    # A timed-out Secret write may still have created the Secret, so deletion
    # must not depend on the flag that only a completed write sets.
    delete = _find_task(
        setup_tasks, "Rollback - delete hub Secret if it was created this run"
    )
    assert delete["when"] == ["not (_pure_secret_preexisting | default(true) | bool)"]

    confirm = _find_task(setup_tasks, "Rollback - confirm the hub Secret is gone")
    assert confirm["kubernetes.core.k8s_info"]["kind"] == "Secret"
    assert confirm["register"] == "_pure_rollback_hub_secret_state"


def test_rollback_pod_check_fails_closed_when_the_lookup_errors():
    """An unconfirmed Pod lookup keeps the Realm claim instead of releasing it."""
    setup_tasks = _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml")
    record = _find_task(
        setup_tasks,
        "Rollback - record whether the controller Pods were confirmed stopped",
    )
    expression = record["ansible.builtin.set_fact"][
        "_pure_rollback_controller_pods_stopped"
    ]

    def rendered(context: dict) -> str:
        return str(_render(expression, context)).strip()

    # an API error is masked by failed_when and leaves no resource list
    assert rendered({
        "_pure_controller_name": "pure-csi-x",
        "_pure_rollback_controller_pods": {"failed": False, "msg": "lookup failed"},
    }) == "False"
    # Pods are still terminating
    assert rendered({
        "_pure_controller_name": "pure-csi-x",
        "_pure_rollback_controller_pods": {"resources": [{"metadata": {"name": "pod"}}]},
    }) == "False"
    # a missing name proves nothing: a crashed run can leave a controller
    assert rendered({
        "_pure_controller_name": "",
        "_pure_rollback_controller_pods": {},
    }) == "False"
    # confirmed stopped
    assert rendered({
        "_pure_controller_name": "pure-csi-x",
        "_pure_rollback_controller_pods": {"resources": []},
    }) == "True"


def test_controller_names_are_derived_before_the_realm_is_claimed():
    """Rollback must know which controller to wait for on every failure path."""
    provision = _find_task(
        _load_yaml(PURE_ROLE_DIR / "tasks" / "setup.yaml"),
        "Provision Pure Storage Realm for tenant",
    )
    block_names = [
        task["name"] for task in provision["block"] if isinstance(task, dict) and "name" in task
    ]
    assert block_names.index("Compute tenant hash for per-tenant controller resources") < (
        block_names.index("Check if tenant already has a Pure Storage allocation")
    )
