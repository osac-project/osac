r"""Exercise the companion CaaS workflow with offline guest and runner fixtures.

Run from the OSAC repository root with the companion change checked out:

    OSAC_TEST_INFRA_DIR=/path/to/osac-test-infra \
        uv run pytest -o addopts= -n 0 tests/workflow_policy/test_caas_lvms_disk.py
"""

import json
import os
import shutil
import stat
import subprocess
from collections.abc import Callable
from pathlib import Path
from types import SimpleNamespace
from typing import Any
from unittest.mock import Mock, patch

import pytest
import yaml

ROLE = b"osac-lvms-data"
BY_ID = "/dev/disk/by-id/"
DEFAULT_FLAVOR = "sno-4-22"
DEFAULT_IMAGE = f"quay.io/osac-project/cluster-flavors:{DEFAULT_FLAVOR}"
SCRIPTS = Path(".github/scripts")
PREFLIGHT = SCRIPTS / "caas-lvms-preflight.sh"
PROBE = SCRIPTS / "caas-lvms-guest-probe.py"
Steps = dict[str, dict[str, Any]]
Runner = tuple[Callable[[str, str], None], Callable[..., subprocess.CompletedProcess[str]]]


@pytest.fixture
def companion() -> Path:
    directory = os.environ.get("OSAC_TEST_INFRA_DIR")
    if not directory:
        pytest.skip("Set OSAC_TEST_INFRA_DIR to the osac-test-infra checkout")
    return Path(directory)


@pytest.fixture
def workflow(companion: Path) -> Steps:
    path = companion / ".github/workflows/e2e-caas-full-install.yml"
    job = yaml.safe_load(path.read_text())["jobs"]["e2e"]
    steps = {step.get("id", step.get("name")): step for step in job["steps"]}
    if "lvms-disk" not in steps:
        pytest.fail("Check out the companion CaaS LVMS workflow or merge its staged change first")
    return steps


def test_preflight_helpers_use_the_executing_workflow_revision(workflow: Steps) -> None:
    checkout = workflow["Checkout management LVMS helpers"]
    assert checkout["uses"] == workflow["Checkout repository"]["uses"]
    assert checkout["with"] == {
        "repository": "${{ job.workflow_repository }}",
        "ref": "${{ job.workflow_sha }}",
        "path": "${{ steps.boot.outputs.lvms-helpers-dir }}",
        "persist-credentials": False,
        "sparse-checkout-cone-mode": False,
        "sparse-checkout": f"/{PREFLIGHT}\n/{PROBE}\n",
    }
    assert checkout["if"] == (
        "steps.boot.outputs.lvms-by-id == 'true' && steps.boot.outputs.lvms-helpers-dir != '' && "
        "job.workflow_repository != '' && job.workflow_sha != ''"
    )
    preflight = workflow["lvms-disk"]
    assert preflight["if"] == "steps.boot.outputs.lvms-by-id == 'true'"
    assert preflight["env"]["LVMS_HELPERS_DIR"] == checkout["with"]["path"]
    order = list(workflow)
    assert order.index("boot") < order.index("Checkout management LVMS helpers") < order.index("lvms-disk")
    assert order.index("lvms-disk") < order.index("install-infra")


