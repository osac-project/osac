# /// script
# requires-python = ">=3.11"
# ///
"""Delete one run's topics from the shared outer Strimzi Kafka.

The chart derives every run's event topics from global.eventTopicPrefix
(<run>.events.), and the broker auto-creates them on first produce;
nothing removed them, so a same-named rerun started on its predecessor's
message streams. The lab validates fresh installations: the topics are
the run's share of the shared Kafka, exactly like the KafkaUsers the
down flow already removes.

The shared Kafka's single listener is TLS (9093) with SCRAM-SHA-512 and
no plaintext. Its broker certificates advertise the pod DNS names, so a
host-side client cannot resolve the brokers (live-verified through a
port-forward: the metadata arrives, every broker connection then fails)
and the broker pods expose no truststore files for in-pod tooling. The
sweep therefore runs inside a transient pod on the cluster network --
same image as the brokers, so the admin tools and the JDK exist, and
the advertised names resolve -- authenticated by a temporary per-run
SCRAM KafkaUser (the run's own users may already be deleted by the
preceding phase) and the shared CI certificate authority. The typed
orchestration here manages the user, the pod and the verification;
every step is checked, no step falls back.
"""

from __future__ import annotations

import argparse
import base64
import json
import re
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path

KAFKA_NAMESPACE = "osac-kafka"
KAFKA_CLUSTER = "osac-kafka"
BOOTSTRAP_SERVICE = "osac-kafka-kafka-bootstrap"
BROKER_POD = f"{KAFKA_CLUSTER}-dual-role-0"
# The broker certificate is issued by the shared CI certificate
# authority (the chart configures the cluster CA from cert-manager's
# default-ca), not by Strimzi's own CA -- the trustbundle secret does
# not verify the served certificate (live-verified with openssl).
CA_NAMESPACE = "cert-manager"
CA_SECRET = "default-ca"
CA_KEY = "ca.crt"
SWEEPER_SUFFIX = "-topic-sweeper"
TOOLS_POD_PREFIX = "osac-topic-sweeper-"

RUN_NAME_RE = re.compile(r"^[a-z0-9]{1,12}$")

# Every bounded wait, in seconds.
SECRET_WAIT_SECONDS = 150.0
POD_READY_WAIT_SECONDS = 180.0


class SweepError(Exception):
    """A checked step failed; the message states the fact."""


@dataclass(frozen=True)
class Kubectl:
    """A checked kubectl against the outer cluster."""

    kubeconfig: str

    def run(self, *args: str, stdin: str | None = None) -> str:
        command = ["kubectl", "--kubeconfig", self.kubeconfig, *args]
        result = subprocess.run(
            command, input=stdin, capture_output=True, text=True, timeout=300
        )
        if result.returncode != 0:
            raise SweepError(
                f"`{' '.join(command)}` failed with exit {result.returncode}: "
                f"{result.stderr.strip()}"
            )
        return result.stdout

    def secret_data(self, namespace: str, name: str, key: str) -> bytes:
        secret = json.loads(
            self.run("-n", namespace, "get", "secret", name, "-o", "json")
        )
        try:
            return base64.b64decode(secret["data"][key])
        except KeyError as exc:
            raise SweepError(f"Secret {name} in {namespace} has no key {key}") from exc


