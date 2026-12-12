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
