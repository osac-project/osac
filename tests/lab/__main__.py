"""Command line entry point: ``python3 -m tests.lab <subcommand>``."""

from __future__ import annotations

import argparse
import sys

from tests.lab import CONTRACT_VERSION


def _contract_version(_args: argparse.Namespace) -> int:
    print(CONTRACT_VERSION)
    return 0


def build_parser() -> argparse.ArgumentParser:
    """Return the parser; later subcommands are added with ``subparsers.add_parser``."""
    parser = argparse.ArgumentParser(prog="python3 -m tests.lab", description="OSAC E2E lab contract")
    subparsers = parser.add_subparsers(dest="command", required=True)
    contract_version = subparsers.add_parser("contract-version", help="print the lab contract version")
    contract_version.set_defaults(handler=_contract_version)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    return args.handler(args)


if __name__ == "__main__":
    sys.exit(main())
