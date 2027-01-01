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

## Block StorageClass filesystem type

Set the storage worker environment through Helm:

```yaml
aap:
  instanceGroups:
    storageFulfillment:
      enabled: true
      config:
        OSAC_STORAGE_BLOCK_FSTYPE: "ext4"
```

The default for new native VAST, LVMS/TopoLVM, and direct Trident block classes
is `ext4`; OSAC CSI File-policy classes do not consume this setting.
An empty Helm value is omitted, leaving the worker default
in effect. An explicitly empty worker environment value is rejected when a new
block class consumes it. See the canonical
[AAP filesystem configuration](../../osac-aap/docs/aap-configuration.md#block-storageclass-filesystem-type)
for override precedence, provider coverage, and existing-class behavior.

## How It Works

Instance group ConfigMaps and Secrets are managed by the osac-aap subchart
via Helm values under `aap.instanceGroups.*`. Configure them in your values
file and they are applied during `make install-osac`.

## ConfigMap Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `EXTERNAL_ACCESS_BASE_DOMAIN` | `box.massopen.cloud` | Base domain for CaaS API and ingress DNS records. When set for CaaS, it must equal `HOSTED_CLUSTER_BASE_DOMAIN`. |
| `EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS` | `box.massopen.cloud` | Comma-separated list of allowed domains |
| `EXTERNAL_ACCESS_API_INTERNAL_NETWORK` | `hypershift` | Internal network for API access |
| `HOSTED_CLUSTER_BASE_DOMAIN` | Deployment-specific | HostedCluster certificate base domain. For CaaS, when either base domain is set both must be equal; Helm rejects a mismatched pair. |
| `HOSTED_CLUSTER_CONTROLLER_AVAILABILITY_POLICY` | `HighlyAvailable` | Control plane HA policy |
| `HOSTED_CLUSTER_INFRASTRUCTURE_AVAILABILITY_POLICY` | `HighlyAvailable` | Infrastructure HA policy |
| `DNS_CLASS` | `dns.route53.dns` | DNS backend driver role (see [DNS Backend](dns-backend.md)). Cannot change while a Cluster exists. |
| `DNS_ZONE` | `EXTERNAL_ACCESS_BASE_DOMAIN` | Authoritative DNS zone for record management; it may differ from the base domain. Cannot change while a Cluster exists. |
| `DNS_SERVER` | — | Optional IPv4 address, IPv6 address or host name that the unsigned endpoint readiness probe queries. Not used to send updates; see [DNS Backend](dns-backend.md#rfc-2136-configuration-bind) |
| `DNS_RFC2136_SERVER` | — | Literal IPv4 or IPv6 address of the primary DNS server that accepts RFC 2136 dynamic updates for the `dns.rfc2136.dns` backend. Required when that backend is selected; host names are not supported |
| `DNS_RFC2136_PORT` | `53` | Port on the update server that accepts RFC 2136 dynamic updates |
| `DNS_RFC2136_PROTOCOL` | `tcp` | Transport for updates and signed verification: `tcp` or `udp` |
| `DNS_RFC2136_KEY_NAME` | — | TSIG key name, in DNS name form, that signs RFC 2136 updates. Required when the backend is selected |
| `DNS_RFC2136_KEY_ALGORITHM` | `hmac-sha256` | TSIG algorithm for RFC 2136 updates: `hmac-sha224`, `hmac-sha256`, `hmac-sha384` or `hmac-sha512`. HMAC-MD5 and HMAC-SHA1 are not accepted |
| `CI_GUEST_INGRESS_IP_RANGE` | — | Provider-reserved IPv4 range (`first-last`) for guest ingress VIPs. Required by the CI CaaS template (`osac.templates.ocp_ci_small`): each ClusterOrder claims one address from the range for its `*.apps` record. Guest cluster provisioning fails loudly when it is missing |

When CaaS and the cluster-fulfillment instance group are enabled, the chart
rejects a mismatched pair of base domains: setting only one is a mismatch.
Both empty keeps the playbook defaults. Before an upgrade, the installer compares the
proposed CaaS DNS settings with
the running `cluster-fulfillment-ig` configuration and lists Clusters through
Fulfillment. A change to `EXTERNAL_ACCESS_BASE_DOMAIN`, `DNS_ZONE`, or
`DNS_CLASS` is rejected while any Cluster remains; delete the Clusters first.
The guard runs whenever the cluster-fulfillment instance group is enabled,
including an upgrade that disables CaaS. It reads the public capabilities
endpoint first and skips the Cluster listing when CaaS is not enabled in the
running release, because a CaaS-disabled Fulfillment neither serves the
private Clusters API nor has live Clusters; this also lets an upgrade enable
CaaS for the first time.
Because a disabled Fulfillment cannot serve or clean up Clusters, the guard
also rejects disabling CaaS while Clusters still exist, even when the DNS
settings do not change. Delete the Clusters first, then disable CaaS.
The guard runs as a Helm pre-upgrade and pre-rollback hook. Helm runs rollback
hooks from the revision being restored, so a rollback to a revision created
before this guard is not protected: delete every Cluster before such a
rollback.

## Secret Variables

Values must be **plaintext** — the script base64-encodes them when patching the
Kubernetes Secret. Do not pre-encode them. The TSIG secret is already a base64
string: paste the `secret` value from `tsig-keygen` or the server's key file
unchanged, and the script encodes that string once more for Kubernetes.

| Variable | Description |
|----------|-------------|
| `AWS_ACCESS_KEY_ID` | AWS credentials for Route53 DNS |
| `AWS_SECRET_ACCESS_KEY` | AWS credentials for Route53 DNS |
| `DNS_RFC2136_KEY_SECRET` | Base64 TSIG secret for the `dns.rfc2136.dns` backend (see [DNS Backend](dns-backend.md)) |

Network manager credentials go in `aap.instanceGroups.networkFulfillment.secret`
(Secret `network-fulfillment-ig`).

> **Note on SSH keys:** SSH private keys are not set via environment variables.
> They must be added directly to the `cluster-fulfillment-ig` Kubernetes Secret.

## Reference

See `../osac-aap/config/base/configmap-cluster-fulfillment-ig-example.yaml` and
`../osac-aap/config/base/secret-cluster-fulfillment-ig-example.yaml` for full
examples.
