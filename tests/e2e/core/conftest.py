"""Let the E2E core's own unit tests run without a cluster.

The tests beside this file exercise the shared helpers in process, with
scripted HTTP responses and a fake clock: they reach no cluster and install
nothing. The suite conftest above seeds a deployed install from seven
session-scoped autouse fixtures, so without these overrides every one of
these tests errors in setup on a machine or CI job that has no cluster, which
is why they ran in no check until now.

A conftest closer to the tests wins, so naming the same fixtures here keeps
the seeding for the rest of the suite and skips it for this directory. When
every pytest path is ``tests/conformance/unit`` or ``tests/e2e/core``, the
parent also skips the hooks that mint an admin token, restore quota defaults,
expose the metering route, and fetch the quarantine list. A new session-scoped
autouse fixture in the parent has to be named here too.
"""

from __future__ import annotations

import pytest


@pytest.fixture(scope="session", autouse=True)
def failure_snapshot_sources() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def quota_defaults() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def cluster_tenants() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def ensure_tenants() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def _wait_for_default_networking_ready() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def ensure_jwt_users() -> None:
    return None


@pytest.fixture(scope="session", autouse=True)
def setup_organization_memberships() -> None:
    return None