@pytest.mark.parametrize(
    ("toggle", "flavor", "image", "has_flag", "expected"),
    [
        ("", DEFAULT_FLAVOR, DEFAULT_IMAGE, "no", "false"),
        ("true", DEFAULT_FLAVOR, DEFAULT_IMAGE, "yes", "true"),
        ("true", "another-flavor", DEFAULT_IMAGE, "yes", "false"),
        ("true", DEFAULT_FLAVOR, DEFAULT_IMAGE.upper(), "yes", "false"),
        ("true", DEFAULT_FLAVOR, "example.test/other:tag", "yes", "false"),
        ("true", DEFAULT_FLAVOR, DEFAULT_IMAGE, "no", "fail"),
    ],
)
def test_boot_opt_in_only_for_known_flavor(
    workflow: Steps, runner: Runner, tmp_path: Path, toggle: str, flavor: str, image: str, has_flag: str, expected: str
) -> None:
    add_tool, run = runner
    add_tool(
        "python3",
        '[[ "$*" == "/usr/local/bin/cluster-tool boot --help" ]]\n'
        'if [[ "$HAS_FLAG" == yes ]]; then echo "--lvms-data-disk FILENAME"; fi\n',
    )
    add_tool(
        "sudo",
        """
        case "$1" in
            python3) printf '%s\n' "$@" > "$RUN_LOG";;
            cp) touch "$3";;
            chown) :;;
            *) exit 2;;
        esac
    """,
    )
    result = run(
        workflow["boot"],
        CAAS_LVMS_BY_ID=toggle,
        FLAVOR_NAME=flavor,
        FLAVOR_IMAGE=image,
        CLONE_NAME="sno",
        FLAVOR_LOCK=str(tmp_path / "lock"),
        HAS_FLAG=has_flag,
    )
    if expected == "fail":
        assert result.returncode != 0
        assert "requires the released cluster-tool" in result.stdout
        assert not (tmp_path / "commands").exists()
        return
    assert result.returncode == 0, result.stderr
    outputs = dict(line.split("=", 1) for line in (tmp_path / "output").read_text().splitlines())
    assert outputs.pop("lvms-by-id") == expected
    if expected == "true":
        helpers_dir = outputs.pop("lvms-helpers-dir")
        assert helpers_dir.startswith(".caas-lvms-workflow.")
        assert Path(helpers_dir).name == helpers_dir
        assert (tmp_path / helpers_dir).is_dir()
        assert not list((tmp_path / helpers_dir).iterdir())
    assert not outputs
    call = (tmp_path / "commands").read_text().splitlines()
    assert call == [
        "python3",
        "/usr/local/bin/cluster-tool",
        "boot",
        "--flavor",
        flavor,
        "--name",
        "sno",
        "--pull-secret",
        str(tmp_path / "pull-secret.json"),
        *(["--lvms-data-disk", "disk-1.qcow2"] if expected == "true" else []),
    ]


def block(name: str, number: str, kind: str = "disk") -> dict[str, Any]:
    return {"name": name, "kname": name, "type": kind, "maj:min": number, "ro": False, "mountpoints": []}


