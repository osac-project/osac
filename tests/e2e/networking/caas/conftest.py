from __future__ import annotations

from tests.e2e.caas import conftest as caas_fixtures

# Reuse the CaaS suite's fixture definitions; pytest discovers these module globals.
cluster_template = caas_fixtures.cluster_template
pull_secret_path = caas_fixtures.pull_secret_path
ssh_key_secret = caas_fixtures.ssh_key_secret
ssh_public_key_path = caas_fixtures.ssh_public_key_path
test_run_id = caas_fixtures.test_run_id
