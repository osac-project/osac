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
CONFORMANCE_IMAGE = "ghcr.io/osac-project/osac-conformance"
FINAL_REF = f"docker://{CONFORMANCE_IMAGE}:{VERSION}"
SOURCE_SHA = "1" * 40
CAPTURED_DIGEST = "sha256:" + "b" * 64
EXISTING_DIGEST = "sha256:" + "a" * 64
WORKFLOW_REF = "refs/heads/main"
IDENTITY = f"https://github.com/{REPO}/.github/workflows/osac-build-and-publish.yaml@{WORKFLOW_REF}"

PROMOTION_MOCKS = r"""
skopeo() {
    printf 'skopeo %s\n' "$*" >> "$OPERATIONS"
    case "$1" in
        list-tags) printf '%s\n' "$TAGS_JSON" ;;
        copy) return 0 ;;
        inspect)
            if [[ "$*" == "inspect --no-creds --no-tags --format {{.Digest}} $FINAL_REF" ]]; then
                printf '%s\n' "$TAG_DIGEST"
            elif [[ "$#" == 2 && "$2" == docker://*:"$SUB_VERSION" ]]; then
                echo '{}'
            else
                return 1
            fi ;;
        *) return 1 ;;
    esac
}
cosign() {
    printf 'cosign %s\n' "$*" >> "$OPERATIONS"
    [[ "$*" == "${EXPECTED_VERIFY}" ]]
}
"""


