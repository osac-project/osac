from __future__ import annotations

import os
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CONTAINERFILE = ROOT / "fulfillment-service" / "Containerfile"


def dependency_download_script() -> str:
    lines = CONTAINERFILE.read_text().splitlines()
    for index, line in enumerate(lines):
        if line.startswith("RUN --mount=type=cache,id=osac-go-pkg"):
            script = []
            for current in lines[index + 1 :]:
                if current.startswith("ARG VERSION"):
                    break
                script.append(current)
            return "\n".join(script)
    raise AssertionError("dependency download RUN command not found")


def write_stub(path: Path, body: str) -> None:
    path.write_text(body)
    path.chmod(0o755)


def run_download_script(tmp_path: Path, *, go_body: str) -> tuple[int, str]:
    stub_dir = tmp_path / "bin"
    stub_dir.mkdir()
    attempts_file = tmp_path / "attempts"
    sleeps_file = tmp_path / "sleeps"
    attempts_file.write_text("0")
    sleeps_file.write_text("0")

    write_stub(
        stub_dir / "go",
        f"""#!/usr/bin/env bash
count=$(cat "$GO_DOWNLOAD_ATTEMPTS")
count=$((count + 1))
printf '%s\\n' "$count" > "$GO_DOWNLOAD_ATTEMPTS"
{go_body}
""",
    )
    write_stub(
        stub_dir / "sleep",
        """#!/usr/bin/env bash
count=$(cat "$GO_DOWNLOAD_SLEEPS")
count=$((count + 1))
printf '%s\\n' "$count" > "$GO_DOWNLOAD_SLEEPS"
""",
    )

    environment = os.environ.copy()
    environment["PATH"] = f"{stub_dir}:{environment['PATH']}"
    environment["GO_DOWNLOAD_ATTEMPTS"] = str(attempts_file)
    environment["GO_DOWNLOAD_SLEEPS"] = str(sleeps_file)
    result = subprocess.run(
        ["bash", "-c", dependency_download_script()],
        cwd=ROOT,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
    )
    return result.returncode, attempts_file.read_text().strip()


def test_dependency_download_retries_transient_failure(tmp_path: Path) -> None:
    returncode, attempts = run_download_script(tmp_path, go_body='if [[ "$count" -eq 1 ]]; then exit 1; fi')

    assert returncode == 0
    assert attempts == "2"


def test_dependency_download_is_bounded(tmp_path: Path) -> None:
    returncode, attempts = run_download_script(tmp_path, go_body='echo "unexpected EOF" >&2; exit 1')

    assert returncode == 1
    assert attempts == "3"
