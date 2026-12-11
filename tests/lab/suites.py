"""E2E suite selection: which pytest runs make up a suite and which environment it needs."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class PytestRun:
    name: str  # JUnit file stem
    paths: tuple[str, ...]
    args: tuple[str, ...]


@dataclass(frozen=True)
class Suite:
    runs: tuple[PytestRun, ...]
    required_env: tuple[str, ...] = ()
    filterable: bool = True
    base_filter: str = ""


_SERIAL = ("-x", "-n", "0", "-v", "--tb=short")
_BMAAS_ENV = (
    "KUBECONFIG",
    "OSAC_NAMESPACE",
    "OSAC_BMH_SSH_HOSTS",
    "OSAC_BMI_INSTANCE_TYPE",
    "OSAC_BMI_NETWORK_INTERFACE",
)
_STRETCHED_ENV = (
    "KUBECONFIG",
    "OSAC_NAMESPACE",
    "OSAC_VM_KUBECONFIG",
    "OSAC_BMH_SSH_HOSTS",
    "OSAC_BMI_INSTANCE_TYPE",
    "OSAC_BMI_NETWORK_INTERFACE",
)

# networking/vmaas is one ordered module and must not be filtered; networking/bmaas keeps PROTOCOL_ICMP rules,
# which the API rejects with cudn_evpn.
_FULL_FILTER = (
    "not test_cluster_provisioning_chain_by_name and not test_cross_tenant_cluster_template_reference"
    " and not test_create_subnet_with_virtual_network_by_name and not test_disabled_services and not external_ip"
)

SUITES: dict[str, Suite] = {
    "vmaas": Suite(
        runs=(PytestRun("vmaas-networking", ("tests/e2e/networking/vmaas/test_vmaas_networking.py",), _SERIAL),),
        required_env=("KUBECONFIG", "OSAC_NAMESPACE", "OSAC_VM_KUBECONFIG"),
        filterable=False,
    ),
    "bmaas": Suite(
        runs=(PytestRun("bmaas-networking", ("tests/e2e/networking/bmaas/",), _SERIAL),), required_env=_BMAAS_ENV
    ),
    "stretched": Suite(
        runs=(PytestRun("stretched", ("tests/e2e/networking/stretched/",), _SERIAL),), required_env=_STRETCHED_ENV
    ),
    "full": Suite(
        runs=(
            PytestRun(
                "full",
                ("tests/e2e/",),
                (
                    "--ignore=tests/e2e/networking/vmaas",
                    "--ignore=tests/e2e/networking/bmaas",
                    "-n",
                    "0",
                    "-v",
                    "--tb=short",
                ),
            ),
        ),
        required_env=_STRETCHED_ENV,
        base_filter=_FULL_FILTER,
    ),
    "caas": Suite(runs=(PytestRun("caas", ("tests/e2e/caas/",), ("-v",)),)),
    "storage": Suite(runs=(PytestRun("storage", ("tests/e2e/storage/",), ("-v",)),)),
    "metering": Suite(runs=(PytestRun("metering", ("tests/e2e/",), ("-m", "metering", "-v")),)),
    "references": Suite(runs=(PytestRun("references", ("tests/e2e/references/",), ("-v",)),)),
    # Names the lab accepts whose tests do not exist yet; run-tests fails on them.
    "maas": Suite(runs=()),
    "caas_networking": Suite(runs=()),
    "maas_networking": Suite(runs=()),
}


def pytest_argvs(suite: Suite, reports: Path, test_filter: str | None) -> list[list[str]]:
    """Return one argv per run, to follow ``python -m pytest``."""
    if test_filter and not suite.filterable:
        raise ValueError("this suite runs one ordered module; a filter must not slice it")
    if test_filter and suite.base_filter:
        expr = f"({test_filter}) and {suite.base_filter}"
    else:
        expr = test_filter or suite.base_filter
    argvs = []
    for run in suite.runs:
        argv = [*run.paths, *run.args]
        if expr:
            argv += ["-k", expr]
        argv.append(f"--junitxml={reports}/{run.name}.xml")
        argvs.append(argv)
    return argvs


def run_suite(suite: Suite, reports: Path, test_filter: str | None, runner: Callable[[list[str]], int]) -> int:
    """Run every run in order, even after a failure; return the first non-zero code, or 0."""
    argvs = pytest_argvs(suite, reports, test_filter)
    reports.mkdir(parents=True, exist_ok=True)
    first_failure = 0
    for argv in argvs:
        code = runner(argv)
        if code and not first_failure:
            first_failure = code
    return first_failure
