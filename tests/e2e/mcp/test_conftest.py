from __future__ import annotations

import importlib
import os
import subprocess
import sys
import warnings
from pathlib import Path

import pytest

from tests.e2e.mcp import conftest as mcp_conftest
from tests.e2e.mcp.helpers import discover_id
from tests.e2e.vmaas import networking_lifecycle_helpers

_REPO_ROOT = Path(__file__).resolve().parents[3]


def _deployed_test_module(name: str) -> object:
    with warnings.catch_warnings():
        warnings.simplefilter("ignore", pytest.PytestUnknownMarkWarning)
        return importlib.import_module(f"tests.e2e.mcp.{name}")


class _FakeGRPC:
    def __init__(self, *, fail_security_group_create: bool = False) -> None:
        self.fail_security_group_create = fail_security_group_create

    def create_security_group_with_rules(self, **_: object) -> str:
        if self.fail_security_group_create:
            raise RuntimeError("security group create failed")
        return "sg-id"


class _FakeFixtureRequest:
    def __init__(self, cluster_domain: str | None = None, fixtures: dict[str, object] | None = None) -> None:
        self.cluster_domain = cluster_domain
        self.fixtures = fixtures or {}

    def getfixturevalue(self, name: str) -> str:
        if name in self.fixtures:
            return self.fixtures[name]  # type: ignore[no-any-return]
        assert name == "cluster_domain"
        if self.cluster_domain is None:
            raise AssertionError("cluster_domain must not resolve when OSAC_MCP_URL is set")
        return self.cluster_domain


class _FakeFilterClient:
    def __init__(self) -> None:
        self.filters: list[str] = []

    def call_tool(
        self, name: str, arguments: dict[str, object], *, require_structured: bool = False
    ) -> dict[str, object]:
        assert name == "list_resources"
        assert require_structured is True
        self.filters.append(str(arguments["filter"]))
        return {"items": [{"id": "resource-id"}]}

    def call_tool_result(
        self, name: str, arguments: dict[str, object], *, require_structured: bool = False
    ) -> dict[str, object]:
        assert name == "list_resources"
        assert require_structured is True
        self.filters.append(str(arguments["filter"]))
        return {"structuredContent": {"items": []}}


def test_mcp_discovery_filters_use_supported_public_paths() -> None:
    client = _FakeFilterClient()
    admin_prerequisites = _deployed_test_module("test_admin_prerequisites")
    secret_resume = _deployed_test_module("test_secret_resume")

    assert discover_id(client, "project", by_name="project-name") == "resource-id"
    assert discover_id(client, "project", by_id="resource-id") == "resource-id"
    assert admin_prerequisites._resource_items(client, "project", by_name="project-name") == [  # type: ignore[attr-defined]
        {"id": "resource-id"}
    ]
    assert secret_resume._secret_items(client, "secret-name", lambda: "secret-value") == []  # type: ignore[attr-defined]

    assert client.filters == [
        'this.metadata.name == "project-name"',
        'this.id == "resource-id"',
        'this.metadata.name == "project-name"',
        'this.metadata.name == "secret-name"',
    ]


def test_mcp_url_override_skips_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_MCP_URL", "https://mcp.example.test")

    fixture = mcp_conftest.mcp_url.__wrapped__
    result = fixture(namespace="osac", request=_FakeFixtureRequest())

    assert result == "https://mcp.example.test"


def test_mcp_url_default_resolves_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_MCP_URL", raising=False)

    fixture = mcp_conftest.mcp_url.__wrapped__
    result = fixture(namespace="osac", request=_FakeFixtureRequest(cluster_domain="cluster.example.test"))

    assert result == "https://fulfillment-mcp-server-osac.cluster.example.test"


class _FakeBrowserOwner:
    def __init__(self) -> None:
        self.closed = False

    def close(self) -> None:
        self.closed = True


class _FakeSecretGRPC:
    def call(self, **kwargs: object) -> dict[str, object]:
        return {}