@dataclass(frozen=True)
class SweeperUser:
    """The temporary SCRAM KafkaUser authenticating this sweep."""

    kubectl: Kubectl
    run: str

    @property
    def name(self) -> str:
        return f"{self.run}{SWEEPER_SUFFIX}"

    def ensure(self) -> tuple[str, str]:
        self.kubectl.run(
            "-n",
            KAFKA_NAMESPACE,
            "apply",
            "-f",
            "-",
            stdin=(
                "apiVersion: kafka.strimzi.io/v1beta2\n"
                "kind: KafkaUser\n"
                "metadata:\n"
                f"  name: {self.name}\n"
                f"  namespace: {KAFKA_NAMESPACE}\n"
                "  labels:\n"
                f"    strimzi.io/cluster: {KAFKA_CLUSTER}\n"
                "spec:\n"
                "  authentication:\n"
                "    type: scram-sha-512\n"
            ),
        )
        deadline = time.monotonic() + SECRET_WAIT_SECONDS
        while time.monotonic() < deadline:
            try:
                password = self.kubectl.secret_data(
                    KAFKA_NAMESPACE, self.name, "password"
                ).decode()
            except SweepError:
                time.sleep(2.0)
                continue
            if not password:
                raise SweepError(f"The secret of KafkaUser {self.name} is empty")
            return self.name, password
        raise SweepError(
            f"The temporary KafkaUser {self.name} did not materialize within "
            f"{SECRET_WAIT_SECONDS}s"
        )

    def remove(self) -> None:
        self.kubectl.run(
            "-n", KAFKA_NAMESPACE, "delete", "kafkauser", self.name, "--ignore-not-found"
        )


@dataclass(frozen=True)
class ToolsPod:
    """A transient pod on the cluster network running the sweep."""

    kubectl: Kubectl
    run: str

    @property
    def name(self) -> str:
        return f"{TOOLS_POD_PREFIX}{self.run}"

    def __enter__(self) -> "ToolsPod":
        image = self.kubectl.run(
            "-n", KAFKA_NAMESPACE, "get", f"pod/{BROKER_POD}",
            "-o", "jsonpath={.spec.containers[0].image}",
        ).strip()
        if not image:
            raise SweepError(f"Cannot read the image of broker pod {BROKER_POD}")
        self.kubectl.run(
            "-n",
            KAFKA_NAMESPACE,
            "run",
            self.name,
            f"--image={image}",
            "--restart=Never",
            # The java admin tools need real memory; a BestEffort pod is
            # the node's first OOM victim (live-verified: exit 137).
            "--requests=memory=512Mi",
            "--limits=memory=1Gi",
            "--command",
            "--",
            "sleep",
            "600",
        )
        try:
            deadline = time.monotonic() + POD_READY_WAIT_SECONDS
            while time.monotonic() < deadline:
                phase = self.kubectl.run(
                    "-n", KAFKA_NAMESPACE, "get", f"pod/{self.name}",
                    "-o", "jsonpath={.status.phase}",
                ).strip()
                if phase == "Running":
                    return self
                if phase not in ("Pending",):
                    raise SweepError(f"The tools pod {self.name} reached phase {phase}")
                time.sleep(3.0)
            raise SweepError(
                f"The tools pod {self.name} did not run within {POD_READY_WAIT_SECONDS}s"
            )
        except BaseException:
            self.__exit__(None, None, None)
            raise

    def __exit__(self, *_exc: object) -> None:
        self.kubectl.run(
            "-n", KAFKA_NAMESPACE, "delete", f"pod/{self.name}", "--ignore-not-found"
        )


# The sweep itself runs in the tools pod: keytool builds a truststore
# from the CA, the client properties carry the SCRAM credentials, and
# kafka-topics.sh lists, deletes and re-verifies through the bootstrap
# service. The output contract the host parses: one "TOPIC <name>" line
# per deleted topic, then exactly "CLEAN" -- anything else, or a
# non-zero exit, fails the sweep.
SWEEP_SCRIPT = r"""
set -euo pipefail
run="$1"; user="$2"; password="$3"
base=/tmp/osac-topic-sweep
keytool -importcert -noprompt -alias ca -file "${base}-ca.crt" \
  -keystore "${base}-ts.p12" -storetype PKCS12 -storepass sweeppass >/dev/null
cat >"${base}.properties" <<P
security.protocol=SSL
sasl.mechanism=SCRAM-SHA-512
sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="${user}" password="${password}";
ssl.truststore.location=${base}-ts.p12
ssl.truststore.password=sweeppass
ssl.endpoint.identification.algorithm=
P
admin() {
  bin/kafka-topics.sh --command-config "${base}.properties" \
    --bootstrap-server BOOTSTRAP_PLACEHOLDER "$@"
}
# The listing itself is exit-checked: an unreachable broker or rejected
# credentials must fail the sweep, not read as "no topics" (the
# silent-fallback class this script exists to eliminate).
topics_raw="$(admin --list)"
topics="$(grep "^${run}\." <<<"${topics_raw}" || true)"
if [[ -n "${topics}" ]]; then
  while IFS= read -r topic; do
    [[ -n "${topic}" ]] || continue
    echo "TOPIC ${topic}"
    admin --delete --topic "${topic}"
  done <<<"${topics}"
fi
survivors_raw="$(admin --list)"
survivors="$(grep "^${run}\." <<<"${survivors_raw}" || true)"
if [[ -n "${survivors}" ]]; then
  echo "SURVIVORS ${survivors//$'\n'/ }" >&2
  exit 1
fi
echo CLEAN
"""


