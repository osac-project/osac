#!/usr/bin/env python3
"""Build and run the shared Helm commands for installer CI profiles."""

from __future__ import annotations

import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class ProfileRender:
    profile: str
    release: str
    chart: str
    args: tuple[str, ...]


def profile_renders(installer: Path) -> list[ProfileRender]:
    """Return the installer profile renders and ordered Helm arguments."""
    profile_bases: dict[str, str] = {}
    for line in (installer / "values/profile-bases.tsv").read_text(encoding="utf-8").splitlines():
        if not line or line.startswith("#"):
            continue
        profile, separator, base = line.partition("\t")
        if not separator or not profile or not base or profile in profile_bases:
            raise ValueError("installer profile base inventory is malformed")
        profile_bases[profile] = base

    renders: list[ProfileRender] = []
    for directory in sorted(path for path in (installer / "values").glob("*/") if path.is_dir()):
        profile = directory.name
        base = profile_bases.get(profile, "")
        infra_args: list[str] = []
        instance_args: list[str] = []
        if base:
            infra_args.extend(["--values", f"values/{base}/infra.yaml"])
            instance_args.extend(["--values", f"values/{base}/instance.yaml"])

        if (directory / "infra.yaml").is_file():
            infra_args.extend(["--values", f"values/{profile}/infra.yaml"])
            renders.extend(
                ProfileRender(profile, release, chart, tuple(infra_args))
                for release, chart in (("osac-deps", "charts/osac-deps"), ("osac-infra", "charts/osac-infra"))
            )

        if (directory / "instance.yaml").is_file():
            instance_args.extend(["--values", f"values/{profile}/instance.yaml"])
            if profile == "bmaas-netbox-ci":
                instance_args.extend(["--set", "bmf.netbox.tokenValue=ci-render-placeholder"])
            if profile in {"caas-ci", "full-ci"}:
                instance_args.extend(
                    [
                        "--set",
                        "aap.instanceGroups.clusterFulfillment.config.EXTERNAL_ACCESS_BASE_DOMAIN=example.com",
                        "--set",
                        "aap.instanceGroups.clusterFulfillment.config.HOSTED_CLUSTER_BASE_DOMAIN=example.com",
                    ]
                )
            # These render-only values satisfy required fields without changing
            # the profile-specific overrides above.
            instance_args.extend(
                [
                    "--set",
                    "service.externalHostname=fulfillment-api.example.com",
                    "--set",
                    "service.internalHostname=fulfillment-internal-api.example.com",
                    "--set",
                    "global.clusterDomain=example.com",
                    "--set-string",
                    "global.osacDeploymentId=ci/osac",
                    "--set",
                    "ui.auth.oidcIssuerURL=https://keycloak-keycloak.example.com/realms/osac",
                ]
            )
            renders.append(ProfileRender(profile, "osac", "charts/osac", tuple(instance_args)))

    return renders


def main() -> int:
    installer = Path(__file__).resolve().parents[1] / "osac-installer"
    for render in profile_renders(installer):
        print(f"--- profile: {render.profile} ({render.release}) ---", file=sys.stderr, flush=True)
        result = subprocess.run(
            ["helm", "template", render.release, render.chart, *render.args], cwd=installer, check=False
        )
        if result.returncode:
            return result.returncode
    return 0


if __name__ == "__main__":
    sys.exit(main())