@pytest.mark.parametrize(
    ("data_letter", "link_name", "problem", "error"),
    [
        ("b", "scsi-0QEMU_QEMU_HARDDISK_osac-lvms-data", None, None),
        ("a", "wwn-0x0123456789", None, None),
        ("b", "scsi-data", "missing", "found 0"),
        ("b", "scsi-data", "wrong", "found 0"),
        ("b", "scsi-data", "duplicate", "found 2"),
        ("b", "scsi-data", "boot", "backs /boot"),
        ("b", "scsi-data", "root", "backs /sysroot"),
        ("b", "scsi-data", "root-unknown", "cannot identify the disk backing /sysroot"),
        ("b", "scsi-data", "mounted", "read-only or in use"),
        ("b", "scsi-data", "partitioned", "read-only or in use"),
        ("b", "scsi-data", "holder", "read-only or in use"),
        ("b", "scsi-data", "read-only", "read-only or in use"),
        ("b", "scsi-data", "signature", "existing signatures"),
        ("b", "scsi-data", "no-link", "no usable whole-disk by-id symlink"),
        ("b", "scsi-data", "stale-link", "no usable whole-disk by-id symlink"),
        ("b", "scsi-data", "partition-link", "no usable whole-disk by-id symlink"),
        ("b", "scsi-data", "wrong-target", "no usable whole-disk by-id symlink"),
        ("b", "scsi-data", "not-block", "no usable whole-disk by-id symlink"),
        ("b", "scsi-data", "replaced-device", "no usable whole-disk by-id symlink"),
    ],
)
def test_guest_preflight(
    companion: Path,
    capsys: pytest.CaptureFixture[str],
    data_letter: str,
    link_name: str,
    problem: str | None,
    error: str | None,
) -> None:
    probe_path = companion / PROBE
    probe = compile(probe_path.read_text(), str(probe_path), "exec")
    data = f"/dev/sd{data_letter}"
    boot = "/dev/sda" if data_letter == "b" else "/dev/sdb"
    data_num, boot_num = ("8:16", "8:0") if data_letter == "b" else ("8:0", "8:16")
    boot_minor = int(boot_num.split(":")[1])
    boot_partition = block(f"{boot}1", f"8:{boot_minor + 1}", "part")
    root_partition = block(f"{boot}4", f"8:{boot_minor + 4}", "part")
    data_disk = block(data, data_num)
    boot_disk = block(boot, boot_num)
    boot_disk["children"] = [boot_partition, root_partition]
    serials = {data: ROLE, boot: b"boot"}
    if problem == "missing":
        del serials[data]
    if problem == "wrong":
        serials[data] = ROLE + b"-other"
    if problem in {"boot", "duplicate"}:
        serials[boot] = ROLE
        if problem == "boot":
            del serials[data]
    if problem == "mounted":
        data_disk["mountpoints"] = ["/mnt/data"]
    if problem == "partitioned":
        data_disk["children"] = [block(f"{data}1", "8:17", "part")]
    if problem == "read-only":
        data_disk["ro"] = True

    link = BY_ID + link_name
    mount_sources = {"/boot": boot_partition["maj:min"], "/sysroot": root_partition["maj:min"]}
    if problem in {"root", "root-unknown"}:
        mount_sources["/sysroot"] = data_num if problem == "root" else "0:99"

    def check_output(args: tuple[str, ...], *, text: bool) -> str:
        assert text
        command = args[0]
        if command == "lsblk":
            disks = sorted((data_disk, boot_disk), key=lambda disk: disk["name"])
            return json.dumps({"blockdevices": disks})
        if command == "findmnt":
            return mount_sources[args[-1]]
        if command == "wipefs":
            assert args[1:] == ("--no-act", "--json", "--output", "TYPE", "--", data)
            return json.dumps({"signatures": [{"type": "LVM2_member"}] if problem == "signature" else []})
        if command == "udevadm":
            assert args[1:] == ("info", "--query=symlink", "--root", "--name", data)
            return "/dev/disk/by-path/pci-fixture" if problem == "no-link" else link
        pytest.fail(f"Unexpected guest command {args}")

    handles = {}
    for disk_path in (data, boot):
        sysfs = Path("/sys/class/block") / Path(disk_path).name
        vpd = handles[str(sysfs / "device/vpd_pg80")] = Mock()
        if disk_path in serials:
            serial = serials[disk_path]
            vpd.read_bytes.return_value = bytes((0, 0x80, 0, len(serial))) + serial
        else:
            vpd.read_bytes.side_effect = FileNotFoundError
        holders = handles[str(sysfs / "holders")] = Mock()
        holders.iterdir.return_value = [Path("dm-0")] if disk_path == data and problem == "holder" else []

    target = {"partition-link": f"{data}1", "wrong-target": boot}.get(problem, data)
    link_handle = handles[link] = Mock()
    link_handle.is_symlink.return_value = True
    link_handle.resolve.return_value = Path(target)
    if problem == "stale-link":
        link_handle.resolve.side_effect = FileNotFoundError
    devnum = boot_num if problem == "replaced-device" else data_num
    link_handle.stat.return_value = SimpleNamespace(
        st_mode=stat.S_IFREG if problem == "not-block" else stat.S_IFBLK,
        st_rdev=os.makedev(*map(int, devnum.split(":"))),
    )

    with (
        patch.object(Path, "read_bytes", lambda p: handles[str(p)].read_bytes()),
        patch.object(Path, "iterdir", lambda p: iter(handles[str(p)].iterdir())),
        patch.object(Path, "is_symlink", lambda p: handles[str(p)].is_symlink()),
        patch.object(Path, "resolve", lambda p, strict: handles[str(p)].resolve(strict=strict)),
        patch.object(Path, "stat", lambda p: handles[str(p)].stat()),
        patch("subprocess.check_output", side_effect=check_output),
    ):
        if error:
            with pytest.raises(SystemExit, match=error):
                exec(probe, {"__name__": "__main__"})
        else:
            exec(probe, {"__name__": "__main__"})
    assert capsys.readouterr().out.strip() == ("" if error else link)


@pytest.fixture
def runner(tmp_path: Path) -> Runner:
    def add_tool(name: str, script: str) -> None:
        tool = tmp_path / name
        tool.write_text("#!/usr/bin/env bash\nset -euo pipefail\n" + script)
        tool.chmod(0o755)

    def run(step: dict[str, Any], **extra: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["bash", "-e", "-o", "pipefail", "-c", step["run"]],
            cwd=tmp_path,
            env={
                **os.environ,
                "PATH": f"{tmp_path}:{os.environ['PATH']}",
                "GITHUB_OUTPUT": str(tmp_path / "output"),
                "GITHUB_WORKSPACE": str(tmp_path),
                "RUNNER_TEMP": str(tmp_path),
                "INSTALLER_DIR": str(tmp_path),
                "INSTALLER_NAMESPACE": "osac-test",
                "RUN_LOG": str(tmp_path / "commands"),
                **extra,
            },
            capture_output=True,
            text=True,
            check=False,
        )

    return add_tool, run


