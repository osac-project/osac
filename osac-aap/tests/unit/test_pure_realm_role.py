"""Unit and contract tests for the pure_realm role's REST request shapes."""

from pathlib import Path
from urllib.parse import unquote

import yaml  # type: ignore[import-untyped]
from ansible.parsing.dataloader import DataLoader  # type: ignore[import-not-found]
from ansible.template import Templar  # type: ignore[import-not-found]

REPO_ROOT = Path(__file__).resolve().parents[2]
PURE_REALM_DIR = (
    REPO_ROOT
    / "collections"
    / "ansible_collections"
    / "osac"
    / "service"
    / "roles"
    / "pure_realm"
)
TASKS = PURE_REALM_DIR / "tasks" / "main.yaml"


def _load_tasks() -> list[dict]:
    return yaml.safe_load(TASKS.read_text(encoding="utf-8"))


def _find_task(tasks: list[dict], name: str) -> dict:
    for task in tasks:
        if not isinstance(task, dict):
            continue
        if task.get("name") == name:
            return task
        for section in ("block", "rescue", "always"):
            nested = task.get(section)
            if isinstance(nested, list):
                try:
                    return _find_task(nested, name)
                except AssertionError:
                    pass
    raise AssertionError(f"Task {name!r} not found")


def _render(expression, variables: dict):
    templar = Templar(loader=DataLoader(), variables=variables)
    return templar.template(expression)


def _grant_filter() -> str:
    task = _find_task(_load_tasks(), "Build the management DNS resource-access filter")
    return _render(
        task["ansible.builtin.set_fact"]["_pure_realm_dns_grant_filter"],
        {"realm": {"name": "acme"}},
    )


def test_stale_dns_grant_lookup_filters_by_scope_and_resource():
    """A filtered list finds the grant even when it is not on page one."""
    task = _find_task(_load_tasks(), "List the Realm's resource-access grants")
    url = _render(
        task["ansible.builtin.uri"]["url"],
        {
            "_pure_realm_fb_host": "10.3.11.50",
            "pure_realm_api_version": "2.26",
            "_pure_realm_dns_grant_filter": _grant_filter(),
        },
    )

    decoded = unquote(url)
    assert "filter=" in url
    assert "limit=" not in url
    assert "resource.resource_type='dns'" in decoded
    assert "scope.name='acme'" in decoded
    assert "scope.resource_type='realms'" in decoded


def test_failed_grant_cleanup_picks_only_the_realm_management_grant():
    """A server that ignores the filter must not make us delete another grant."""
    task = _find_task(_load_tasks(), "Record the grant a failed request may still have created")
    items = [
        {"id": "1", "scope": {"name": "other"}, "resource": {"name": "management"}},
        {"id": "2", "scope": {"name": "acme"}, "resource": {"name": "management"}},
        {"id": "3", "scope": {"name": "acme"}, "resource": {"name": "other"}},
    ]
    found = _render(
        task["ansible.builtin.set_fact"]["_pure_realm_dns_failed_id"],
        {
            "realm": {"name": "acme"},
            "_pure_realm_dns_failed_lookup": {"json": {"items": items}},
        },
    )
    assert found == "2"


def test_subnet_create_sends_integer_vlan_and_mtu():
    """Numeric strings are normalized before the REST body is serialized."""
    task = _find_task(_load_tasks(), "Create the Realm's data-plane subnet")
    body = _render(
        task["ansible.builtin.uri"]["body"],
        {
            "realm": {
                "name": "acme",
                "subnet_prefix": "192.0.2.64/26",
                "subnet_vlan": "2500",
                "subnet_gateway": "192.0.2.65",
            },
            "pure_realm_subnet_mtu": "9000",
            "pure_realm_subnet_lag": "lag1",
        },
    )

    assert body["vlan"] == 2500
    assert isinstance(body["vlan"], int)
    assert body["mtu"] == 9000
    assert isinstance(body["mtu"], int)


def test_subnet_validation_rejects_non_numeric_vlan_and_mtu():
    """Invalid text fails instead of being coerced to zero."""
    task = _find_task(_load_tasks(), "Validate the data-plane subnet VLAN and MTU are integers")
    conditions = task["ansible.builtin.assert"]["that"]

    def check(vlan, mtu):
        return [
            _render(
                "{{ " + condition + " }}",
                {"realm": {"subnet_vlan": vlan}, "pure_realm_subnet_mtu": mtu},
            )
            for condition in conditions
        ]

    assert check("2500", "9000") == [True, True]
    assert check(2500, 9000) == [True, True]
    assert check("not-a-vlan", "9000") == [False, True]
    assert check("2500", "not-an-mtu") == [True, False]


def test_endpoint_canonicalization_ignores_only_the_default_https_port():
    """An explicit :443 names the same listener; :8443 stays distinct."""
    task = _find_task(_load_tasks(), "Normalize the FlashBlade management endpoint")

    def canonicalize(value):
        return _render(
            task["ansible.builtin.set_fact"]["_pure_realm_fb_host"],
            {"pure_realm_fb_url": value},
        )

    assert canonicalize("https://10.3.11.50") == "10.3.11.50"
    assert canonicalize("https://10.3.11.50:443") == "10.3.11.50"
    assert canonicalize("10.3.11.50:443") == "10.3.11.50"
    assert canonicalize("https://10.3.11.50:8443") == "10.3.11.50:8443"


def test_revoke_treats_404_as_gone_and_reads_back_unconfirmed_results():
    """Only an unconfirmed status needs a read-back before reporting."""
    tasks = _load_tasks()
    revoke = _find_task(tasks, "Revoke the Realm's access to the global DNS")
    assert 404 in revoke["ansible.builtin.uri"]["status_code"]
    assert _find_task(
        tasks, "Check whether the global DNS grant still exists after an unconfirmed revoke"
    )


def test_revoke_state_classification():
    """A timeout is unconfirmed; a read-back decides gone versus remains."""
    task = _find_task(_load_tasks(), "Classify the global DNS grant revocation")
    expression = task["ansible.builtin.set_fact"]["_pure_realm_dns_revoke_state"]

    def state(revoke_status, check_status=None, ids=None):
        variables = {
            "_pure_realm_dns_access_id": "7",
            "_pure_realm_dns_revoke": {"status": revoke_status},
        }
        if check_status is not None:
            variables["_pure_realm_dns_revoke_check"] = {
                "status": check_status,
                "json": {"items": [{"id": item_id} for item_id in ids or []]},
            }
        return _render(expression, variables)

    assert state(200) == "gone"
    assert state(404) == "gone"
    assert state(0, 200, []) == "gone"
    assert state(0, 200, ["7"]) == "remains"
    assert state(0, 200, ["8"]) == "gone"
    assert state(0, 0) == "unconfirmed"
