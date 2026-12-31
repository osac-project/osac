from __future__ import annotations

import pytest

from tests.e2e.caas import conftest as caas_fixtures
from tests.e2e.core.runner import env

# Reuse the CaaS suite's fixture definitions; pytest discovers these module globals.
pull_secret_path = caas_fixtures.pull_secret_path
ssh_key_secret = caas_fixtures.ssh_key_secret
ssh_public_key_path = caas_fixtures.ssh_public_key_path
test_run_id = caas_fixtures.test_run_id


@pytest.fixture(scope="session")
def cluster_template() -> str:
    """CaaS cluster template name; this one leaves the endpoints to the ClusterOrder controller."""
    return env("OSAC_CLUSTER_TEMPLATE", "ocp-small")