@pytest.mark.parametrize(
    "probe_answer", ["valid", "failure", "unsafe", "two-nodes", "no-directory", "no-wrapper", "no-probe"]
)
def test_preflight_emits_only_verified_values(
    companion: Path, workflow: Steps, runner: Runner, tmp_path: Path, probe_answer: str
) -> None:
    add_tool, run = runner
    # Model the sparse workflow checkout alongside a caller's primary checkout.
    (tmp_path / SCRIPTS).mkdir(parents=True)
    (tmp_path / PREFLIGHT).write_text('echo "unexpected primary checkout wrapper" >&2\nexit 99\n')
    (tmp_path / PROBE).write_text('raise SystemExit("unexpected primary checkout probe")\n')
    helpers_dir = tmp_path / ".caas-lvms-workflow.fixture"
    (helpers_dir / SCRIPTS).mkdir(parents=True)
    for path, missing in [(PREFLIGHT, "no-wrapper"), (PROBE, "no-probe")]:
        if probe_answer != missing:
            shutil.copyfile(companion / path, helpers_dir / path)
    add_tool(
        "oc",
        """
        if [[ "$*" == 'get nodes -o json' ]]; then
            if [[ "$PROBE_ANSWER" == two-nodes ]]; then
                echo '{"items":[{"metadata":{"name":"sno"}},{"metadata":{"name":"other"}}]}'
            else
                echo '{"items":[{"metadata":{"name":"sno"}}]}'
            fi
            exit 0
        fi
        [[ "$#" == 10 ]]
        [[ "$1 $2 $3 $4 $5 $6 $7 $8 $9" == 'debug --quiet node/sno -t=false -- chroot /host python3 -c' ]]
        printf '%s' "${10}" > "$RUN_LOG"
        case "$PROBE_ANSWER" in
            valid) echo '/dev/disk/by-id/wwn-0x123';;
            unsafe) printf '/dev/disk/by-id/scsi-fixture\nextra output\n';;
            *) exit 1;;
        esac
    """,
    )
    result = run(
        workflow["lvms-disk"],
        PROBE_ANSWER=probe_answer,
        LVMS_HELPERS_DIR="" if probe_answer == "no-directory" else helpers_dir.name,
    )
    commands = tmp_path / "commands"
    if probe_answer in {"valid", "failure", "unsafe"}:
        assert commands.read_text() == (companion / PROBE).read_text().rstrip("\n")
    else:
        assert not commands.exists()
    assert "unexpected primary checkout" not in result.stderr
    if probe_answer != "valid":
        assert result.returncode != 0, result.stdout
        assert not list(tmp_path.glob("caas-lvms.*.json"))
        assert not (tmp_path / "output").exists()
        return
    assert result.returncode == 0, result.stderr
    values_file = Path((tmp_path / "output").read_text().strip().removeprefix("values-file="))
    assert values_file.parent == tmp_path
    assert json.loads(values_file.read_text()) == {
        "lvms": {"deviceSelector": {"paths": [BY_ID + "wwn-0x123"], "optionalPaths": []}}
    }


@pytest.mark.parametrize("mode", ["disabled", "enabled", "missing", "old-chart"])
def test_install_requires_paths_only_render_when_enabled(
    workflow: Steps, runner: Runner, tmp_path: Path, mode: str
) -> None:
    add_tool, run = runner
    add_tool("make", 'printf "%s\n" "$@" > "$RUN_LOG"\n')
    add_tool("yq", 'if [[ "$1" == "-o=json" ]]; then cat; else echo false; fi\n')
    add_tool(
        "helm",
        """
        [[ "$1 $2 $3" == 'template osac-infra charts/osac-infra' ]]
        [[ "$6 $7 $8 $9" == "--values values/caas-ci/infra.yaml --values $LVMS_VALUES_FILE" ]]
        if [[ "$MODE" == old-chart ]]; then
            echo '{"optionalPaths":[]}'
        else
            jq '.lvms.deviceSelector | {paths}' "$LVMS_VALUES_FILE"
        fi
    """,
    )
    values_file = tmp_path / "disk.json"
    if mode in {"enabled", "old-chart"}:
        values_file.write_text(json.dumps({"lvms": {"deviceSelector": {"paths": [BY_ID + "scsi-fixture"]}}}))
    result = run(
        workflow["install-infra"],
        USE_LVMS_BY_ID="false" if mode == "disabled" else "true",
        LVMS_VALUES_FILE=str(values_file),
        MODE=mode,
    )
    calls = tmp_path / "commands"
    if mode in {"missing", "old-chart"}:
        assert result.returncode != 0
        assert not calls.exists()
        return
    assert result.returncode == 0, result.stdout + result.stderr
    expected = ["install-infra", "PLATFORM=openshift", "PROFILE=caas-ci", "NS=osac-test"]
    if mode == "enabled":
        expected.append(f"INFRA_VALUES_EXTRA=-f {values_file}")
    assert calls.read_text().splitlines() == expected
