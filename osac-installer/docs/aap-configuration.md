# AAP Configuration

The OSAC automation backend (AAP) receives its runtime configuration via
Kubernetes ConfigMaps and Secrets that are mounted into AAP instance group
execution pods via `envFrom`. This makes every key available as an environment
variable during playbook execution.

Two instance groups carry networking and CaaS settings:

- `cluster-fulfillment-ig` (`aap.instanceGroups.clusterFulfillment`): CaaS
  settings such as the hosted-cluster and external-access DNS settings below.
- `network-fulfillment-ig` (`aap.instanceGroups.networkFulfillment`): the
  network managers' settings (`config`, a ConfigMap) and credentials
  (`secret`, a Secret), written verbatim. Each key starts with the manager's
  registration name in upper case, for example `NETRIS_CONTROLLER_URL`,
  `NETRIS_PASSWORD` or `NETRIS_SITE_ID`. See
  [Networking configuration](network-backend.md).

Netris manager settings and credentials are read directly from
`aap.instanceGroups.networkFulfillment.config` and `.secret` by generic
networking jobs. They are not selected through a `NETWORK_CLASS` environment
variable. See [shared CaaS endpoint lifecycle](network-backend.md#shared-caas-endpoint-lifecycle)
for the endpoint flow and upgrade guidance.

## How It Works

Instance group ConfigMaps and Secrets are managed by the osac-aap subchart
via Helm values under `aap.instanceGroups.*`. Configure them in your values
file and they are applied during `make install-osac`.

## Storage management TLS

`aap.instanceGroups.storageFulfillment.enable_certificate_validation` defaults
to `true`. AAP passes the setting as `OSAC_STORAGE_VALIDATE_CERTS` through the
`storage-operations-ig` ConfigMap to the storage and compute workers. The Kind
`dev-full` installer passes the same value to the AWX job environment. The
development profiles set it to `false` for lab endpoints.

Storage and compute workers mount the `ca-bundle` ConfigMap when available.
For private storage trust, set `aap.configAsCode.storageCaBundleConfigMap`
to the ConfigMap name in the worker namespace. Match the infrastructure
chart's `certs.caBundle.configMap` when using its trust-manager Bundle. The
named ConfigMap and its `bundle.pem` key are required for those workers.
Standalone AAP administrators can set `OSAC_STORAGE_CA_CONFIGMAP` in the
config-as-code environment and must supply the ConfigMap in the worker namespace.

VAST uses the mounted CA file when available and verifies against the
execution environment's trusted roots otherwise. A dedicated NetApp backend
requires a CA file to configure Trident verification. An execution environment
with a separately mounted CA file can set `OSAC_STORAGE_CA_BUNDLE_PATH` for
both providers. Replace any worker `VAST_VALIDATE_CERTS` or
`NETAPP_VALIDATE_CERTS` entries with the Helm setting, or set
`OSAC_STORAGE_VALIDATE_CERTS` directly in manually managed worker ConfigMaps.
For private CA installation and NetApp rotation, use the shared bundle
procedure. [Shared CA bundle procedure](../../docs/guides/installation/helm-deployment-guide.md#adding-ca-roots-to-the-shared-bundle-at-runtime)

## ConfigMap Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `EXTERNAL_ACCESS_BASE_DOMAIN` | `box.massopen.cloud` | Base domain for cluster DNS records |
| `EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS` | `box.massopen.cloud` | Comma-separated list of allowed domains |
| `EXTERNAL_ACCESS_API_INTERNAL_NETWORK` | `hypershift` | Internal network for API access |
| `HOSTED_CLUSTER_BASE_DOMAIN` | `hosted.` plus the hub's apps domain without `apps.` | Base domain for hosted clusters. The chart sets this default from the hub `Ingress`; `box.massopen.cloud` is only the playbook fallback when the variable is absent |
| `HOSTED_CLUSTER_CONTROLLER_AVAILABILITY_POLICY` | `HighlyAvailable` | Control plane HA policy |
| `HOSTED_CLUSTER_INFRASTRUCTURE_AVAILABILITY_POLICY` | `HighlyAvailable` | Infrastructure HA policy |
| `DNS_CLASS` | `dns.route53.dns` | DNS backend driver role (see [DNS Backend](dns-backend.md)) |
| `DNS_ZONE` | `EXTERNAL_ACCESS_BASE_DOMAIN` | DNS zone for record management |

## Secret Variables

Values must be **plaintext** — the script base64-encodes them when patching the
Kubernetes Secret. Do not pre-encode them.

| Variable | Description |
|----------|-------------|
| `AWS_ACCESS_KEY_ID` | AWS credentials for Route53 DNS |
| `AWS_SECRET_ACCESS_KEY` | AWS credentials for Route53 DNS |

Network manager credentials go in `aap.instanceGroups.networkFulfillment.secret`
(Secret `network-fulfillment-ig`).

> **Note on SSH keys:** SSH private keys are not set via environment variables.
> They must be added directly to the `cluster-fulfillment-ig` Kubernetes Secret.

## Reference

See `../osac-aap/config/base/configmap-cluster-fulfillment-ig-example.yaml` and
`../osac-aap/config/base/secret-cluster-fulfillment-ig-example.yaml` for full
examples.
