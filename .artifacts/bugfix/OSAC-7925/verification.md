# OSAC-7925 PR verification

## AWX launch result

AWX launch is verified for the current PR revision. The controller has all 21
network-task templates, and the `osac-create-external-ip-pool` launch request
created job 17 in `osac-networking-operations-ig`. The worker started
`playbook_osac_network_task.yml`; this was not an HTTP 404.

The job then failed during Ansible's SSH remote setup for `network-node` with
`Failed to create temporary directory` and `UNREACHABLE`. The result is marked
`no_log`, so AWX does not expose the underlying SSH command output. This means
AWX launch works, but the positive profile still does not prove end-to-end
network provisioning.

## Fixture delivery diagnosis

The AWX worker runs as UID 1000, GID 0. The temporary fixture directory and
files were initially owner-only, so the worker could not read or update its
SQLite and switch state through the hostPath mount. The profile runner now
grants the isolated per-run fixture the access the worker needs. A live worker
probe then confirmed that the SSH executable was runnable, both state files
were readable and writable, and the fake SSH state query returned valid JSON.

After that correction, job 17 still failed at the SSH remote setup step. The
fixture SSH program handles the switch's `bridge` and NVUE commands; it does
not implement Ansible's general remote shell and module-transfer protocol.
That is the remaining blocker to a successful profile run.

## Review finding updates

- **AWX template merge:** Confirmed. The selected network tasks share one
  playbook, so merging templates by playbook collapses distinct jobs. The local
  fix now merges the Kind overrides by template name, checks the selected names
  after the merge, and queries AWX after configuration to assert every selected
  network template was loaded. An earlier live run in this checkout found all
  21 templates and successfully launched job 17. The new post-bootstrap
  assertion has not run yet because the latest full profile stopped before
  image loading completed.
- **Netris HTTPS:** Confirmed. The Kind fixture now generates a short-lived
  self-signed certificate, serves HTTPS, and stores the key in a temporary
  namespace Secret. Focused fixture tests and a VMaaS Netris Helm render pass.
  A live smoke test in a new isolated Kind cluster confirmed HTTPS readiness,
  the HTTPS admin port-forward, an HTTPS request to the Service DNS name from
  inside the Pod, and cleanup of the Secret, ConfigMap, Service, and Deployment.
  The full profile stopped before OSAC deployment when the Podman Kind image
  loader failed with `failed to detect containerd snapshotter`.
- **Namespace override:** Confirmed. CaaS Fulfillment IT helpers and AWX URLs
  still require namespace `osac`. The Makefile now rejects another `NS` before
  setup starts; `NS=not-osac make prepare` stopped at that guard.

## Checks

- AWX API: 21 network-task templates found; job 17 created and started from
  `osac-create-external-ip-pool` in the networking execution group.
- `make -C tests/integration/caas check`: passed, including Go lint and chart
  rendering.
- `go test ./internal/awx ./suites/fixtures`: passed.
- `uv run --group development python -m pytest tests/unit/test_netris_kind_fixture.py tests/unit/test_fake_netris_fixture.py`:
  15 passed, including certificate generation and a live HTTPS request to the fake server.
- Live Netris fixture smoke in an isolated Kind cluster: HTTPS Service DNS and
  admin port-forward both returned HTTP 200; fixture resources were removed.
- Netris VMaaS `_profile-render` with an HTTPS controller URL: passed.
- `pre-commit run --files ...`: passed.
- Live worker check: fixture files and fake SSH executable were available to
  the worker after the permission adjustment.
- `bash -n tests/integration/caas/scripts/run-networking-profile.sh` and
  `git diff --check`: passed.
- Full AAP `make lint`: blocked by a host Ansible CLI/module version mismatch;
  rerunning in the development environment reported existing repository-wide
  lint violations outside the changed files.
- Focused `ansible-lint` on the bootstrap file could not resolve the existing
  `awx.awx.token` module in the host collection path.
- Full `bmaas-agentless-net` profile: incomplete; the AWX job failed during
  SSH remote setup.
- Full `vmaas-netris-cudn-evpn` profile: incomplete; Kind image loading failed
  before OSAC deployment. Its trap deleted only the new profile cluster; the
  separate `osac-7599-verify` and `osac-7600-it` Kind entries were untouched.
