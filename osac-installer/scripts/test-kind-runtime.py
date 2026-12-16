#!/usr/bin/env python3
"""Exercise Kind host commands with fake runtimes and sudo credentials."""

import json
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import socket
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import patch


INSTALLER = Path(__file__).resolve().parents[1]
REPO = INSTALLER.parent
RUNTIME = INSTALLER / "scripts/dev-full/kind-runtime.sh"
JQ = shutil.which("jq")


class KindRuntimeTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="osac-kind-runtime-test-")
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.bin = self.directory / "bin"
        self.bin.mkdir()
        self.log = self.directory / "commands.log"
        self.cache = self.directory / "sudo-cache"
        self.cluster_name = "osac-dev"
        self.env = {
            **os.environ,
            "PATH": f"{self.bin}:/usr/bin:/bin",
            "KIND_PROFILE": "dev-full",
            "KIND_EXPERIMENTAL_PROVIDER": "podman",
            "ROOTFUL_SOCKET": str(self.directory / "podman.sock"),
            "MOCK_LOG": str(self.log),
            "MOCK_CACHE": str(self.cache),
            "MOCK_OS": "Linux",
            "MOCK_UID": "1000",
            "MOCK_AUTH_DENIED": "0",
            "MOCK_NOPASSWD": "0",
            "MOCK_FORCE_ROOTLESS": "0",
            "MOCK_KIND_NODES": f"{self.cluster_name}-control-plane",
            "MOCK_KIND_NODES_FAILURE": "0",
            "MOCK_KIND_DELETE_FAILURE": "0",
            "MOCK_KIND_CREATED": str(self.directory / "kind-created"),
            "MOCK_NODE_STATE": "running",
            "MOCK_RUNNING_NODE": "",
            "MOCK_NODE_INSPECT_FAILURE": "0",
            "MOCK_NODE_START_FAILURE": "0",
            "MOCK_MOUNTS_FAILURE": "0",
            "MOCK_READY_FAILURES": "0",
            "MOCK_READY_COUNT": str(self.directory / "ready-count"),
            "MOCK_DOCKER_INFO_FAILURE": "0",
            "MOCK_PID_DIR": str(self.directory),
            "MOCK_PID_LIMIT": "65536",
            "MOCK_PID_INSPECT_FAILURE": "0",
            "MOCK_PID_UPDATE_FAILURE": "0",
            "MOCK_PID_UPDATE_NOOP": "0",
            "MOCK_PID_VERIFY_FAILURE": "0",
            "MOCK_SYSCTL_FAILURE": "0",
            "MOCK_SYSCTL_NOOP": "0",
            "MOCK_SYSCTL_ERROR": "sysctl: setting key: Read-only file system",
            "MOCK_DOCKER_CONTEXT": "default",
            "MOCK_CONTEXT_FAILURE": "0",
            "MOCK_SUDO_ERROR": "sudo: a password is required",
            "MOCK_PODMAN_REMOTE": "false",
            "MOCK_PODMAN_URI": "unix:///run/podman/podman.sock",
            "MOCK_PODMAN_METADATA_FAILURE": "0",
            "GOTOOLCHAIN": "local",
        }
        for name in (
            "CONTAINER_HOST", "CONTAINER_CONNECTION", "DOCKER_HOST", "DOCKER_CONTEXT",
            "KIND_NODE_IMAGE", "MOCK_AS_ROOT", "PROFILE",
        ):
            self.env.pop(name, None)
        self.write_command("uname", 'if [[ "${1:-}" == -m ]]; then echo x86_64; else echo "$MOCK_OS"; fi')
        self.write_command("id", 'echo "$MOCK_UID"')
        self.write_command("sysctl", """
printf 'sysctl %s\\n' "$*" >> "$MOCK_LOG"
echo 'sysctl stdout must stay suppressed'
if [[ "$MOCK_SYSCTL_FAILURE" != 0 ]]; then
  echo "$MOCK_SYSCTL_ERROR" >&2
  exit 1
fi
[[ "${1:-}" == -w && "${2:-}" == fs.inotify.max_user_instances=512 ]] || exit 1
[[ -n "${_INOTIFY_INSTANCES_FILE:-}" ]] || exit 1
if [[ "$MOCK_SYSCTL_NOOP" == 0 ]]; then
  echo 512 > "$_INOTIFY_INSTANCES_FILE"
fi
""")
        self.write_command("go", 'echo /tmp/osac-test-go')
        self.write_command("helm", 'echo v3.0.0')
        self.write_command("jq", 'exit 0')
        self.write_command("kubectl", """
printf 'kubectl %s\n' "$*" >> "$MOCK_LOG"
if [[ "$*" == 'config view --raw' ]]; then
  first="${KUBECONFIG%%:*}"
  cat "$first"
  exit 0
fi
if [[ "$*" == *'get --raw=/readyz' ]]; then
  attempt=0
  if [[ -f "$MOCK_READY_COUNT" ]]; then attempt=$(cat "$MOCK_READY_COUNT"); fi
  attempt=$((attempt + 1))
  echo "$attempt" > "$MOCK_READY_COUNT"
  if (( attempt > MOCK_READY_FAILURES )); then echo ok; exit 0; fi
fi
exit 1
""")
        self.write_command("sleep", 'printf "sleep %s\\n" "$*" >> "$MOCK_LOG"')
        self.write_command("sudo", """
printf 'sudo %s\n' "$*" >> "$MOCK_LOG"
if [[ "${1:-}" == -n ]]; then
  shift
  if [[ ! -f "$MOCK_CACHE" && "$MOCK_NOPASSWD" != 1 ]]; then
    echo "$MOCK_SUDO_ERROR" >&2
    exit 1
  fi
elif [[ ! -f "$MOCK_CACHE" && "$MOCK_NOPASSWD" != 1 ]]; then
  echo 'sudo prompt' >> "$MOCK_LOG"
  if [[ "$MOCK_AUTH_DENIED" == 1 ]]; then
    echo 'sudo: authentication failed' >&2
    exit 1
  fi
  touch "$MOCK_CACHE"
fi
while [[ "${1:-}" == *=* ]]; do export "$1"; shift; done
MOCK_AS_ROOT=1 "$@"
""")
        self.write_command("podman", """
mode=user
if [[ -n "${CONTAINER_HOST:-}" ]]; then
  mode=socket
elif [[ "${MOCK_AS_ROOT:-0}" == 1 || "$MOCK_UID" == 0 ]]; then
  mode=root
fi
printf 'podman %s %s\n' "$mode" "$*" >> "$MOCK_LOG"
if [[ "$*" == 'info --format {{.Host.ServiceIsRemote}}' ]]; then
  if [[ "$MOCK_PODMAN_METADATA_FAILURE" == 1 ]]; then
    echo 'sentinel-private-metadata' >&2
    exit 1
  fi
  echo "$MOCK_PODMAN_REMOTE"
elif [[ "$*" == 'system connection list --format {{range .}}{{if .Default}}{{.URI}}{{end}}{{end}}' ]]; then
  if [[ "$MOCK_PODMAN_METADATA_FAILURE" == 2 ]]; then
    echo 'sentinel-private-connection' >&2
    exit 1
  fi
  echo "$MOCK_PODMAN_URI"
elif [[ "${1:-}" == inspect && "${3:-}" == '{{.HostConfig.PidsLimit}}' ]]; then
  [[ "$MOCK_PID_INSPECT_FAILURE" == 0 ]] || exit 1
  if [[ -f "$MOCK_PID_DIR/$4.pids" ]]; then
    [[ "$MOCK_PID_VERIFY_FAILURE" == 0 ]] || exit 1
    cat "$MOCK_PID_DIR/$4.pids"
  else
    echo "$MOCK_PID_LIMIT"
  fi
elif [[ "${1:-}" == update && "${2:-}" == --pids-limit ]]; then
  [[ "$MOCK_PID_UPDATE_FAILURE" == 0 ]] || exit 1
  if [[ "$MOCK_PID_UPDATE_NOOP" == 0 ]]; then echo "$3" > "$MOCK_PID_DIR/$4.pids"; fi
elif [[ "${1:-}" == info ]]; then
  if [[ "$mode" != user && "$MOCK_FORCE_ROOTLESS" != 1 ]]; then echo false; else echo true; fi
elif [[ "${1:-}" == load && -n "${MOCK_LOAD_PATH:-}" ]]; then
  cat > "$MOCK_LOAD_PATH"
elif [[ "${1:-}" == save ]]; then
  echo 'stub archive'
elif [[ "${1:-}" == inspect && "${2:-}" == --format ]]; then
  if [[ "$MOCK_NODE_INSPECT_FAILURE" == 1 ]]; then exit 1; fi
  if [[ "$4" == "$MOCK_RUNNING_NODE" ]]; then echo running; else echo "$MOCK_NODE_STATE"; fi
elif [[ "${1:-}" == start && "$MOCK_NODE_START_FAILURE" == 1 ]]; then
  exit 1
elif [[ "${1:-}" == run && "${!#}" == *'dmsetup version'* ]]; then
  echo 252
fi
""")
        self.write_command("kind", """
printf 'kind %s %s\n' "${MOCK_AS_ROOT:-0}" "$*" >> "$MOCK_LOG"
printf 'kind context provider=%s host=%s connection=%s\n' "${KIND_EXPERIMENTAL_PROVIDER:-unset}" "${CONTAINER_HOST:-unset}" "${CONTAINER_CONNECTION:-unset}" >> "$MOCK_LOG"
cluster_name=kind
kubeconfig=
previous=
for argument in "$@"; do
  if [[ "$previous" == --name ]]; then cluster_name="$argument"; fi
  if [[ "$previous" == --kubeconfig ]]; then kubeconfig="$argument"; fi
  previous="$argument"
done
if [[ "${MOCK_PROVIDER_STATE:-0}" == 1 ]]; then
  provider="${KIND_EXPERIMENTAL_PROVIDER:-docker}"
  state="$MOCK_PID_DIR/cluster-$provider-$cluster_name"
  printf 'provider=%s %s\\n' "$provider" "$*" >> "$MOCK_LOG"
  case "$1 $2" in
    'create cluster') touch "$state" ;;
    'get nodes') if [[ -f "$state" ]]; then echo "$cluster_name-control-plane"; fi ;;
    'load docker-image')
      docker image inspect "$3"
      [[ -f "$state" ]] || { echo 'ERROR: no nodes found for cluster' >&2; exit 1; }
      docker save "$3" >/dev/null ;;
    'delete cluster') rm -f "$state" ;;
  esac
  exit 0
fi
if [[ "$1 $2" == 'get nodes' ]]; then
  if [[ "$MOCK_KIND_NODES_FAILURE" == 1 ]]; then
    printf '%s\n' "$MOCK_KIND_NODES"
    exit 1
  fi
  if [[ -f "$MOCK_KIND_CREATED" ]]; then
    if [[ "$(cat "$MOCK_KIND_CREATED")" == "$cluster_name" ]]; then echo "$cluster_name-control-plane"; fi
  else
    printf '%s\n' "$MOCK_KIND_NODES"
  fi
elif [[ "${1:-}" == create ]]; then
  if [[ "${MOCK_KIND_CREATE_FAILURE:-0}" == 1 ]]; then
    # Kind may rewrite or remove the selected export during failed-create cleanup.
    rm -f -- "$kubeconfig"
    echo 'Kind create failed' >&2
    exit 1
  fi
  printf '%s\n' "$cluster_name" > "$MOCK_KIND_CREATED"
  output="${kubeconfig:-${MOCK_KIND_AMBIENT_CONFIG:-}}"
  if [[ "$output" == "$MOCK_PID_DIR/"* ]]; then printf 'stub kubeconfig\n' > "$output"; fi
elif [[ "$1 $2" == 'export kubeconfig' ]]; then
  if [[ "$kubeconfig" == "$MOCK_PID_DIR/"* ]]; then printf 'stub kubeconfig\n' > "$kubeconfig"; fi
elif [[ "$1 $2" == 'get kubeconfig' ]]; then
  echo 'stub kubeconfig'
elif [[ "$1 $2" == 'delete cluster' && "$MOCK_KIND_DELETE_FAILURE" == 1 ]]; then
  exit 1
elif [[ "${1:-}" == load ]]; then
  [[ "$(cat "$3")" == 'stub archive' ]]
fi
""")
        self.write_command("docker", """
printf 'docker %s\n' "$*" >> "$MOCK_LOG"
if [[ "$*" == 'context show' ]]; then
  if [[ "$MOCK_CONTEXT_FAILURE" == 1 ]]; then
    echo 'sentinel-private-context diagnostic' >&2
    exit 1
  fi
  if [[ -n "${DOCKER_HOST:-}" ]]; then echo default; else echo "$MOCK_DOCKER_CONTEXT"; fi
elif [[ "${1:-}" == info && "$MOCK_DOCKER_INFO_FAILURE" == 1 ]]; then
  echo 'installation preflight must not run while loading an image' >&2
  exit 1
elif [[ "${1:-}" == save ]]; then
  echo 'stub archive'
elif [[ "${1:-}" == inspect && "${2:-}" == --format ]]; then
  if [[ "$MOCK_NODE_INSPECT_FAILURE" == 1 ]]; then exit 1; fi
  if [[ "$4" == "$MOCK_RUNNING_NODE" ]]; then echo running; else echo "$MOCK_NODE_STATE"; fi
elif [[ "${1:-}" == start && "$MOCK_NODE_START_FAILURE" == 1 ]]; then
  exit 1
fi
""")

    def write_command(self, name, body):
        path = self.bin / name
        path.write_text("#!/usr/bin/env bash\nset -euo pipefail\n" + body + "\n")
        path.chmod(0o755)
        return path

    def run_shell(self, command, *, stdin=None):
        return subprocess.run(
            ["/bin/bash", "-c", f"source {shlex.quote(str(RUNTIME))}; {command}"],
            env=self.env, input=stdin, text=True, capture_output=True, timeout=15,
        )

    def commands(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def assert_success(self, result):
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_expired_credentials_prompt_before_selecting_rootful_podman(self):
        result = self.run_shell("container_cmd ps")
        self.assert_success(result)
        self.assertEqual(self.commands().count("sudo prompt"), 1)
        self.assertIn("podman root ps", self.commands())
        self.assertNotIn("podman user ps", self.commands())

    def test_cached_credentials_do_not_prompt(self):
        self.cache.touch()
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertNotIn("sudo prompt", self.commands())
        self.assertIn("podman root ps", self.commands())

    def test_container_commands_reauthenticate_after_expiry(self):
        self.assert_success(self.run_shell('container_cmd ps; rm "$MOCK_CACHE"; container_cmd images'))
        self.assertEqual(self.commands().count("sudo prompt"), 2)
        self.assertIn("podman root images", self.commands())

    def test_kind_commands_reauthenticate_after_expiry(self):
        self.assert_success(self.run_shell('container_cmd ps; rm "$MOCK_CACHE"; kind_cmd get nodes --name osac-dev'))
        self.assertEqual(self.commands().count("sudo prompt"), 2)
        self.assertIn("kind 1 get nodes --name osac-dev", self.commands())

    def test_authentication_failure_stops_without_rootless_fallback(self):
        self.env["MOCK_AUTH_DENIED"] = "1"
        result = self.run_shell("container_cmd ps")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("sudo: authentication failed", result.stderr)
        self.assertNotIn("podman user ps", self.commands())
        self.assertNotIn("podman root ps", self.commands())

    def test_rootful_engine_is_checked_after_authentication(self):
        self.env["MOCK_FORCE_ROOTLESS"] = "1"
        result = self.run_shell("container_cmd ps")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("requires a reachable rootful Podman engine", result.stderr)
        self.assertNotIn("podman user ps", self.commands())

    def test_authentication_does_not_consume_container_input(self):
        output = self.directory / "loaded-image"
        self.env["MOCK_LOAD_PATH"] = str(output)
        self.assert_success(self.run_shell("container_cmd load", stdin="image archive input\n"))
        self.assertEqual(output.read_text(), "image archive input\n")
        self.assertEqual(self.commands().count("sudo prompt"), 1)

    def test_command_specific_passwordless_sudo_does_not_prompt(self):
        self.env["MOCK_NOPASSWD"] = "1"
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertNotIn("sudo prompt", self.commands())
        self.assertIn("podman root ps", self.commands())

    def test_rootful_socket_needs_no_sudo(self):
        with socket.socket(socket.AF_UNIX) as service:
            service.bind(self.env["ROOTFUL_SOCKET"])
            self.assert_success(self.run_shell("container_cmd ps"))
        self.assertIn("podman socket ps", self.commands())
        self.assertFalse(any(line.startswith("sudo ") for line in self.commands()))

    def test_root_user_needs_no_sudo(self):
        self.env["MOCK_UID"] = "0"
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertIn("podman root ps", self.commands())
        self.assertFalse(any(line.startswith("sudo ") for line in self.commands()))

    def test_rootless_dev_profile_does_not_prompt(self):
        self.env["KIND_PROFILE"] = "dev"
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertIn("podman user ps", self.commands())
        self.assertNotIn("sudo prompt", self.commands())

    def test_docker_needs_no_sudo(self):
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertIn("docker ps", self.commands())
        self.assertFalse(any(line.startswith("sudo ") for line in self.commands()))

    def test_podman_desktop_needs_no_host_sudo(self):
        self.env["MOCK_OS"] = "Darwin"
        self.assert_success(self.run_shell("container_cmd ps"))
        self.assertIn("podman user ps", self.commands())
        self.assertFalse(any(line.startswith("sudo ") for line in self.commands()))

    def test_cleanup_has_permissions_for_pod_owned_directories(self):
        arguments = self.directory / "cleanup-arguments"
        self.env["MOCK_RUN_ARGS"] = str(arguments)
        self.assert_success(self.run_shell('''
configure_topolvm_device_access() { :; }
container_cmd() {
  if [[ "$1" == run ]]; then printf '%s\\0' "$@" > "$MOCK_RUN_ARGS"; fi
}
delete_topolvm_runtime
'''))
        args = arguments.read_bytes().decode().rstrip("\0").split("\0")
        self.assertIn("--cap-drop=ALL", args)
        self.assertIn("--cap-add=DAC_OVERRIDE", args)
        self.assertIn("--cap-add=FOWNER", args)
        self.assertIn("--security-opt", args)
        self.assertIn("label=disable", args)
        self.assertIn("/var/lib/osac-dev-full/topolvm:/runtime", args)
        self.assertNotIn("--privileged", args)
        self.assertTrue(args[-1].endswith("rm -rf /runtime/*"))

    def test_runtime_dir_creation_disables_selinux_labeling(self):
        arguments = self.directory / "runtime-dir-arguments"
        self.env["MOCK_OS"] = "Darwin"
        self.env["MOCK_RUN_ARGS"] = str(arguments)
        self.assert_success(self.run_shell('''
container_cmd() { printf '%s\\0' "$@" > "$MOCK_RUN_ARGS"; }
ensure_topolvm_runtime_dir
'''))
        args = arguments.read_bytes().decode().rstrip("\0").split("\0")
        self.assertEqual(args[:2], ["run", "--rm"])
        self.assertEqual(args[2:4], ["--security-opt", "label=disable"])
        self.assertIn("/var/lib:/host-var-lib", args)
        self.assertIn("/host-var-lib/osac-dev-full/topolvm/socket", args)
        self.assertIn("/host-var-lib/osac-dev-full/topolvm/kubelet", args)

    def configure_storage_stubs(self, devices="Block devices:\n252 device-mapper\n", *, rule=None,
                                provider="podman", image="osac-dev/topolvm-lvmd:0.41.1-container-v2"):
        devices_file = self.directory / "proc-devices"
        devices_file.write_text(devices)
        inspect_file = self.directory / "lvmd-inspect.json"
        config = {
            "Image": image,
            "Cmd": ["/usr/local/bin/lvmd", "--config=/etc/topolvm/lvmd.yaml"],
        }
        host_config = {}
        if provider == "podman":
            config["CreateCommand"] = ["podman", "run", "--device-cgroup-rule", rule]
        elif rule is not None:
            host_config["DeviceCgroupRules"] = [rule]
        inspect_file.write_text(json.dumps([{
            "Config": config, "HostConfig": host_config, "State": {"Running": True},
        }]))
        self.env.update({
            "MOCK_UID": "0",
            "MOCK_PROC_DEVICES": str(devices_file),
            "MOCK_LVMD_INSPECT": str(inspect_file),
            "MOCK_LVMD_EXISTS": "1" if rule is not None else "0",
            "MOCK_DMSETUP_FAILURE": "0",
            "MOCK_RUN_ARGS": str(self.directory / "storage-run-arguments"),
            "KIND_EXPERIMENTAL_PROVIDER": provider,
        })
        self.assertIsNotNone(JQ, "jq must be installed for device-access tests")
        self.write_command("jq", f'exec {shlex.quote(JQ)} "$@"')
        self.write_command("awk", 'exec /usr/bin/awk "$1" "$MOCK_PROC_DEVICES"')
        self.write_command("dmsetup", '[[ "$MOCK_DMSETUP_FAILURE" == 0 ]]')
        body = '''
if [[ "$1" == info ]]; then echo false; exit 0; fi
printf 'runtime %s\\n' "$1" >> "$MOCK_LOG"
case "$1" in
  inspect)
    if [[ "$MOCK_LVMD_EXISTS" == 0 ]]; then exit 1; fi
    cat "$MOCK_LVMD_INSPECT"
    ;;
  run)
    printf '%s\\0' "$@" > "$MOCK_RUN_ARGS"
    if [[ "${!#}" == *'dmsetup version'* ]]; then bash -euo pipefail -c "${!#}"; fi
    ;;
esac
'''
        self.write_command(provider, body)

    def storage_run_arguments(self):
        return Path(self.env["MOCK_RUN_ARGS"]).read_bytes().decode().rstrip("\0").split("\0")

    def test_device_mapper_major_comes_from_selected_engine(self):
        for provider in ("podman", "docker"):
            for major in (252, 253, 254):
                with self.subTest(provider=provider, major=major):
                    self.configure_storage_stubs(
                        f"Character devices:\n199 device-mapper\nBlock devices:\n7 loop\n{major} device-mapper\n",
                        provider=provider,
                    )
                    result = self.run_shell('configure_topolvm_device_access; printf "%s\\n" "${TOPOLVM_LVM_DEVICE_ARGS[@]}"')
                    self.assert_success(result)
                    rules = [line for line in result.stdout.splitlines() if line.startswith("b ")]
                    self.assertEqual(rules, ["b 7:* rwm", f"b {major}:* rwm"])
                    self.assertIn("/dev:/dev", self.storage_run_arguments())
                    self.assertNotIn("--privileged", self.storage_run_arguments())

    def test_invalid_device_mapper_major_stops_before_storage_setup(self):
        for devices in ("", "Character devices:\n252 device-mapper\n", "Block devices:\ninvalid device-mapper\n",
                        "Block devices:\n252 device-mapper\n253 device-mapper\n"):
            with self.subTest(devices=devices):
                self.log.write_text("")
                self.configure_storage_stubs(devices)
                result = self.run_shell('ensure_topolvm_image() { :; }; ensure_topolvm_runtime')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("valid device-mapper block-device major", result.stderr)
                self.assertEqual(self.commands(), ["runtime run"])

    def test_device_mapper_probe_failure_stops_before_storage_setup(self):
        self.configure_storage_stubs()
        self.env["MOCK_DMSETUP_FAILURE"] = "1"
        result = self.run_shell('ensure_topolvm_image() { :; }; ensure_topolvm_runtime')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Could not determine", result.stderr)
        self.assertEqual(self.commands(), ["runtime run"])

    def test_lvmd_uses_detected_major_and_replaces_stale_permissions(self):
        for provider in ("podman", "docker"):
            for rule in (None, "b 253:* rwm", "b 252:* rwm"):
                with self.subTest(provider=provider, rule=rule):
                    self.log.write_text("")
                    self.configure_storage_stubs(rule=rule, provider=provider)
                    result = self.run_shell('configure_topolvm_device_access; start_topolvm_lvmd')
                    self.assert_success(result)
                    commands = self.commands()
                    if rule == "b 252:* rwm":
                        self.assertNotIn("runtime rm", commands)
                        self.assertEqual(commands.count("runtime run"), 1)
                    else:
                        self.assertEqual("runtime rm" in commands, rule is not None)
                        self.assertEqual(commands.count("runtime run"), 2)
                        self.assertIn("b 252:* rwm", self.storage_run_arguments())
                        self.assertNotIn("b 253:* rwm", self.storage_run_arguments())

    def test_storage_setup_and_cleanup_use_detected_major(self):
        for operation in ("prepare_topolvm_storage", "delete_topolvm_runtime"):
            with self.subTest(operation=operation):
                self.configure_storage_stubs()
                command = f'configure_topolvm_device_access; {operation}' if operation == "prepare_topolvm_storage" else operation
                result = self.run_shell(command)
                self.assert_success(result)
                self.assertIn("b 252:* rwm", self.storage_run_arguments())
                self.assertNotIn("b 253:* rwm", self.storage_run_arguments())
                self.assertNotIn("--privileged", self.storage_run_arguments())

    def test_topolvm_backing_size_is_passed_to_storage_setup(self):
        for size in ("20G", "2G"):
            with self.subTest(size=size):
                self.configure_storage_stubs()
                self.env["TOPOLVM_BACKING_SIZE"] = size
                result = self.run_shell("configure_topolvm_device_access; prepare_topolvm_storage")
                self.assert_success(result)
                arguments = self.storage_run_arguments()
                self.assertIn("--env", arguments)
                self.assertIn(f"TOPOLVM_BACKING_SIZE={size}", arguments)
                setup_script = arguments[-1]
                self.assertIn(
                    'expected_size=$(numfmt --from=iec "$TOPOLVM_BACKING_SIZE" 2>/dev/null)',
                    setup_script,
                )
                self.assertIn('truncate -s "$expected_size" "$disk"', setup_script)

    def test_lvmd_replaces_image_with_udev_dependent_configuration(self):
        for provider in ("podman", "docker"):
            with self.subTest(provider=provider):
                self.log.write_text("")
                self.configure_storage_stubs(rule="b 252:* rwm", provider=provider,
                                             image="osac-dev/topolvm-lvmd:0.41.1-container")
                result = self.run_shell('configure_topolvm_device_access; start_topolvm_lvmd')
                self.assert_success(result)
                self.assertIn("runtime rm", self.commands())
                self.assertIn("osac-dev/topolvm-lvmd:0.41.1-container-v2", self.storage_run_arguments())
                self.assertIn("b 252:* rwm", self.storage_run_arguments())

    def test_reusing_storage_reactivates_only_the_verified_volume_group(self):
        self.configure_storage_stubs()
        self.assert_success(self.run_shell("prepare_topolvm_storage"))
        runtime_dir = self.directory / "runtime"
        runtime_dir.mkdir()
        disk = runtime_dir / "backing.img"
        disk.write_text("existing disk contents")
        setup_script = self.storage_run_arguments()[-1].replace(
            "/runtime", shlex.quote(str(runtime_dir)),
        )
        activated = self.directory / "activated"
        self.env["MOCK_ACTIVATED"] = str(activated)
        self.env["TOPOLVM_BACKING_SIZE"] = "1G"
        self.write_command("awk", 'exec /usr/bin/awk "$@"')
        self.write_command("numfmt", "echo 1073741824")
        self.write_command("stat", "echo 1073741824")
        self.write_command("losetup", '[[ "$1" == -j ]]; echo "/dev/loop0: backing.img"')
        self.write_command("vgs", "exit 0")
        self.write_command("pvs", 'echo "$MOCK_STORAGE_PV"')
        self.write_command("vgchange", '''
[[ "$*" == '--activate y vg1' ]]
if [[ "$MOCK_ACTIVATION_FAILURE" == 1 ]]; then
  echo 'activation failed' >&2
  exit 1
fi
touch "$MOCK_ACTIVATED"
''')
        for command in ("pvcreate", "vgcreate", "truncate"):
            self.write_command(command, "exit 99")

        for pv, failure in (("/dev/loop0", "0"), ("/dev/loop1", "0"), ("/dev/loop0", "1")):
            with self.subTest(pv=pv, activation_failure=failure):
                activated.unlink(missing_ok=True)
                self.env["MOCK_STORAGE_PV"] = pv
                self.env["MOCK_ACTIVATION_FAILURE"] = failure
                result = subprocess.run(
                    ["/bin/bash", "-euo", "pipefail", "-c", setup_script],
                    env=self.env, text=True, capture_output=True, timeout=15,
                )
                if pv == "/dev/loop0" and failure == "0":
                    self.assert_success(result)
                    self.assertTrue(activated.exists())
                else:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(activated.exists())
                    expected_error = "activation failed" if failure == "1" else "not the dev-full backing device"
                    self.assertIn(expected_error, result.stderr)
                self.assertEqual(disk.read_text(), "existing disk contents")

    def run_create_cluster(self):
        kubeconfig = self.directory / "cluster.kubeconfig"
        return self.run_shell(f'''
ensure_topolvm_runtime() {{ echo 'topolvm prepare' >> "$MOCK_LOG"; }}
check_topolvm_cluster_mounts() {{
  echo 'topolvm check mounts' >> "$MOCK_LOG"
  [[ "$MOCK_MOUNTS_FAILURE" == 0 ]]
}}
create_cluster osac-dev config.yaml {shlex.quote(str(kubeconfig))}
''')

    def test_direct_infra_rebuilds_osac_dependencies(self):
        """Check direct infra setup rebuilds OSAC's deps and keeps infra's."""
        sandbox = self.directory / "installer"
        shutil.copytree(INSTALLER, sandbox)
        sentinels = {chart: sandbox / "charts" / chart / "charts/preservation-sentinel"
                     for chart in ("osac", "osac-infra")}
        for sentinel in sentinels.values():
            sentinel.parent.mkdir(parents=True, exist_ok=True)
            sentinel.write_text("preserve vendored dependencies\n")
        with patch.dict(globals(), INSTALLER=sandbox):
            result = self.run_direct_infra(skip_deps=False)
        self.assert_success(result)
        self.assertFalse(
            sentinels["osac"].is_file(),
            "helm-osac-deps must rebuild charts/osac's dependencies")
        self.assertTrue(
            sentinels["osac-infra"].is_file(),
            "helm-infra-deps must keep the vendored osac-infra archives")
        self.assertIn("dependency build", self.log.read_text())

    def run_direct_infra(self, cluster_name=None, skip_deps=True, *, make_args=("install-infra",)):
        """Run an installer goal with mocked Helm and kubectl."""
        self.write_command("helm", r'''
if [[ "$1" == version ]]; then echo v3.0.0; exit 0; fi
printf 'helm %s\n' "$*" >> "$MOCK_LOG"
if [[ "$1" == pull ]]; then
  archive="${!#}/trust-manager-v0.22.0.tgz"
  [[ ! -e "$archive" ]] || exit 1
  if (( $(grep -c '^helm pull ' "$MOCK_LOG") <= ${MOCK_TRUST_PULL_FAILURES:-0} )); then
    echo 'partial chart' > "$archive"
    echo 'GET https://registry.example.test/blob?private-query-canary: remote error: tls: internal error' >&2
    exit 1
  fi
  echo 'chart' > "$archive"
elif [[ "$1 $2 $3" == 'upgrade --install trust-manager' ]]; then
  [[ $(cat "$4") == chart ]] || exit 1
  exit "${MOCK_TRUST_INSTALL_STATUS:-0}"
fi
''')
        self.write_command("kubectl", 'printf "kubectl %s\\n" "$*" >> "$MOCK_LOG"')
        args = ["/usr/bin/make", "--no-print-directory", "-C", str(INSTALLER)]
        if skip_deps:
            args += ["-o", "helm-osac-deps", "-o", "helm-infra-deps"]
        return subprocess.run(
            args + [
                *make_args, "PLATFORM=kind", "PROFILE=dev", "NS=osac",
                f"KIND_CLUSTER_NAME={cluster_name or self.cluster_name}",
                f"KIND_KUBECONFIG={self.directory / 'cluster.kubeconfig'}"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )

    def test_kind_install_requires_python_before_cluster_changes(self):
        for command in ("bash", "env", "awk", "sed", "basename", "dirname",
                        "grep", "mktemp", "rm", "date", "cat"):
            (self.bin / command).symlink_to(shutil.which(command))
        self.env.update(PATH=str(self.bin), KIND_EXPERIMENTAL_PROVIDER="docker", MOCK_KIND_NODES="")
        for make_args in (("install-infra",), ("install",), ("-j4", "install")):
            with self.subTest(make_args=make_args):
                self.log.unlink(missing_ok=True)
                result = self.run_direct_infra(make_args=make_args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("python3 is required to install Kind infrastructure", result.stderr)
                install_commands = ("kind ", "kubectl ", "helm upgrade ", "helm pull ")
                self.assertFalse(any(cmd.startswith(install_commands) for cmd in self.commands()), self.commands())

    def test_trust_manager_pull_retries_before_install(self):
        for pull_failures, install_status, expected_pulls in ((1, 0, 2), (3, 0, 3), (0, 1, 1)):
            with self.subTest(pull_failures=pull_failures, install_status=install_status):
                self.log.unlink(missing_ok=True)
                self.env.update(MOCK_TRUST_PULL_FAILURES=str(pull_failures),
                                MOCK_TRUST_INSTALL_STATUS=str(install_status))
                result = self.run_direct_infra()
                commands = self.commands()
                pulls = [cmd for cmd in commands if cmd.startswith("helm pull ")]
                self.assertEqual(len(pulls), expected_pulls)
                destination = Path(pulls[0].split(" --destination ")[1])
                self.assertEqual(pulls, [
                    "helm pull oci://quay.io/jetstack/charts/trust-manager "
                    f"--version v0.22.0 --destination {destination}",
                ] * expected_pulls)
                self.assertEqual(commands.count("sleep 2"), expected_pulls - 1)
                self.assertFalse(destination.exists())
                self.assertNotIn("private-query-canary", result.stdout + result.stderr)
                if pull_failures:
                    self.assertIn("TLS error", result.stderr)

                installs = [cmd for cmd in commands if cmd.startswith("helm upgrade --install trust-manager ")]
                if pull_failures == 3:
                    self.assertEqual(installs, [])
                    self.assertIn("could not retrieve the trust-manager v0.22.0 chart after 3 attempts", result.stderr)
                else:
                    self.assertEqual(installs, [
                        f"helm upgrade --install trust-manager {destination}/trust-manager-v0.22.0.tgz "
                        "--namespace cert-manager --set defaultPackage.enabled=false "
                        f"--kubeconfig {self.directory / 'cluster.kubeconfig'} "
                        f"--kube-context kind-{self.cluster_name} --wait --timeout 5m",
                    ])
                if pull_failures == 3 or install_status:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(any(cmd.startswith("helm upgrade --install envoy-gateway ") for cmd in commands))
                else:
                    self.assert_success(result)

    def test_direct_podman_create_and_reuse_raise_and_verify_pid_limits(self):
        self.assert_direct_podman_create_and_reuse()

    def test_kind_cluster_creation_honors_node_image_override(self) -> None:
        image = "registry.example.test/kind-node:v1.35.0@sha256:" + "a" * 64
        self.env.update(CONTAINER_TOOL="docker", KIND_EXPERIMENTAL_PROVIDER="docker", MOCK_KIND_NODES="")
        for create in (self.run_direct_infra, self.run_create_cluster):
            for override in (None, "", image):
                with self.subTest(path=create.__name__, override=override):
                    self.log.unlink(missing_ok=True)
                    (self.directory / "kind-created").unlink(missing_ok=True)
                    (self.directory / "cluster.kubeconfig").unlink(missing_ok=True)
                    if override is None:
                        self.env.pop("KIND_NODE_IMAGE", None)
                    else:
                        self.env["KIND_NODE_IMAGE"] = override
                    self.assert_success(create())

                    creation = [cmd for cmd in self.commands() if cmd.startswith("kind 0 create cluster ")]
                    self.assertEqual(len(creation), 1, self.commands())
                    args = shlex.split(creation[0])
                    if override:
                        self.assertEqual(args.count("--image"), 1)
                        self.assertEqual(args[args.index("--image") + 1], override)
                    else:
                        self.assertNotIn("--image", args)

    def assert_direct_podman_create_and_reuse(self):
        output = self.directory / "cluster.kubeconfig"
        ambient = self.directory / "existing client config"
        ambient.write_text("unrelated context\n")
        self.env.update(KUBECONFIG=f"{output}:{ambient}", MOCK_KIND_AMBIENT_CONFIG=str(ambient))
        for existing in ("", f"{self.cluster_name}-control-plane\n{self.cluster_name}-worker"):
            with self.subTest(existing=bool(existing)):
                self.log.unlink(missing_ok=True)
                (self.directory / "kind-created").unlink(missing_ok=True)
                for state in self.directory.glob("*.pids"):
                    state.unlink()
                self.env["MOCK_KIND_NODES"] = existing
                self.env["MOCK_PID_LIMIT"] = "2048"
                self.env["CONTAINER_CONNECTION"] = "test-connection"
                self.assert_success(self.run_direct_infra())
                commands = self.commands()
                self.assertEqual(any(cmd.startswith("kind 0 create cluster") for cmd in commands), not bool(existing))
                exports = [cmd for cmd in commands if cmd.startswith("kind 0 export kubeconfig")]
                self.assertEqual(exports, [f"kind 0 export kubeconfig --name {self.cluster_name} --kubeconfig {output}"])
                if not existing:
                    creation = next(cmd for cmd in commands if cmd.startswith("kind 0 create cluster"))
                    self.assertIn(f"--name {self.cluster_name} ", creation)
                    self.assertNotIn("--image", shlex.split(creation))
                    config = Path(creation.split("--kubeconfig ")[1])
                    self.assertNotEqual(config, output)
                    self.assertFalse(config.parent.exists())
                self.assertEqual(output.read_text(), "stub kubeconfig\n")
                self.assertEqual(ambient.read_text(), "unrelated context\n")
                nodes = existing.splitlines() or [f"{self.cluster_name}-control-plane"]
                for node in nodes:
                    inspect = f"podman user inspect --format {{{{.HostConfig.PidsLimit}}}} {node}"
                    update = f"podman user update --pids-limit 65536 {node}"
                    self.assertEqual(commands.count(inspect), 2)
                    self.assertLess(commands.index(inspect), commands.index(update))
                    self.assertGreater(len(commands) - 1 - commands[::-1].index(inspect), commands.index(update))
                self.assertIn("kind context provider=podman host=unset connection=test-connection", commands)
                self.assertFalse(any(cmd.startswith("sudo ") or "podman user info" in cmd for cmd in commands))
                helm = [cmd for cmd in commands if cmd.startswith("helm upgrade")]
                kubectl = [cmd for cmd in commands if cmd.startswith("kubectl ")]
                self.assertTrue(helm)
                self.assertTrue(kubectl)
                for command in helm:
                    self.assertIn(f"--kubeconfig {output} --kube-context kind-{self.cluster_name}", command)
                for command in kubectl:
                    self.assertIn(f"--kubeconfig {output} --context kind-{self.cluster_name}", command)

    def test_direct_nondefault_cluster_create_and_reuse(self):
        self.cluster_name = "review-cluster"
        self.assert_direct_podman_create_and_reuse()
        self.assertNotIn("create cluster", "\n".join(self.commands()))
        self.assertIn(f"kind 0 get nodes --name {self.cluster_name}", self.commands())
        self.assertTrue(any(cmd.startswith(f"kind 0 export kubeconfig --name {self.cluster_name} ")
                            for cmd in self.commands()))
        self.assertNotIn("osac-dev", "\n".join(self.commands()))

    def test_direct_auto_podman_pins_kind_without_changing_connection(self):
        self.cluster_name = "socket-cluster"
        self.env["MOCK_KIND_NODES"] = f"{self.cluster_name}-control-plane"
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        self.env["CONTAINER_HOST"] = "unix:///test-podman.sock"
        self.env["MOCK_PID_LIMIT"] = "2048"
        self.assert_success(self.run_direct_infra())
        self.assertIn("kind context provider=podman host=unix:///test-podman.sock connection=unset", self.commands())
        self.assertIn(f"podman socket update --pids-limit 65536 {self.cluster_name}-control-plane", self.commands())

    def test_direct_provider_survives_separate_load_and_delete_invocations(self):
        self.cluster_name = "provider-cluster"
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        self.env["MOCK_PROVIDER_STATE"] = "1"
        self.env["CONTAINER_TOOL"] = "docker"
        self.write_command("ginkgo", 'echo "application test stub" >> "$MOCK_LOG"')
        self.assert_success(self.run_direct_infra())
        cluster = self.directory / f"cluster-podman-{self.cluster_name}"
        self.assertTrue(cluster.exists())
        args = ["/usr/bin/make", "--no-print-directory", "-C", str(INSTALLER),
                f"OSAC_CHART={self.directory / 'chart'}", "PLATFORM=kind", "PROFILE=dev", "NS=osac",
                f"KIND_CLUSTER_NAME={self.cluster_name}"]
        result = subprocess.run(args + ["test", "SUITE=operator"], env=self.env,
                                text=True, capture_output=True, timeout=15)
        self.assert_success(result)
        self.assertIn(f"provider=podman load docker-image localhost/osac-operator:it --name {self.cluster_name}",
                      self.commands())
        self.assertIn("docker image inspect localhost/osac-operator:it", self.commands())
        self.assertIn("docker save localhost/osac-operator:it", self.commands())
        self.assertEqual(self.commands().count("application test stub"), 2)
        result = subprocess.run(args + ["uninstall-infra"], env=self.env,
                                text=True, capture_output=True, timeout=15)
        self.assert_success(result)
        self.assertFalse(cluster.exists())
        self.assertFalse(any(cmd.startswith("provider=docker ") for cmd in self.commands()))

    def test_direct_provider_export_reaches_recursive_make_and_honors_overrides(self):
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        probe = self.directory / "provider.mk"
        probe.write_text("parent:\n\t$(MAKE) -f Makefile -f " + str(probe)
                         + " child\nchild:\n\t@echo provider=$${KIND_EXPERIMENTAL_PROVIDER-unset}\n")
        for selection, expected in ((None, "podman"), ("", "podman"),
                                    ("docker", "docker"), ("nerdctl", "nerdctl")):
            with self.subTest(selection=selection):
                args = ["/usr/bin/make", "--no-print-directory", "-C", str(INSTALLER),
                        "-f", "Makefile", "-f", str(probe), "parent", "PLATFORM=kind",
                        "PROFILE=dev", "NS=osac"]
                if selection is not None:
                    args.append(f"KIND_EXPERIMENTAL_PROVIDER={selection}")
                result = subprocess.run(args, env=self.env, text=True, capture_output=True, timeout=15)
                self.assert_success(result)
                self.assertIn(f"provider={expected}\n", result.stdout)

    def test_reusable_ci_pins_provider_for_make_and_raw_kind_steps(self):
        workflow = (REPO / ".github/workflows/tests.yml").read_text()
        job = workflow.split("\n  run:\n", 1)[1].split("    steps:", 1)[0]
        self.assertRegex(job, r"(?m)^    env:\n      KIND_EXPERIMENTAL_PROVIDER: docker$")
        self.assertIn("kind load docker-image localhost/fulfillment-service:it --name osac-dev", workflow)

    def test_direct_non_podman_selection_has_no_pid_operations(self):
        for provider in ("docker", "nerdctl", "unset"):
            with self.subTest(provider=provider):
                self.log.unlink(missing_ok=True)
                if provider == "unset":
                    self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
                    (self.bin / "podman").unlink()
                    for command in ("bash", "env", "awk", "sed", "basename", "dirname",
                                    "grep", "mktemp", "rm", "python3", "cat"):
                        (self.bin / command).symlink_to(shutil.which(command))
                    self.env["PATH"] = str(self.bin)
                else:
                    self.env["KIND_EXPERIMENTAL_PROVIDER"] = provider
                self.assert_success(self.run_direct_infra())
                self.assertIn(f"kind context provider={provider} host=unset connection=unset", self.commands())
                self.assertFalse(any(cmd.startswith(("podman ", "docker ", "sudo ")) for cmd in self.commands()))

    def test_direct_non_podman_lookup_failure_preserves_creation_fallback(self):
        for provider in ("docker", "nerdctl"):
            with self.subTest(provider=provider):
                self.log.unlink(missing_ok=True)
                (self.directory / "kind-created").unlink(missing_ok=True)
                self.env["KIND_EXPERIMENTAL_PROVIDER"] = provider
                self.env["MOCK_KIND_NODES_FAILURE"] = "1"
                self.assert_success(self.run_direct_infra())
                creation = next(cmd for cmd in self.commands() if cmd.startswith("kind 0 create cluster "))
                self.assertIn("--kubeconfig ", creation)
                self.assertIn(f"kind 0 export kubeconfig --name {self.cluster_name} "
                              f"--kubeconfig {self.directory / 'cluster.kubeconfig'}", self.commands())
                self.assertTrue(any(cmd.startswith("helm upgrade") for cmd in self.commands()))
                self.assertFalse(any(cmd.startswith(("podman ", "docker ", "sudo ")) for cmd in self.commands()))

    def test_podman_sufficient_and_unlimited_pid_limits_are_preserved(self):
        for limit in ("65536", "131072", "0", "-1"):
            with self.subTest(limit=limit):
                self.log.unlink(missing_ok=True)
                self.env["MOCK_PID_LIMIT"] = limit
                self.assert_success(self.run_direct_infra())
                self.assertFalse(any(" update " in cmd for cmd in self.commands()))

    def test_direct_cluster_errors_stop_before_helm(self) -> None:
        """Keep the selected kubeconfig intact on creation or PID errors."""
        output = self.directory / "cluster.kubeconfig"
        output.write_text("existing context\n")
        self.env["MOCK_KIND_NODES"] = ""
        cases = (("MOCK_KIND_CREATE_FAILURE", "1", "Kind create failed"),
                 ("MOCK_KIND_NODES_FAILURE", "1", "Could not list Podman Kind nodes"),
                 ("MOCK_PID_INSPECT_FAILURE", "1", "inspect"),
                 ("MOCK_PID_LIMIT", "invalid", "inspect"),
                 ("MOCK_PID_UPDATE_FAILURE", "1", "raise"),
                 ("MOCK_PID_UPDATE_NOOP", "1", "verification"),
                 ("MOCK_PID_VERIFY_FAILURE", "1", "verification"))
        for setting, value, diagnostic in cases:
            with self.subTest(setting=setting):
                self.log.unlink(missing_ok=True)
                (self.directory / "kind-created").unlink(missing_ok=True)
                self.env["MOCK_PID_LIMIT"] = "2048"
                self.env[setting] = value
                result = self.run_direct_infra()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(diagnostic, result.stderr)
                self.assertEqual(output.read_text(), "existing context\n")
                self.assertFalse(any(cmd.startswith("helm upgrade") for cmd in self.commands()))
                self.env[setting] = "0"
                for state in self.directory.glob("*.pids"):
                    state.unlink()

    def test_wrapper_pid_hook_uses_existing_dispatch_on_create_and_reuse(self):
        for existing in ("", "osac-dev-control-plane\nosac-dev-worker"):
            with self.subTest(existing=bool(existing)):
                self.log.unlink(missing_ok=True)
                (self.directory / "kind-created").unlink(missing_ok=True)
                for state in self.directory.glob("*.pids"):
                    state.unlink()
                self.env["MOCK_KIND_NODES"] = existing
                self.env["MOCK_PID_LIMIT"] = "2048"
                self.assert_success(self.run_create_cluster())
                for node in existing.splitlines() or ["osac-dev-control-plane"]:
                    self.assertIn(f"podman root update --pids-limit 65536 {node}", self.commands())
                self.assertFalse(any(cmd.startswith("podman user update") for cmd in self.commands()))

    def test_wrapper_pid_hook_preserves_desktop_connection_and_kubeconfig_on_error(self):
        self.env["MOCK_OS"] = "Darwin"
        self.env["CONTAINER_CONNECTION"] = "test-desktop"
        self.env["MOCK_PID_LIMIT"] = "2048"
        self.env["MOCK_PID_UPDATE_FAILURE"] = "1"
        result = self.run_create_cluster()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Could not raise Podman PID limit", result.stderr)
        self.assertIn("podman user update --pids-limit 65536 osac-dev-control-plane", self.commands())
        self.assertIn("kind context provider=podman host=unset connection=test-desktop", self.commands())
        self.assertFalse(any(cmd.startswith("sudo ") or "get kubeconfig" in cmd for cmd in self.commands()))

    def test_wrapper_loads_pid_helper_only_when_needed_and_reuses_it(self):
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.env["OC_IMPERSONATE"] = "test-user"
        self.assert_success(self.run_shell('! declare -F oc; [[ -z "${POSTGRES_INSTALL_DOC+x}" ]]'))
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "podman"
        self.env["KIND_PROFILE"] = "dev"
        self.env["MOCK_PID_LIMIT"] = "2048"
        result = self.run_shell(f'''
source "${{SCRIPT_DIR}}/../lib.sh"
create_cluster osac-dev config.yaml {shlex.quote(str(self.directory / 'cluster.kubeconfig'))}
''')
        self.assert_success(result)
        self.assertIn("podman user update --pids-limit 65536 osac-dev-control-plane", self.commands())

    def test_create_keeps_credentials_when_cluster_lookup_fails(self):
        self.env["MOCK_KIND_NODES_FAILURE"] = "1"
        for output in ("", "osac-dev-control-plane"):
            with self.subTest(lookup_output=output):
                self.env["MOCK_KIND_NODES"] = output
                result = self.run_create_cluster()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("refusing to reset kubelet credentials", result.stderr)
                self.assertNotIn("topolvm prepare", self.commands())
                self.assertFalse(any(cmd.startswith("podman root run ")
                                     or cmd.startswith("kind 1 create ")
                                     or cmd.startswith("kind 1 get kubeconfig ")
                                     for cmd in self.commands()))
                self.assertFalse((self.directory / "cluster.kubeconfig").exists())

    def test_create_reuses_existing_cluster_without_resetting_credentials(self):
        self.assert_success(self.run_create_cluster())
        self.assertIn("topolvm check mounts", self.commands())
        self.assertIn("topolvm prepare", self.commands())
        self.assertFalse(any(cmd.startswith("podman root run ")
                             or cmd.startswith("kind 1 create ")
                             or cmd.startswith("podman root start ")
                             or cmd.startswith("kubectl ")
                             for cmd in self.commands()))

    def test_reuse_starts_stopped_nodes_after_storage_before_exporting_kubeconfig(self):
        for provider, runtime, kind_user in (("podman", "podman root", "1"), ("docker", "docker", "0")):
            for state in ("created", "exited", "stopped"):
                with self.subTest(provider=provider, state=state):
                    self.log.write_text("")
                    self.env["KIND_EXPERIMENTAL_PROVIDER"] = provider
                    self.env["MOCK_NODE_STATE"] = state
                    self.env["MOCK_KIND_NODES"] = "osac-dev-control-plane\nosac-dev-worker"
                    self.env["MOCK_RUNNING_NODE"] = "osac-dev-worker"
                    self.assert_success(self.run_create_cluster())
                    commands = self.commands()
                    storage = commands.index("topolvm prepare")
                    start = commands.index(f"{runtime} start osac-dev-control-plane")
                    export = commands.index(f"kind {kind_user} get kubeconfig --name osac-dev")
                    ready = next(i for i, cmd in enumerate(commands) if "get --raw=/readyz" in cmd)
                    self.assertLess(storage, start)
                    self.assertLess(start, export)
                    self.assertLess(export, ready)
                    self.assertNotIn(f"{runtime} start osac-dev-worker", commands)
                    self.assertFalse(any(" restart " in cmd or " create cluster " in cmd
                                         or "rm -rf /kubelet/pki" in cmd for cmd in commands))
                    kubeconfig = self.directory / "cluster.kubeconfig"
                    self.assertEqual(kubeconfig.read_text(), "stub kubeconfig\n")
                    self.assertEqual(kubeconfig.stat().st_mode & 0o777, 0o600)
                    self.assertIn(f"--kubeconfig {kubeconfig} --namespace osac", commands[ready])

    def test_wrapper_merges_kubeconfig_as_user_and_preserves_it_on_failure(self) -> None:
        """Delegate a new-first merge, then replace atomically with user-owned mode 600."""
        target = self.directory / "configs with spaces" / "cluster config"
        target.parent.mkdir()
        original = "unrelated context and previous Kind credentials\n"
        merged = "new Kind credentials and unrelated context\n"
        self.env.update(KIND_PROFILE="dev")
        self.write_command("kubectl", '''
printf 'kubectl %s\\n' "$*" >> "$MOCK_LOG"
[[ "$*" == 'config view --raw' ]]
IFS=: read -r new old <<< "$KUBECONFIG"
[[ "$old" == "$MOCK_SOURCE" ]]
[[ "${new%/*}" == "$MOCK_TARGET_DIR" ]]
[[ "$(cat "$new")" == 'stub kubeconfig' ]]
[[ "$(cat "$old")" == 'unrelated context and previous Kind credentials' ]]
[[ "${MOCK_AS_ROOT:-0}" == 0 ]]
if [[ "$MOCK_MERGE_RESULT" == empty ]]; then exit 0; fi
printf 'new Kind credentials and unrelated context\\n'
[[ "$MOCK_MERGE_RESULT" == success ]]
''')
        link = self.directory / "kubeconfig link"
        for link_target in (None, str(target), os.path.relpath(target, self.directory)):
            link.unlink(missing_ok=True)
            if link_target is not None:
                link.symlink_to(link_target)
            configured = link if link_target is not None else target
            self.env.update(MOCK_SOURCE=str(configured), MOCK_TARGET_DIR=str(target.parent))
            for operating_system in ("Linux", "Darwin"):
                for outcome in ("success", "failure", "empty"):
                    with self.subTest(os=operating_system, outcome=outcome):
                        target.write_text(original)
                        target.chmod(0o640)
                        self.env.update(MOCK_OS=operating_system, MOCK_MERGE_RESULT=outcome)
                        result = self.run_shell(
                            f'create_cluster osac-dev "Kind config.yaml" {shlex.quote(str(configured))}'
                        )
                        if outcome == "success":
                            self.assert_success(result)
                            self.assertEqual(target.read_text(), merged)
                            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
                        else:
                            self.assertNotEqual(result.returncode, 0)
                            self.assertIn("Could not merge Kind kubeconfig", result.stderr)
                            self.assertEqual(target.read_text(), original)
                            self.assertEqual(target.stat().st_mode & 0o777, 0o640)
                        if link_target is not None:
                            self.assertTrue(link.is_symlink())
                            self.assertEqual(os.readlink(link), link_target)
                        self.assertEqual(target.stat().st_uid, os.getuid())
                        self.assertEqual(list(target.parent.glob(target.name + ".tmp.*")), [])

    def test_reuse_keeps_kubeconfig_when_node_inspection_or_start_fails(self):
        kubeconfig = self.directory / "cluster.kubeconfig"
        for failure, message in (("MOCK_NODE_INSPECT_FAILURE", "Could not inspect Kind node"),
                                 ("MOCK_NODE_START_FAILURE", "Could not start Kind node")):
            with self.subTest(failure=failure):
                self.log.write_text("")
                kubeconfig.write_text("existing kubeconfig\n")
                self.env["MOCK_NODE_INSPECT_FAILURE"] = "0"
                self.env["MOCK_NODE_START_FAILURE"] = "0"
                self.env[failure] = "1"
                self.env["MOCK_NODE_STATE"] = "exited"
                result = self.run_create_cluster()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertEqual(kubeconfig.read_text(), "existing kubeconfig\n")
                self.assertNotIn("kind 1 get kubeconfig --name osac-dev", self.commands())
                self.assertFalse(any(" create cluster " in cmd or "rm -rf /kubelet/pki" in cmd
                                     for cmd in self.commands()))

    def test_reuse_rejects_unsupported_node_states(self):
        for state in ("paused", "restarting", "removing", "unknown"):
            with self.subTest(state=state):
                self.log.write_text("")
                self.env["MOCK_NODE_STATE"] = state
                result = self.run_create_cluster()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f"is in state '{state}'", result.stderr)
                self.assertNotIn("podman root start osac-dev-control-plane", self.commands())
                self.assertNotIn("kind 1 get kubeconfig --name osac-dev", self.commands())

    def test_reuse_checks_storage_mounts_before_starting_nodes(self):
        self.env["MOCK_NODE_STATE"] = "exited"
        self.env["MOCK_MOUNTS_FAILURE"] = "1"
        result = self.run_create_cluster()
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("topolvm prepare", self.commands())
        self.assertNotIn("podman root start osac-dev-control-plane", self.commands())
        self.assertNotIn("kind 1 get kubeconfig --name osac-dev", self.commands())

    def test_reuse_waits_for_api_to_recover_after_starting_nodes(self):
        self.env["MOCK_NODE_STATE"] = "exited"
        self.env["MOCK_READY_FAILURES"] = "1"
        self.assert_success(self.run_create_cluster())
        probes = [cmd for cmd in self.commands() if cmd.startswith("kubectl ")]
        self.assertEqual(len(probes), 2)
        self.assertIn("--request-timeout=5s get --raw=/readyz", probes[0])
        self.assertEqual(self.commands().count("sleep 2"), 1)

    def test_reuse_fails_when_api_does_not_recover(self):
        self.env["MOCK_NODE_STATE"] = "exited"
        self.env["MOCK_READY_FAILURES"] = "30"
        result = self.run_create_cluster()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Kubernetes API did not become ready", result.stderr)
        self.assertEqual(sum(cmd.startswith("kubectl ") for cmd in self.commands()), 30)

    def test_create_resets_credentials_only_after_confirming_cluster_absence(self):
        ambient = self.directory / "existing client config"
        ambient.write_text("unrelated context\n")
        output = self.directory / "cluster.kubeconfig"
        self.env.update(MOCK_KIND_NODES="", KUBECONFIG=f"{output}:{ambient}",
                        MOCK_KIND_AMBIENT_CONFIG=str(ambient), TMPDIR=str(self.directory))
        self.assert_success(self.run_create_cluster())
        commands = self.commands()
        lookup = commands.index("kind 1 get nodes --name osac-dev")
        reset = next(i for i, cmd in enumerate(commands) if cmd.endswith("rm -rf /kubelet/pki"))
        creation = next(i for i, cmd in enumerate(commands) if cmd.startswith("kind 1 create cluster"))
        self.assertLess(lookup, reset)
        self.assertLess(reset, creation)
        prefix = "kind 1 create cluster --name osac-dev --config config.yaml --wait 60s --kubeconfig "
        self.assertTrue(commands[creation].startswith(prefix), commands[creation])
        self.assertNotIn("--image ", commands[creation])
        temporary = Path(commands[creation].removeprefix(prefix))
        self.assertNotEqual(temporary, output)
        self.assertTrue(temporary.is_relative_to(self.directory))
        self.assertFalse(temporary.exists())
        self.assertEqual(ambient.read_text(), "unrelated context\n")
        self.assertEqual(output.read_text(), "stub kubeconfig\n")
        self.assertEqual(output.stat().st_mode & 0o777, 0o600)

    def test_uninstall_deletes_cluster_before_storage_cleanup(self):
        self.assert_success(self.run_shell("delete_cluster osac-dev"))
        commands = self.commands()
        deletion = commands.index("kind 1 delete cluster --name osac-dev")
        cleanup = next(i for i, cmd in enumerate(commands) if cmd.startswith("podman root run "))
        self.assertLess(deletion, cleanup)
        self.assertNotIn("kind 1 get clusters", commands)

    def test_uninstall_retries_cleanup_when_cluster_is_already_absent(self):
        self.env["MOCK_KIND_NODES"] = ""
        self.assert_success(self.run_shell("delete_cluster osac-dev"))
        self.assertNotIn("kind 1 delete cluster --name osac-dev", self.commands())
        self.assertTrue(any(cmd.startswith("podman root run ") for cmd in self.commands()))

    def test_uninstall_keeps_storage_when_cluster_lookup_fails(self):
        self.env["MOCK_KIND_NODES_FAILURE"] = "1"
        result = self.run_shell("delete_cluster osac-dev")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("refusing to remove its storage", result.stderr)
        self.assertFalse(any(cmd.startswith("podman root rm ") or cmd.startswith("podman root run ")
                             for cmd in self.commands()))

    def test_uninstall_keeps_storage_when_cluster_deletion_fails(self):
        self.env["MOCK_KIND_DELETE_FAILURE"] = "1"
        result = self.run_shell("delete_cluster osac-dev")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("refusing to remove its storage", result.stderr)
        self.assertFalse(any(cmd.startswith("podman root rm ") or cmd.startswith("podman root run ")
                             for cmd in self.commands()))

    def test_standalone_virtualization_setup_authenticates(self):
        self.env.pop("KIND_PROFILE")
        result = subprocess.run(
            ["/bin/bash", str(INSTALLER / "scripts/dev-full/install-virt-node-setup.sh"), "osac-dev"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertEqual(self.commands().count("sudo prompt"), 1)
        self.assertIn("podman root inspect osac-dev-control-plane", self.commands())
        self.assertTrue(any(line.startswith("podman root exec osac-dev-control-plane ") for line in self.commands()))

    def test_all_component_load_targets_select_dev_full(self):
        for component in ("fulfillment-service", "osac-operator", "osac-csi-driver", "bare-metal-fulfillment-operator"):
            with self.subTest(component=component):
                result = subprocess.run(
                    ["make", "--no-print-directory", "-n", "-C", str(REPO / component), "kind-load-image", "NS=osac"],
                    env=self.env, text=True, capture_output=True, timeout=15,
                )
                self.assert_success(result)
                self.assertIn('KIND_PROFILE="dev-full"', result.stdout)

    def test_operator_legacy_load_target_uses_shared_loader(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(REPO / "osac-operator"), "kind-load", "NS=osac"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn("kind-load-image.sh", result.stdout)
        self.assertIn('KIND_PROFILE="dev-full"', result.stdout)
        self.assertNotIn("kind load docker-image", result.stdout)

    def test_fulfillment_reports_are_opt_in_and_use_the_configured_directory(self):
        checkout = self.directory / "checkout"
        installer = checkout / "osac-installer"
        module = checkout / "fulfillment-service"
        installer.mkdir(parents=True)
        (module / "it").mkdir(parents=True)
        shutil.copy(INSTALLER / "Makefile", installer / "Makefile")
        (installer / "scripts").mkdir()
        shutil.copy(INSTALLER / "scripts/kind-images.mk", installer / "scripts/kind-images.mk")
        env = {key: value for key, value in self.env.items() if key != "FULFILLMENT_IT_REPORT_DIR"}
        phases = ["service-only", "networking-operator", "bmaas-disabled", "compute-storage"]
        cases = [("default", None), ("disabled", ""), ("relative", "../local-reports"),
                 ("absolute", str(module / "logs/timings"))]
        for name, directory in cases:
            with self.subTest(name=name):
                args = ["make", "--no-print-directory", "-n", "-C", str(installer), "test",
                        "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=fulfillment", "MAKE=true"]
                case_env = env.copy()
                if name == "absolute":
                    case_env["FULFILLMENT_IT_REPORT_DIR"] = directory
                elif directory is not None:
                    args.append(f"FULFILLMENT_IT_REPORT_DIR={directory}")
                result = subprocess.run(args, env=case_env, text=True, capture_output=True, timeout=15)
                self.assert_success(result)
                commands = [shlex.split(line) for line in result.stdout.splitlines() if "ginkgo run " in line]
                self.assertEqual(len(commands), len(phases))
                reports = [[word.split("=", 1)[1] for word in command
                            if word.startswith("--json-report=")] for command in commands]
                cleanup = [word for line in result.stdout.splitlines() if line.startswith("rm -f ")
                           for word in shlex.split(line)[2:] if word.endswith(".json")]
                if not directory:
                    self.assertEqual(reports, [[] for _ in phases])
                    self.assertEqual(cleanup, [])
                    continue
                report_dir = (installer / directory).resolve()
                expected = [report_dir / f"{phase}.json" for phase in phases]
                self.assertTrue(all(Path(path).is_absolute() for paths in reports for path in paths))
                self.assertEqual([[Path(path).resolve() for path in paths] for paths in reports],
                                 [[path] for path in expected])
                self.assertEqual([Path(path).resolve() for path in cleanup], expected)

    def test_fulfillment_service_only_phase_runs_without_the_operator(self):
        # The service-only specs report networking and tenant status through the
        # private API in place of the operator's feedback controllers. A running
        # operator makes those resources READY first, so only the
        # networking-operator phase deploys it.
        checkout = self.directory / "checkout"
        installer = checkout / "osac-installer"
        installer.mkdir(parents=True)
        (checkout / "fulfillment-service" / "it").mkdir(parents=True)
        shutil.copy(INSTALLER / "Makefile", installer / "Makefile")
        (installer / "scripts").mkdir()
        shutil.copy(INSTALLER / "scripts/kind-images.mk", installer / "scripts/kind-images.mk")
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(installer), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=fulfillment", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        enabled = []
        for line in result.stdout.replace("\\\n", " ").splitlines():
            if " install-osac " not in line:
                continue
            words = shlex.split(line)
            helm = [word.split("=", 1)[1] for word in words if word.startswith("EXTRA_HELM_ARGS=")][0].split()
            enabled.append([value for value in helm if value.startswith("operator.enabled=")])
        self.assertEqual(enabled, [["operator.enabled=false"], ["operator.enabled=true"],
                                   ["operator.enabled=false"], ["operator.enabled=true"]])

    def test_native_provider_crds_are_selected_for_validation_and_installation(self):
        """Render and install the same CRDs for native-provider and ordinary suites."""
        for goal, count in (("install-infra", 3), ("install-dry-run", 1)):
            for fake_crds in ("true", "false"):
                with self.subTest(goal=goal, fake_crds=fake_crds):
                    result = subprocess.run(
                        ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), goal,
                         "PLATFORM=kind", "PROFILE=dev", "NS=osac", "MAKE=true",
                         f"KIND_FAKE_CRDS={fake_crds}"],
                        env=self.env, text=True, capture_output=True, timeout=15,
                    )
                    self.assert_success(result)
                    commands = [line for line in result.stdout.replace("\\\n", " ").splitlines()
                                if any(command in line for command in (
                                    "render_chart_offline osac-infra ", "netbox_seed_check osac-infra ",
                                    "helm template osac-infra ", "helm upgrade --install osac-infra ",
                                ))]
                    self.assertEqual(len(commands), count)
                    for command in commands:
                        self.assertIn(f"--set fakeCrds.enabled={fake_crds}", command)

    def test_platform_images_reject_invalid_namespace_before_commands(self):
        """Validate shared image-helper inputs before building or loading images."""
        sentinel = self.directory / "namespace-command-ran"
        for namespace in ("../other", f"osac; touch {sentinel}", f"$(shell touch {sentinel})"):
            with self.subTest(namespace=namespace):
                self.log.unlink(missing_ok=True)
                result = subprocess.run(
                    ["make", "--no-print-directory", "-C", str(INSTALLER), "test-platform-images",
                     "PLATFORM=kind", "PROFILE=dev", f"NS={namespace}"],
                    env=self.env, text=True, capture_output=True, timeout=15,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("ERROR: invalid NS", result.stderr)
                self.assertFalse(sentinel.exists())
                self.assertEqual(self.commands(), [])

    def test_caas_delegates_test_to_the_suite(self):
        probe = self.directory / "delegate.mk"
        probe.write_text('override KUBECONFIG := $(value KUBECONFIG)\nexport KUBECONFIG\n'
                         'test:\n\t@printf "delegated:%s:%s\\n" "$(CURDIR)" "$$KUBECONFIG"\n')
        relative = 'link/../caller "$config"'
        kubeconfig = f"{relative}::{self.directory / 'absolute'}"
        expected = f"{INSTALLER / relative}::{self.directory / 'absolute'}"
        result = subprocess.run(
            ["make", "--no-print-directory", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=caas",
             f"MAKE=make -f {probe}", f"KUBECONFIG={kubeconfig}"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn(f"delegated:{REPO / 'tests/integration/caas'}:{expected}\n", result.stdout)

    def test_compute_storage_phase_uses_real_services_and_only_the_aap_recorder(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=compute-storage", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn("true test-platform-images", result.stdout)
        images = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test-platform-images",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(images)
        self.assertIn("fulfillment-service:it", images.stdout)
        self.assertIn('container save localhost/fulfillment-service:it > "$tmpfile"', images.stdout)
        self.assertIn("osac-operator:it", images.stdout)
        self.assertIn("operator.controllers.computeInstance=true", result.stdout)
        self.assertIn("operator.controllers.storage=true", result.stdout)
        self.assertIn("operator.controllers.volume=false", result.stdout)
        self.assertIn("operator.controllers.tenant=false", result.stdout)
        self.assertIn("operator.aap.url=http://compute-storage-aap.osac.svc.cluster.local:8080/api", result.stdout)
        self.assertIn("IT_TEST_SUITE=compute-storage", result.stdout)
        self.assertIn("cd ../fulfillment-service && go test -race ./it/testdata/computestorageaap", result.stdout)
        self.assertIn("--label-filter 'compute-storage'", result.stdout)
        self.assertNotIn("service.enabled=false", result.stdout)

    def test_bmf_phase_runs_combined_controllers_with_controlled_aap(self):
        self.write_command("kubectl", 'printf "kubectl %s\\n" "$*" >> "$MOCK_LOG"')
        self.write_command("ginkgo", 'echo "application test stub" >> "$MOCK_LOG"')
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=bmf", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn("localhost/osac-operator:it", result.stdout)
        self.assertIn("localhost/bmf-operator:it", result.stdout)
        self.assertIn("scripts/test-bmf-handoff.sh", result.stdout)
        self.assertEqual(self.commands(), [])

        handoff_script = (INSTALLER / "scripts/test-bmf-handoff.sh").read_text()
        self.assertIn("secrets.token_urlsafe(32)", handoff_script)
        self.assertIn('token_secret="osac-aap-api-token-it-', handoff_script)
        self.assertIn('bmf.env.aapTokenSecretName=${token_secret}', handoff_script)
        self.assertIn('operator.aap.tokenSecret.name=${token_secret}', handoff_script)
        self.assertIn("osac-aap-recorder.${NS}.svc.cluster.local:8080/api", handoff_script)
        self.assertIn("global.networking.provisioningEnabled=true", handoff_script)
        self.assertIn("global.networking.provisioningEnabled=false", handoff_script)
        self.assertIn("bmaas-networking-enabled.xml", handoff_script)
        self.assertIn("bmaas-networking-disabled.xml", handoff_script)
        self.assertIn("--label-filter 'bmaas-networking'", handoff_script)
        self.assertIn("--label-filter 'bmaas-networking-disabled'", handoff_script)

    def test_operator_phase_uses_the_aap_recorder(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=operator", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn("osac-operator:it", result.stdout)
        self.assertIn("global.networking.provisioningEnabled=false", result.stdout)
        # The operator points at the recorder the spec installs before it
        # creates a ComputeInstance; the same inline override shape the
        # compute-storage phase uses.
        self.assertIn("operator.aap.url=http://osac-aap-recorder.osac.svc.cluster.local:8080/api", result.stdout)
        self.assertIn("operator.aap.statusPollInterval=1s", result.stdout)
        self.assertIn("IT_TEST_SUITE=operator", result.stdout)

    def test_service_only_phase_excludes_compute_storage_specs(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=fulfillment", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        service_only = next(line for line in result.stdout.splitlines() if "--skip " in line)
        self.assertIn("ComputeInstance storage handoff", service_only)

    def test_fulfillment_suite_does_not_require_extra_system_project_credential(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "test",
             "PLATFORM=kind", "PROFILE=dev", "NS=osac", "SUITE=fulfillment", "MAKE=true"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertGreaterEqual(result.stdout.count("ginkgo run "), 4)
        self.assertNotIn("IT_SYSTEM_PROJECT_PROVISIONER", result.stdout)
        self.assertNotIn("osac-tenant-project-provisioner", result.stdout)
        self.assertNotIn("systemProjectProvisioning.enabled", result.stdout)

    def prepare_helm_dependencies(self):
        installer = self.directory / "installer"
        infra = installer / "charts/osac-infra"
        infra.mkdir(parents=True)
        shutil.copy(INSTALLER / "Makefile", installer / "Makefile")
        # install-infra validates NS through validate-ns before its Helm
        # dependency prerequisites run, so the sandbox needs the library
        # the Makefile sources for that check (lib.sh also sources oc.sh).
        scripts = installer / "scripts"
        scripts.mkdir()
        shutil.copy(INSTALLER / "scripts/lib.sh", scripts / "lib.sh")
        shutil.copy(INSTALLER / "scripts/oc.sh", scripts / "oc.sh")
        shutil.copy(INSTALLER / "scripts/kind-images.mk", scripts / "kind-images.mk")
        shutil.copy(INSTALLER / "charts/osac-infra/Chart.yaml", infra / "Chart.yaml")
        devstack = installer / "charts/osac-devstack"
        devstack.mkdir(parents=True)
        shutil.copy(INSTALLER / "charts/osac-devstack/Chart.yaml", devstack / "Chart.yaml")
        # One pinned archive per dependency declared in Chart.yaml; the Makefile
        # derives its build targets from the same list.
        deps = []
        for line in (infra / "Chart.yaml").read_text().splitlines():
            if line.startswith("  - name:"):
                deps.append({"name": line.split()[2]})
            elif line.startswith("    version:") and deps and "version" not in deps[-1]:
                deps[-1]["version"] = line.split()[1].strip('"')
        self.archives = [infra / "charts" / f"{d['name']}-{d['version']}.tgz" for d in deps]
        self.env["MOCK_HELM_ARCHIVES"] = " ".join(str(a) for a in self.archives)
        self.archive = self.archives[0]
        self.write_command("helm", """
if [[ "$*" == 'version --short' ]]; then echo v3.19.0; exit 0; fi
printf 'helm %s\n' "$*" >> "$MOCK_LOG"
if [[ "$*" == "${MOCK_HELM_FAILURE:-}" ]]; then exit 1; fi
if [[ "$*" == 'dependency build charts/osac-infra' ]]; then
  for archive in $MOCK_HELM_ARCHIVES; do
    mkdir -p "$(dirname "$archive")"
    touch "$archive"
  done
fi
""")
        return installer

    def test_general_helm_dependencies_do_not_download_topolvm(self):
        installer = self.prepare_helm_dependencies()
        result = subprocess.run(
            ["make", "--no-print-directory", "-C", str(installer),
             "helm-deps", "CONTAINER_TOOL=podman"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertFalse(self.archive.exists())
        self.assertFalse(any("topolvm" in cmd or "charts/osac-infra" in cmd
                             for cmd in self.commands()))

    def test_helm_lint_downloads_missing_topolvm_and_reuses_it(self):
        installer = self.prepare_helm_dependencies()
        # Stale archives must not satisfy the versions pinned in Chart.yaml.
        self.archive.parent.mkdir()
        for archive in self.archives:
            (archive.parent / f"{archive.name.rsplit('-', 1)[0]}-0.0.0.tgz").touch()
        for _ in range(2):
            result = subprocess.run(
                ["make", "--no-print-directory", "-C", str(installer),
                 "helm-lint", "CONTAINER_TOOL=podman"],
                env=self.env, text=True, capture_output=True, timeout=15,
            )
            self.assert_success(result)
            self.assertTrue(self.archive.is_file())
        self.assertEqual(self.commands().count("helm dependency build charts/osac-infra"), 1)
        self.assertEqual(self.commands().count(
            "helm repo add topolvm https://topolvm.github.io/topolvm --force-update"), 1)
        self.assertFalse(any("dependency update charts/osac-infra" in cmd for cmd in self.commands()))

    def test_topolvm_dependency_download_failure_stops_install(self):
        installer = self.prepare_helm_dependencies()
        for command in ("repo add topolvm https://topolvm.github.io/topolvm --force-update",
                        "dependency build charts/osac-infra"):
            with self.subTest(command=command):
                self.env["MOCK_HELM_FAILURE"] = command
                result = subprocess.run(
                    ["make", "--no-print-directory", "-C", str(installer), "install-infra",
                     "PLATFORM=kind", "PROFILE=dev-full", "NS=osac", "CONTAINER_TOOL=podman"],
                    env=self.env, text=True, capture_output=True, timeout=15,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f"helm {command}", self.commands())
                self.assertFalse(self.archive.exists())
                self.assertFalse(any("upgrade --install" in cmd for cmd in self.commands()))

    def test_keycloak_passwords_use_profile_generation_or_explicit_input(self) -> None:
        """Keep development profiles on generated credentials and production inputs file-backed."""
        installer = self.prepare_helm_dependencies()
        self.write_command("oc", 'echo 4.20.1')
        cases = [
            ("kind", "dev", "values/dev/kind-infra.yaml", None),
            ("kind", "dev-full", "values/dev/kind-infra.yaml", None),
            ("openshift", "caas-ci", "values/caas-ci/infra.yaml", None),
            (
                "openshift",
                "dev",
                "values/dev/infra.yaml",
                "--set-file keycloak.adminPassword=/secure/keycloak-admin-password",
            ),
        ]
        for platform, profile, infra_values, keycloak_args in cases:
            with self.subTest(platform=platform, profile=profile):
                command = [
                    "make",
                    "--no-print-directory",
                    "--dry-run",
                    "-C",
                    str(installer),
                    "install-infra",
                    f"PLATFORM={platform}",
                    f"PROFILE={profile}",
                    "NS=osac",
                    "CONTAINER_TOOL=podman",
                ]
                if keycloak_args:
                    command.append(f"KEYCLOAK_HELM_ARGS={keycloak_args}")
                result = subprocess.run(
                    command,
                    env=self.env,
                    text=True,
                    capture_output=True,
                    timeout=15,
                )
                self.assert_success(result)
                self.assertIn(infra_values, result.stdout)
                self.assertNotIn("keycloak-ci-fixtures.yaml", result.stdout)
                if keycloak_args:
                    self.assertIn(keycloak_args, result.stdout)

    def test_render_targets_keep_secret_manifests_out_of_terminal_output(self) -> None:
        """Clean successful renders and retain protected output only on request or failure."""
        installer = self.prepare_helm_dependencies()
        secret_data = {
            key: secrets.token_urlsafe(24)
            for key in ("admin-password", "default-user-password", "access-token")
        }
        for key, value in secret_data.items():
            env_key = key.upper().replace("-", "_")
            self.env[f"MOCK_HELM_{env_key}"] = value
        render_env = {**self.env, "TMPDIR": str(self.directory)}
        self.write_command("helm", """
printf 'helm %s\\n' "$*" >> "$MOCK_LOG"
if [[ "${1:-}" == template ]]; then
  printf 'apiVersion: v1\\nkind: Secret\\nmetadata:\\n  name: keycloak-admin-credentials\\nstringData:\\n  admin-password: %s\\n  default-user-password: %s\\n  access-token: %s\\n' \\
    "$MOCK_HELM_ADMIN_PASSWORD" "$MOCK_HELM_DEFAULT_USER_PASSWORD" "$MOCK_HELM_ACCESS_TOKEN"
fi
""")

        cases = [
            (
                "Kind",
                ["install-dry-run", "PLATFORM=kind", "PROFILE=dev", "NS=osac",
                 "KEYCLOAK_HELM_ARGS=--set-file keycloak.adminPassword=/secure/keycloak-password"],
                ("helm-deps", "validate-osac-chart-oci-ref"),
            ),
            (
                "OpenShift",
                ["install-dry-run", "PLATFORM=openshift", "PROFILE=caas-ci", "NS=osac",
                 "DRY_RUN_CLUSTER_DOMAIN=apps.example.com", "DRY_RUN_OCP_VERSION=4.20",
                 "KEYCLOAK_HELM_ARGS=--set-file keycloak.adminPassword=/secure/keycloak-password"],
                ("helm-deps", "validate-osac-chart-oci-ref"),
            ),
            ("helm-template", ["helm-template"], ("helm-infra-deps",)),
        ]

        for name, target_args, old_targets in cases:
            with self.subTest(target=name):
                command = ["make", "--no-print-directory"]
                for old_target in old_targets:
                    command.extend(["-o", old_target])
                command.extend(["-C", str(installer), *target_args])
                result = subprocess.run(
                    command,
                    env=render_env,
                    text=True,
                    capture_output=True,
                    timeout=30,
                )
                self.assert_success(result)
                terminal_output = result.stdout + result.stderr
                for key, value in secret_data.items():
                    self.assertNotIn(key, terminal_output)
                    self.assertNotIn(value, terminal_output)
                self.assertIn("temporary manifests were removed", terminal_output)
                self.assertFalse(list(self.directory.glob("osac-*-render.*")))

        self.assertTrue(
            any(
                command.startswith("helm template osac-infra ")
                and "keycloak.devFixtures.enabled=true" in command
                for command in self.commands()
            ),
            "helm-template must render with generated development credentials by default",
        )

        retained = subprocess.run(
            [
                "make", "--no-print-directory", "-o", "helm-infra-deps", "-C", str(installer),
                "helm-template", "KEEP_RENDERED_MANIFESTS=1",
            ],
            env=render_env,
            text=True,
            capture_output=True,
            timeout=30,
        )
        self.assert_success(retained)
        retained_match = re.search(r"Rendered manifests \(including Secrets\) to (.+)", retained.stdout)
        self.assertIsNotNone(retained_match, retained.stdout)
        retained_file = Path(retained_match.group(1))
        try:
            self.assertEqual(stat.S_IMODE(retained_file.stat().st_mode), 0o600)
            retained_output = retained_file.read_text(encoding="utf-8")
            for key, value in secret_data.items():
                self.assertIn(key, retained_output)
                self.assertIn(value, retained_output)
        finally:
            retained_file.unlink(missing_ok=True)

        self.write_command("helm", """
printf 'helm %s\\n' "$*" >> "$MOCK_LOG"
if [[ "${1:-}" == template ]]; then
  printf 'apiVersion: v1\\nkind: Secret\\nstringData:\\n  admin-password: %s\\n  default-user-password: %s\\n  access-token: %s\\n' \\
    "$MOCK_HELM_ADMIN_PASSWORD" "$MOCK_HELM_DEFAULT_USER_PASSWORD" "$MOCK_HELM_ACCESS_TOKEN"
  printf 'Error: execution error at (templates/secret.yaml:2:3): admin-password=%s\\n' \\
    "$MOCK_HELM_ADMIN_PASSWORD" >&2
  exit 1
fi
""")
        for name, target_args, old_targets in cases:
            with self.subTest(target=f"{name} failure"):
                command = ["make", "--no-print-directory"]
                for old_target in old_targets:
                    command.extend(["-o", old_target])
                command.extend(["-C", str(installer), *target_args])
                result = subprocess.run(
                    command,
                    env=render_env,
                    text=True,
                    capture_output=True,
                    timeout=30,
                )
                self.assertNotEqual(result.returncode, 0)
                terminal_output = result.stdout + result.stderr
                for key, value in secret_data.items():
                    self.assertNotIn(key, terminal_output)
                    self.assertNotIn(value, terminal_output)
                self.assertIn("template check failed in templates/secret.yaml:2:3", result.stderr)
                match = re.search(r"partial output is protected at (.+)", result.stderr)
                self.assertIsNotNone(match, result.stderr)
                diagnostics_file = Path(match.group(1))
                try:
                    self.assertEqual(stat.S_IMODE(diagnostics_file.stat().st_mode), 0o600)
                    diagnostics = diagnostics_file.read_text(encoding="utf-8")
                    for key, value in secret_data.items():
                        self.assertIn(key, diagnostics)
                        self.assertIn(value, diagnostics)
                finally:
                    diagnostics_file.unlink(missing_ok=True)
                self.assertFalse(list(self.directory.glob("osac-*-error.*")))

    def test_installer_helm_apply_flags_match_each_release(self) -> None:
        """Scope Helm 3 and Helm 4 server-side flags to their intended releases."""
        for version in ("v3.19.0", "v4.2.2"):
            self.write_command("helm", f"echo {version}")
            for target, release in (("install-devstack", "osac-devstack"), ("install-osac", "osac")):
                with self.subTest(version=version, target=target):
                    result = subprocess.run(
                        ["make", "--no-print-directory", "-n", "-C", str(INSTALLER),
                         "-o", "helm-devstack-deps", target, "PLATFORM=kind",
                         "PROFILE=dev-full", "NS=osac"],
                        env=self.env, text=True, capture_output=True, timeout=15,
                    )
                    self.assert_success(result)
                    command_text = result.stdout.replace("\\\n", " ")
                    commands = []
                    for line in command_text.splitlines():
                        marker = "helm upgrade --install "
                        if marker in line:
                            commands.append(shlex.split(line[line.index(marker) :]))
                    self.assertEqual(len(commands), 1, result.stdout)
                    args = commands[0]
                    self.assertEqual(args[3], release)
                    self.assertEqual(args[args.index("--kubeconfig") + 1], "$KIND_KUBECONFIG")
                    self.assertEqual(args[args.index("--kube-context") + 1], "kind-osac-dev")
                    if release == "osac-devstack":
                        self.assertNotIn("--force-conflicts", args)
                        self.assertIn("ui.enabled=true", args)
                        if version.startswith("v4."):
                            self.assertIn("--server-side=false", args)
                            self.assertEqual(args[args.index("--post-renderer") + 1], "osac-dev-full-awx-image")
                        else:
                            self.assertFalse(any(arg.startswith("--server-side") for arg in args))
                    else:
                        self.assertNotIn("--server-side=false", args)
                        self.assertEqual("--force-conflicts" in args, version.startswith("v4."))

    def run_image_load_target(self, target, profile, container_tool):
        return subprocess.run(
            ["make", "--no-print-directory", "-C", str(REPO / "osac-operator"),
             "-o", "image-build", target, f"PROFILE={profile}",
             f"CONTAINER_TOOL={container_tool}", "IMG=test/operator:latest", "NS=osac",
             f"KUBECONFIG={self.directory / 'cluster.kubeconfig'}"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )

    def test_operator_dev_image_load_needs_no_virtualization_preflight(self):
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        self.env["MOCK_DOCKER_INFO_FAILURE"] = "1"
        self.assert_success(self.run_image_load_target("kind-load", "dev", "docker"))
        self.assertIn("docker save test/operator:latest", self.commands())
        self.assertIn("kind 0 get nodes --name osac-dev", self.commands())
        self.assertTrue(any(cmd.startswith("kind 0 load image-archive ") for cmd in self.commands()))
        self.assertFalse(any(cmd.startswith("docker info") or cmd.startswith("podman ")
                             or cmd.startswith("sudo ") for cmd in self.commands()))

    def test_component_dev_full_image_load_still_authenticates_rootful_podman(self):
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        self.assert_success(self.run_image_load_target("kind-load-image", "dev-full", "podman"))
        self.assertEqual(self.commands().count("sudo prompt"), 1)
        self.assertIn("podman user save test/operator:latest", self.commands())
        self.assertTrue(any(cmd.startswith("kind 1 load image-archive ") for cmd in self.commands()))

    def test_macos_image_load_uses_a_portable_temporary_file(self):
        self.env["MOCK_OS"] = "Darwin"
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.write_command("mktemp", '''
[[ "${!#}" == *XXXXXX ]] || { echo 'invalid BSD mktemp template' >&2; exit 1; }
exec /usr/bin/mktemp "$@"
''')
        self.assert_success(self.run_image_load_target("kind-load-image", "dev-full", "docker"))
        self.assertIn("docker save test/operator:latest", self.commands())
        self.assertTrue(any(cmd.startswith("kind 0 load image-archive ") for cmd in self.commands()))

    def test_shared_image_loader_uses_unique_portable_archives_and_cleans_failures(self):
        """Exercise both archive branches of the shared Make macro with BSD templates."""
        self.write_command("mktemp", '''
[[ "${!#}" == *XXXXXX ]] || { echo 'invalid BSD mktemp template' >&2; exit 1; }
file=$(/usr/bin/mktemp "$@")
printf 'archive %s\\n' "$file" >> "$MOCK_LOG"
printf '%s\\n' "$file"
''')
        self.write_command("runtime", '''
if [[ "$1 $2" == 'container save' ]]; then
  [[ "${MOCK_SAVE_FAILURE:-0}" == 0 ]] || exit 17
  echo 'stub archive'
else
  kind "$@"
fi
''')
        self.write_command("podman", '''
[[ "$1" == save && "$3" == -o ]] || exit 1
[[ "${MOCK_SAVE_FAILURE:-0}" == 0 ]] || exit 17
echo 'stub archive' > "$4"
''')
        makefile = self.directory / "images.mk"
        makefile.write_text(
            "SHELL := /bin/bash\n.SHELLFLAGS := -ec\n"
            f"include {INSTALLER / 'scripts/kind-images.mk'}\n"
            "load:\n\t$(call kind-load-image,test/image:latest)\n"
        )
        archives = []
        for required in ("true", "false"):
            for failure in ("0", "0", "1"):
                with self.subTest(runtime=required, failure=failure):
                    self.env["MOCK_SAVE_FAILURE"] = failure
                    result = subprocess.run(
                        ["make", "--no-print-directory", "-f", str(makefile), "load",
                         f"KIND_RUNTIME_REQUIRED={required}", "KIND_RUNTIME_CMD=runtime",
                         "CONTAINER_TOOL=podman", "KIND_CLUSTER_NAME=osac-dev-caas"],
                        env=self.env, text=True, capture_output=True, timeout=15,
                    )
                    self.assertEqual(result.returncode == 0, failure == "0", result.stderr)
                    archive = [line.removeprefix("archive ") for line in self.commands()
                               if line.startswith("archive ")][-1]
                    self.assertFalse(Path(archive).exists(), "temporary archive leaked")
                    archives.append(archive)
        self.assertEqual(len(set(archives)), len(archives))

    def test_image_load_reports_authentication_failure_before_saving(self):
        self.env["MOCK_AUTH_DENIED"] = "1"
        result = self.run_image_load_target("kind-load-image", "dev-full", "podman")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("sudo: authentication failed", result.stderr)
        self.assertIn("Could not check Kind cluster", result.stderr)
        self.assertNotIn("podman user save test/operator:latest", self.commands())
        self.assertFalse(any(" load image-archive " in cmd for cmd in self.commands()))

    def test_image_load_stops_when_cluster_is_absent(self):
        self.env["MOCK_KIND_NODES"] = ""
        result = self.run_image_load_target("kind-load-image", "dev-full", "podman")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("does not exist", result.stderr)
        self.assertNotIn("podman user save test/operator:latest", self.commands())
        self.assertFalse(any(" load image-archive " in cmd for cmd in self.commands()))

    def test_image_load_honors_explicit_kind_provider(self):
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.assert_success(self.run_image_load_target("kind-load-image", "dev", "podman"))
        self.assertIn("podman user save test/operator:latest", self.commands())
        self.assertTrue(any(cmd.startswith("kind 0 load image-archive ") for cmd in self.commands()))
        self.assertFalse(any(cmd.startswith("sudo ") for cmd in self.commands()))

    def test_devfull_arm64_preflight_requires_uv(self):
        """Fail before setup when the ARM64 image build lacks uv."""
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.env["KIND_REQUIRE_UV"] = "true"
        self.env["MOCK_OS"] = "Darwin"
        for tool in ("curl", "openssl", "python3"):
            self.write_command(tool, "exit 0")
        (self.bin / "dirname").symlink_to(shutil.which("dirname"))
        self.env["PATH"] = str(self.bin)
        result = subprocess.run(
            ["/bin/bash", str(RUNTIME), "check"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Missing required tools: uv", result.stderr)
        self.assertFalse(any(line.startswith("docker info") for line in self.commands()))

    def test_installer_ui_load_propagates_the_selected_profile(self):
        result = subprocess.run(
            ["make", "--no-print-directory", "-n", "-C", str(INSTALLER), "kind-load-images", "PLATFORM=kind", "PROFILE=dev-full", "NS=osac"],
            env=self.env, text=True, capture_output=True, timeout=15,
        )
        self.assert_success(result)
        self.assertIn('KIND_PROFILE=dev-full KIND_OSAC_NAMESPACE=osac', result.stdout)
        metering_load = result.stdout.find(
            'kind-load-image.sh" "ghcr.io/osac-project/metering-service:latest"'
        )
        ui_load = result.stdout.find('kind-load-image.sh" "ghcr.io/osac-project/osac-ui:latest"')
        self.assertGreaterEqual(metering_load, 0, result.stdout)
        self.assertGreater(ui_load, metering_load, result.stdout)

    def test_arm64_devfull_install_builds_and_loads_all_images_before_osac(self):
        """Check the Apple Silicon install builds and loads all local images first."""
        result = subprocess.run(
            [
                "make", "--no-print-directory", "-n", "-C", str(INSTALLER), "install",
                "PLATFORM=kind", "PROFILE=dev-full", "NS=osac",
                "CONTAINER_TOOL=docker", "KIND_EXPERIMENTAL_PROVIDER=docker",
                "HOST_IS_MAC_ARM=true",
            ],
            env=self.env, text=True, capture_output=True, timeout=30,
        )
        self.assert_success(result)

        output = result.stdout
        builds = [
            "image-build IMG=ghcr.io/osac-project/fulfillment-service:latest",
            "image-build IMG=ghcr.io/osac-project/osac-operator:latest",
            "image-build IMG=ghcr.io/osac-project/metering-service:latest",
            "execution-environment-build IMG=ghcr.io/osac-project/osac-aap:latest",
            "build -f ../osac-ui/Containerfile -t ghcr.io/osac-project/osac-ui:latest ..",
        ]
        build_positions = [output.find(command) for command in builds]
        self.assertTrue(all(position >= 0 for position in build_positions), output)
        osac_install = output.find("helm upgrade --install osac ")
        devstack_install = output.find("helm upgrade --install osac-devstack ")
        self.assertGreater(osac_install, max(build_positions), output)
        self.assertGreater(devstack_install, osac_install, output)
        fedora_prepare = "bash scripts/dev-full/build-fedora-image.sh "
        self.assertEqual(output.count(fedora_prepare), 1, output)
        self.assertGreater(output.find(fedora_prepare), osac_install, output)
        self.assertLess(output.find(fedora_prepare), devstack_install, output)
        self.assertIn("kind-build-load-images", output)
        self.assertIn("KIND_REQUIRE_UV=true", output)
        self.assertNotIn("container save quay.io/openshift/origin-cli:4.19", output)
        preflight = output.find("scripts/dev-full/kind-runtime.sh check")
        cluster_create = output.find("scripts/dev-full/kind-runtime.sh create-cluster")
        preflight_line = next(
            (line for line in output.splitlines() if "scripts/dev-full/kind-runtime.sh check" in line),
            "",
        )
        self.assertGreaterEqual(preflight, 0, output)
        self.assertIn("KIND_REQUIRE_UV=true", preflight_line)
        self.assertGreater(cluster_create, preflight, output)
        aap_cli_image = output.find(
            "build-arm64-cli-image.sh osac-dev quay.io/openshift/origin-cli:4.19 4.19.0"
        )
        aap_build = output.find(
            "execution-environment-build IMG=ghcr.io/osac-project/osac-aap:latest"
        )
        self.assertGreaterEqual(aap_cli_image, 0, output)
        self.assertGreater(aap_build, aap_cli_image, output)
        self.assertIn(
            'kind-load-image.sh" "ghcr.io/osac-project/metering-service:latest"',
            output,
        )
        self.assertIn(
            'kind-load-image.sh" "ghcr.io/osac-project/osac-ui:latest"',
            output,
        )
        for image in (
            "kind-load-image IMG=ghcr.io/osac-project/fulfillment-service:latest",
            "kind-load-image IMG=ghcr.io/osac-project/osac-operator:latest",
            "kind-load-image IMG=ghcr.io/osac-project/osac-aap:latest",
        ):
            self.assertIn(image, output)

        mixed_runtime_result = subprocess.run(
            [
                "make", "--no-print-directory", "-n", "-C", str(INSTALLER), "install",
                "PLATFORM=kind", "PROFILE=dev-full", "NS=osac",
                "CONTAINER_TOOL=docker", "KIND_EXPERIMENTAL_PROVIDER=podman",
                "HOST_IS_MAC_ARM=true",
            ],
            env=self.env, text=True, capture_output=True, timeout=30,
        )
        self.assert_success(mixed_runtime_result)
        mixed_output = mixed_runtime_result.stdout
        self.assertEqual(mixed_output.count(fedora_prepare), 1, mixed_output)
        copy_out = mixed_output.find("container save quay.io/openshift/origin-cli:4.19")
        copy_in = mixed_output.find("docker load -i")
        mixed_aap_build = mixed_output.find(
            "execution-environment-build IMG=ghcr.io/osac-project/osac-aap:latest"
        )
        self.assertGreaterEqual(copy_out, 0, mixed_output)
        self.assertGreater(copy_in, copy_out, mixed_output)
        self.assertGreater(mixed_aap_build, copy_in, mixed_output)

        linux_result = subprocess.run(
            [
                "make", "--no-print-directory", "-n", "-C", str(INSTALLER), "install",
                "PLATFORM=kind", "PROFILE=dev-full", "NS=osac",
                "CONTAINER_TOOL=docker", "HOST_IS_MAC_ARM=false",
            ],
            env=self.env, text=True, capture_output=True, timeout=30,
        )
        self.assert_success(linux_result)
        self.assertNotIn("kind-build-load-images", linux_result.stdout)
        self.assertNotIn("metering-service:latest", linux_result.stdout)
        self.assertNotIn("origin-cli:4.19", linux_result.stdout)

    def _run_inotify(self):
        """Run the shared helper with only stubbed host commands."""
        return self.run_shell(
            'source "${SCRIPT_DIR}/../lib.sh"; ensure_inotify_instances')

    def _run_inotify_make(self, provider):
        """Exercise provider transport through the real Make recipe."""
        return subprocess.run(
            ["make", "--no-print-directory", "-C", str(INSTALLER),
             "ensure-inotify", f"KIND_EXPERIMENTAL_PROVIDER={provider}"],
            env=self.env, text=True, capture_output=True, timeout=15)

    def test_inotify_make_provider_is_data(self):
        """Reject shell metacharacters without executing provider contents."""
        target = self.directory / "max_user_instances"
        target.write_text("1024\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(target)
        marker = self.directory / "injected-marker"
        for provider in (f'docker"; printf injected > {marker}; #',
                         f'podman$$(printf injected > {marker})',
                         "unknown", "docker podman"):
            with self.subTest(provider=provider):
                marker.unlink(missing_ok=True)
                result = self._run_inotify_make(provider)
                self.assertFalse(marker.exists(), "provider was executed as shell source")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("unsupported inotify provider", result.stderr)
                self.assertEqual(target.read_text(), "1024\n")

    def test_inotify_podman_effective_transport(self):
        """Saved remote targets matter only in effective API remote mode."""
        target = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(target)
        self.env["MOCK_UID"] = "0"
        cases = (("false", "ssh://sentinel@remote.invalid/socket", True),
                 ("true", "ssh://sentinel@remote.invalid/socket", False),
                 ("true", "tcp://sentinel.invalid:1234", False),
                 ("true", "unix:///run/podman/podman.sock", True),
                 ("true", "", False),
                 ("true", "unknown://sentinel", False),
                 ("true", "unix:///run/podman.sock\nssh://sentinel", False),
                 ("", "unix:///run/podman/podman.sock", False),
                 ("unknown", "unix:///run/podman/podman.sock", False))
        for mode, uri, allowed in cases:
            for value in ("128", "1024"):
                with self.subTest(mode=mode, uri=uri, value=value):
                    self.log.unlink(missing_ok=True)
                    target.write_text(value + "\n")
                    self.env.update(MOCK_PODMAN_REMOTE=mode, MOCK_PODMAN_URI=uri)
                    result = self._run_inotify_make("podman")
                    self.assertEqual(result.returncode == 0, allowed, result.stderr)
                    self.assertNotIn("sentinel", result.stdout + result.stderr)
                    self.assertNotIn("docker context show", self.commands())
                    if not allowed:
                        self.assertEqual(target.read_text().strip(), value)
                        self.assertFalse(any(command.startswith(("sysctl ", "sudo "))
                                             for command in self.commands()))
                    if mode == "false":
                        self.assertFalse(any("system connection list" in command
                                             for command in self.commands()))

    def test_inotify_podman_metadata_failure_and_host_override(self):
        """Fail closed on unsupported metadata while honoring explicit Unix hosts."""
        target = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(target)
        self.env.update(MOCK_UID="0", MOCK_PODMAN_REMOTE="true",
                        MOCK_PODMAN_URI="ssh://sentinel@remote.invalid/socket")
        for failure in ("1", "2"):
            with self.subTest(failure=failure):
                self.log.unlink(missing_ok=True)
                target.write_text("1024\n")
                self.env["MOCK_PODMAN_METADATA_FAILURE"] = failure
                result = self._run_inotify()
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("sentinel", result.stdout + result.stderr)
                self.assertFalse(any(command.startswith(("sysctl ", "sudo "))
                                     for command in self.commands()))
        self.env["MOCK_PODMAN_METADATA_FAILURE"] = "0"
        self.env["CONTAINER_HOST"] = "unix:///run/podman/podman.sock"
        target.write_text("128\n")
        self.assert_success(self._run_inotify())
        self.assertEqual(target.read_text().strip(), "512")

    def test_inotify_docker_does_not_query_podman(self):
        """An unselected Podman runtime cannot block a local Docker target."""
        target = self.directory / "max_user_instances"
        target.write_text("128\n")
        self.env.update(_INOTIFY_INSTANCES_FILE=str(target), MOCK_UID="0",
                        MOCK_PODMAN_METADATA_FAILURE="1")
        self.assert_success(self._run_inotify_make("docker"))
        self.assertFalse(any(command.startswith("podman ") for command in self.commands()))

    def test_inotify_write_errors_are_sanitized(self):
        """Categorize failures without disclosing arbitrary privileged stderr."""
        target = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(target)
        cases = (("sysctl: sentinel-host.invalid /sentinel/path sentinel-token Read-only file system", "read-only filesystem"),
                 ("sysctl: sentinel-host.invalid Invalid argument", "invalid argument"),
                 ("sysctl: permission denied /sentinel/path", "permission denied"),
                 ("sysctl: sentinel-token unrecognized failure", "write command failed"))
        for uid in ("0", "1000"):
            for diagnostic, category in cases:
                with self.subTest(uid=uid, category=category):
                    target.write_text("128\n")
                    self.env.update(MOCK_UID=uid, MOCK_NOPASSWD="1",
                                    MOCK_SYSCTL_FAILURE="1", MOCK_SYSCTL_ERROR=diagnostic)
                    result = self._run_inotify()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(category, result.stderr)
                    self.assertNotIn("sentinel", result.stderr + result.stdout)
                    self.assertNotIn("passwordless sudo", result.stderr)
                    self.assertEqual(result.stdout, "")
        self.env.update(MOCK_UID="1000", MOCK_NOPASSWD="0", MOCK_SYSCTL_FAILURE="0")
        for diagnostic, category in (
                ("sudo: unable to resolve host sentinel-host.invalid\nsudo: a password is required", "passwordless sudo"),
                ("sudo: unable to initialize policy plugin /sentinel/path", "sudo policy plugin failure"),
                ("sudo: sentinel-token is not allowed to execute command", "authorization denied")):
            with self.subTest(category=category):
                target.write_text("128\n")
                self.env["MOCK_SUDO_ERROR"] = diagnostic
                result = self._run_inotify()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(category, result.stderr)
                self.assertNotIn("sentinel", result.stderr + result.stdout)
                self.assertEqual(result.stdout, "")

    def test_inotify_sufficient_values_skip_write(self):
        """Values >= 512 are preserved with no sysctl or elevation."""
        for value in ("512", "1024", "65536"):
            with self.subTest(value=value):
                self.log.unlink(missing_ok=True)
                inotify = self.directory / "max_user_instances"
                inotify.write_text(f"{value}\n")
                self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
                self.assert_success(self._run_inotify())
                self.assertEqual(inotify.read_text().strip(), value)
                cmds = self.commands()
                self.assertFalse(
                    any("sysctl" in command for command in cmds))
                self.assertFalse(
                    any(command.startswith("sudo ") for command in cmds))

    def test_inotify_low_as_root_raises_to_floor(self):
        """Root user: direct sysctl -w, no sudo, verifies."""
        for initial in ("128", "0"):
            with self.subTest(initial=initial):
                self.log.unlink(missing_ok=True)
                inotify = self.directory / "max_user_instances"
                inotify.write_text(f"{initial}\n")
                self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
                self.env["MOCK_UID"] = "0"
                self.assert_success(self._run_inotify())
                self.assertEqual(
                    inotify.read_text().strip(), "512")
                cmds = self.commands()
                self.assertIn(
                    "sysctl -w fs.inotify.max_user_instances=512",
                    cmds)
                self.assertFalse(
                    any(command.startswith("sudo ") for command in cmds))
        self.env["MOCK_UID"] = "1000"

    def test_inotify_low_nonroot_uses_passwordless_sudo(self):
        """Non-root: sudo -n sysctl write."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_NOPASSWD"] = "1"
        self.assert_success(self._run_inotify())
        self.assertEqual(inotify.read_text().strip(), "512")
        self.assertIn(
            "sudo -n sysctl -w fs.inotify.max_user_instances=512",
            self.commands())
        self.env["MOCK_NOPASSWD"] = "0"

    def test_inotify_writes_only_target_key(self):
        """Exactly one sysctl call with the one expected key."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_UID"] = "0"
        self.assert_success(self._run_inotify())
        sysctl_cmds = [
            command for command in self.commands() if command.startswith("sysctl ")]
        self.assertEqual(len(sysctl_cmds), 1)
        self.assertEqual(
            sysctl_cmds[0],
            "sysctl -w fs.inotify.max_user_instances=512")
        self.env["MOCK_UID"] = "1000"

    def test_inotify_missing_proc_file_errors(self):
        """Missing instances file returns error."""
        absent = self.directory / "absent" / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(absent)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("not found", result.stderr)

    def test_inotify_invalid_value_errors(self):
        """Non-numeric value returns error."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("garbage\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("could not read a numeric value", result.stderr)

    def test_inotify_sysctl_write_failure_errors(self):
        """sysctl write failure stops with error."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_UID"] = "0"
        self.env["MOCK_SYSCTL_FAILURE"] = "1"
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("failed", result.stderr)
        self.assertEqual(inotify.read_text().strip(), "128")
        self.env["MOCK_UID"] = "1000"
        self.env["MOCK_SYSCTL_FAILURE"] = "0"

    def test_inotify_verify_still_low_after_write_errors(self):
        """Write succeeds but re-read still low returns error."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_UID"] = "0"
        self.env["MOCK_SYSCTL_NOOP"] = "1"
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("after write", result.stderr)
        self.env["MOCK_UID"] = "1000"
        self.env["MOCK_SYSCTL_NOOP"] = "0"

    def test_inotify_non_linux_fails_with_guidance(self):
        """Non-Linux host fails with actionable guidance."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_OS"] = "Darwin"
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("native Linux", result.stderr)
        self.assertIn("512", result.stderr)
        self.assertEqual(inotify.read_text().strip(), "128")
        self.assertFalse(
            any("sysctl" in command for command in self.commands()))
        self.env["MOCK_OS"] = "Linux"

    def test_inotify_remote_container_host_fails_closed(self):
        """Remote CONTAINER_HOST/DOCKER_HOST: no sysctl, no
        endpoint value in stderr."""
        inotify = self.directory / "max_user_instances"
        for var, url in (
            ("CONTAINER_HOST", "ssh://sentinel-user@sentinel-host"),
            ("CONTAINER_HOST", "tcp://192.0.2.1:2375"),
            ("DOCKER_HOST", "tcp://sentinel-dock:2376"),
        ):
            for val in ("128", "1024"):
                with self.subTest(var=var, url=url, val=val):
                    self.log.unlink(missing_ok=True)
                    inotify.write_text(f"{val}\n")
                    self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
                    self.env[var] = url
                    result = self._run_inotify()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("remote", result.stderr)
                    self.assertNotIn("sentinel", result.stderr)
                    self.assertEqual(
                        inotify.read_text().strip(), val)
                    self.assertFalse(any(
                        "sysctl" in command for command in self.commands()))
                    self.assertFalse(any(
                        command.startswith("sudo ") for command in
                        self.commands()))
                    del self.env[var]

    def test_inotify_mixed_endpoints_remote_detected(self):
        """Local unix in one var must not mask remote in the other."""
        inotify = self.directory / "max_user_instances"
        cases = (
            {"CONTAINER_HOST": "unix:///run/podman.sock",
             "DOCKER_HOST": "tcp://example.invalid:2376"},
            {"CONTAINER_HOST": "ssh://sentinel@remote.invalid",
             "DOCKER_HOST": "unix:///var/run/docker.sock"},
        )
        for env_set in cases:
            for val in ("128", "1024"):
                with self.subTest(env=env_set, val=val):
                    self.log.unlink(missing_ok=True)
                    inotify.write_text(f"{val}\n")
                    self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
                    for variable, value in env_set.items():
                        self.env[variable] = value
                    result = self._run_inotify()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("remote", result.stderr)
                    self.assertNotIn("sentinel", result.stderr)
                    self.assertEqual(
                        inotify.read_text().strip(), val)
                    self.assertFalse(any(
                        "sysctl" in command for command in self.commands()))
                    for variable in env_set:
                        del self.env[variable]

    def test_inotify_local_unix_socket_proceeds(self):
        """CONTAINER_HOST=unix://... is local, guard proceeds."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_UID"] = "0"
        self.env["CONTAINER_HOST"] = "unix:///run/podman.sock"
        self.assert_success(self._run_inotify())
        self.assertEqual(inotify.read_text().strip(), "512")
        del self.env["CONTAINER_HOST"]
        self.env["MOCK_UID"] = "1000"

    def test_inotify_named_connection_fails_closed(self):
        """Named Podman connection / Docker context: error,
        no connection/context name in stderr."""
        inotify = self.directory / "max_user_instances"
        for var in ("CONTAINER_CONNECTION", "DOCKER_CONTEXT"):
            with self.subTest(var=var):
                self.log.unlink(missing_ok=True)
                inotify.write_text("128\n")
                self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
                self.env[var] = "sentinel-ctx-name"
                result = self._run_inotify()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("engine host", result.stderr)
                self.assertNotIn("sentinel", result.stderr)
                self.assertEqual(
                    inotify.read_text().strip(), "128")
                self.assertFalse(any(
                    "sysctl" in command for command in self.commands()))
                del self.env[var]

    def test_inotify_sudo_not_authorized_errors(self):
        """Non-root without passwordless sudo fails actionably."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("passwordless sudo", result.stderr)
        self.assertIn("passwordless sudo required", result.stderr)
        self.assertEqual(inotify.read_text().strip(), "128")

    def test_inotify_baseline_install_infra_unchanged(self):
        """Existing install-infra flow does not touch inotify."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.assert_success(self.run_direct_infra())
        self.assertEqual(inotify.read_text().strip(), "128")
        self.assertFalse(
            any("sysctl" in command for command in self.commands()))

    def test_inotify_ensure_make_target(self):
        """make ensure-inotify invokes the guard."""
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_UID"] = "0"
        result = subprocess.run(
            ["/usr/bin/make", "--no-print-directory",
             "-C", str(INSTALLER), "ensure-inotify"],
            env=self.env, text=True, capture_output=True,
            timeout=15)
        self.assert_success(result)
        self.assertEqual(inotify.read_text().strip(), "512")
        self.assertIn(
            "sysctl -w fs.inotify.max_user_instances=512",
            self.commands())
        self.env["MOCK_UID"] = "1000"

    def test_inotify_persisted_docker_context_refused(self):
        """Refuse non-default Docker contexts before any limit success."""
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.env["MOCK_DOCKER_CONTEXT"] = "sentinel-private-context"
        self.env["MOCK_UID"] = "0"
        inotify = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        for value in ("128", "1024"):
            with self.subTest(value=value):
                self.log.unlink(missing_ok=True)
                inotify.write_text(f"{value}\n")
                result = self._run_inotify()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Docker context", result.stderr)
                self.assertNotIn("sentinel", result.stderr + result.stdout)
                self.assertEqual(inotify.read_text().strip(), value)
                self.assertFalse(any("sysctl" in cmd or cmd.startswith("sudo ")
                                     for cmd in self.commands()))

    def test_inotify_docker_default_and_host_override(self):
        """Allow default Docker and its explicit local Unix-host override."""
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.env["MOCK_UID"] = "0"
        inotify = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        for host in ("", "unix:///var/run/docker.sock"):
            with self.subTest(host=host):
                self.log.unlink(missing_ok=True)
                self.env["DOCKER_HOST"] = host
                self.env["MOCK_DOCKER_CONTEXT"] = (
                    "sentinel-private-context" if host else "default")
                inotify.write_text("128\n")
                result = self._run_inotify()
                self.assert_success(result)
                self.assertEqual(result.stdout, "")
                self.assertIn("docker context show", self.commands())
                self.assertEqual(inotify.read_text().strip(), "512")

    def test_inotify_podman_ignores_persisted_docker_context(self):
        """An unselected Docker context cannot prevent local Podman setup."""
        self.env["MOCK_DOCKER_CONTEXT"] = "sentinel-private-context"
        self.env["MOCK_CONTEXT_FAILURE"] = "1"
        self.env["MOCK_UID"] = "0"
        inotify = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        for provider in ("podman", ""):
            with self.subTest(provider=provider):
                self.log.unlink(missing_ok=True)
                self.env["KIND_EXPERIMENTAL_PROVIDER"] = provider
                inotify.write_text("128\n")
                self.assert_success(self._run_inotify())
                self.assertNotIn("docker context show", self.commands())
                self.assertEqual(inotify.read_text().strip(), "512")

    def test_inotify_docker_context_probe_fails_closed(self):
        """Failed context discovery never falls through to a local write."""
        self.env["KIND_EXPERIMENTAL_PROVIDER"] = "docker"
        self.env["MOCK_CONTEXT_FAILURE"] = "1"
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Docker context", result.stderr)
        self.assertNotIn("sentinel", result.stderr + result.stdout)
        self.assertFalse(any("sysctl" in cmd or cmd.startswith("sudo ")
                             for cmd in self.commands()))

    def test_inotify_auto_detects_docker_without_podman(self):
        """Use Docker context checks when Podman-first discovery falls back."""
        (self.bin / "podman").unlink()
        for name in ("bash", "dirname", "cat"):
            (self.bin / name).symlink_to(shutil.which(name))
        self.env["PATH"] = str(self.bin)
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        self.env["MOCK_DOCKER_CONTEXT"] = "sentinel-private-context"
        self.env["MOCK_UID"] = "0"
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Docker context", result.stderr)
        self.assertNotIn("sentinel", result.stderr + result.stdout)
        self.assertEqual(inotify.read_text().strip(), "128")

    def test_inotify_make_explicit_provider_checks_context(self):
        """Honor the Make provider override rather than installed binaries."""
        self.env["MOCK_DOCKER_CONTEXT"] = "sentinel-private-context"
        self.env["MOCK_UID"] = "0"
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env.pop("KIND_EXPERIMENTAL_PROVIDER")
        result = subprocess.run(
            ["make", "--no-print-directory", "-C", str(INSTALLER),
             "ensure-inotify", "KIND_EXPERIMENTAL_PROVIDER=docker"],
            env=self.env, text=True, capture_output=True, timeout=15)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Docker context", result.stderr)
        self.assertNotIn("sentinel", result.stderr + result.stdout)
        self.assertEqual(inotify.read_text().strip(), "128")

    def test_inotify_write_diagnostics_do_not_blame_sudo(self):
        """Sanitize sysctl failures without suggesting unrelated sudo policy."""
        inotify = self.directory / "max_user_instances"
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        self.env["MOCK_SYSCTL_FAILURE"] = "1"
        self.env["MOCK_NOPASSWD"] = "1"
        for uid in ("0", "1000"):
            for diagnostic, category in (
                    ("sysctl: setting key: Read-only file system", "read-only filesystem"),
                    ("sysctl: setting key: Invalid argument", "invalid argument"),
                    ("sysctl: permission denied on key", "permission denied")):
                with self.subTest(uid=uid, diagnostic=diagnostic):
                    self.env["MOCK_UID"] = uid
                    self.env["MOCK_SYSCTL_ERROR"] = diagnostic
                    inotify.write_text("128\n")
                    result = self._run_inotify()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(category, result.stderr)
                    self.assertNotIn(diagnostic, result.stderr)
                    self.assertNotIn("passwordless sudo", result.stderr)
                    self.assertEqual(result.stdout, "")
                    self.assertEqual(inotify.read_text().strip(), "128")

    def test_inotify_sudo_non_auth_failure_has_no_auth_hint(self):
        """Report a safe plugin-failure category, not an authorization hint."""
        self.env["MOCK_SUDO_ERROR"] = "sudo: unable to initialize policy plugin"
        inotify = self.directory / "max_user_instances"
        inotify.write_text("128\n")
        self.env["_INOTIFY_INSTANCES_FILE"] = str(inotify)
        result = self._run_inotify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("sudo policy plugin failure", result.stderr)
        self.assertNotIn(self.env["MOCK_SUDO_ERROR"], result.stderr)
        self.assertNotIn("passwordless sudo", result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual(inotify.read_text().strip(), "128")
        self.assertFalse(any(cmd.startswith("sysctl ") for cmd in self.commands()))


if __name__ == "__main__":
    unittest.main(verbosity=2)
