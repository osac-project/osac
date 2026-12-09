"""Regression tests for the umbrella release publisher."""

import io
import json
import os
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
WORKFLOW = yaml.safe_load((ROOT / ".github/workflows/osac-build-and-publish.yaml").read_text())


def workflow_header(
    version: str = VERSION,
    commit: str = "abc1234",
    values: str = "osac-installer/values/dev/instance.yaml",
    registry: str = "ghcr.io",
    charts: str = "osac-project/charts",
) -> str:
    """Render the image header from the workflow's own echo line."""
    job = WORKFLOW["jobs"]["publish-umbrella"]
    generate = next(step for step in job["steps"] if step.get("name") == "Generate images.txt")
    line = next(line for line in generate["run"].splitlines() if 'echo "# osac:' in line)
    template = line.split('echo "', 1)[1].rsplit('" >>', 1)[0]
    replacements = {
        "${BASE_VERSION}": version,
        "${GITHUB_SHA:0:7}": commit,
        "${VALUES_FILE}": values,
        "${REGISTRY}": registry,
        "${CHARTS_REPO}": charts,
        "${VERSION}": version,
    }
    for token, value in replacements.items():
        template = template.replace(token, value)
    return template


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
            },
            {
                "name": "fulfillment-service",
                "version": ">=0.0.0-0",
                "repository": "file://../../../fulfillment-service/charts/service",
                "alias": "service",
            },
        ],
    }
    lock = {
        "dependencies": [
            {
                "name": "osac-operator",
                "version": version,
                "repository": "oci://ghcr.io/osac-project/charts/osac-operator",
            },
            {
                "name": "fulfillment-service",
                "version": version,
                "repository": "oci://ghcr.io/osac-project/charts/fulfillment-service",
            },
        ]
    }
    with tarfile.open(path, "w:gz") as archive:
        add_file(archive, "osac/Chart.yaml", yaml.safe_dump(chart))
        add_file(archive, "osac/Chart.lock", yaml.safe_dump(lock))


def make_images(path: Path, version: str = VERSION, header: bool = True) -> None:
    """Write the image inventory format produced by publish-umbrella."""
    lines = ["ghcr.io/osac-project/osac-operator:" + version, "ghcr.io/osac-project/fulfillment-service:" + version, ""]
    if header:
        lines.extend(["# Chart source & version", workflow_header(version)])
    path.write_text("\n".join(lines) + "\n")


def releases(*tags: str) -> str:
    """Return the paginated GitHub Releases API response shape gh returns."""
    return json.dumps([[{"tag_name": tag, "draft": False, "prerelease": False} for tag in tags]])


class WorkflowWiringTests(unittest.TestCase):
    def test_release_job_uses_the_generated_inventory(self) -> None:
        release = WORKFLOW["jobs"]["create-umbrella-release"]
        self.assertIn("inputs.mode == 'release'", release["if"])
        step = next(step for step in release["steps"] if step.get("name") == "Create or update umbrella chart release")
        self.assertEqual(step["env"]["IMAGES"], "umbrella-artifacts/images.txt")

    def test_publish_job_uploads_the_inventory(self) -> None:
        job = WORKFLOW["jobs"]["publish-umbrella"]
        generate = next(step for step in job["steps"] if step.get("name") == "Generate images.txt")
        self.assertIn("images.txt", generate["run"])
        self.assertIn("values=${VALUES_FILE}", generate["run"])
        names = [step.get("name") for step in job["steps"]]
        validation = next(step for step in job["steps"] if step.get("name") == "Validate images.txt")
        self.assertIn("--validate-images", validation["run"])
        self.assertLess(names.index("Validate images.txt"), names.index("Upload artifacts"))
        upload = next(step for step in job["steps"] if step.get("name") == "Upload artifacts")
        self.assertIn("images.txt", upload["with"]["path"])


class ImageInventoryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name)
        self.images = self.directory / "images.txt"

    def test_accepts_matching_inventory(self) -> None:
        make_images(self.images)
        inventory = umbrella_release.read_image_inventory(self.images, VERSION)
        self.assertIn(f"chart=oci://ghcr.io/osac-project/charts/osac:{VERSION}", inventory)

    def test_rejects_missing_inventory(self) -> None:
        with self.assertRaisesRegex(ValueError, "not readable"):
            umbrella_release.read_image_inventory(self.directory / "missing.txt", VERSION)

    def test_rejects_inventory_without_images(self) -> None:
        self.images.write_text("# only a header\n")
        with self.assertRaisesRegex(ValueError, "no image references"):
            umbrella_release.read_image_inventory(self.images, VERSION)

    def test_rejects_missing_header(self) -> None:
        make_images(self.images, header=False)
        with self.assertRaisesRegex(ValueError, "exactly one"):
            umbrella_release.read_image_inventory(self.images, VERSION)

    def test_rejects_duplicate_header(self) -> None:
        make_images(self.images)
        with self.images.open("a") as stream:
            stream.write(
                "# osac: source=v0.6.0 (abc1234), "
                "values=osac-installer/values/dev/instance.yaml, "
                "chart=oci://ghcr.io/osac-project/charts/osac:0.6.0\n"
            )
        with self.assertRaisesRegex(ValueError, "exactly one"):
            umbrella_release.read_image_inventory(self.images, VERSION)

    def test_rejects_version_mismatch(self) -> None:
        make_images(self.images, version="0.5.0")
        with self.assertRaisesRegex(ValueError, "does not match release"):
            umbrella_release.read_image_inventory(self.images, VERSION)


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

    def fake_gh(self, *arguments: str) -> str:
        self.calls.append(arguments)
        if arguments[:3] == ("api", "--paginate", "--slurp"):
            return releases()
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
        self.assertIn("--prerelease=false", create)
        upload = self.call("release", "upload")
        self.assertIn("umbrella-dependencies.json", upload)
        self.assertIn("images.txt", upload)
        self.assertIn("--clobber", upload)
        self.assertTrue((self.directory / "images.txt").is_file())
        notes = (self.directory / "umbrella-release-notes.md").read_text()
        self.assertIn(f"gh release download osac/v{VERSION}", notes)

    def test_accepts_inventory_from_downloaded_artifact_directory(self) -> None:
        artifact = self.directory / "umbrella-artifacts" / "images.txt"
        artifact.parent.mkdir()
        make_images(artifact)
        self.publish(images=artifact)
        upload = self.call("release", "upload")
        self.assertIn("images.txt", upload)
        self.assertTrue((self.directory / "images.txt").is_file())

    def test_updates_existing_release(self) -> None:
        self.fake_releases = releases(f"osac/v{VERSION}")

        def fake_gh(*arguments: str) -> str:
            self.calls.append(arguments)
            if arguments[:3] == ("api", "--paginate", "--slurp"):
                return self.fake_releases
            return ""

        with patch.object(umbrella_release, "gh", side_effect=fake_gh):
            umbrella_release.publish(self.package, self.images, VERSION, {"osac-csi-driver": VERSION}, REPO)
        edit = self.call("release", "edit")
        self.assertIn(f"osac/v{VERSION}", edit)
        self.assertIn("--latest=true", edit)

    def test_higher_stable_release_stays_latest(self) -> None:
        self.fake_releases = releases("osac/v0.7.0")

        def fake_gh(*arguments: str) -> str:
            self.calls.append(arguments)
            if arguments[:3] == ("api", "--paginate", "--slurp"):
                return self.fake_releases
            return ""

        with patch.object(umbrella_release, "gh", side_effect=fake_gh):
            umbrella_release.publish(self.package, self.images, VERSION, {"osac-csi-driver": VERSION}, REPO)
        create = self.call("release", "create")
        self.assertIn("--latest=false", create)

    def test_prerelease_is_marked_and_never_latest(self) -> None:
        version = "0.6.0-rc.1"
        make_package(self.package, version)
        make_images(self.images, version)
        self.publish(version=version)
        create = self.call("release", "create")
        self.assertIn("--prerelease=true", create)
        self.assertIn("--latest=false", create)

    def test_rejects_bad_inventory_before_any_release_call(self) -> None:
        self.images.write_text("ghcr.io/osac-project/osac-operator:0.6.0\n")
        with self.assertRaisesRegex(ValueError, "exactly one"):
            self.publish()
        self.assertEqual(self.calls, [])


if __name__ == "__main__":
    unittest.main()
