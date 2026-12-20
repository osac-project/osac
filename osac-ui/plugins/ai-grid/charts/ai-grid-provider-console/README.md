# ai-grid-provider-console chart

The AI Grid provider console for one ACM hub: one pod with kube-auth-proxy, the console (BFF and
frontend) and `ai-grid-provider-backend`. `hack/deploy.sh` (`make deploy`) installs it with the
OAuthClient and Secrets it expects; `docs/dev-setup.md`, "Deploy to a cluster", has the details.
`values.yaml` documents every value and `values.schema.json` refuses any it doesn't list.

## Provider admins

The console is for provider admins only. Before it serves anything but `/api/v1/user` and
`/api/v1/config`, the BFF asks the hub with the caller's own token whether they may `post` to the
non-resource URL `/ai-grid/provider-console`. No server serves that path; the right exists only
for this check. The chart creates ClusterRole `ai-grid-provider-admin` with that rule, and the
Monitoring page's reads described below, and binds it to nobody. Any role with a `*`
nonResourceURLs rule for `post` (or every verb) grants it too, such as cluster-admin, so
cluster-admins already hold it. The
verb is `post` because OpenShift's `cluster-reader` may `get` every non-resource URL. Anyone else
who signs in gets "Access permissions needed", and 403 from the API and the relays, until they
are bound to the role.

Provider admins sign in with their OpenShift account on the hub, through kube-auth-proxy. Bind
OpenShift users and groups of the hub. An organization's identity provider and its groups are
unrelated: organization users never reach this console.

Grant access with `oc` (needs cluster-admin, or the right to bind the role):

```sh
oc adm policy add-cluster-role-to-group ai-grid-provider-admin <group>
oc adm policy add-cluster-role-to-user ai-grid-provider-admin <user>
# and to take it away
oc adm policy remove-cluster-role-from-group ai-grid-provider-admin <group>
oc adm policy remove-cluster-role-from-user ai-grid-provider-admin <user>
```

Or with the chart's values, which keep the list in the release (for example in the GitOps
repository that installs it). Non-empty lists create ClusterRoleBinding `ai-grid-provider-admins`:

```yaml
providerAdmins:
  groups: [ai-grid-provider-admins]
  users: [alice]
```

