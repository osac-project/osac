# -*- coding: utf-8 -*-

#
# Copyright (c) 2026 Red Hat Inc.
#
# Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
# the License. You may obtain a copy of the License at
#
#   http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
# "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
# specific language governing permissions and limitations under the License.
#

import json
import logging
import pathlib
import subprocess
import tempfile

import click

from . import commands
from . import dirs
from . import setup


@click.group(invoke_without_command=True)
@click.pass_context
def lint(ctx) -> None:
    """
    Runs the linters. When no sub-command is specified it runs all of them.
    """
    if ctx.invoked_subcommand is None:
        ctx.invoke(go)
        ctx.invoke(proto)
        ctx.invoke(it_labels)


@lint.command()
def go() -> None:
    """
    Runs the Go linter.
    """
    logging.info("Running Go linter")
    setup.install_golangci_lint()
    commands.run(
        args=["golangci-lint", "run"],
        check=True,
    )


@lint.command()
def it_labels() -> None:
    """
    Checks integration specs have exactly one approved area label.
    """
    allowed = {
        "area:caas",
        "area:vmaas",
        "area:bmaas",
        "area:core",
        "area:metering",
        "area:networking",
        "area:storage",
        "area:ai-sdlc",
    }
    logging.info("Checking integration test area labels")
    with tempfile.TemporaryDirectory() as tmp_dir:
        report_file = pathlib.Path(tmp_dir) / "it.json"
        result = commands.run(
            args=["ginkgo", "run", "--dry-run", f"--json-report={report_file}", "it"],
            stdout=subprocess.PIPE,
            text=True,
        )
        if result.returncode != 0:
            raise click.ClickException(result.stdout)
        reports = json.loads(report_file.read_text())

    error_count = 0
    for report in reports:
        for spec in report["SpecReports"]:
            if spec["LeafNodeType"] != "It":
                continue
            label_groups = [
                report["SuiteLabels"],
                *(spec["ContainerHierarchyLabels"] or []),
                spec["LeafNodeLabels"],
            ]
            areas = {label for group in label_groups for label in group or [] if label.startswith("area:")}
            if len(areas) == 1 and areas <= allowed:
                continue
            name = " ".join([*(spec["ContainerHierarchyTexts"] or []), spec["LeafNodeText"]])
            location = spec["LeafNodeLocation"]
            logging.error(
                "%s:%s: %s has invalid area labels: %s",
                location["FileName"], location["LineNumber"], name, sorted(areas),
            )
            error_count += 1
    if error_count > 0:
        raise click.ClickException(
            f"{error_count} integration specs must have exactly one of: {', '.join(sorted(allowed))}"
        )
    logging.info("All integration specs have exactly one approved area label")


@lint.command()
def proto() -> None:
    """
    Runs the Protobuf linter.
    """
    project_dir = dirs.project()
    bin_dir = dirs.bin()
    bin_dir.mkdir(parents=True, exist_ok=True)
    plugin_file = bin_dir / "buf-plugin-osac-lint"

    logging.info("Building 'buf-plugin-osac-lint'")
    commands.run(
        args=[
            "go", "build",
            "-o", f"{plugin_file.relative_to(project_dir)}",
            "./cmd/buf-plugin-osac-lint",
        ],
        check=True,
    )

    logging.info("Running Protobuf linter")
    # Buf.yaml lives in the top-level proto/ module now. The plugin
    # is still built into fulfillment-service/bin/ above and referenced from
    # proto/buf.yaml by relative path.
    commands.run(
        args=["buf", "lint"],
        cwd=dirs.proto(),
        check=True,
    )
