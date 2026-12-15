"""Publish package-derived platform notes and image inventory without changing immutable tags."""

import argparse
import html
import io
import json
import os
import re
import subprocess
import tarfile
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any

import yaml

STABLE = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:\+[0-9A-Za-z.-]+)?$")
DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")
DIGEST_REF = re.compile(r"@sha256:[0-9a-f]{64}$")
IMAGE_HEADER = re.compile(
    r"^# osac: source=v\S+ \([0-9a-f]{7,40}\), "
    r"values=\S+, "
    r"chart=oci://\S+/osac:(?P<version>\S+)\s*$",
    re.MULTILINE,
)
PACKAGE_URL = "https://github.com/orgs/osac-project/packages/container/package/charts%2Fosac"
GUIDE = "docs/guides/installation/customer-install-guide.md"


def gh(*arguments: str) -> str:
    """Capture GitHub CLI output and propagate failures to the publishing job."""
    return subprocess.check_output(["gh", *arguments], text=True)


def stable_key(version: str) -> tuple[int, ...] | None:
    """Order stable SemVer cores numerically while excluding evaluation versions."""
    match = STABLE.fullmatch(version)
    return tuple(map(int, match.groups())) if match else None


def image_repository(reference: str) -> str:
    """Return the repository part of a tagged image reference."""
    repository, separator, tag = reference.rpartition(":")
    if not separator or not repository or "/" in tag:
        raise ValueError(f"image reference has no tag or digest: {reference}")
    return repository


