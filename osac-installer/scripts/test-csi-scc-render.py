#!/usr/bin/env python3
"""Check rendered CSI node DaemonSets against the SCCs granted to them.

OpenShift admits a pod only when an SCC that lists its ServiceAccount allows
everything the pod spec asks for. Kind has no SCCs, so a mismatch shows up only
on OpenShift as a FailedCreate on the DaemonSet. This reads `helm template`
output on stdin and fails on any request the granting SCC does not allow:
added capabilities, privileged containers, host network, PID or IPC, volume
types, and host ports.
"""

from __future__ import annotations

import sys

import yaml

VOLUME_TYPES = {
    "hostPath": "hostPath",
    "emptyDir": "emptyDir",
    "projected": "projected",
    "secret": "secret",
    "configMap": "configMap",
    "downwardAPI": "downwardAPI",
    "persistentVolumeClaim": "persistentVolumeClaim",
    "ephemeral": "ephemeral",
}


def scc_allows_volume(scc: dict, volume: dict) -> tuple[bool, str]:
    allowed = scc.get("volumes") or []
    for key, kind in VOLUME_TYPES.items():
        if key in volume:
            if "*" in allowed or kind in allowed:
                if kind == "hostPath" and not scc.get("allowHostDirVolumePlugin"):
                    return False, "hostPath (allowHostDirVolumePlugin is false)"
                return True, kind
            return False, kind
    return True, "unknown"


def check(docs: list[dict]) -> list[str]:
    sccs = [d for d in docs if d.get("kind") == "SecurityContextConstraints"]
    grants: dict[str, list[dict]] = {}
    for scc in sccs:
        for user in scc.get("users") or []:
            grants.setdefault(user, []).append(scc)

    errors: list[str] = []
    for ds in (d for d in docs if d.get("kind") == "DaemonSet"):
        name = ds["metadata"]["name"]
        pod = ds["spec"]["template"]["spec"]
        sa = pod.get("serviceAccountName", "default")
        ns = ds["metadata"].get("namespace", "")
        user = f"system:serviceaccount:{ns}:{sa}"
        granted = grants.get(user, [])
        if not granted:
            errors.append(f"{name}: no SCC grants {user}")
            continue

        reasons: list[str] = []
        for scc in granted:
            problems: list[str] = []
            for flag, field in (("hostNetwork", "allowHostNetwork"),
                                ("hostPID", "allowHostPID"),
                                ("hostIPC", "allowHostIPC")):
                if pod.get(flag) and not scc.get(field):
                    problems.append(f"{flag} needs {field}")
            for vol in pod.get("volumes") or []:
                ok, kind = scc_allows_volume(scc, vol)
                if not ok:
                    problems.append(f"volume {vol.get('name')} type {kind} not allowed")
            allowed_caps = set(scc.get("allowedCapabilities") or [])
            for ctr in (pod.get("initContainers") or []) + (pod.get("containers") or []):
                sc = ctr.get("securityContext") or {}
                if sc.get("privileged") and not scc.get("allowPrivilegedContainer"):
                    problems.append(f"container {ctr['name']} privileged needs allowPrivilegedContainer")
                for cap in (sc.get("capabilities") or {}).get("add") or []:
                    if "*" not in allowed_caps and cap not in allowed_caps:
                        problems.append(
                            f"container {ctr['name']} adds capability {cap}, not in allowedCapabilities")
                for port in ctr.get("ports") or []:
                    if port.get("hostPort") and not scc.get("allowHostPorts"):
                        problems.append(f"container {ctr['name']} hostPort needs allowHostPorts")
            if not problems:
                break
            reasons.append(f"SCC {scc['metadata']['name']}: " + "; ".join(problems))
        else:
            errors.append(f"{name}: " + " | ".join(reasons))
    return errors


def main() -> int:
    docs = [d for d in yaml.safe_load_all(sys.stdin) if isinstance(d, dict)]
    if not any(d.get("kind") == "SecurityContextConstraints" for d in docs):
        print("no SecurityContextConstraints in the render; pass --api-versions security.openshift.io/v1",
              file=sys.stderr)
        return 1
    errors = check(docs)
    for err in errors:
        print(err, file=sys.stderr)
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
