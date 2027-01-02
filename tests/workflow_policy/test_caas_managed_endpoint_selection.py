"""CI selection for the CaaS managed endpoint integration case."""

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def test_enabled_caas_profiles_select_managed_endpoints_and_networking_smoke() -> None:
    """Run the managed cases in every networking-enabled Kind installation."""
    jobs = yaml.safe_load((ROOT / ".github/ci-tests.yml").read_text())
    by_suffix = {job.get("artifact_suffix"): job for job in jobs}

    for suffix, values in (
        ("-caas-netris-managed", "values/networking/netris.yaml"),
        ("-caas-agentless-net-managed", "values/networking/agentless-net.yaml"),
        ("-caas-netris-no-k8s", "values/networking/netris.yaml values/networking/no-k8s-manager.yaml"),
        ("-caas-netris-route53", "values/networking/netris.yaml values/networking/route53.yaml"),
    ):
        job = by_suffix[suffix]
        assert job["kind"] == "it-caas"
        assert job["extra_values"] == values
        assert job["test_suites"].split() == ["cluster", "networking"]
        assert job["ginkgo_label_filter"] == "caas-it && (networking-smoke || managed-endpoint)"
        assert job["timeout"] == 180

    assert "-caas-agentless-net-cudn-evpn" not in by_suffix

    route53 = yaml.safe_load((ROOT / "tests/integration/caas/values/networking/route53.yaml").read_text())
    assert route53["operator"]["endpointDNS"]["markerAware"] is False


def test_existing_networking_consumer_rows_remain_selected() -> None:
    """Keep the upstream BMaaS, VMaaS, and shared suites in enabled CI."""
    jobs = yaml.safe_load((ROOT / ".github/ci-tests.yml").read_text())
    by_suffix = {job.get("artifact_suffix"): job for job in jobs}

    assert by_suffix["-caas-netris"]["test_suites"].split() == [
        "networking", "bmaas", "shared", "vmaas",
    ]
    assert by_suffix["-caas-agentless-net"]["test_suites"].split() == [
        "networking", "shared", "bmaas",
    ]


def test_disabled_caas_profile_excludes_managed_endpoints() -> None:
    """Retain the default cluster regression without selecting an enabled-only case."""
    jobs = yaml.safe_load((ROOT / ".github/ci-tests.yml").read_text())
    default = next(job for job in jobs if job.get("artifact_suffix") == "-caas-default")

    assert "extra_values" not in default
    assert default["ginkgo_label_filter"] == "caas-it && !managed-endpoint"


def test_managed_caas_ginkgo_timeout_fits_the_ci_job() -> None:
    """Allow the managed cases to finish before the CI job deadline."""
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    steps = workflow["jobs"]["run"]["steps"]
    run_step = next(step for step in steps if step.get("name") == "Run CaaS integration tests")

    assert run_step["env"]["GINKGO_TIMEOUT"] == "150m"