def test_browser_secret_url_override_skips_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    secret_resume = _deployed_test_module("test_secret_resume")
    monkeypatch.setenv("OSAC_UI_BASE_URL", "https://ui.example.test")

    def fail_wizard(**kwargs: object) -> str:
        raise RuntimeError("wizard failed")

    monkeypatch.setattr(secret_resume, "_run_browser_secret_wizard", fail_wizard)  # type: ignore[attr-defined]
    owner = _FakeBrowserOwner()
    fixture = secret_resume.browser_secret.__wrapped__  # type: ignore[attr-defined]
    generator = fixture(
        mcp_client_factory=lambda: owner,
        grpc=_FakeSecretGRPC(),
        jwt_username="tenant1_admin",
        namespace="osac",
        request=_FakeFixtureRequest(fixtures={"jwt_password": "password"}),
    )

    with pytest.raises(RuntimeError, match="wizard failed"):
        next(generator)

    assert owner.closed is True


def test_browser_secret_default_resolves_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    secret_resume = _deployed_test_module("test_secret_resume")
    monkeypatch.delenv("OSAC_UI_BASE_URL", raising=False)
    captured: dict[str, str] = {}

    def run_wizard(**kwargs: str) -> str:
        captured.update(kwargs)
        return "secret-id"

    monkeypatch.setattr(secret_resume, "_run_browser_secret_wizard", run_wizard)  # type: ignore[attr-defined]
    monkeypatch.setattr(secret_resume, "discover_id", lambda *args, **kwargs: "secret-id")  # type: ignore[attr-defined]
    owner = _FakeBrowserOwner()
    fixture = secret_resume.browser_secret.__wrapped__  # type: ignore[attr-defined]
    generator = fixture(
        mcp_client_factory=lambda: owner,
        grpc=_FakeSecretGRPC(),
        jwt_username="tenant1_admin",
        namespace="osac",
        request=_FakeFixtureRequest(cluster_domain="cluster.example.test", fixtures={"jwt_password": "password"}),
    )

    secret = next(generator)
    next(generator, None)

    assert secret["id"] == "secret-id"
    assert captured["ui_url"] == "https://osac-ui-osac.cluster.example.test"
    assert owner.closed is True


def test_mcp_networking_stops_before_children_when_network_setup_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    subnet_created = False

    def fail_virtual_network_setup(*_: object, **__: object) -> tuple[str, str]:
        raise RuntimeError("virtual network setup failed")

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        nonlocal subnet_created
        subnet_created = True
        raise AssertionError("subnet creation must not run")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", fail_virtual_network_setup)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="virtual network setup failed"):
        next(generator)

    assert subnet_created is False


def test_mcp_networking_retries_failed_network_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("virtual network ready failed")
    creation_error = networking_lifecycle_helpers.VirtualNetworkCreationError(
        "vn-id", "vn-cr", False, readiness_error, RuntimeError("virtual network rollback failed")
    )

    def fail_virtual_network_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise AssertionError("subnet creation must not run")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", fail_virtual_network_creation)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(networking_lifecycle_helpers.VirtualNetworkCreationError, match="virtual network ready failed"):
        next(generator)

    assert deleted == ["vn"]


def test_mcp_networking_deletes_parent_when_security_group_create_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", lambda *_, **__: ("subnet-id", "subnet-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_subnet_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(
        grpc=_FakeGRPC(fail_security_group_create=True), k8s_hub_client=object(), mcp_project={"name": "project"}
    )

    with pytest.raises(RuntimeError, match="security group create failed"):
        next(generator)

    assert deleted == ["subnet", "vn"]