def sweep_in_pod(kubectl: Kubectl, pod: ToolsPod, run: str, user: str, password: str) -> None:
    ca_pem = kubectl.secret_data(CA_NAMESPACE, CA_SECRET, CA_KEY).decode()
    if not ca_pem.strip():
        raise SweepError(f"Secret {CA_SECRET} in {CA_NAMESPACE} has an empty {CA_KEY}")
    # Stage the CA and the sweep script: two execs with stdin payloads,
    # both checked.
    kubectl.run(
        "-n", KAFKA_NAMESPACE, "exec", "-i", f"pod/{pod.name}",
        "--", "bash", "-c", "cat > /tmp/osac-topic-sweep-ca.crt", stdin=ca_pem,
    )
    script = SWEEP_SCRIPT.replace("BOOTSTRAP_PLACEHOLDER", f"{BOOTSTRAP_SERVICE}:9093")
    output = kubectl.run(
        "-n", KAFKA_NAMESPACE, "exec", "-i", f"pod/{pod.name}",
        "--", "bash", "-s", run, user, password, stdin=script,
    )
    lines = [line for line in output.splitlines() if line.strip()]
    if "CLEAN" not in lines:
        raise SweepError(
            f"The in-pod sweep did not report CLEAN; output: {output!r}"
        )
    deleted = [line for line in lines if line.startswith("TOPIC ")]
    topic_prefix_len = len("TOPIC ")
    if deleted:
        for line in deleted:
            print(f"Deleting Kafka topic '{line[topic_prefix_len:]}'...")
    else:
        print(f"[+] Run {run} has no topics in the shared Kafka.")
    print(f"[+] Topics of run {run} are gone from the shared Kafka.")


def delete_run_topics(kubeconfig: str, run: str) -> None:
    kubectl = Kubectl(kubeconfig)
    sweeper = SweeperUser(kubectl=kubectl, run=run)
    # The sweeper must not survive a failed sweep: everything below runs
    # under its removal.
    user, password = sweeper.ensure()
    try:
        with ToolsPod(kubectl=kubectl, run=run) as pod:
            sweep_in_pod(kubectl, pod, run, user, password)
    finally:
        sweeper.remove()


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["create", "delete"])
    parser.add_argument("run", help="the run whose topics are swept")
    args = parser.parse_args(argv)

    if not RUN_NAME_RE.match(args.run):
        print(f"Run id '{args.run}' must match {RUN_NAME_RE.pattern}", file=sys.stderr)
        return 1
    import os

    kubeconfig = os.environ.get("REMOTE_KUBECONFIG", "")
    if not kubeconfig or not Path(kubeconfig).is_file():
        print(
            "REMOTE_KUBECONFIG is required: point it at the outer cluster's kubeconfig.",
            file=sys.stderr,
        )
        return 1
    if args.action == "create":
        print("[+] Topic creation is the broker's job on first use; nothing to do.")
        return 0
    try:
        delete_run_topics(kubeconfig, args.run)
    except SweepError as exc:
        print(f"[x] {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