def resolve_skopeo_digest(reference: str) -> str:
    """Resolve one image tag to its registry digest with bounded retries."""
    last_error = ""
    for attempt in range(3):
        result = subprocess.run(
            ["skopeo", "inspect", "--format", "{{.Digest}}", f"docker://{reference}"],
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode == 0:
            digest = result.stdout.strip()
            if DIGEST.fullmatch(digest):
                return digest
            last_error = f"invalid digest {digest!r}"
        else:
            last_error = result.stderr.strip()
        if attempt < 2:
            time.sleep(2)
    raise ValueError(f"could not resolve {reference}: {last_error}")


# Digest resolution is intentionally live and serial. images.txt is generated
# from the rendered umbrella chart, so it carries tags only; the inventory also
# includes upstream images (for example docker.io/envoyproxy/envoy) that OSAC
# does not build, so there is no single build step to thread every digest from.
# The step runs after all images are pushed and before upload, so a registry
# failure fails the release instead of publishing unpinned references. The
# bounded retry (3 attempts, 2s backoff) keeps the current ~10-image inventory
# under a minute in the worst case; revisit if the inventory grows.
def pin_image_digests(references: list[str], resolve: Callable[[str], str] = resolve_skopeo_digest) -> list[str]:
    """Replace tags with immutable digests while preserving existing digests."""
    pinned = set()
    for reference in references:
        if DIGEST_REF.search(reference):
            pinned.add(reference)
            continue
        # Validation-only call; the parsed repository is not used below.
        _ = image_repository(reference)
        digest = resolve(reference)
        if not DIGEST.fullmatch(digest):
            raise ValueError(f"resolver returned an invalid digest for {reference}: {digest!r}")
        pinned.add(f"{reference}@{digest}")
    return sorted(pinned)


def format_image_header(source: str, commit: str, values: str, chart: str, version: str) -> str:
    """Render the inventory provenance header from one shared format."""
    return f"# osac: source=v{source} ({commit[:7]}), values={values}, chart={chart}:{version}"


def read_image_inventory(images: Path, version: str) -> str:
    """Validate that the generated inventory belongs to this exact chart version."""
    try:
        inventory = images.read_text()
    except OSError as error:
        raise ValueError(f"image inventory is not readable: {images}") from error
    references = [line.strip() for line in inventory.splitlines() if line.strip() and not line.lstrip().startswith("#")]
    if not references:
        raise ValueError(f"image inventory contains no image references: {images}")
    if not all(DIGEST_REF.search(reference) for reference in references):
        raise ValueError(f"image inventory must use digest references: {images}")
    headers = list(IMAGE_HEADER.finditer(inventory))
    if len(headers) != 1:
        raise ValueError("image inventory must contain exactly one '# osac:' chart source header")
    inventory_version = headers[0].group("version")
    if inventory_version != version:
        raise ValueError(f"image inventory chart version {inventory_version!r} does not match release {version!r}")
    return inventory


def package_manifest(package: Path, version: str) -> dict[str, Any]:
    """Validate umbrella identity and resolve dependencies from its published package."""
    with tarfile.open(package, "r:gz") as archive:

        def read_yaml(name: str) -> dict[str, Any]:
            """Read chart metadata directly from the archive without extracting paths."""
            return yaml.safe_load(archive.extractfile(name))

        chart = read_yaml("osac/Chart.yaml")
        if chart["name"] != "osac" or str(chart["version"]) != version:
            raise ValueError("Published package does not match the requested umbrella version")
        lock = read_yaml("osac/Chart.lock")
        locked = {entry["name"]: entry for entry in lock["dependencies"]}
        bundled = {}
        for member in archive.getmembers():
            parts = member.name.split("/")
            if len(parts) == 4 and parts[:2] == ["osac", "charts"] and parts[-1] == "Chart.yaml":
                metadata = read_yaml(member.name)
                bundled[parts[2]] = str(metadata["version"])
            elif len(parts) == 3 and parts[:2] == ["osac", "charts"] and parts[-1].endswith(".tgz"):
                with tarfile.open(fileobj=io.BytesIO(archive.extractfile(member).read()), mode="r:gz") as dependency:
                    for nested in dependency.getmembers():
                        if len(nested.name.split("/")) == 2 and nested.name.endswith("/Chart.yaml"):
                            metadata = yaml.safe_load(dependency.extractfile(nested))
                            dep_name, dep_version = metadata["name"], str(metadata["version"])
                            if dep_name in bundled and bundled[dep_name] != dep_version:
                                raise ValueError(f"Ambiguous packaged versions for {dep_name}")
                            bundled[dep_name] = dep_version
        rows = []
        for dependency in chart.get("dependencies", []):
            name = dependency["name"]
            entry = locked.get(name, {})
            packaged_version = bundled.get(dependency.get("alias", name), bundled.get(name))
            resolved = str(entry["version"]) if "version" in entry else packaged_version
            if packaged_version and resolved != packaged_version:
                raise ValueError(f"Package/lock version mismatch for {name}")
            repository = entry.get("repository", dependency.get("repository", "unknown"))
            provenance = repository
            if not repository.startswith("oci://"):
                provenance += " (local fallback; not a published dependency)"
            if not entry:
                provenance += "; missing lock entry"
            rows.append({"chart": name, "version": resolved, "source": provenance})
    return {"chart": "osac", "version": version, "dependencies": rows}


def release_notes(manifest: dict[str, Any], component_versions: dict[str, str], repo: str) -> str:
    """Render package inventory, pinned installation steps, and upgrade precautions."""
    version = manifest["version"]
    rows = ["| Chart | Exact packaged/locked version | Source |", "| --- | --- | --- |"]
    for entry in manifest["dependencies"]:
        rows.append(f"| {entry['chart']} | {entry['version'] or 'unknown (not recorded)'} | {entry['source']} |")
    csi_version = component_versions.get("osac-csi-driver")
    standalone = csi_version or "not resolved/published this run"
    return f"""OSAC platform umbrella Helm chart **{version}**.

[Published chart package]({PACKAGE_URL})

OCI reference: `oci://ghcr.io/osac-project/charts/osac` (version `{version}`).

### Installed umbrella dependencies

These are the dependencies recorded in the published package and its Chart.lock,
including reused versions and CRD charts. Conditional charts require their values
toggles to be enabled. Local fallbacks are not claimed as published OCI charts.

{chr(10).join(rows)}

### Separately published standalone charts (not umbrella dependencies)

| Chart | Resolved version |
| --- | --- |
| csi-driver | {standalone} |
| csi-backends | {standalone} |

### Install this version

First complete the prerequisites and configure `my-values.yaml` using the
[customer installation guide](https://github.com/{repo}/blob/osac/v{version}/{GUIDE}).
Choose a namespace and replace `apps.example.com` with the cluster's application
domain before running:

```sh
export NS=osac
export DOMAIN=apps.example.com
helm install osac oci://ghcr.io/osac-project/charts/osac --version '{version}' \\
  --namespace "$NS" --create-namespace --values my-values.yaml \\
  --set global.clusterDomain="$DOMAIN" \\
  --set service.externalHostname="fulfillment-api-$NS.$DOMAIN" \\
  --set service.internalHostname="fulfillment-internal-api-$NS.$DOMAIN" \\
  --wait --timeout 40m
```

### Disconnected image inventory

This release attaches `images.txt`, generated from the same packaged chart and
the release job's delivery values, with every image resolved to an immutable
`@sha256:` digest. Download the exact inventory for this version:

```sh
gh release download osac/v{version} --repo {repo} --pattern images.txt
```

The inventory lists image references only. Coverage follows the release job's
dev instance values; optional images not enabled there, such as the M360
metering adapter, are not listed. The inventory does not by itself establish
disconnected-installation support; use your organization's approved mirroring
and IDMS/ITMS procedure.

### Upgrade notes

This manifest is a version inventory, not a compatibility or migration guarantee.
Before upgrading, compare it with your installed release, review the changed
components' release notes and the installation guide, and back up configuration
and persistent data. Check CRD migration requirements and required values changes;
do not assume Helm upgrades CRDs automatically. No unverified upgrade path is
asserted here. Prereleases/nightlies are for evaluation, not the stable recommendation.
"""


def slack_chart_summary(package: Path, version: str, component_versions: dict[str, str]) -> str:
    """List the exact bundled versions, including dependencies reused from earlier releases."""
    manifest = package_manifest(package, version)

    def cell(value: str) -> str:
        return html.escape(value.replace("\r", " ").replace("\n", " ").replace("`", "'"), quote=False)

    rows = []
    for dependency in manifest["dependencies"]:
        resolved = dependency["version"] or "unknown (not recorded)"
        source = dependency["source"]
        if not source.startswith("oci://") or "missing lock entry" in source:
            resolved += f" [{source}]"
        rows.append((cell(dependency["chart"]), cell(resolved)))
    width = max([len("Chart"), *(len(name) for name, _ in rows)])
    table = "\n".join([f"{'Chart':<{width}}  Version", *(f"{name:<{width}}  {value}" for name, value in rows)])
    standalone = cell(component_versions.get("osac-csi-driver") or "not resolved this run")
    summary = (
        f"*OSAC umbrella chart:* `osac {cell(version)}`\n"
        f"<{PACKAGE_URL}|Published umbrella package>\n\n"
        f"*Bundled subcharts (includes reused versions):*\n```\n{table}\n```\n\n"
        "*Standalone charts (not installed by the umbrella):*\n"
        f"```\ncsi-driver    {standalone}\ncsi-backends  {standalone}\n```"
    )
    if len(summary) > 3000:
        raise ValueError("Chart inventory exceeds Slack's section limit; split the inventory into more sections")
    return summary


def publish(package: Path, images: Path, version: str, component_versions: dict[str, str], repo: str) -> None:
    """Publish the chart inventory, notes, and image list while preserving Latest."""
    inventory = read_image_inventory(images, version)
    manifest = package_manifest(package, version)
    notes = release_notes(manifest, component_versions, repo)
    Path("umbrella-dependencies.json").write_text(json.dumps(manifest, indent=2) + "\n")
    Path("images.txt").write_text(inventory)
    Path("umbrella-release-notes.md").write_text(notes)
    pages = json.loads(gh("api", "--paginate", "--slurp", f"repos/{repo}/releases?per_page=100"))
    releases = [release for page in pages for release in page]
    current = stable_key(version)
    candidates = [
        stable_key(release["tag_name"].removeprefix("osac/v"))
        for release in releases
        if release["tag_name"].startswith("osac/v") and not release["draft"] and not release["prerelease"]
    ]
    higher_stable = any(candidate is not None and candidate > current for candidate in candidates) if current else False
    tag = f"osac/v{version}"
    operation = "edit" if any(release["tag_name"] == tag for release in releases) else "create"
    gh(
        "release",
        operation,
        tag,
        "--repo",
        repo,
        "--title",
        f"OSAC Platform Chart v{version}",
        "--notes-file",
        "umbrella-release-notes.md",
        "--verify-tag",
        f"--latest={'true' if current and not higher_stable else 'false'}",
        f"--prerelease={'false' if current else 'true'}",
        "--draft=false",
    )
    # A rerun of the publisher job must replace the assets; the version guard
    # above ensures the replacement belongs to this chart version.
    gh("release", "upload", tag, "umbrella-dependencies.json", "images.txt", "--repo", repo, "--clobber")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--slack-summary", action="store_true", help="Print the chart inventory without publishing")
    parser.add_argument(
        "--validate-images", action="store_true", help="Validate the image inventory against VERSION without publishing"
    )
    parser.add_argument(
        "--pin-digests", action="store_true", help="Resolve image tags in the inventory to immutable digests"
    )
    parser.add_argument(
        "--print-image-header",
        action="store_true",
        help="Print the provenance header for the generated image inventory",
    )
    arguments = parser.parse_args()
    images = Path(os.environ.get("IMAGES", "images.txt"))
    if arguments.print_image_header:
        version = os.environ["VERSION"]
        print(
            format_image_header(
                source=os.environ["BASE_VERSION"],
                commit=os.environ["GITHUB_SHA"],
                values=os.environ["VALUES_FILE"],
                chart=f"oci://{os.environ['REGISTRY']}/{os.environ['CHARTS_REPO']}/osac",
                version=version,
            )
        )
    elif arguments.pin_digests:
        references = [
            line.strip()
            for line in images.read_text().splitlines()
            if line.strip() and not line.lstrip().startswith("#")
        ]
        pinned = pin_image_digests(references)
        images.write_text("\n".join(pinned) + "\n")
        print(f"Pinned {len(pinned)} images in {images}")
    elif arguments.validate_images:
        version = os.environ["VERSION"]
        read_image_inventory(images, version)
        print(f"Validated {images} for chart version {version}")
    elif arguments.slack_summary:
        version = os.environ["VERSION"]
        package = Path(os.environ["PACKAGE"])
        component_versions = json.loads(os.environ["COMPONENT_VERSIONS"])
        print(slack_chart_summary(package, version, component_versions))
    else:
        version = os.environ["VERSION"]
        package = Path(os.environ["PACKAGE"])
        component_versions = json.loads(os.environ["COMPONENT_VERSIONS"])
        publish(package, images, version, component_versions, os.environ["REPO"])
