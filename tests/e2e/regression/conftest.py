from __future__ import annotations

import pytest


def pytest_configure(config: pytest.Config) -> None:
    """Register the iam marker without changing the shared e2e conftest."""
    config.addinivalue_line("markers", "iam: hub identity and access management tests (tenant onboarding, IdP, RBAC)")
