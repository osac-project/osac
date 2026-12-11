"""Command line entry point: ``python3 -m tests.lab <subcommand>``."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path

from tests.lab import CONTRACT_VERSION, REPO_ROOT
from tests.lab.images import image_values
from tests.lab.suites import SUITES, run_suite


def _contract_version(_args: argparse.Namespace) -> int:
    print(CONTRACT_VERSION)
    return 0


def _image_values(args: argparse.Namespace) -> int:
    try:
        images = json.loads(args.images_json)
        if not isinstance(images, dict):
            raise ValueError("--images-json must be a JSON object")
        print(json.dumps(image_values(images), sort_keys=True))
    except ValueError as exc:  # includes json.JSONDecodeError
        print(f"image-values: {exc}", file=sys.stderr)
        return 2
    return 0


def _required_env(args: argparse.Namespace) -> int:
    suite = SUITES.get(args.suite)
    if suite is None:
        print(f"required-env: unknown suite {args.suite!r}; known: {', '.join(sorted(SUITES))}", file=sys.stderr)
        return 2
    print(" ".join(suite.required_env))
    return 0


def _pytest_runner(argv: list[str]) -> int:
    return subprocess.run([sys.executable, "-m", "pytest", *argv], cwd=REPO_ROOT, check=False).returncode


def _run_tests(args: argparse.Namespace) -> int:
    suite = SUITES.get(args.suite)
    if suite is None:
        print(f"run-tests: unknown suite {args.suite!r}; known: {', '.join(sorted(SUITES))}", file=sys.stderr)
        return 2
    if not suite.runs:
        print(f"{args.suite} has no tests in this osac checkout", file=sys.stderr)
        return 2
    try:
        return run_suite(suite, Path(args.reports).resolve(), args.filter, _pytest_runner)
    except ValueError:
        print(f"{args.suite} runs one ordered module; --filter must not slice it", file=sys.stderr)
        return 2


def build_parser() -> argparse.ArgumentParser:
    """Return the parser; later subcommands are added with ``subparsers.add_parser``."""
    parser = argparse.ArgumentParser(prog="python3 -m tests.lab", description="OSAC E2E lab contract")
    subparsers = parser.add_subparsers(dest="command", required=True)
    contract_version = subparsers.add_parser("contract-version", help="print the lab contract version")
    contract_version.set_defaults(handler=_contract_version)
    image_values_parser = subparsers.add_parser("image-values", help="print Helm values for built component images")
    image_values_parser.add_argument("--images-json", required=True, help='JSON object: {"<var>": "<image>", ...}')
    image_values_parser.set_defaults(handler=_image_values)
    required_env = subparsers.add_parser("required-env", help="print the env vars a suite needs, space separated")
    required_env.add_argument("suite")
    required_env.set_defaults(handler=_required_env)
    run_tests = subparsers.add_parser("run-tests", help="run a test suite from this checkout")
    run_tests.add_argument("suite")
    run_tests.add_argument("--reports", required=True, help="directory for JUnit XML files")
    run_tests.add_argument("--filter", default=None, help="pytest -k expression")
    run_tests.set_defaults(handler=_run_tests)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    return args.handler(args)


if __name__ == "__main__":
    sys.exit(main())
