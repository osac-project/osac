# Advisory workload-policy checks

The advisory Helm/schema runner also compares the component and UI chart renders with KubeLinter and Checkov. Both
scanners are report-only and stay outside the required `CI` dependency graph. Findings and incomplete scans appear in the
workflow log and step summary; neither can block a merge.

## Scope and input handling

KubeLinter and Checkov receive the same rendered files under the runner's `components/` directory. Installer renders are
validated by Kubeconform but are not included in workload-policy scans.

Before either scanner runs, `tools/yaml_input_preflight.py` parses the component render tree and rejects malformed YAML,
invalid UTF-8, and duplicate mapping keys. If the preflight finds any issue, both scanner results are `INCOMPLETE`, even
when a scanner reports no findings. This catches duplicate keys before Checkov's YAML loader can silently retain only one
value. The Checkov coverage helper also checks the original inputs against the resources loaded into its graph and marks
post-load dropped or unsupported objects `INCOMPLETE`.

The fixtures cover clean and known-bad workloads, rejected YAML, a resource that Checkov drops after loading, and a
duplicate-key ConfigMap that Checkov otherwise accepts as clean. The duplicate-key fixture passes only when the shared
preflight rejects the input and the Checkov result is still classified as `INCOMPLETE`.

## Pins

| Tool | Pin |
|---|---|
| KubeLinter | 0.8.3; release binary SHA-256 is verified before execution |
| Checkov | 3.4.14, pinned container image digest `sha256:88a33c2e04916457842d798cba680a7e1aaaec265235a272e2308a68d94caaee` |
| PyYAML | 6.0.3 |

Both tools use their default policy bundles for comparison only. No policy bundle is an enforcement gate, and there are no
blanket suppressions or skipped input schemas.

## Local commands

Run from the repository root. Use Helm 3.22.0, Python 3, Docker or Podman, and the repository's chart preparation steps
from the [Helm/schema guide](advisory-helm-schema.md). The runner downloads the pinned scanner binary and image and may
need network access on the first run.

```bash
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py --self-test-only
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py
```

The self-test command verifies scanner clean, findings, invalid-input, graph-coverage, and duplicate-key behavior without
rendering repository charts. A scanner setup or execution failure is reported as `INCOMPLETE`; the command remains
report-only. CI logs include per-rule and per-file findings, while the step summary records status and elapsed time.
