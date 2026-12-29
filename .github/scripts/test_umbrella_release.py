"""Regression tests for the umbrella release publisher."""

import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import umbrella_release
import yaml

VERSION = "0.6.0"
REPO = "osac-project/osac"
ROOT = Path(__file__).resolve().parents[2]


def add_file(archive: tarfile.TarFile, name: str, content: str) -> None:
    """Add one text member to a chart archive without touching the filesystem."""
    data = content.encode()
    member = tarfile.TarInfo(name)
    member.size = len(data)
    archive.addfile(member, io.BytesIO(data))


def make_package(path: Path, version: str = VERSION) -> None:
    """Build the minimal published package shape package_manifest expects."""
    chart = {
        "apiVersion": "v2",
        "name": "osac",
        "version": version,
        "dependencies": [
            {
                "name": "osac-operator",
                "version": ">=0.0.0-0",
                "repository": "file://../../../osac-operator/charts/operator",
                "alias": "operator",
            }
        ],
    }
    lock = {
        "dependencies": [
            {
                "name": "osac-operator",
                "version": version,
                "repository": "oci://ghcr.io/osac-project/charts/osac-operator",
            }
        ]
    }
    with tarfile.open(path, "w:gz") as archive:
        add_file(archive, "osac/Chart.yaml", yaml.safe_dump(chart))
        add_file(archive, "osac/Chart.lock", yaml.safe_dump(lock))


def make_images(path: Path, version: str = VERSION) -> None:
    """Write the image inventory format produced by publish-umbrella."""
    header = umbrella_release.format_image_header(
        source=version,
        commit="abc1234",
        values="osac-installer/values/dev/instance.yaml",
        chart="oci://ghcr.io/osac-project/charts/osac",
        version=version,
    )
    digest = "sha256:" + "a" * 64
    path.write_text(f"ghcr.io/osac-project/osac-operator:{version}@{digest}\n\n# Chart source & version\n{header}\n")


def releases(*tags: str) -> str:
    """Return the paginated GitHub Releases API response shape gh returns."""
    return json.dumps([[{"tag_name": tag, "draft": False, "prerelease": False} for tag in tags]])


class ImageInventoryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name)
        self.images = self.directory / "images.txt"

    def test_rejects_missing_inventory(self) -> None:
        with self.assertRaisesRegex(ValueError, "not readable"):
            umbrella_release.read_image_inventory(self.directory / "missing.txt", VERSION)

    def test_rejects_tagged_inventory(self) -> None:
        make_images(self.images)
        digest = "sha256:" + "a" * 64
        self.images.write_text(self.images.read_text().replace(f":{VERSION}@{digest}", f":{VERSION}"))
        with self.assertRaisesRegex(ValueError, "digest references"):
            umbrella_release.read_image_inventory(self.images, VERSION)


class PinDigestTests(unittest.TestCase):
    def test_replaces_tags_and_preserves_existing_digests(self) -> None:
        existing = "quay.io/team/existing@sha256:" + "c" * 64
        pinned = umbrella_release.pin_image_digests(
            ["registry:5000/team/image:v1", existing], lambda reference: "sha256:" + "a" * 64
        )
        self.assertEqual(pinned, sorted(["registry:5000/team/image:v1@sha256:" + "a" * 64, existing]))

    def test_rejects_tagless_reference(self) -> None:
        with self.assertRaisesRegex(ValueError, "no tag or digest"):
            umbrella_release.pin_image_digests(["quay.io/team/image"], lambda reference: "sha256:" + "a" * 64)

    def test_rejects_invalid_resolver_digest(self) -> None:
        with self.assertRaisesRegex(ValueError, "invalid digest"):
            umbrella_release.pin_image_digests(["quay.io/team/image:v1"], lambda reference: "not-a-digest")


