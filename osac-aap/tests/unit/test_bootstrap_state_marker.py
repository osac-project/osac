"""Render contracts for the bootstrap skip-state marker.

The identity recorded by the bootstrap job must live only in the live
ConfigMap, never in the rendered release manifest:

- a rendered value (however produced) is stored in each revision and
  ``helm rollback`` restores it stale over the live marker, so the next
  upgrade can skip configure over partially applied configuration;
- with server-side apply, rendering the key at all conflicts with the
  job's ``oc patch`` field ownership and fails every upgrade.

``helm template`` renders without cluster access, so a template `lookup`
produces its no-cluster default here; any rendered identity key fails
this test, which is the bug being guarded against.
"""

import subprocess
from pathlib import Path

import yaml


CHART_PATH = Path(__file__).resolve().parents[2] / "charts/aap"


def test_bootstrap_state_never_renders_identity_into_the_release_manifest():
    """The marker ConfigMap must be applied with no data keys at all."""
    result = subprocess.run(
        [
            "helm",
            "template",
            "aap-test",
            str(CHART_PATH),
            "--show-only",
            "templates/bootstrap-state.yaml",
        ],
        check=True,
        capture_output=True,
        text=True,
        timeout=300,
    )
    marker = yaml.safe_load(result.stdout)

    assert marker["kind"] == "ConfigMap"
    assert marker["data"] == {}
