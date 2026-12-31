#!/usr/bin/env python3
"""Check the metering DB pool limits render into the DB URL secret.

pgxpool defaults MaxConns to max(4, NumCPU), which follows the node's CPU
count rather than the container limit, so the metering pool could open more
connections than the shared PostgreSQL server allows (OSAC-9765). The
umbrella chart renders metering.database.pool into pool_max_conns and
pool_max_conn_idle_time URL params; this test pins that the defaults reach
the osac-db-metering-config URL, that operator overrides flow through,
that the schema rejects out-of-bounds values, and that the fulfillment
URL stays untouched.
"""

from __future__ import annotations

import subprocess

import yaml

from _render import select_one, template_command

PROFILE = "vmaas-ci"
TIMEOUT_SECONDS = 300


def render_with(extra_sets: list[str]) -> list[str]:
    """Render the platform chart for PROFILE plus extra --set/--set-string args."""
    cmd = template_command(PROFILE) + extra_sets
    try:
        manifest = subprocess.run(
            cmd, check=True, capture_output=True, text=True, timeout=TIMEOUT_SECONDS
        ).stdout
    except subprocess.TimeoutExpired as exc:
        raise SystemExit(
            f"helm template timed out after {exc.timeout} seconds for profile {PROFILE}"
        ) from exc
    return [doc for doc in manifest.split("\n---\n") if doc.strip()]


def secret_url(docs: list[str], name: str) -> str:
    doc = select_one(
        docs,
        lambda doc: "kind: Secret" in doc and f"  name: {name}\n" in doc,
        f"Secret {name}",
    )
    return yaml.safe_load(doc)["stringData"]["url"]


def check_default_params_in_metering_url() -> None:
    url = secret_url(render_with([]), "osac-db-metering-config")
    assert "pool_max_conns=10" in url, url
    assert "pool_max_conn_idle_time=5m" in url, url


def check_override_reaches_metering_url() -> None:
    docs = render_with(
        [
            "--set", "metering.database.pool.maxConns=7",
            "--set-string", "metering.database.pool.maxConnIdleTime=2m",
        ]
    )
    url = secret_url(docs, "osac-db-metering-config")
    assert "pool_max_conns=7" in url, url
    assert "pool_max_conn_idle_time=2m" in url, url


def check_fulfillment_url_has_no_pool_params() -> None:
    url = secret_url(render_with([]), "osac-db-config")
    assert "pool_max_conns" not in url, url


def check_schema_rejects_out_of_bounds() -> None:
    for bad in (
        "metering.database.pool.maxConns=0",
        "metering.database.pool.maxConns=500",
        "metering.database.pool.maxConnIdleTime=soon",
    ):
        try:
            render_with(["--set", bad])
        except subprocess.CalledProcessError:
            continue
        raise AssertionError(f"schema accepted invalid value: {bad}")


if __name__ == "__main__":
    check_default_params_in_metering_url()
    check_override_reaches_metering_url()
    check_fulfillment_url_has_no_pool_params()
    check_schema_rejects_out_of_bounds()
    print("Metering DB pool render checks passed.")
