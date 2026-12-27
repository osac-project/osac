#!/usr/bin/env python3
"""Check empty and configured database and Kafka connection-source rendering."""

import itertools
import json
import subprocess
from pathlib import Path

import yaml


def main() -> None:
    chart = Path(__file__).resolve().parents[1] / "charts/service"
    nonempty = {}
    for name, parameter in (("database", "url"), ("kafka", "brokers")):
        nonempty[name] = [
            {
                "configMap": {
                    "name": f"ci-{name}-config",
                    "items": [{"key": "value", "param": parameter}],
                }
            },
            {
                "secret": {
                    "name": f"ci-{name}-credentials",
                    "items": [
                        {"key": "username", "param": "user"},
                        {"key": "passphrase", "param": "password"},
                    ],
                }
            },
        ]

    for variant, publisher, empty_db, empty_kafka in itertools.product(
        ("kind", "openshift"), (False, True), (False, True), (False, True)
    ):
        context = f"{variant=}, {publisher=}, {empty_db=}, {empty_kafka=}"
        command = [
            "helm",
            "template",
            "test",
            str(chart),
            "-f",
            f"{chart}/ci-values.yaml",
            "--set",
            f"variant={variant}",
            "--set",
            f"eventPublisher.enabled={str(publisher).lower()}",
        ]
        expected = {}
        for name, empty in (("database", empty_db), ("kafka", empty_kafka)):
            sources = [] if empty else nonempty[name]
            command += ["--set-json", f"{name}.connection={json.dumps(sources)}"]
            expected[name] = [
                {
                    kind: {
                        "name": entry["name"],
                        "items": [{"key": item["key"], "path": item["param"]} for item in entry["items"]],
                    }
                }
                for source in sources
                for kind, entry in source.items()
            ]
        result = subprocess.run(command, capture_output=True, text=True, timeout=60)
        assert result.returncode == 0, f"{context}: {result.stderr}"
        deployments = {
            doc["metadata"]["name"]: doc
            for doc in yaml.safe_load_all(result.stdout)
            if doc
            and doc.get("kind") == "Deployment"
            and doc["metadata"]["name"] in ("fulfillment-grpc-server", "fulfillment-event-publisher")
        }
        names = {"fulfillment-grpc-server"} | ({"fulfillment-event-publisher"} if publisher else set())
        assert set(deployments) == names, context
        for deployment in deployments.values():
            volumes = deployment["spec"]["template"]["spec"]["volumes"]
            actual = {
                volume["name"]: volume["projected"]["sources"] for volume in volumes if volume["name"] in expected
            }
            assert actual == expected, f"{context}: {actual} != {expected}"
        print(f"{context}: passed")
    print("16 connection-projection render cases passed.")


if __name__ == "__main__":
    main()