Check a user with `oc auth can-i post /ai-grid/provider-console --as=<user> [--as-group=<group>]`,
the same question the BFF asks (`oc adm policy who-can` can't evaluate non-resource URLs).
`helm uninstall` deletes the ClusterRole and the chart's binding. Bindings made with
`oc adm policy` stay and take effect again when the chart is reinstalled.

The role lets a provider admin into the console and grants the reads its Monitoring page needs,
and no writes. The Monitoring page reads the hub's Perses through the BFF's Perses relay, which
forwards the caller's own token:

- **Perses** asks the hub whether the caller may `get` the PersesDashboards and PersesDatasources
  in the `console.perses.project` namespace and the PersesGlobalDatasources. The role grants `get`
  on those three resources in every namespace, and `list` so a provider admin can `oc get` them.
  It grants no Secrets.
- **Metrics.** Perses sends the caller's token on to the datasource. ACM's `rbac-query-proxy`
  returns metrics only for the managed clusters whose namespaces the caller can see, so the role
  grants `get` and `list` on namespaces. A provider admin therefore sees the name of every
  namespace on the hub and the metrics of every managed cluster. The proxy caches each token's
  project list for a while, so an admin whose queries already reached it before the upgrade, with
  Perses reads granted separately, might see no metrics until that cached list expires.
- **Usage logs.** A datasource that authenticates with its own Secret, such as cluster-gitops'
  `usage-logs-all`, needs nothing more from the caller.

Before this check, the console asked whether the caller may `patch` ManagedClusters. On ACM hubs
the `open-cluster-management:hypershift-addon:agent` ClusterRoleBinding grants that to
`system:authenticated`, so every OpenShift user was let in. Upgrading leaves out every admin who
is not a cluster-admin until they are bound to the new role.

## OSAC UI plugin

The console provides Overview, Monitoring, Grid clusters, Models, and Subscriptions
in OSAC UI. Manage tenants under Administration > Tenants.

Set `console.plugin.enabled` to run the BFF with OSAC authentication. The BFF
verifies the caller's Keycloak access token and allows access to OSAC admins
with the `admins` group or the `cloud-provider-admin` realm role. The Service
exposes the HTTPS listener to the OSAC proxy, and the Route serves the public
plugin assets under `/plugins/ai-grid-provider-console/`. When
`console.hubOAuth.url` is also set, the chart adds a sibling Route for
`/oauth/callback` on the configured callback host. Set the same host in
`route.host` when using an explicit plugin assets hostname. Register the HTTPS callback URL with
the hub OAuth client and set `console.hubOAuth.returnDefault` to an
absolute HTTPS URL on the OSAC UI origin. Use `console.hubOAuth.existingSecret`
for confidential client credentials. The hub sign-in is requested by
Monitoring as needed. Provider API authorization continues to use the
validated OSAC session. The BFF keeps pending OAuth flows and hub tokens
in memory, so the callback must reach that deployment's single replica.

The BFF caches a hub grant by the verified OSAC account's subject and preferred
username. Any OSAC session for that account can reuse the grant while it has a
valid OSAC access token and provider admin access. Logging out of OSAC leaves
the grant cached for later sessions until the hub rejects it or its cache
lifetime ends. The cache uses the OAuth token's reported lifetime, capped at
eight hours, or one hour when the hub omits a positive lifetime. Restarting the
BFF clears the cache.

When the console runs outside the hub, also set `console.hubOAuth.apiUrl` to
the hub's reachable HTTPS API endpoint. The BFF verifies the OAuth token
against this endpoint. For private certificates, set
`console.hubOAuth.caBundleConfigMapName` to a ConfigMap in the release namespace
with the PEM CA certificates for the hub API and OAuth endpoints. The chart
mounts the `ca.crt` key by default. Override it with
`console.hubOAuth.caBundleKey`. Leaving these settings unset uses the in-cluster
API URL and CA, with system roots also trusted for hub OAuth.

Set `console.plugin.oidcIssuerUrl` and `console.plugin.oidcClientId` to the values
used by OSAC UI. For a private issuer CA, configure
`console.plugin.caBundleConfigMapName` and `console.plugin.caBundleKey` for the
BFF's token validation. When the backend uses the same private CA for Keycloak
Admin API calls, also configure [its trust bundle](#trusted-cas).

Monitoring uses `console.perses`. With hub OAuth enabled, Perses receives the
hub access token. Otherwise configure Perses to accept the OSAC user's access
token. Restrict the configured project and global datasources to trusted
destinations.

See the [plugin guide](../../README.md) for building the image, registering the
remote in `ui.plugins`, and configuring the OSAC proxy's TLS trust.

## Remote Perses

A console outside the hub can use a reachable Perses HTTPS endpoint. Set
`console.perses.url` and `console.perses.project`. If the URL host differs
from the DNS name on the server's certificate, set `console.perses.serverName`
to that certificate name. If the console lacks DNS for the URL host, an optional
`console.hostAliases` entry maps it to the reachable IP inside the console pod.

Keep a ConfigMap in the release namespace with the CA that issued the remote
Perses certificate. Set `console.perses.caBundleConfigMapName` to that ConfigMap.
The chart mounts `ca.crt` by default or the key named by
`console.perses.caBundleKey`. The BFF uses this CA instead of
`console.perses.caFile`. Without the ConfigMap, the existing `caFile` setting
still defaults to the local OpenShift service CA. After changing the CA,
restart the console pod to reload it.

```yaml
console:
  hostAliases:
    - ip: 192.0.2.10
      hostnames: [perses.example.net]
  perses:
    url: https://perses.example.net:18443
    project: ai-grid
    serverName: perses.monitoring.svc
    caBundleConfigMapName: hub-perses-ca
```

Perses must accept the caller's existing access token. These settings apply in
standalone and plugin deployments.

## Images

Each image is `repository:tag`, `repository@digest`, or `repository:tag@digest` when both are set.

- **Backend** (`images.backend`): the build of the backend commit in `.backend-api-version`,
  `ghcr.io/ai-grid-cloud/ai-grid-provider-backend:sha-<commit>` with its digest. That is the commit
  the console's API is generated from, and a console ships with the backend it was built against:
  a newer backend can refuse what an older console sends. `make backend-pin SHA=<commit>` sets it,
  with `manifests/base` and `hack/test-chart-kind.sh`, and `make check-generated-api` fails CI when
  one of them names another build. Override it only to run a backend you built yourself.
- **Console** (`images.console`): `latest` by default. A chart in this repository can't name the
  build of its own commit, which is published only after the commit merges. Set `images.console.tag`
  to `sha-<commit>` (or a digest) when you install; `make deploy` requires `TAG`. Once the chart is
  published, the plan is to stamp the console's tag and digest at release time, as OSAC's
  `osac-installer` does in `.github/workflows/publish-charts.yaml` ("Update image tags in
  values.yaml", before `helm package`).
- **Proxy** (`images.authProxy`): `quay.io/opendatahub/odh-kube-auth-proxy:latest`; the kind test
  pins a digest.

## Identity provider secrets

An organization's identity provider names the Secret that holds its OIDC client secret (key
`client-secret`), never the secret itself (`config.client_secret_secret_name`; the backend reads
the Secret's namespace from `AI_GRID_IDP_SECRET_NAMESPACE` in ai-grid-provider-backend's
`cmd/ai-grid-provider-backend/main.go`). By default the chart creates
namespace `ai-grid-idp-secrets` for those Secrets, sets the backend's `AI_GRID_IDP_SECRET_NAMESPACE`
to it, and lets the backend `get` Secrets there: not list, watch or write them. A provider admin
creates each Secret before creating the organization:

```sh
oc -n ai-grid-idp-secrets create secret generic acme-idp --from-literal=client-secret=CLIENT_SECRET
```

Replace `CLIENT_SECRET` with the client secret from the organization's identity provider.

- `backend.idpSecrets.namespace` moves it to another namespace. Keep only identity provider client
  secrets in it, because the backend can get every Secret there. The chart refuses the release
  namespace, which holds the console's own credentials.
- `backend.idpSecrets.createNamespace=false` uses a namespace that already exists or something else
  owns. Helm keeps the namespace it creates on uninstall, so the Secrets in it survive. Argo CD keeps it
  too: it doesn't prune it or delete it with the Application.
- `backend.idpSecrets.enabled=false` renders none of this. Creating an organization with an identity
  provider then fails.

`manifests/idp-secrets` holds the same objects for an install from `manifests/base`.

## Trusted CAs

The backend calls the Git repository (`backend.git.url`) and Keycloak over HTTPS, and trusts the
public CAs of its image's CA bundle. A server whose certificate comes from a private CA, or is
self-signed, fails with `x509: certificate signed by unknown authority`: for the Git repository,
Models and Subscriptions answer Unavailable.

`backend.trustedCABundle` adds CAs: the chart mounts key `ca-bundle.crt` of a ConfigMap as
`/etc/pki/tls/certs/ai-grid-trusted-ca-bundle.crt`, in the backend's container only. The backend, a
Go binary, trusts every certificate in that directory as well as its image's bundle, which stays.
Two ways to give it the ConfigMap:

- `configMapName: <name>`: a ConfigMap you keep in the release namespace, whose key `ca-bundle.crt`
  holds only your CAs, PEM-encoded. The backend trusts them and its image's bundle, and nothing else
  changes. Not together with `inject`.

  ```sh
  oc -n <release namespace> create configmap company-ca --from-file=ca-bundle.crt=company-ca.pem
  ```

- `inject: true` (OpenShift only), for a cluster that already keeps its private CAs in
  `proxy/cluster` `spec.trustedCA` (see "Configuring a custom PKI" in the OpenShift documentation;
  changing it changes the trusted CAs of the whole cluster). The chart creates ConfigMap
  `<fullnameOverride>-trusted-ca-bundle` (`ai-grid-provider-console-trusted-ca-bundle` by default),
  empty and labeled `config.openshift.io/inject-trusted-cabundle: "true"`, which OpenShift fills with
  the cluster's system CAs and the CAs of `spec.trustedCA`. The backend then also trusts the
  cluster's system CAs, which the cluster's updates maintain: a CA the image's updates distrust, as
  they did the compromised eMudhra CAs, stays trusted while the cluster's bundle still holds it. The
  bundle doesn't hold the cluster's default ingress CA (`openshift-config-managed`
  `default-ingress-cert`): for a Keycloak Route signed by it, use `configMapName` with that CA.

The pod, all three containers, waits until the ConfigMap has key `ca-bundle.crt`; with `inject` on
a cluster that doesn't fill it, it waits for good. Nothing checks what the key holds: with an empty
or wrong value the backend starts, and its calls fail with `x509: certificate signed by unknown
authority`. The backend reads the CAs once, when it first needs them: after the ConfigMap changes,
a CA added or removed, restart it
(`oc -n <release namespace> rollout restart deployment/ai-grid-provider-console`).
Don't set `SSL_CERT_DIR` in the backend's container: it replaces the directories Go reads, so the
added file is ignored. (`SSL_CERT_FILE` replaces only the image's bundle file.)

Argo CD on the hub reads the same repository to deliver Models and Subscriptions, and trusts its own
list of CAs: add your CA to Argo CD's repository certificates as well.

## Timeouts

A call goes through the OpenShift router, then kube-auth-proxy, then the BFF, and each waits for the
next. The BFF answers within its 60s server write timeout (a write to the backend is bounded by
`BACKEND_WRITE_TIMEOUT`, 30s by default and at most 50s; `docs/bff.md`). So the two in
front of it wait longer, and a slow model or subscription write ends in the BFF's own answer rather
than a proxy's 504:

- `route.timeout` (default `70s`): the Route's `haproxy.router.openshift.io/timeout`. OpenShift's
  default is 30s.
- `authProxy.upstreamTimeout` (default `65s`): kube-auth-proxy's `--upstream-timeout`. Its own
  default is 30s.

Keep `route.timeout` longer than `authProxy.upstreamTimeout`, and both longer than 60s.
`hack/check-chart.sh` checks the defaults, and the schema refuses a value that isn't a duration.

## Model hardware

The Deploy model wizard offers a **Hardware** choice: each one fills in the model's CPU, memory and
accelerators, sets its runtime image, and adds its environment variables. The provider admin
defines the list in `console.models.hardware`. The chart passes it to the BFF as `MODEL_HARDWARE`
(JSON), and the wizard reads it from `GET /api/v1/config`. The defaults live in `values.yaml`, which
documents each field: **NVIDIA GPU** (selected first; no image, so the cluster's default vLLM image
for NVIDIA GPUs runs) and **CPU only** (OpenShift AI 3.6's vLLM CPU image and settings). The BFF
keeps a copy of the same two (`config.DefaultModelHardware`) for a local run without
`MODEL_HARDWARE`, and for an empty list; `hack/check-chart.sh` fails when the two copies differ.

A hub's list, in its GitOps repository, replaces the default one whole, and its first entry is the
wizard's default. Repeat the default entries you keep. `values.schema.json` refuses an entry the
BFF would refuse at start (an unknown or misspelled field, an id that isn't a DNS label, an
accelerator that isn't a Kubernetes extended resource name, an image with spaces, an `imageName` without an image or with leading or trailing spaces, a CPU or memory
the wizard doesn't take, accelerators without an accelerator), and the template refuses an id used
twice. Changing the list restarts the console's pod, since the BFF reads it at start; models already
deployed keep what they were deployed with. Editing a model starts on the entry it runs on (its
accelerator, or for CPU only the entry's environment variables; not its image), if any, without
changing the model; selecting another entry there applies that entry's image, environment and
resources.

In GitOps, keep the list with the console's other values in the GitOps repository: the values file,
or `spec.source.helm.valuesObject`, of the Argo CD Application that installs this chart. For
example, NVIDIA GPU first, then AMD GPU and CPU only:

```yaml
console:
  models:
    hardware:
      - id: nvidia-gpu
        label: NVIDIA GPU
        description: For clusters with NVIDIA GPUs.
        accelerator: nvidia.com/gpu
        defaults: { accelerators: 1, cpu: "2", memory: 16Gi }
      - id: amd-gpu
        label: AMD GPU
        description: For clusters with AMD Instinct GPUs.
        accelerator: amd.com/gpu
        # An image built for ROCm: without one, the cluster's default vLLM image, built for NVIDIA
        # GPUs, would run.
        image: registry.example.com/vllm/vllm-rocm@sha256:<digest>
        defaults: { accelerators: 1, cpu: "4", memory: 32Gi }
      - id: cpu
        label: CPU only
        description: For x86_64 clusters without GPUs.
        image: registry.redhat.io/rhaii/vllm-cpu-rhel9@sha256:0ec0f5ff9a5ff263f58db0cfb19e3d7eef24b94c2d8629fe5145f5a8747e28c9
        imageName: vLLM CPU 0.18.0 (OpenShift AI 3.6) # shown in the wizard; bump it with the digest
        env: { VLLM_CPU_KVCACHE_SPACE: "4", OMP_NUM_THREADS: "4" }
        defaults: { cpu: "4", memory: 8Gi }
```

The wizard sends no presets (`spec.base_refs`), whose names carry the OpenShift AI version and so
exist only on clusters with that version. A model's own image and environment are applied over
KServe's default preset, which is for NVIDIA GPUs. So the wizard lets a model leave the runtime
image empty only on `nvidia.com/gpu`, where the cluster's default vLLM image runs; any other
hardware needs an image, from its entry or typed in.

This console needs a backend that accepts a model without a runtime image and without presets.
With an older backend, deploying NVIDIA GPU with an empty image is refused with the backend's
message: enter an image, or move the backend (`images.backend`) to a build that accepts it. Nothing in a model selects nodes by
architecture: OpenShift AI's CPU preset also sets `kubernetes.io/arch: amd64`, which the backend's
model API has no field for, so place a CPU model on x86_64 clusters only.