class ConformancePromotionTests(unittest.TestCase):
    def test_promote_signed_image_lifecycle(self) -> None:
        new_digest = "sha256:" + "b" * 64
        reused_digest = "sha256:" + "a" * 64
        signed_sha = "1" * 40
        identity = f"https://github.com/{REPO}/.github/workflows/osac-build-and-publish.yaml@refs/heads/main"
        mocks = rf"""
skopeo() {{
    case "$1" in
        list-tags) printf '%s\n' "$TAGS_JSON" ;;
        inspect) echo "$TAG_DIGEST" ;;
        copy) echo copy >> operations; return 0 ;;
        *) echo "$1" >> unexpected-operations; return 1 ;;
    esac
}}
cosign() {{
    [[ "$1" == verify ]] || return 1
    echo verify >> operations
    shift
    while (( $# > 1 )); do
        case "$1" in
            --certificate-identity) [[ "$2" == "$EXPECTED_IDENTITY" ]] || return 1 ;;
            --certificate-oidc-issuer) [[ "$2" == https://token.actions.githubusercontent.com ]] || return 1 ;;
            --certificate-github-workflow-sha) [[ "$2" == "$SIGNED_SHA" ]] || return 1 ;;
            *) return 1 ;;
        esac
        shift 2
    done
    [[ "$1" == "ghcr.io/osac-project/osac-conformance@${{TAG_DIGEST}}" ]]
}}
source "{ROOT}/osac-installer/scripts/nightly-charts.sh"
promote_signed_image \
    "ghcr.io/osac-project/osac-conformance" "$NEW_DIGEST" "{VERSION}" \
    "$SOURCE_SHA" "$EXPECTED_IDENTITY"
"""
        scenarios = (
            # label, tag list, release-tag digest, source sha, ok, operations
            ("absent tag copies the captured digest", "[]", new_digest, signed_sha, 0, ["copy"]),
            ("same digest is a no-op", f'["{VERSION}"]', new_digest, signed_sha, 0, []),
            ("different signed digest is reused", f'["{VERSION}"]', reused_digest, signed_sha, 0, ["verify"]),
            ("digest signed from another source is rejected", f'["{VERSION}"]', reused_digest, "2" * 40, 1, ["verify"]),
            ("missing source commit is rejected", f'["{VERSION}"]', reused_digest, "", 1, []),
            ("malformed digest is rejected", f'["{VERSION}"]', reused_digest, signed_sha, 1, []),
        )
        for label, tags_json, tag_digest, source_sha, expected_rc, expected_ops in scenarios:
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                result = subprocess.run(
                    ["bash", "-c", mocks],
                    cwd=tmp,
                    env={
                        "TAGS_JSON": '{{"Tags":{}}}'.format(tags_json),
                        "TAG_DIGEST": tag_digest,
                        "NEW_DIGEST": "not-a-digest" if "malformed" in label else new_digest,
                        "SOURCE_SHA": source_sha,
                        "EXPECTED_IDENTITY": identity,
                        "SIGNED_SHA": signed_sha,
                    },
                    capture_output=True,
                    text=True,
                    timeout=10,
                )
                self.assertFalse((Path(tmp) / "unexpected-operations").exists(), result.stdout)
                operations = Path(tmp) / "operations"
                actual_ops = operations.read_text().splitlines() if operations.exists() else []
                self.assertCountEqual(actual_ops, expected_ops)
                if expected_rc == 0:
                    self.assertEqual(result.returncode, 0, result.stderr)
                else:
                    self.assertNotEqual(result.returncode, 0)

    def test_workflow_wires_the_captured_digest(self) -> None:
        workflow = yaml.safe_load((ROOT / ".github/workflows/osac-build-and-publish.yaml").read_text())
        promote_steps = workflow["jobs"]["promote-and-publish"]["steps"]
        promote = next(step["run"] for step in promote_steps if step.get("name") == "Promote image(s) to final version")
        self.assertIn("promote_signed_image", promote)
        self.assertIn("conformance-digest/image.digest", promote)
        download = next(step for step in promote_steps if step.get("name") == "Download captured image digest")
        self.assertEqual(download["if"], "matrix.component == 'conformance'")
        self.assertEqual(download["with"]["name"], "image-digest-conformance")
        build_steps = workflow["jobs"]["build"]["steps"]
        sign = next(step["run"] for step in build_steps if step.get("name") == "Sign image with cosign")
        self.assertIn("image.digest", sign)
        makefile = (ROOT / "tests/conformance/Makefile").read_text()
        self.assertIn("--build-arg OSAC_RELEASE=$(VERSION)", makefile)
        self.assertIn("--digestfile image.digest", makefile)


class CommandLineTests(unittest.TestCase):
    def test_validate_images(self) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            images = Path(temporary) / "images.txt"
            for version, expected in ((VERSION, 0), ("0.5.0", 1)):
                with self.subTest(version=version):
                    make_images(images, version=version)
                    result = subprocess.run(
                        [sys.executable, str(ROOT / ".github/scripts/umbrella_release.py"), "--validate-images"],
                        env={**os.environ, "VERSION": VERSION, "IMAGES": str(images)},
                        capture_output=True,
                        text=True,
                        check=False,
                        timeout=30,
                    )
                    self.assertEqual(result.returncode, expected, result.stderr)


class PublishTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name)
        self.package = self.directory / f"osac-{VERSION}.tgz"
        self.images = self.directory / "images.txt"
        make_package(self.package)
        make_images(self.images)
        self.previous = Path.cwd()
        os.chdir(self.directory)
        self.addCleanup(os.chdir, self.previous)
        self.calls: list[tuple[str, ...]] = []
        self.release_pages = releases()

    def fake_gh(self, *arguments: str) -> str:
        self.calls.append(arguments)
        if arguments[:3] == ("api", "--paginate", "--slurp"):
            return self.release_pages
        return ""

    def publish(self, *, version: str = VERSION, images: Path | None = None) -> None:
        with patch.object(umbrella_release, "gh", side_effect=self.fake_gh):
            umbrella_release.publish(self.package, images or self.images, version, {"osac-csi-driver": version}, REPO)

    def call(self, *prefix: str) -> tuple[str, ...]:
        return next(call for call in self.calls if call[: len(prefix)] == prefix)

    def test_creates_release_with_both_inventories(self) -> None:
        self.publish()
        create = self.call("release", "create")
        self.assertIn(f"osac/v{VERSION}", create)
        self.assertIn("--latest=true", create)
        upload = self.call("release", "upload")
        self.assertIn("umbrella-dependencies.json", upload)
        self.assertIn("images.txt", upload)
        self.assertIn("--clobber", upload)
        notes = (self.directory / "umbrella-release-notes.md").read_text()
        self.assertIn(f"gh release download osac/v{VERSION}", notes)

    def test_updates_existing_release(self) -> None:
        self.release_pages = releases(f"osac/v{VERSION}")
        self.publish()
        edit = self.call("release", "edit")
        self.assertIn(f"osac/v{VERSION}", edit)
        upload = self.call("release", "upload")
        self.assertIn("images.txt", upload)

    def test_prerelease_is_marked_and_never_latest(self) -> None:
        version = "0.6.0-rc.1"
        make_package(self.package, version)
        make_images(self.images, version)
        self.publish(version=version)
        create = self.call("release", "create")
        self.assertIn("--prerelease=true", create)
        self.assertIn("--latest=false", create)

    def test_rejects_bad_inventory_before_any_release_call(self) -> None:
        make_images(self.images, version="0.5.0")
        with self.assertRaisesRegex(ValueError, "does not match release"):
            self.publish()
        self.assertEqual(self.calls, [])


if __name__ == "__main__":
    unittest.main()
