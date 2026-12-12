"""Resolve and build the BMF test image from its pinned container recipe."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

RECIPE = Path(__file__).resolve().parents[2] / "Containerfile.wiremock"
REPOSITORY = "quay.io/osac-project/wiremock"
LOCAL_REPOSITORY = "localhost/wiremock"
BUILDER = ("docker", "buildx", "build")
BUILD_OPTIONS = ("--platform=linux/amd64", "--provenance=false", "--sbom=false")
MANIFEST_TYPES = ("application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json")
HEX_HASH = r"[0-9a-f]{64}"
TIMEOUT = 30


class RegistryError(Exception):
    """Quay could not prove either existence or absence of the image."""


def key():
    # Stdin contains only the recipe. BuildKit has no local build context.
    settings = (*BUILDER, *BUILD_OPTIONS, "--load", "--push", "-")
    return hashlib.sha256("\0".join(settings).encode() + b"\0" + RECIPE.read_bytes()).hexdigest()


def lookup(image_key):
    if not re.fullmatch(HEX_HASH, image_key):
        raise ValueError("invalid WireMock image key")

    scope = urlencode({"service": "quay.io", "scope": "repository:osac-project/wiremock:pull"})
    try:
        with urlopen(Request(f"https://quay.io/v2/auth?{scope}"), timeout=TIMEOUT) as response:
            token = json.load(response)["token"]
        if not isinstance(token, str) or not token or any(c.isspace() for c in token):
            raise ValueError("invalid bearer token")
    except (OSError, ValueError, KeyError, TypeError) as exc:
        raise RegistryError("Quay anonymous authentication failed") from exc

    request = Request(
        f"https://quay.io/v2/osac-project/wiremock/manifests/{image_key}",
        headers={"Authorization": f"Bearer {token}", "Accept": ", ".join(MANIFEST_TYPES)},
    )
    try:
        with urlopen(request, timeout=TIMEOUT) as response:
            manifest = response.read()
            digest = response.headers.get("Docker-Content-Digest")
            media_type = response.headers.get("Content-Type", "").split(";", 1)[0]
    except HTTPError as exc:
        with exc:
            if exc.code == 404:
                try:
                    errors = json.load(exc)["errors"]
                    if errors and all(error["code"] == "MANIFEST_UNKNOWN" for error in errors):
                        return None
                except (OSError, ValueError, KeyError, TypeError):
                    pass
        raise RegistryError(f"Quay manifest request failed (HTTP {exc.code})") from exc
    except (OSError, URLError) as exc:
        raise RegistryError("Quay manifest request failed") from exc

    if media_type not in MANIFEST_TYPES or digest != "sha256:" + hashlib.sha256(manifest).hexdigest():
        raise RegistryError("Quay returned an invalid image manifest digest or media type")
    try:
        document = json.loads(manifest)
        if document["schemaVersion"] != 2 or not re.fullmatch(r"sha256:" + HEX_HASH, document["config"]["digest"]):
            raise ValueError("invalid image manifest")
    except (ValueError, KeyError, TypeError) as exc:
        raise RegistryError("Quay returned an invalid image manifest") from exc
    return f"{REPOSITORY}@{digest}"


def build(image_key, publish):
    if publish:
        image = f"{REPOSITORY}:{image_key}"
    else:
        image = f"{LOCAL_REPOSITORY}:{image_key}"

    with tempfile.TemporaryDirectory() as directory, RECIPE.open("rb") as recipe:
        metadata = Path(directory) / "image.json"
        subprocess.run(
            [
                *BUILDER, *BUILD_OPTIONS,
                "--push" if publish else "--load",
                "--metadata-file", str(metadata), "--tag", image, "-",
            ],
            stdin=recipe,
            stdout=sys.stderr,
            check=True,
        )
        if not publish:
            return image
        digest = json.loads(metadata.read_text())["containerimage.digest"]
    published = lookup(image_key)
    if published is None or published != f"{REPOSITORY}@{digest}":
        raise RegistryError("Quay did not return the digest reported by the image push")
    return published


def resolve(image_key):
    override = os.environ.get("WIREMOCK_IMAGE")
    if override:
        if not re.fullmatch(rf"(?:{re.escape(REPOSITORY)}@sha256:|{re.escape(LOCAL_REPOSITORY)}:){HEX_HASH}", override):
            raise ValueError("WIREMOCK_IMAGE must be a Quay WireMock digest or a local WireMock build tag")
        return override
    image = lookup(image_key)
    if image is None:
        raise RegistryError("WireMock image is absent. See docs/testing/bare-metal-fulfillment-operator.md for local build steps")
    return image


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("key", "lookup", "resolve", "build", "publish"))
    args = parser.parse_args()
    try:
        image_key = key()
        if args.command == "key":
            print(image_key)
        elif args.command == "lookup":
            print(lookup(image_key) or "miss")
        elif args.command == "resolve":
            print(resolve(image_key))
        else:
            print(build(image_key, publish=args.command == "publish"))
    except (OSError, ValueError, KeyError, TypeError, RegistryError, subprocess.CalledProcessError) as exc:
        print(f"WireMock image: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
