#!/usr/bin/env python3
"""Install the conformance image's RPMs from a checksum-verified lockfile."""

from __future__ import annotations

import hashlib
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from urllib.request import urlopen

import yaml


def download_and_verify(url: str, expected_checksum: str, destination: Path) -> None:
    with urlopen(url, timeout=60) as response, destination.open("wb") as output:
        shutil.copyfileobj(response, output)

    actual_checksum = hashlib.sha256(destination.read_bytes()).hexdigest()
    if actual_checksum != expected_checksum:
        raise ValueError(
            f"checksum mismatch for {destination.name}: expected {expected_checksum}, got {actual_checksum}"
        )


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit(f"usage: {sys.argv[0]} RPMS_LOCK_YAML")

    lock_path = Path(sys.argv[1])
    lock = yaml.safe_load(lock_path.read_text(encoding="utf-8"))
    arches = lock.get("arches", [])
    if len(arches) != 1 or arches[0].get("arch") != "x86_64":
        raise ValueError("rpms.lock.yaml must contain exactly the x86_64 architecture")

    packages = arches[0].get("packages", [])
    if not packages:
        raise ValueError("rpms.lock.yaml contains no packages")

    with tempfile.TemporaryDirectory(prefix="osac-rpms-") as temporary_directory:
        rpm_files: list[Path] = []
        for package in packages:
            url = package["url"]
            checksum = package["checksum"]
            algorithm, expected_checksum = checksum.split(":", 1)
            if algorithm != "sha256":
                raise ValueError(f"unsupported checksum algorithm for {url}: {algorithm}")

            destination = Path(temporary_directory) / url.rsplit("/", 1)[-1]
            download_and_verify(url, expected_checksum, destination)
            rpm_files.append(destination)

        subprocess.run(["rpm", "-Uvh", *(str(path) for path in rpm_files)], check=True)


if __name__ == "__main__":
    main()
