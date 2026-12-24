# Netris fake for Kind/AWX tests

`fake_netris.py` is the single stateful Netris API fake used by the local
`netris_fabric` target and Kind/AWX profile tests. The local target starts it
with the default loopback HTTP listener. `kind_fixture.py` runs the same file
inside Kind behind a namespaced HTTPS ClusterIP Service, so AWX job pods can
reach the URL required by the installer chart. It generates a short-lived
self-signed certificate and stores it in a namespace-scoped TLS Secret for the
fixture's lifetime.

Use this only with an isolated Kind test cluster. The fake's admin API has no
authentication; the Service is cluster-internal, and the profile runner's
admin port-forward listens on `127.0.0.1` only.

## Run a profile command

From the OSAC repository root, point `KUBECONFIG` at the disposable Kind
cluster, then run the profile command through the fixture:

```bash
python3 osac-aap/tests/integration/fixtures/netris/kind_fixture.py run \
  --kubeconfig "$KUBECONFIG" \
  --namespace osac-tests \
  --image <AAP execution-environment image available to Kind> \
  -- <profile command>
```

The namespace must already exist. The helper requires `openssl` and creates a
uniquely named TLS Secret, ConfigMap, Deployment, and ClusterIP Service, waits
for HTTPS readiness, and starts a loopback-only `kubectl port-forward` for
admin controls. It runs the supplied command with these environment variables:

| Variable | Value |
|---|---|
| `NETRIS_CONTROLLER_URL` | HTTPS service DNS name reachable by AWX job pods |
| `NETRIS_USERNAME` | Per-run test username (`osac`) |
| `NETRIS_PASSWORD` | Fixed dummy password accepted by the fake |
| `NETRIS_FAKE_ADMIN_URL` | Loopback URL for fixture state and fault controls |
| `NETRIS_FAKE_ADMIN_CA` | Per-run certificate used to verify the fixture admin endpoint |
| `NETRIS_FAKE_NAME` | Kubernetes resource name for this run |
| `NETRIS_FAKE_NAMESPACE` | Namespace containing the fake |

Use `NETRIS_CONTROLLER_URL`, `NETRIS_USERNAME`, and `NETRIS_PASSWORD` with the
existing Netris networking instance-group settings. Store the password through
the profile's Secret path; do not print it or enable shell tracing around it.
See the [AAP Netris settings](../../../../collections/ansible_collections/osac/config_as_code/README.md).

The profile runner trusts only this fixture's certificate for loopback admin
calls. Netris controller traffic uses the instance-group validation setting.
The helper deletes the Deployment, Service,
ConfigMap, and TLS Secret after the supplied command exits, including a
non-zero exit. The fake's state lives in an `emptyDir`, so deleting the Pod
removes the state. If running the helper's separate `start` command for manual
work, pass the same `--name` and `--namespace` to `stop` when finished.

## Control and inspect the fake

The profile command can use `NETRIS_FAKE_ADMIN_URL` to seed/reset state,
configure faults, and inspect provider requests. Available endpoints include:

- `GET /__admin/state` and `GET /__admin/calls`
- `POST /__admin/reset`, `/__admin/seed`, `/__admin/update`, `/__admin/remove`
- `POST /__admin/set`, `/__admin/faults`, `/__admin/faults/clear`

For `server_ports` and `ipam_hosts`, `/__admin/remove` treats `id` as the map
key, allowing a test to remove only its seeded host or lease collection.

For example, a smoke command can read the recorded requests after an AWX job
finishes:

```bash
curl --cacert <(printf '%s' "$NETRIS_FAKE_ADMIN_CA") --fail --silent "$NETRIS_FAKE_ADMIN_URL/__admin/calls"
```

The profile owns AWX instance-group configuration and must run
`playbook_osac_network_task.yml` through a real AWX job. OSAC-6194 provides the
Netris service and controls; the all-service Kind/AWX profile and its smoke
evidence belong to OSAC-7925.