def test_create_and_wait_for_subnet_reports_failed_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    class _FakeSubnetGRPC:
        def __init__(self) -> None:
            self.subnet_name = ""

        def create_subnet(self, *, name: str, **_: object) -> str:
            self.subnet_name = name
            return "subnet-id"

        def list_subnet_ids(self) -> list[str]:
            return ["subnet-id"]

        def get_subnet(self, subnet_id: str) -> dict[str, object]:
            return {"object": {"metadata": {"name": self.subnet_name}}}

    def fail_subnet_ready(**_: object) -> None:
        raise readiness_error

    def fail_subnet_rollback(*_: object, **__: object) -> None:
        raise RuntimeError("subnet rollback failed")

    fake_grpc = _FakeSubnetGRPC()
    readiness_error = RuntimeError("subnet ready failed")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_cr", lambda **_: "subnet-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_ready", fail_subnet_ready)
    monkeypatch.setattr(networking_lifecycle_helpers, "delete_and_wait_for_subnet", fail_subnet_rollback)

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError) as raised:
        networking_lifecycle_helpers.create_and_wait_for_subnet(fake_grpc, object(), "vn-id", "192.0.2.0/24")

    assert raised.value.subnet_id == "subnet-id"
    assert raised.value.subnet_cr_name == "subnet-cr"
    assert raised.value.rollback_confirmed is False
    assert raised.value.__cause__ is readiness_error


def test_delete_and_wait_for_subnet_confirms_absence_after_delete_not_found(monkeypatch: pytest.MonkeyPatch) -> None:
    class _FakeSubnetGRPC:
        def __init__(self) -> None:
            self.get_calls: list[str] = []

        def delete_subnet(self, *, subnet_id: str) -> None:
            assert subnet_id == "subnet-id"
            raise subprocess.CalledProcessError(69, ["grpcurl"])

        def get_subnet(self, *, subnet_id: str) -> dict[str, object]:
            self.get_calls.append(subnet_id)
            assert subnet_id == "subnet-id"
            raise subprocess.CalledProcessError(69, ["grpcurl"])

    fake_grpc = _FakeSubnetGRPC()
    cr_deletions: list[str] = []
    monkeypatch.setattr(
        networking_lifecycle_helpers,
        "wait_for_subnet_deletion",
        lambda **kwargs: cr_deletions.append(str(kwargs["name"])),
    )

    networking_lifecycle_helpers.delete_and_wait_for_subnet(fake_grpc, object(), "subnet-id", "subnet-cr")

    assert cr_deletions == ["subnet-cr"]
    assert fake_grpc.get_calls == ["subnet-id"]


def test_mcp_networking_retries_subnet_and_deletes_parent_when_subnet_rollback_fails(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError, match="subnet ready failed"):
        next(generator)

    assert deleted == ["subnet", "vn"]


def test_mcp_networking_preserves_parent_when_subnet_retry_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    def fail_subnet_retry(*_: object, **__: object) -> None:
        deleted.append("subnet")
        raise RuntimeError("subnet retry failed")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", fail_subnet_retry)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="Subnet: RuntimeError"):
        next(generator)

    assert deleted == ["subnet"]


