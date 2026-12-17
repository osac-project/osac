# Running the OSAC conformance suite

**Audience:** a provider onboarding a component into an OSAC installation, and
the Cloud Infrastructure Admin who runs the suite on the provider's behalf.
For networking, the component is the provider's Fabric Manager.

This guide explains when to run the OSAC conformance suite, how to configure
and run it, how to read its report, and what the report means for support. It
is the single place to look for the suite itself. The
[installation guide](../installation/customer-install-guide.md) and the
[Fabric Manager Guide](../networking/customer-fabric-manager-guide.md) end by
pointing here instead of repeating these steps.

**Contents**

- [Start here](#start-here)
- [1. What the suite does](#1-what-the-suite-does)
- [2. When to run it](#2-when-to-run-it)
- [3. Before you start](#3-before-you-start)
- [4. Configure the run](#4-configure-the-run)
- [5. Run the suite](#5-run-the-suite)
- [6. Read the report](#6-read-the-report)
- [7. Read the evidence and diagnostics](#7-read-the-evidence-and-diagnostics)
- [8. Leftovers](#8-leftovers)
- [9. Share the report and state support](#9-share-the-report-and-state-support)
- [10. Troubleshoot configuration errors](#10-troubleshoot-configuration-errors)
- [Reference: profiles and selectors](#reference-profiles-and-selectors)
- [Related documents](#related-documents)

## Start here

The suite runs the tests its profiles select and writes a report. A
`conformant` report means the named checks passed for the tests the run
selected. It does not mean every test passed: read `tests[]` for each test
result, and do not treat a non-blocking failure as a pass. Support conditions
are defined per domain; see
[Share the report and state support](#9-share-the-report-and-state-support).

## 1. What the suite does

The suite entry point is `osac-conformance`. One suite image covers one OSAC
release. Profiles whose tests create resources in the target installation can
leave those resources behind when a focused or interrupted run stops before
teardown. In this release the networking profiles (`networking`, `vm`,
`baremetal`) create and delete resources through the fulfillment API; the
read-only profiles (`generic`, `netris`) create nothing and read the target
installation's hub through the kubeconfig. The pipeline is described in the
[suite README](../../../tests/conformance/README.md).

## 2. When to run it

Run the suite:

- as the last step of an installation, before you rely on the component in
  production;
- again after an OSAC upgrade or a configuration change, using the new
  release's suite image;
- whenever you publish a new version of your component, even when the OSAC
  release does not change;
- before you attach a report to the component's design or ask for support.

A passing report covers **one OSAC release**. Rerun the suite for each new
component version or execution-environment image.

## 3. Before you start

You need:

- a target installation running the same OSAC release as the suite image;
- a runner with Podman or Docker, and network access from the runner to the
  target installation's hub;
- the target installation's hub kubeconfig. The suite uses the identity in
  that kubeconfig and never impersonates `system:admin`. The read-only
  profiles (`generic`, `netris`) need only the read permissions in
  [Grant the service account read access](#grant-the-service-account-read-access);
  the networking profiles (`networking`, `vm`, `baremetal`) also read the OSAC
  resources their tests create and need the additional rules documented there;
- a short-lived `admin` service-account token for Fulfillment's private API,
  the private API URL, and a separate short-lived token for the read-only hub
  kubeconfig. The configuration requires the private-API credential and URL.
  Profiles whose tests use the fulfillment API need them; in this release the
  networking profiles create resources through the API and read the target
  installation's hub through the kubeconfig;
- the install namespace's Tenant and the `shared` Tenant already present in
  the target installation. The suite reads them at session start and does not
  create them with the read-only kubeconfig; an administrator must apply them
  before the run;
- when quota enforcement is enabled, quota limits or defaults that cover the
  resources the selected profiles create. The suite does not create, raise, or
  restore installation-wide quota defaults; it validates the installation as
  configured;
- for the networking profiles, two distinct identities as described in
  [E2E settings for the shipped profiles](#e2e-settings-for-the-shipped-profiles):
  a tenant-1 public API token (or tenant-1 JWT credentials) and a separate
  tenant-2 token (or tenant-2 Keycloak credentials). Supplying both token
  files makes Keycloak optional; a Keycloak-backed identity also needs the
  Keycloak URL and admin credentials the suite uses to prepare its
  organization membership.

The image runs as UID 1001 by default. Rootless Podman with
`--userns=keep-id:uid=1001,gid=1001` maps that UID to you, so you can read the
credentials and write the results. The rootful Podman and Docker alternatives
run the suite as your own UID and GID.

When a release ships the VMaaS networking profile, the runner must also have a
specific route to the ExternalIP pool used by the Netris tests. The image
installs `iproute` and checks that route before Phase C; a container whose only
route is its default route fails setup before those traffic tests run.

## 4. Configure the run

The configuration is one YAML file:

```yaml
# conformance.yaml
profiles: [networking]
target:
  namespace: osac                      # defaults to osac when omitted
  kubeconfig: /config/hub.kubeconfig   # target installation hub
  apiURL: https://fulfillment-internal-api-osac.example.com
  publicApiURL: https://fulfillment-api-osac.example.com
  tokenFile: /config/private-api-token  # short-lived Fulfillment admin token
  publicTokenFile: /config/suite-public-token  # optional tenant-1 token for E2E public-API tests
  tenant2TokenFile: /config/suite-tenant2-token  # optional tenant-2 token for isolation tests
environment:                            # optional, domain-specific E2E settings
  OSAC_VM_KUBECONFIG: /config/vm.kubeconfig
  OSAC_BMH_SSH_HOSTS: '{"virtual-bmh-1":"198.51.100.10"}'
  OSAC_BMI_NETWORK_INTERFACE: eth9
```

Paths in `conformance.yaml` are paths inside the container, not on the runner.
`tokenFile` names a file, so the credential stays out of the configuration
file.

| Key | Meaning |
|---|---|
| `profiles` | The profiles the run selects. The catalog expands each profile into selectors. Defaults to `generic` when omitted. |
| `target` | The target installation. Required. |
| `target.namespace` | The namespace that holds the OSAC installation. Defaults to `osac`. |
| `target.kubeconfig` | The target installation's hub kubeconfig. |
| `target.apiURL` | An absolute HTTPS URL for the target installation's internal fulfillment API. The private-API fixtures use this address. |
| `target.publicApiURL` | An absolute HTTPS URL for the tenant-facing public fulfillment API. Required for the `vm`, `baremetal`, and `networking` profiles so the public-API fixtures exercise the route tenants use. Other profiles default this key to `target.apiURL`. |
| `target.tokenFile` | A file holding a short-lived `admin` service-account token for Fulfillment's private API. This is not the hub-reader Kubernetes token used by `target.kubeconfig`. Create a fresh, time-limited token for the run and delete the file afterwards. The private-API fixtures use this token. |
| `target.publicTokenFile` | Optional file holding a tenant-scoped token for the public API. The E2E public-API fixtures use it so creates default to that tenant instead of the shared tenant an admin service-account token resolves to. For the networking profiles it must be a tenant-1 token. When omitted, those fixtures fall back to Keycloak JWT credentials from `OSAC_KEYCLOAK_URL`, `OSAC_JWT_USERNAME`, and `OSAC_JWT_PASSWORD`. |
| `target.tenant2TokenFile` | Optional file holding the tenant-2 token for the networking profiles' cross-tenant isolation checks. It must be a different identity from `target.publicTokenFile`. When both token files are supplied, the suite does not call the Keycloak admin API; when this file is omitted, the networking profiles log in as the `tenant2_admin` Keycloak user. See [E2E settings for the shipped profiles](#e2e-settings-for-the-shipped-profiles). |
| `environment` | Optional mapping of extra environment variables for the E2E tests. The target namespace, kubeconfig, API addresses and token files are exported automatically; use this map for the remaining lab-specific settings. Keys starting with `OSAC_CONFORMANCE_` are rejected. `KUBECONFIG`, `OSAC_NAMESPACE`, `OSAC_FULFILLMENT_ADDRESS`, and `OSAC_FULFILLMENT_PRIVATE_ADDRESS` are also rejected: set `target.kubeconfig`, `target.namespace`, `target.publicApiURL`, and `target.apiURL` instead, so the tests cannot run against a different hub, namespace, or API than the release check verified. |

The configuration does not name the release. The suite reads the installed
release from the `osac-release-info` ConfigMap and requires the suite image
release to agree with it; the verified value is what the report records.

Unknown keys are ignored, including an `osacRelease` key from older
configurations. This release defines no per-domain configuration section and
no `timeouts`, `target.caFile`, or `target.aap` keys. Put the files the tests
read under `config/` and name them by their container paths.

## 5. Run the suite

### Get the image and its digest

The suite image reference is
`ghcr.io/osac-project/osac-conformance:<release>`, where `<release>` is the
chart version installed on the target. The current release workflow does not
build this image. Verify the pull before you use it; if it fails, do not run a
cached image. Until the release publishes it, use the local developer build in
the [suite README](../../../tests/conformance/README.md).

Set the shared values once, then use either runtime:

```sh
OSAC_RELEASE_VERSION="${OSAC_RELEASE_VERSION:?set this to the version you installed}"
IMAGE=ghcr.io/osac-project/osac-conformance:$OSAC_RELEASE_VERSION
```

With Podman:

```sh
if ! podman pull "$IMAGE"; then
  echo "cannot pull $IMAGE; check the release tag and registry access" >&2
  exit 1
fi
digest=$(podman image inspect --format '{{.Digest}}' "$IMAGE")
test -n "$digest" || { echo "cannot resolve the digest for $IMAGE" >&2; exit 1; }
echo "$digest"
```

With Docker, resolve the digest from the repository digest instead:

```sh
if ! docker pull "$IMAGE"; then
  echo "cannot pull $IMAGE; check the release tag and registry access" >&2
  exit 1
fi
reference=$(docker image inspect --format '{{index .RepoDigests 0}}' "$IMAGE")
digest="${reference##*@}"
test -n "$digest" || { echo "cannot resolve the digest for $IMAGE" >&2; exit 1; }
echo "$digest"
```

Resolve the release identity from the same image you pulled. The image label
is authoritative; use the tag only when the label is empty:

```sh
release=$(podman image inspect --format '{{index .Config.Labels "org.osac.conformance.release"}}' "$IMAGE")
if [ -z "$release" ]; then release="${IMAGE##*:}"; fi
test -n "$release" || { echo "cannot determine the suite image release for $IMAGE" >&2; exit 1; }
echo "$release"
```

With Docker, replace `podman image inspect` with `docker image inspect`. The
suite refuses an explicit `OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE` that disagrees
with this label or tag.

The commands below use `$digest` and `$release`. The suite records its own
digest as `suiteImageDigest` in the report. A local developer build is a
diagnostic, not support evidence: it has no published digest.

### Release agreement

Before any test runs, the suite compares two releases: the version in the
`osac-release-info` ConfigMap in `target.namespace` and the suite image release
you resolved above. If the two disagree, `list` and `run` print both values and
exit `2`; `list` writes no plan and `run` writes no report.

There is no declarative release in the configuration. A checked run records
the installed release it verified. A run with `--skip-release-check` records
the installed release when the ConfigMap can be read, otherwise the suite image
release, which may be empty.

The umbrella chart publishes `osac-release-info` with the chart name and
version. An installation made before the chart shipped that ConfigMap has no
such object; the check says the installed chart predates it, and you must
upgrade the installation or use the development escape hatch below.

The check needs only `get` on that one ConfigMap. The reader Role above grants
it with `resourceNames`; no Secret access and no namespace-wide ConfigMap
listing is required. A networking run needs both Roles: this one for the
release check and diagnostics, and the networking Role for the OSAC resources.

`--skip-release-check` runs `list` and `run` without the agreement check. Use
it only to test a development image against a different OSAC release. The
suite prints a warning, and the report's `result` is `unverified` and the
command exits `1` even when every test passed, so a skipped run is never
mistaken for a conformance result.

### Prepare the run directory

Use a new, empty results directory for each run. The suite refuses a results
directory that holds anything other than a plan from `list`.

```sh
mkdir -p conformance-run/config
mkdir -p conformance-run/results/2026-11-29-full
cd conformance-run
```

Write `config/conformance.yaml` as shown in
[Configure the run](#4-configure-the-run), and put the files it names under
`config/`:

```sh
(
set -e
umask 077
TARGET_KUBECONFIG="$HOME/.kube/target-hub.kubeconfig"  # replace with the target hub kubeconfig
HUB_SERVICE_ACCOUNT="osac-conformance"                 # replace with your hub-reader service account
FULFILLMENT_SERVICE_ACCOUNT="admin"                    # Fulfillment private-API service account
NAMESPACE="osac"                                       # replace with the OSAC namespace
ADMIN_KUBECONFIG=$(mktemp)

cleanup() {
  rm -f "$ADMIN_KUBECONFIG"
}
trap cleanup EXIT

rm -f config/hub.kubeconfig config/hub-token config/private-api-token
kubectl --kubeconfig "$TARGET_KUBECONFIG" config view \
  --flatten --minify --raw > "$ADMIN_KUBECONFIG"
kubectl --kubeconfig "$ADMIN_KUBECONFIG" create token \
  "$HUB_SERVICE_ACCOUNT" -n "$NAMESPACE" --duration=12h > config/hub-token
kubectl --kubeconfig "$ADMIN_KUBECONFIG" create token \
  "$FULFILLMENT_SERVICE_ACCOUNT" -n "$NAMESPACE" --duration=12h > config/private-api-token

server=$(kubectl --kubeconfig "$ADMIN_KUBECONFIG" config view --minify \
  -o jsonpath='{.clusters[0].cluster.server}')
ca=$(kubectl --kubeconfig "$ADMIN_KUBECONFIG" config view --minify --raw \
  -o jsonpath='{.clusters[0].cluster.certificate-authority-data}')
tls_server_name=$(kubectl --kubeconfig "$ADMIN_KUBECONFIG" config view --minify \
  -o jsonpath='{.clusters[0].cluster.tls-server-name}')
hub_token=$(cat config/hub-token)

ca_line=""
if [ -n "$ca" ]; then
  ca_line="    certificate-authority-data: \"$ca\""
fi
tls_line=""
if [ -n "$tls_server_name" ]; then
  tls_line="    tls-server-name: \"$tls_server_name\"
"
fi

cat > config/hub.kubeconfig <<EOF
apiVersion: v1
kind: Config
clusters:
- name: conformance
  cluster:
    server: "$server"
${ca_line}
${tls_line}users:
- name: conformance
  user:
    token: "$hub_token"
contexts:
- name: conformance
  context:
    cluster: conformance
    user: conformance
current-context: conformance
EOF

unset hub_token
chmod 600 config/hub.kubeconfig config/hub-token config/private-api-token
)
```

The administrator kubeconfig is written to a temporary file, used only to
create the two service-account tokens, and removed when the block exits.
`config/hub-token` is embedded in `config/hub.kubeconfig` and grants only the
hub-reader permissions documented below. `config/private-api-token` is the
separate `admin` credential named by `target.tokenFile`; it authorizes the
private API and is not placed in the hub kubeconfig. The staged kubeconfig is
self-contained:
`--flatten` embeds the certificate data, and static bearer-token credentials
mean the suite container does not need a host-only exec plugin. The block
preserves the cluster's `tls-server-name` when the administrator kubeconfig
sets one. When the administrator kubeconfig has no
`certificate-authority-data`, the staged kubeconfig has none either, so
kubectl verifies the hub with the system trust store. The block never sets
`insecure-skip-tls-verify`; if your hub uses a private CA, stage a kubeconfig
that embeds it.

### Grant the service account read access

The suite uses the kubeconfig's own identity. It does not impersonate
`system:admin`, so every permission below must be granted to the service
account itself.

The read-only profiles (`generic`, `netris`) need `get` on the named
ConfigMaps the suite reads, `get`/`list` on `pods`, `events`, and
`deployments`, and `get` on `pods/log` in the OSAC namespace. For example:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: osac-conformance-reader
  namespace: osac
rules:
- apiGroups: [""]
  resources: ["configmaps"]
  resourceNames: ["osac-release-info", "network-fulfillment-ig", "ca-bundle", "osac-fulfillment-ca"]
  verbs: ["get"]
- apiGroups: [""]
  resources: ["pods", "events"]
  verbs: ["get", "list"]
- apiGroups: ["apps"]
  resources: ["deployments"]
  verbs: ["get", "list"]
- apiGroups: [""]
  resources: ["pods/log"]
  verbs: ["get"]
```

Bind the Role to the service account with a RoleBinding.

The networking profiles (`networking`, `vm`, `baremetal`) also wait on the
OSAC custom resources their tests create, and the BMaaS tests read
BareMetalHosts. Add these rules to the same Role, or bind a second Role:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: osac-conformance-networking-reader
  namespace: osac
rules:
- apiGroups: [""]
  resources: ["configmaps"]
  resourceNames:
  - osac-network-fabric-manager-netris
  - osac-network-k8s-manager-cudn-evpn
  verbs: ["get"]
- apiGroups: ["osac.openshift.io"]
  resources:
  - tenants
  - computeinstances
  - virtualnetworks
  - subnets
  - securitygroups
  - externalips
  - externalippools
  - externalipattachments
  - natgateways
  - baremetalinstances
  verbs: ["get", "list"]
```

The BMaaS tests also list `BareMetalHost` objects in `OSAC_BMH_NAMESPACE`
(default `host-inventory`). Grant the service account `get`/`list` on
`baremetalhosts.metal3.io` in that namespace, for example:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: osac-conformance-bmh-reader
  namespace: host-inventory
rules:
- apiGroups: ["metal3.io"]
  resources: ["baremetalhosts"]
  verbs: ["get", "list"]
```

Bind both Roles with RoleBindings in their namespaces.

Before the run, an administrator must create the install namespace's Tenant
and the `shared` Tenant with an administrator kubeconfig. The suite validates
that they exist and never applies them:

```sh
TARGET_KUBECONFIG="$HOME/.kube/target-hub.kubeconfig"  # administrator kubeconfig
NAMESPACE=osac
for tenant in "$NAMESPACE" shared; do
  cat <<EOF | kubectl --kubeconfig "$TARGET_KUBECONFIG" apply -f -
apiVersion: osac.openshift.io/v1alpha1
kind: Tenant
metadata:
  name: $tenant
  namespace: $NAMESPACE
spec: {}
EOF
done
```

Validate the permissions before starting the run. Every command must print
`yes`. The tests use label-selected `kubectl get` calls, which are `list`
operations, so check both verbs:

```sh
KUBECONFIG_PATH=config/hub.kubeconfig
NAMESPACE=osac
BMH_NAMESPACE="${OSAC_BMH_NAMESPACE:-host-inventory}"
for cm in \
  osac-release-info \
  network-fulfillment-ig \
  ca-bundle \
  osac-fulfillment-ca \
  osac-network-fabric-manager-netris \
  osac-network-k8s-manager-cudn-evpn
do
  kubectl --kubeconfig "$KUBECONFIG_PATH" auth can-i get "configmap/$cm" -n "$NAMESPACE"
done
for verb in get list; do
  for resource in \
    tenants.osac.openshift.io \
    computeinstances.osac.openshift.io \
    virtualnetworks.osac.openshift.io \
    subnets.osac.openshift.io \
    securitygroups.osac.openshift.io \
    externalips.osac.openshift.io \
    externalippools.osac.openshift.io \
    externalipattachments.osac.openshift.io \
    natgateways.osac.openshift.io \
    baremetalinstances.osac.openshift.io
  do
    kubectl --kubeconfig "$KUBECONFIG_PATH" auth can-i "$verb" "$resource" -n "$NAMESPACE"
  done
done
for verb in get list; do
  kubectl --kubeconfig "$KUBECONFIG_PATH" auth can-i "$verb" baremetalhosts.metal3.io -n "$BMH_NAMESPACE"
done
kubectl --kubeconfig "$KUBECONFIG_PATH" get pods -n "$NAMESPACE" > /dev/null
```

`kubectl auth can-i` evaluates RBAC `resourceNames` only when the check names
the resource, so the named ConfigMaps are checked as `configmap/<name>`. The
VM cluster kubeconfig is validated by its own permissions and is not covered
by this loop.

When the run collects a test Tenant's resources, the diagnostics bundle runs
`kubectl get all -A` with the tenant label and needs cluster-wide read access.

Create tokens long enough for a full run. At the end of the run, delete
`config/hub-token`, `config/private-api-token`, `config/hub.kubeconfig`, and
any public or tenant token files staged for the run. `config/hub.kubeconfig`
embeds the hub token. Deleting the files does not revoke the tokens, so revoke
them from the cluster when your policy requires that.

### Run the container

Run the image by digest, and pass the same digest explicitly. This release's
tests do not need the container runtime socket.

With rootless Podman:

```sh
podman run --rm --userns=keep-id:uid=1001,gid=1001 \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST="$digest" \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE="$release" \
  -v "$PWD/config:/config:ro,Z" \
  -v "$PWD/results/2026-11-29-full:/results:Z" \
  "$IMAGE@$digest" run
```

Rootless Podman with `--userns=keep-id` is the supported path. The rootful
Podman and Docker alternatives run the suite as your own UID and GID, so the
credentials stay readable only by you and the results stay writable by you.

With rootful Podman:

```sh
podman run --rm --user "$(id -u):$(id -g)" \
  -e HOME=/tmp \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST="$digest" \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE="$release" \
  -v "$PWD/config:/config:ro,Z" \
  -v "$PWD/results/2026-11-29-full:/results:Z" \
  "$IMAGE@$digest" run
```

With Docker:

```sh
docker run --rm --user "$(id -u):$(id -g)" \
  -e HOME=/tmp \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST="$digest" \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE="$release" \
  -v "$PWD/config:/config:ro" \
  -v "$PWD/results/2026-11-29-full:/results" \
  "$IMAGE@$digest" run
```

If your platform cannot run the container as your UID, run it as a dedicated
isolated user that owns only `config/` and `results/2026-11-29-full`. Do not
use a shared host UID.

Notes:

- Running by digest keeps the recorded `suiteImageDigest` the digest that
  actually executed, even if the tag moves.
- A future suite version that runs component tests needs the container
  runtime socket. Do not mount it for this release. A socket bind mount gives
  the container control of your container runtime, which is effectively
  root-equivalent on the host.
- The suite needs no `--privileged` flag and never uses the host network.

### Commands

| Command | What it does |
|---|---|
| `list` | Computes the plan, writes `/results/conformance-plan.yaml`, and prints it. It creates nothing in the target installation. |
| `run` | Computes the plan and runs it. Use `list` first when you want the plan written to a file. Stops with exit code `2` when the plan holds no tests. |
| `run --plan <file>` | Runs the tests a plan names, after checking that each test exists and the run's profiles select it. |

`run --keep` is accepted but has no effect in this release: the suite's tests
delete the resources they create.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Conformant. In a focused run: the plan has a blocking test, every selected blocking test passed, and `leftovers[]` is empty. |
| `1` | In progress, or a failure. Read the report and the live log. |
| `2` | Configuration or command-line error. No report was written. |
| `130` | Interrupted. |

CI gates on `0` from a complete run. Do not gate on `0` from a focused plan:
a focused plan is never a conformance verdict.

## 6. Read the report

The suite writes `conformance-report.yaml` and `junit.xml` to `/results`. The
report has exactly these top-level keys:

| Key | What it tells you |
|---|---|
| `osacRelease` | The OSAC release the run covers. A checked run records the verified installed release read from the target namespace. A skipped run records the installed release when it can be read, otherwise the suite image release, which may be empty; see `releaseCheckSkipped`. |
| `suiteImageDigest` | The digest of the suite image that ran. |
| `releaseCheckSkipped` | `true` when the run used `--skip-release-check`, so its result is `unverified`. |
| `selectors` | The expanded selectors, in order, starting with `generic`. Each entry has `id`, `type`, and `markers`. |
| `profiles[]` | Each profile in the plan: `id`, `selectors`, `required`, and `result` (`pass`, `fail`, or `skip`). |
| `tests[]` | Each test: `id`, `name`, `profiles`, `classification` (`blocking` or `non_blocking`), `result`, `durationSeconds`, and `message`. |
| `checks[]` | The named checks described below. |
| `leftovers[]` | Always empty: leftover detection is not implemented in this release. Profiles whose tests create resources can still leave resources behind; in this release the networking profiles do. See [Leftovers](#8-leftovers). |
| `complete` | `true` when the plan held every test the selected profiles' selectors select. `false` for a focused run. |
| `result` | `conformant`, `in progress`, or `unverified` (the release check was skipped). |

### The named checks

The verdict is made of three named checks. Each check gives its rule, its
remedy, and a short message that says what it found.

| Check | Rule | What to do when it fails |
|---|---|---|
| `all-blocking-tests-pass` | Every blocking test in the plan passed. | Open the failed test in `tests[]`, then read its evidence. |
| `no-leftovers` | `leftovers[]` is empty. Leftover detection is not implemented in this release, so this check cannot fail. | See [Leftovers](#8-leftovers). |
| `complete-plan` | `complete` is `true`. | Run without `--plan`, or rerun the full plan `list` prints. |

The report is `conformant` only when every check passes. Otherwise it is
`in progress`, including when a focused plan leaves the result unproven. A run
made with `--skip-release-check` is `unverified` and exits `1`, whatever the
tests report.

A test with no `conformance_non_blocking` marker is blocking. A non-blocking
test that fails is reported in `tests[]` but fails no check. A plan whose only
tests are non-blocking can therefore be `conformant`; its profiles report
`skip` because they have no blocking test.

### The JUnit XML

`junit.xml` has one `testcase` per `tests[]` entry. `name` is the test name,
`classname` is `conformance`, and `time` is `durationSeconds`. A failure has a
`failure` element whose message is the test's `message` and whose body is its
`test.log`. A skip has a `skipped` element with the reason.

## 7. Read the evidence and diagnostics

The results directory holds:

| File | Content |
|---|---|
| `conformance-plan.yaml` | The plan, when `list` wrote it: `profiles`, `selectors`, `tests` (`id`, `key`, `name`, `profiles`, `markers`), and `complete`. |
| `conformance-report.yaml` | The report described in [Read the report](#6-read-the-report). |
| `junit.xml` | The same results in CI format. |
| `conformance.log` | The timestamped live log. Its first line is `run <run ID>: <n> tests`, where the run ID is eight lowercase alphanumeric characters. |
| `tests/<id>/test.log` | For a test that ran: its captured stdout, stderr, and log output. `<id>` is an opaque 16-character digest of the test ID. |
| `diagnostics/osac-state.yaml` | The OSAC namespace's pods, deployments, and events. |
| `diagnostics/pod-logs.txt` | The OSAC namespace's pod logs, from pods labeled `app.kubernetes.io/part-of=osac`. |

The live log also carries the run's pytest output and a final line with the
result and exit code.

### Sharing the report and the diagnostics bundle

- The **report** may be shared. See
  [Share the report and state support](#9-share-the-report-and-state-support).
- The **diagnostics bundle** is operator data, not component data. It is not
  tenant-scoped: it holds the OSAC namespace's control-plane state and logs
  and can name resources that belong to other Tenants. Do not share it
  automatically. Share it only under the operator's normal data-handling
  rules.
- Redaction covers the secret values the suite reads (the service-account token and
  kubeconfig credentials) and the internal hostnames it reads (the API host
  and each kubeconfig server address). It also applies to `tests[].message`
  in the report. It does **not** claim to detect secrets it does not read in
  arbitrary control-plane logs. Treat the diagnostics bundle as sensitive
  even after redaction.

## 8. Leftovers

`leftovers[]` is meant to list objects the suite could not delete. Leftover
detection is not implemented in this release, so `leftovers[]` is always empty
and the `no-leftovers` check cannot fail.

This matters for any profile whose tests create resources. In this release
those are the networking profiles (`networking`, `vm`, `baremetal`), which
create and delete VNets, Subnets, SecurityGroups, NAT gateways, ExternalIPs,
BareMetalInstances, and DiskImages in the target installation. A full run
deletes what it created during teardown. A focused `run --plan`, or a run that
is interrupted, can stop before teardown and leave resources behind. A
teardown delete can also fail in a full run, and those resources are not
recorded in `leftovers[]` either. The DiskImage cleanup logs a warning
instead of failing teardown, so a full run can leave one silently.

Inspect the target installation after every full run, after a focused or
interrupted run, and after any teardown error, and delete anything it left.

## 9. Share the report and state support

### The report is self-reported

The report is self-reported, not independently verified, and it can be edited.
`suiteImageDigest` lets a reader rerun the same suite. Attach the report to the
component's design together with the component version and
execution-environment image digest you tested. `suiteImageDigest` identifies
the suite, not the component.

Before onboarding or support, the Cloud Infrastructure Admin reviews the
report:

- `result` is `conformant`;
- `tests[]` shows `pass` for every test the decision relies on. A
  `conformant` result alone is not enough: a plan with no blocking test can be
  `conformant` even when a non-blocking test failed;
- `osacRelease` is the installed release the report covers;
- `suiteImageDigest` is the digest published for that release;
- the component version and execution-environment image digest recorded with
  the report match what the installation runs.

### The networking support condition

Each domain states its own support condition, and OSAC does not enforce it.
For networking, the support condition is defined in
[§4.11 of the Network Manager Integration Contract](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-network-manager-integration-contract-networking/design.md#411-conformance-tests).

This release ships the suite core and the networking domain's Netris settings
check. It does not yet ship the networking task tests or profile tests, so a
report from this release does not prove the data path and cannot satisfy the
networking support condition. The release workflow also does not publish the
suite image. A local developer build is a diagnostic and does not close that
gap.

## 10. Troubleshoot configuration errors

The suite stops with a configuration error, writes no report, and exits `2`
only when a selected run cannot run. The CLI prints the specific reason. The
non-obvious cases are:

- the results directory holds anything other than `conformance-plan.yaml`;
- a `--plan` file cannot be read, is not a mapping with a `tests` list, or has
  an entry without an id;
- `run` computes an empty plan;
- `run --plan` names a test the image does not contain, or one the run's
  profiles do not select;
- pytest collection fails, or two tests share an id.

Unknown keys in `conformance.yaml` are ignored, not rejected.

## Reference: profiles and selectors

The profile-to-selector-to-marker catalog is in the
[suite README's Catalog section](../../../tests/conformance/README.md#catalog).

Networking is the first domain shipped in this release. Other domains add
tests through the same catalog; the entries below describe the current
release.

This release ships the Netris settings check at
`conformance/tests/networking/test_netris_settings.py`, selected by `netris`
and marked non-blocking. It reads the `network-fulfillment-ig` ConfigMap in
`target.namespace` and passes when `NETRIS_CONTROLLER_URL` is set.

It also ships the networking E2E tests under `e2e/networking/`, selected by
`networking`, `vm` and `baremetal`. The `e2e/networking/stretched` suite and
the cross-tenant BMaaS suite (`test_cross_tenant_bmaas_networking.py`) are
under `e2e/networking/` but carry no conformance marker, so no profile selects
them in this release. The selected tests still read some lab-specific settings
from the E2E `environment:` map; see
[E2E settings for the shipped profiles](#e2e-settings-for-the-shipped-profiles).
The `cluster` and `generic` profiles ship their selectors but no tests yet, so
selecting only one of them computes an empty plan, and `run` exits `2`.

### E2E settings for the shipped profiles

The current release ships these profiles and suites:

| Profile | Suites |
|---|---|
| `vm` | VMaaS networking (`tests/e2e/networking/vmaas/`) |
| `baremetal` | BMaaS networking (`tests/e2e/networking/bmaas/test_bmaas_networking.py`) |
| `networking` | Both of the above |

Each suite fails during setup when a required setting is missing. Set these
keys in the `environment:` map of `conformance.yaml`:

| Key | Profiles that need it | Meaning |
|---|---|---|
| `OSAC_VM_KUBECONFIG` | `vm`, `networking` | Path, inside the container, to the kubeconfig of the workload cluster that runs the test VMs. |
| `OSAC_BMH_SSH_HOSTS` | `baremetal`, `networking` | JSON object mapping each BareMetalHost name to the SSH host used to inspect the provisioned guest, for example `{"virtual-bmh-1":"198.51.100.10"}`. |
| `OSAC_BMI_NETWORK_INTERFACE` | `baremetal`, `networking` | Guest-visible interface the BMaaS networking tests attach to the external network, for example `eth9`. |

#### Networking identity and Keycloak prerequisites

Conformance validates the installation as provisioned. `tenant1` and `tenant2`
must already exist before the run; create them with an administrator kubeconfig.
Normal E2E retains its create-if-missing behavior.

The networking profiles exercise cross-tenant isolation, so they use two
distinct identities. Keep them distinct:

- the tenant-1 identity is the public-API client. Supplying
  `target.publicTokenFile` makes the public-API fixtures use that token;
  otherwise they obtain a tenant-1 JWT from Keycloak using
  `OSAC_JWT_USERNAME` (default `tenant1_admin`) and `OSAC_JWT_PASSWORD`;
- the tenant-2 identity is used for the other side of the isolation checks.
  Supplying `target.tenant2TokenFile` makes those fixtures use that token; it
  must not be the same file as `target.publicTokenFile`. Otherwise they log in
  as the `tenant2_admin` Keycloak user with `OSAC_KEYCLOAK_URL` and
  `OSAC_JWT_PASSWORD`.

Even when both identities are supplied as token files, keep
`OSAC_JWT_USERNAME` pointed at a tenant-1 user (the default `tenant1_admin`).
The suite derives the tenant used by its default-networking and
ExternalIP-ownership checks from it, even though it no longer authenticates
the token-file clients.

When either identity comes from Keycloak, the session also prepares Keycloak
organizations. It logs in to the Keycloak admin API with
`OSAC_KEYCLOAK_ADMIN_PASSWORD` (username `admin`) and adds the test users
(`tenant1_user`, `tenant1_admin`, `tenant2_user`, `tenant2_admin`) to their
Tenants' organizations; without that a JWT can lack its tenant claim and the
tenant-scoped reads return nothing. Supplying both token files skips that
step, so no Keycloak admin access is required. When a Keycloak-backed identity
is used, the lab needs:

- `OSAC_KEYCLOAK_URL` set to the Keycloak base URL. Do not rely on the
  suite's cluster-domain fallback: it reads an OpenShift ingress with the
  read-only kubeconfig and is not granted there;
- `OSAC_KEYCLOAK_ADMIN_PASSWORD` for the realm's `admin` user;
- the test users above, or the private-API access that `target.tokenFile`
  grants to create them, and a password matching `OSAC_JWT_PASSWORD` for each
  user the suite logs in as.

Set the Keycloak settings in the `environment:` map, for example:

```yaml
environment:
  OSAC_KEYCLOAK_URL: https://keycloak-keycloak.apps.example.com
  OSAC_JWT_USERNAME: tenant1_admin
  OSAC_JWT_PASSWORD: change-me
  OSAC_KEYCLOAK_ADMIN_PASSWORD: change-me
```

`OSAC_JWT_PASSWORD` defaults to `foobar` in the test code. Any Keycloak-backed
identity must use a value that matches the password configured for those users
in the lab realm.

The VM cluster kubeconfig named by `OSAC_VM_KUBECONFIG` must be able to
`create`, `get`, `patch`, and `delete` the helper Pods, Secrets, and
NetworkPolicies in the test VM namespaces (`kubectl apply` reads each object
before it creates or patches it, so `get` is required even on the first run),
`get`/`list`/`watch` those Pods, `get`/`list` Events, `create` `pods/exec` to
run commands in them, read their VMIs, and check whether a namespace still
exists. The suite uses that kubeconfig's identity directly and does not
impersonate `system:admin`.

The routed ExternalIPPool is installation capacity, not a per-test object.
Before a conformance run, create a READY pool whose `spec.cidrs` are exactly
`[OSAC_EXTERNAL_IP_POOL_CIDR]`. Conformance adopts that pool and never creates
one; normal E2E retains its create-if-missing behavior.

The BMaaS suites also read catalog-item and ExternalIP-pool settings, which
have code defaults (`ci-bm-default`, `ci-bm-auto-eip`, `tenant-external-pool`,
`198.51.100.24/29`). Override them in `environment:` when your lab uses
different names or ranges: `OSAC_BMI_CATALOG_ITEM`,
`OSAC_BMI_AUTO_EIP_CATALOG_ITEM`, `OSAC_EXTERNAL_IP_POOL`,
`OSAC_EXTERNAL_IP_POOL_CIDR`, `OSAC_BMI_TEMPLATE`, `OSAC_BMI_INSTANCE_TYPE`,
`OSAC_BMH_NAMESPACE`, `OSAC_VM_TEMPLATE`, and `OSAC_VM_SSH_USER`.

#### BMaaS SSH keys

The BMaaS networking tests register a public key with the tenant and log in to
the provisioned guest with the matching private key. By default the suite
reads `/root/.ssh/id_rsa` and `/root/.ssh/id_rsa.pub`; mount or copy both files
there, readable by the image UID, or point the suite at them:

- `OSAC_BMI_SSH_IDENTITY`: private key path. Default `/root/.ssh/id_rsa`.
- `OSAC_BMI_SSH_PUBLIC_KEY`: public key path or the key material itself
  (`ssh-ed25519 ...`). Defaults to `<OSAC_BMI_SSH_IDENTITY>.pub`.
- `OSAC_BMI_SSH_PASSWORD`: optional password for the guest connectivity
  checks (`guest_ssh`). The SSH readiness probe remains key-only.
- `OSAC_BMI_SSH_USER`: guest login user. Default `fedora`.

The readiness probe always authenticates with the key at
`OSAC_BMI_SSH_IDENTITY`. The guest checks use `OSAC_BMI_SSH_USER` and, while
`OSAC_BMI_SSH_PASSWORD` is unset, the same identity file; when the password is
set they authenticate through `sshpass` and do not use the identity file.

For example:

```yaml
environment:
  OSAC_BMI_SSH_IDENTITY: /config/id_rsa
  OSAC_BMI_SSH_PUBLIC_KEY: /config/id_rsa.pub
```

Every path-valued setting is a path inside the container. Mount the directory
that holds those files read-only at the path the configuration uses, as the
container commands in [Run the suite](#5-run-the-suite) do:

```sh
podman run --rm --userns=keep-id:uid=1001,gid=1001 \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST="$digest" \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE="$release" \
  -v "$PWD/config:/config:ro,Z" \
  -v "$PWD/results/2026-11-29-full:/results:Z" \
  "$IMAGE@$digest" run
```

`config/conformance.yaml`, the kubeconfig named by `target.kubeconfig`, the
token files, and any file named under `environment:` are all resolved inside
the container, so they must live under the mounted `config/` directory.

## Related documents

- [Conformance suite design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7068-conformance-suite/design.md)
- [Conformance suite README for developers](../../../tests/conformance/README.md)
