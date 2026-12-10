"""Command line entry point: ``python3 -m tests.lab <subcommand>``."""

from __future__ import annotations

import argparse
import json
import sys

from tests.lab import CONTRACT_VERSION
from tests.lab.images import image_values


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


def build_parser() -> argparse.ArgumentParser:
    """Return the parser; later subcommands are added with ``subparsers.add_parser``."""
    parser = argparse.ArgumentParser(prog="python3 -m tests.lab", description="OSAC E2E lab contract")
    subparsers = parser.add_subparsers(dest="command", required=True)
    contract_version = subparsers.add_parser("contract-version", help="print the lab contract version")
    contract_version.set_defaults(handler=_contract_version)
    image_values_parser = subparsers.add_parser("image-values", help="print Helm values for built component images")
    image_values_parser.add_argument("--images-json", required=True, help='JSON object: {"<var>": "<image>", ...}')
    image_values_parser.set_defaults(handler=_image_values)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    return args.handler(args)


if __name__ == "__main__":
    sys.exit(main())