def test_fixture_failure_reports_hide_credentials(tmp_path: Path) -> None:
    sentinel_password = "sentinel-" + "password"
    sentinel_token = "sentinel-" + "token"
    failure_test = tmp_path / "test_mcp_failure_reports.py"
    failure_test.write_text(
        """
import os

import pytest

from tests.e2e.mcp import conftest as mcp_conftest
from tests.e2e.mcp import client as mcp_client

PASSWORD = os.environ["MCP_FAILURE_TEST_PASSWORD"]
TOKEN = os.environ["MCP_FAILURE_TEST_TOKEN"]


class FakeRequest:
    def getfixturevalue(self, name):
        if name == "keycloak_admin_password":
            return PASSWORD
        if name == "mcp_reader_credentials":
            return {"username": "reader", "password": PASSWORD}
        raise AssertionError(f"unexpected fixture: {name}")


class FakeGRPC:
    def create_project(self, **kwargs):
        return "project-id"

    def create_project_membership(self, **kwargs):
        return "membership-id"

    def delete_project_membership(self, **kwargs):
        return None

    def delete_project(self, **kwargs):
        return None

    def call(self, **kwargs):
        return {"object": {"id": "fulfillment-user-id"}}


def fail(*args, **kwargs):
    raise RuntimeError("expected failure")


def test_login_failure_is_safe(monkeypatch):
    monkeypatch.setattr(mcp_client, "_get_mcp_token", fail)
    mcp_client.get_mcp_token(
        keycloak_url="https://keycloak.example",
        realm="test",
        username="reader",
        password_provider=lambda: PASSWORD,
        resource_url="https://mcp.example",
    )


def test_provisioning_failure_is_safe(monkeypatch):
    monkeypatch.setattr(mcp_conftest, "provision_organization_password_user", fail)
    mcp_conftest._provision_organization_password_user(
        keycloak_url="https://keycloak.example",
        token_provider=lambda: TOKEN,
        org_id="organization-id",
        org_name="tenant1",
        username="reader",
        password_provider=lambda: PASSWORD,
    )


def test_membership_readiness_failure_is_safe(monkeypatch):
    monkeypatch.setattr(mcp_conftest, "wait_for_project_membership_ready", fail)
    generator = mcp_conftest.mcp_project.__wrapped__(
        grpc=FakeGRPC(),
        private_grpc=FakeGRPC(),
        jwt_tenant="tenant1",
        request=FakeRequest(),
    )
    next(generator)


def test_teardown_failure_is_safe(monkeypatch):
    monkeypatch.setattr(mcp_conftest, "_get_admin_token", lambda **kwargs: TOKEN)
    monkeypatch.setattr(mcp_conftest, "_wait_for_organization", lambda **kwargs: "organization-id")
    monkeypatch.setattr(mcp_conftest, "_provision_organization_password_user", lambda **kwargs: None)
    monkeypatch.setattr(mcp_conftest, "_get_user_id", lambda **kwargs: "user-id")
    monkeypatch.setattr(mcp_conftest, "_assign_realm_role", lambda **kwargs: None)
    monkeypatch.setattr(mcp_conftest, "_delete_user_by_username", fail)

    generator = mcp_conftest.mcp_reader_credentials.__wrapped__(
        keycloak_url="https://keycloak.example",
        jwt_tenant="tenant1",
        private_grpc=FakeGRPC(),
        request=FakeRequest(),
    )
    next(generator)
    next(generator)
""",
        encoding="utf-8",
    )
    environment = os.environ.copy()
    environment["MCP_FAILURE_TEST_PASSWORD"] = sentinel_password
    environment["MCP_FAILURE_TEST_TOKEN"] = sentinel_token

    result = subprocess.run(
        [sys.executable, "-m", "pytest", str(failure_test), "--noconftest", "--tb=long", "-q", "-n", "0"],
        cwd=_REPO_ROOT,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
    )
    rendered_report = result.stdout + result.stderr

    assert result.returncode != 0
    assert "4 failed" in rendered_report
    expected_failures = [
        ("test_login_failure_is_safe", "mcp_client.get_mcp_token(", "RuntimeError: expected failure"),
        (
            "test_provisioning_failure_is_safe",
            "mcp_conftest._provision_organization_password_user(",
            "RuntimeError: Keycloak organization user provisioning failed",
        ),
        (
            "test_membership_readiness_failure_is_safe",
            "wait_for_project_membership_ready(grpc=private_grpc, membership_id=membership_id)",
            "RuntimeError: expected failure",
        ),
        (
            "test_teardown_failure_is_safe",
            "_delete_user_by_username(keycloak_url=keycloak_url, token_provider=lambda: admin_token, username=username",
            "RuntimeError: expected failure",
        ),
    ]
    for test_name, target_location, failure_message in expected_failures:
        assert test_name in rendered_report
        assert target_location in rendered_report
        assert failure_message in rendered_report
    assert sentinel_password not in rendered_report
    assert sentinel_token not in rendered_report
