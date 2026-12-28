# Copyright (c) 2026 Red Hat Inc.
# SPDX-License-Identifier: Apache-2.0

import json
import subprocess
import time

import click

from . import commands


REPLICA_ANNOTATION = "osac.openshift.io/scale-fixture-replicas"
WORKER_DEPLOYMENTS = {"fulfillment-controller", "fulfillment-event-publisher", "osac-operator"}
PAUSE_TIMEOUT_SECONDS = 120


def _explicit_name(_ctx, param, value):
    if not value.strip():
        raise click.BadParameter("Provide a non-empty name.", param=param)
    return value


def _get_items(kubectl, resource):
    result = commands.run([*kubectl, "get", resource, "-o", "json"], stdout=subprocess.PIPE, check=True)
    return json.loads(result.stdout)["items"]


def _worker_deployments(kubectl):
    deployments = _get_items(kubectl, "deployments")
    workers = [deployment for deployment in deployments if deployment["metadata"]["name"] in WORKER_DEPLOYMENTS]
    if not workers and all(item["metadata"]["name"] != "fulfillment-grpc-server" for item in deployments):
        raise click.ClickException("No OSAC deployments found in the selected context and namespace.")
    return workers


def _active_workers(kubectl):
    workers = _worker_deployments(kubectl)
    pod_labels = [pod["metadata"].get("labels", {}) for pod in _get_items(kubectl, "pods")]
    active = []
    for worker in workers:
        name = worker["metadata"]["name"]
        selector = worker["spec"]["selector"]
        labels = selector.get("matchLabels", {})
        if not labels or selector.get("matchExpressions"):
            raise click.ClickException(f"Cannot verify worker pods for {name}: unexpected Deployment selector.")

        status = worker.get("status", {})
        if (
            worker["spec"]["replicas"] != 0
            or status.get("observedGeneration", 0) < worker["metadata"]["generation"]
            or status.get("replicas", 0) != 0
            or any(labels.items() <= pod.items() for pod in pod_labels)
        ):
            active.append(name)
    return active


def _patch_worker(kubectl, worker, replicas, saved_replicas):
    metadata = worker["metadata"]
    # Change the replica count and its saved value atomically, using the version we read.
    patch = {
        "metadata": {
            "resourceVersion": metadata["resourceVersion"],
            "annotations": {REPLICA_ANNOTATION: saved_replicas},
        },
        "spec": {"replicas": replicas},
    }
    commands.run([
        *kubectl, "patch", f"deployment/{metadata['name']}", "--type=merge", "-p", json.dumps(patch),
    ], check=True)


@click.command()
@click.argument("action", type=click.Choice(["pause", "resume"]))
@click.option(
    "--context", required=True, callback=_explicit_name, help="Kubernetes context for the OSAC deployment."
)
@click.option("--namespace", default="osac", callback=_explicit_name, show_default=True, help="OSAC worker namespace.")
def scale_db_workers(action, context, namespace):
    """Pause workers for a scale benchmark or restore their saved replica counts."""
    target = f"context {context!r}, namespace {namespace!r}"
    if action == "pause":
        click.echo(f"Warning: Pausing workers in {target} suspends reconciliation for all tenants.", err=True)
    else:
        click.echo(f"Warning: Resuming workers in {target} lets them process queued changes.", err=True)

    kubectl = ["kubectl", "--context", context, "-n", namespace, "--request-timeout=10s"]
    for worker in _worker_deployments(kubectl):
        saved = worker["metadata"].get("annotations", {}).get(REPLICA_ANNOTATION)
        replicas = worker["spec"]["replicas"]
        if action == "pause" and (saved is None or replicas != 0):
            _patch_worker(kubectl, worker, 0, str(replicas) if saved is None else saved)
        elif action == "resume" and saved is not None:
            _patch_worker(kubectl, worker, int(saved), None)

    if action == "resume":
        click.echo("Restored any saved worker replica counts.")
        return

    deadline = time.monotonic() + PAUSE_TIMEOUT_SECONDS
    while active := _active_workers(kubectl):
        if time.monotonic() >= deadline:
            raise click.ClickException(f"Timed out waiting for workers to stop: {', '.join(active)}. Retry pause.")
        time.sleep(1)
    click.echo("OSAC workers are stopped.")


@click.command()
@click.option(
    "--context", required=True, callback=_explicit_name, help="Kubernetes context for the OSAC deployment."
)
@click.option("--namespace", default="osac", callback=_explicit_name, show_default=True, help="OSAC worker namespace.")
@click.option(
    "--infra-namespace", default="osac-infra", callback=_explicit_name, show_default=True, help="PostgreSQL namespace."
)
@click.option("--database", default="osac_service", show_default=True, help="Fulfillment database name.")
@click.option("--profile", type=click.Choice(["smoke", "local", "stress"]), default="smoke", show_default=True)
@click.option("--seed", default="demo", show_default=True, help="Name for the fixture dataset.")
@click.option("--exclude-ipv4-cidr", multiple=True, metavar="CIDR", help="Deployment range to exclude from IP pools.")
@click.option("--isolated", is_flag=True, hidden=True, expose_value=False)
def seed_scale_db(context, namespace, infra_namespace, database, profile, seed, exclude_ipv4_cidr):
    """Load scale fixtures into the PostgreSQL bundled with OSAC."""
    kubectl = ["kubectl", "--context", context]

    generate = [
        "./scripts/seed-scale-db.sh", "sql", "--isolated", "--database", database,
        "--profile", profile, "--seed", seed,
    ]
    for cidr in exclude_ipv4_cidr:
        generate.extend(["--exclude-ipv4-cidr", cidr])

    fixture = commands.run(generate, stdout=subprocess.PIPE, check=True)

    active = _active_workers([*kubectl, "-n", namespace, "--request-timeout=10s"])
    if active:
        raise click.ClickException(f"Workers are still active: {', '.join(active)}. Run scale-db-workers pause first.")

    click.echo(
        f"Warning: Seeding database {database!r} in context {context!r}, namespace {infra_namespace!r} "
        "adds persistent records and queues reconciliation.", err=True
    )
    commands.run([
        *kubectl, "-n", infra_namespace, "exec", "-i", "deploy/postgres", "-c", "server", "--",
        "psql", "-X", "-w", "-U", "postgres", "-d", database, "-f", "-",
    ], input=fixture.stdout, check=True)