def verify_args(source_sha: str, digest: str) -> str:
    return (
        f"verify --certificate-identity {IDENTITY} --certificate-oidc-issuer https://token.actions.githubusercontent.com"
        f" --certificate-github-workflow-sha {source_sha} {CONFORMANCE_IMAGE}@{digest}"
    )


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
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        (self.directory / "osac-installer").symlink_to(ROOT / "osac-installer", target_is_directory=True)
        self.workflow = yaml.safe_load((ROOT / ".github/workflows/osac-build-and-publish.yaml").read_text())
        self.promote = self.workflow["jobs"]["promote-and-publish"]

    def run_promotion(self, script: str, **env: str) -> tuple[subprocess.CompletedProcess[str], list[str]]:
        operations = self.directory / "operations"
        operations.unlink(missing_ok=True)
        result = subprocess.run(
            ["bash", "-c", PROMOTION_MOCKS + script],
            cwd=self.directory,
            env={
                "OPERATIONS": str(operations),
                "RUNNER_TEMP": str(self.directory),
                "SUB_VERSION": VERSION,
                "GITHUB_SHA": SOURCE_SHA,
                "GITHUB_REPOSITORY": REPO,
                "GITHUB_REF": WORKFLOW_REF,
                "TAGS_JSON": '{"Tags":[]}',
                "TAG_DIGEST": CAPTURED_DIGEST,
                "FINAL_REF": FINAL_REF,
                "EXPECTED_VERIFY": verify_args(SOURCE_SHA, EXISTING_DIGEST),
                **env,
            },
            capture_output=True,
            text=True,
            timeout=10,
        )
        return result, operations.read_text().splitlines() if operations.exists() else []

    def run_workflow_promotion(self, component: str) -> tuple[subprocess.CompletedProcess[str], list[str]]:
        row = next(row for row in self.promote["strategy"]["matrix"]["include"] if row["component"] == component)
        step = next(step for step in self.promote["steps"] if step.get("name") == "Promote image(s) to final version")
        return self.run_promotion(
            step["run"],
            IMAGE_REPOS=row["image_repos"],
            REQUIRES_IMAGE_DIGEST=str(row.get("requires_image_digest", False)).lower(),
        )

    def test_promote_signed_image_lifecycle(self) -> None:
        script = """
source osac-installer/scripts/nightly-charts.sh
promote_signed_image "$IMAGE_REPO" "$NEW_DIGEST" "$SUB_VERSION" "$GITHUB_SHA" "$IDENTITY"
"""
        list_tags = f"skopeo list-tags docker://{CONFORMANCE_IMAGE}"
        copy = f"skopeo copy --all --preserve-digests docker://{CONFORMANCE_IMAGE}@{CAPTURED_DIGEST} {FINAL_REF}"
        inspect = f"skopeo inspect --no-creds --no-tags --format {{{{.Digest}}}} {FINAL_REF}"
        other_sha = "2" * 40
        scenarios = (
            # label, existing tag, release-tag digest, source SHA, exit status, ordered operations
            (
                "absent tag copies the captured digest",
                False,
                CAPTURED_DIGEST,
                SOURCE_SHA,
                0,
                [list_tags, copy, inspect],
            ),
            ("same digest is a no-op", True, CAPTURED_DIGEST, SOURCE_SHA, 0, [list_tags, inspect, inspect]),
            (
                "different signed digest is reused",
                True,
                EXISTING_DIGEST,
                SOURCE_SHA,
                0,
                [list_tags, inspect, f"cosign {verify_args(SOURCE_SHA, EXISTING_DIGEST)}", inspect],
            ),
            (
                "digest signed from another source is rejected",
                True,
                EXISTING_DIGEST,
                other_sha,
                1,
                [list_tags, inspect, f"cosign {verify_args(other_sha, EXISTING_DIGEST)}"],
            ),
            ("missing source commit is rejected", True, EXISTING_DIGEST, "", 1, []),
            ("malformed digest is rejected", True, EXISTING_DIGEST, SOURCE_SHA, 1, []),
        )
        for label, tag_exists, tag_digest, source_sha, expected_rc, expected_ops in scenarios:
            with self.subTest(label):
                result, operations = self.run_promotion(
                    script,
                    TAGS_JSON=json.dumps({"Tags": [VERSION] if tag_exists else []}),
                    TAG_DIGEST=tag_digest,
                    NEW_DIGEST="not-a-digest" if "malformed" in label else CAPTURED_DIGEST,
                    GITHUB_SHA=source_sha,
                    IMAGE_REPO=CONFORMANCE_IMAGE,
                    IDENTITY=IDENTITY,
                )
                self.assertEqual(result.returncode, expected_rc, result.stderr)
                self.assertEqual(operations, expected_ops)

    def test_workflow_requires_valid_digest_before_promotion(self) -> None:
        digest_file = self.directory / "image-digest/image.digest"
        digest_file.parent.mkdir()
        scenarios = (
            (None, "Missing required image digest file"),
            ("", "Invalid digest"),
            ("sha256:1234\n", "Invalid digest"),
        )
        for data, error in scenarios:
            with self.subTest(data=data):
                if data is not None:
                    digest_file.write_text(data)
                result, operations = self.run_workflow_promotion("conformance")
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(error, result.stderr)
                self.assertEqual(operations, [])

    def test_workflow_promotes_captured_digest(self) -> None:
        digest_file = self.directory / "image-digest/image.digest"
        digest_file.parent.mkdir()
        digest_file.write_text(f"{CAPTURED_DIGEST}\n")
        result, operations = self.run_workflow_promotion("conformance")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(
            operations,
            [
                f"skopeo list-tags docker://{CONFORMANCE_IMAGE}",
                f"skopeo copy --all --preserve-digests docker://{CONFORMANCE_IMAGE}@{CAPTURED_DIGEST} {FINAL_REF}",
                f"skopeo inspect --no-creds --no-tags --format {{{{.Digest}}}} {FINAL_REF}",
            ],
        )

    def test_workflow_chart_rows_retag_all_component_images(self) -> None:
        build_rows = self.workflow["jobs"]["build"]["strategy"]["matrix"]["include"]
        for row in self.promote["strategy"]["matrix"]["include"]:
            if not row["publish_charts"]:
                continue
            component = row["component"]
            with self.subTest(component=component):
                expected = []
                for build_row in build_rows:
                    if build_row["component"] == component:
                        reference = f"docker://{build_row['image']}"
                        expected.extend(
                            [
                                f"skopeo copy --all {reference}:sha-{SOURCE_SHA[:7]} {reference}:{VERSION}",
                                f"skopeo inspect {reference}:{VERSION}",
                            ]
                        )
                self.assertTrue(expected)
                result, operations = self.run_workflow_promotion(component)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(operations, expected)

    def test_workflow_wires_the_captured_digest(self) -> None:
        promote_steps = self.promote["steps"]
        download = next(step for step in promote_steps if step.get("name") == "Download captured image digest")
        self.assertEqual(download["if"], "steps.check.outputs.needs-build == 'true' && matrix.requires_image_digest")
        self.assertEqual(download["with"]["run-id"], "${{ github.run_id }}")
        self.assertEqual(download["with"]["github-token"], "${{ github.token }}")
        build_steps = self.workflow["jobs"]["build"]["steps"]
        upload = next(step for step in build_steps if step.get("name") == "Upload image digest")
        self.assertEqual(upload["if"], "steps.resolve.outputs.skip != 'true' && matrix.requires_image_digest")
        self.assertEqual(upload["with"]["name"], download["with"]["name"])
        self.assertNotIn("run_attempt", upload["with"]["name"])
        self.assertGreaterEqual(upload["with"]["retention-days"], 30)
        self.assertTrue(upload["with"]["overwrite"])
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        package = next(step for step in promote_steps if step.get("name") == "Package, push, and sign chart(s)")
        self.assertEqual(package["if"], "steps.check.outputs.needs-build == 'true' && matrix.publish_charts")
        self.assertIn("stamp_component_image_refs", package["run"])
        rows = self.promote["strategy"]["matrix"]["include"]
        self.assertEqual([row["component"] for row in rows if not row["publish_charts"]], ["conformance"])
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
