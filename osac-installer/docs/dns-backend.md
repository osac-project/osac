# DNS Backend Configuration

The DNS backend controls how hosted clusters get their DNS records created and
deleted during provisioning. A pluggable dispatcher (`dns.api.dns`) delegates
to a configurable backend driver selected by the `DNS_CLASS` environment
variable.

For general AAP configuration see [AAP Configuration](aap-configuration.md).

## Supported Backends

| `DNS_CLASS` | Collection | Description |
|-------------|------------|-------------|
| `dns.route53.dns` (default) | `dns.route53` | AWS Route 53 |
| `dns.rfc2136.dns` | `dns.rfc2136` | RFC 2136 dynamic updates signed with a TSIG key, validated with BIND |
| `dns.noop.dns` | `dns.noop` | No-op — skips DNS record management |

The **noop** backend performs no DNS create or delete operations. It
logs a generic guidance message without exposing record names or
values, and returns success. Use it in lab or CI environments where
DNS is handled externally or where cluster domains are resolved
through other means (e.g., wildcard records, `/etc/hosts`, or a
local DNS server). Clusters provisioned with the noop backend are
not reachable by domain name unless the required records are created
out of band.

## ConfigMap Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `DNS_CLASS` | `dns.route53.dns` | Fully-qualified Ansible role name of the DNS driver |
| `DNS_ZONE` | Value of `EXTERNAL_ACCESS_BASE_DOMAIN` | DNS zone to operate in (e.g., `box.massopen.cloud`) |

For CaaS, `EXTERNAL_ACCESS_BASE_DOMAIN` and `HOSTED_CLUSTER_BASE_DOMAIN` must
both be set to the same value so public names match the HostedCluster
certificate domain. The installer rejects a missing or mismatched value and
prevents changing `EXTERNAL_ACCESS_BASE_DOMAIN`, `DNS_ZONE`, or `DNS_CLASS`
while any Cluster exists. Rolling back to a revision created before this guard
is not protected by it; delete every Cluster first.

## Route 53 Configuration

The default Route 53 backend requires AWS credentials to manage DNS records.

### Secret Variables

Values must be plaintext — the script base64-encodes them automatically.

| Variable | Description |
|----------|-------------|
| `AWS_ACCESS_KEY_ID` | AWS access key with Route 53 permissions |
| `AWS_SECRET_ACCESS_KEY` | AWS secret access key |

The AWS IAM user or role must have permissions to create, modify, and delete
records in the target Route 53 hosted zone.

## RFC 2136 Configuration (BIND)

The `dns.rfc2136.dns` backend manages CaaS cluster endpoint records on a
provider-operated authoritative DNS primary using RFC 2136 dynamic updates
signed with a TSIG key.

The implementation is validated with ISC BIND. Other RFC 2136-capable
servers (PowerDNS, Knot DNS and others) are not validated and are not
supported, even where the protocol is compatible.

Selecting this backend requires the marker-aware operator, AAP automation
and installer components of the same coordinated release; installer
enablement is completed by
[OSAC-8251](https://redhat.atlassian.net/browse/OSAC-8251).

### Endpoint records and publish markers

Each cluster owns these records, derived from the HostedCluster name
(`<cluster>`) and DNS base domain (`<base>`):

| Owner name | Value |
|------------|-------|
| `api.<cluster>.<base>` | API ExternalIP address |
| `api-int.<cluster>.<base>` | API ExternalIP address |
| `*.apps.<cluster>.<base>` | Ingress ExternalIP address |

The ClusterOrder controller holds each endpoint's attachment IP and
persists an endpoint generation before dispatching DNS jobs. Publication
only proceeds after the marker for that generation is active on the
primary. Each endpoint has one stable TXT marker:

| Marker owner name | Endpoint |
|-------------------|----------|
| `_osac-publish-api.<cluster>.<base>` | API |
| `_osac-publish-ingress.<cluster>.<base>` | Ingress |

The marker contains exactly one string, `active:<generation>` or
`revoked:<generation>`, where the generation is a positive integer that
starts at `1` and never decreases for that marker name. Every write is a
single signed transaction that also checks the marker:

- **Initialize** requires the marker name to be absent and creates
  `active:1`.
- **Publish** requires the marker to contain `active:<N>` and replaces the
  endpoint A RRsets with the intended address and TTL (1800 seconds by
  default). It never creates or restores a marker.
- **Revoke and remove** requires `active:<N>` (or the exact revoked
  predecessor), replaces it with `revoked:<N>` and deletes the endpoint A
  RRsets in the same transaction. Retries require `revoked:<N>`.
- **Activate replacement** advances `revoked:<N>` to `active:<N+1>` only
  after generation `N` cleanup is verified and its IP released.

Revoked markers are retained indefinitely. Do not delete one to make a
cluster name reusable: the retained marker is what makes BIND reject a
delayed write after revocation, and a replacement advances the marker in
place only when the controller can prove the predecessor belongs to the
same endpoint lifecycle. If ownership cannot be proven, a new cluster name
is required.

Because the marker check and the record change happen in one signed
transaction, a delayed publication job cannot recreate records after
revocation, and stale cleanup cannot modify a newer generation's records.

The publication jobs keep their existing unsigned readiness probes
(see `DNS_SERVER` below), which are separate from the signed dynamic
updates and signed verification queries, both of which go only to
`DNS_RFC2136_SERVER`.

### Supported callers

Only the generation-aware ClusterOrder endpoint jobs may write through
this backend. The following markerless paths are rejected before any DNS
write and must not be used with `dns.rfc2136.dns`:

- the NICo template (`osac.templates.ocp_4_20_small_nico`) and the CI
  template (`osac.templates.ocp_ci_small`) external-access steps,
- direct `dns.api.dns` dispatcher calls (its `create` and `delete` entry
  points reject RFC 2136),
- the driver's own legacy `create` and `delete` entry points,
- any ClusterOrder DNS operation without persisted generation data.

These paths continue to work unchanged with `dns.route53.dns` and
`dns.noop.dns`. The base domain of every DNS-managed cluster must be
listed in `EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS`; the guard runs before
marker writes. When it rejects the very first marker initialization, the
job reports an explicit pre-write rejection and the controller can release
the endpoint IP during deletion without a cleanup job, because no DNS
write was possible. A later publish rejection, timeout or unknown launch
does not establish this and keeps the IP held.

### ConfigMap Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `DNS_CLASS` | — | `dns.rfc2136.dns` |
| `DNS_ZONE` | Cluster base domain | The zone configured on the DNS server (its SOA owner name). The driver uses an explicit `DNS_ZONE` first, then the persisted HostedCluster base domain. Every managed A owner and marker must be inside the zone at a label boundary |
| `DNS_RFC2136_SERVER` | — (required) | Literal IPv4 or IPv6 address of the primary server that accepts updates. Host names are not supported |
| `DNS_RFC2136_PORT` | `53` | Server port |
| `DNS_RFC2136_PROTOCOL` | `tcp` | `tcp` or `udp` |
| `DNS_RFC2136_KEY_NAME` | — (required) | TSIG key name in DNS name form |
| `DNS_RFC2136_KEY_ALGORITHM` | `hmac-sha256` | `hmac-sha224`, `hmac-sha256`, `hmac-sha384` or `hmac-sha512`. HMAC-MD5 and HMAC-SHA1 keys are not accepted |
| `DNS_SERVER` | — | Optional IPv4 address, IPv6 address or host name that the unsigned readiness probe queries after publication. When it is omitted, the probe uses the execution environment's resolver, or the zone's authoritative nameserver if `EXTERNAL_ACCESS_DNS_WAIT_USE_AUTHORITATIVE` is `true`. It is not used to send updates. If it points at the update server, that server must answer unsigned UDP queries from the AAP job pods |

The chart schema requires the server, key name and secret when RFC 2136 is
selected once installer enablement lands; until then set all three
explicitly. Omit an optional setting to use its default. `DNS_SERVER` and
`EXTERNAL_ACCESS_DNS_WAIT_USE_AUTHORITATIVE` are existing AAP settings
that the chart schema does not expose yet.

### Secret Variables

| Variable | Description |
|----------|-------------|
| `DNS_RFC2136_KEY_SECRET` | Base64 TSIG key material as supplied by BIND (required) |

```yaml
aap:
  instanceGroups:
    clusterFulfillment:
      config:
        DNS_CLASS: "dns.rfc2136.dns"
        DNS_ZONE: "clusters.example.com"
        EXTERNAL_ACCESS_BASE_DOMAIN: "clusters.example.com"
        EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS: "clusters.example.com"
        HOSTED_CLUSTER_BASE_DOMAIN: "clusters.example.com"
        DNS_RFC2136_SERVER: "192.0.2.53"
        DNS_RFC2136_KEY_NAME: "osac-caas-update"
      secret:
        DNS_RFC2136_KEY_SECRET: "<base64 TSIG secret>"
```

The TSIG secret is already a base64 string: paste the `secret` value from
`tsig-keygen` or the server's key file unchanged. The install script
base64-encodes it once more for the Kubernetes Secret, so do not pre-encode
it again.

The driver validates its settings before it contacts the server and fails
with a message that names the variable to fix. The TSIG secret never
appears in job output, logs, error messages or events, and the driver's own
output does not include record names or addresses. Existing
administrator-facing CaaS diagnostics can still identify the affected
record and job. Record management contacts only `DNS_RFC2136_SERVER`: no
Internet access or external DNS provider is needed for it.

### BIND setup example

The server must be authoritative (primary) for `DNS_ZONE`, accept signed
dynamic updates from the AAP job pods, and answer queries for the zone
from the hub, the cluster nodes and the tenant clients' resolvers.

Generate a dedicated key and restrict what it may change. CaaS replaces
and deletes whole endpoint A RRsets and writes the marker TXT RRsets, so
the key needs `A` and `TXT` update rights inside the zone and nothing
else. Prefer a dedicated zone (or delegated subtree) for cluster
endpoints, and use separate TSIG keys with non-overlapping writable names
for any other DNS write scope on the same server, such as the VM DNS
effort ([OSAC-6156](https://redhat.atlassian.net/browse/OSAC-6156)):
a shared broad key can affect unrelated records.

```bash
# On the BIND primary
umask 077
tsig-keygen -a hmac-sha256 osac-caas-update > /etc/named/osac-caas-update.key
chown root:named /etc/named/osac-caas-update.key
chmod 640 /etc/named/osac-caas-update.key
# The key's "secret" value is DNS_RFC2136_KEY_SECRET.
```

```text
include "/etc/named/osac-caas-update.key";

zone "clusters.example.com" {
    type primary;
    file "dynamic/clusters.example.com.db";
    update-policy {
        grant osac-caas-update subdomain clusters.example.com. A TXT;
    };
};
```

`subdomain` scopes the key to names inside `clusters.example.com.` and to
the listed record types. To tighten it further, split API and ingress into
their own zones, or wrap individual rules per owner-name pattern if your
policy requires it. Keep the journal and the zone file together so marker
state survives a restart: never restore a zone file from a snapshot that
predates the current marker state, and never resume writes or release a
held IP against a primary whose marker state is unverified.

BIND configuration points:

- The AAP job pods on the hub can reach `DNS_RFC2136_SERVER` on the
  configured port and protocol.
- The server answers unsigned queries for the zone from everything that
  resolves it: the resolvers clients and cluster nodes use, the hub, and
  the readiness probe. BIND's default `allow-query` (any) covers all of
  these. If you restrict it, keep those networks:
  `allow-query { <hub-egress-network>; <resolver-networks>; };`. A
  key-only `allow-query` refuses the unsigned probe, so provisioning fails
  while it waits for the records. The driver's signed verification queries
  must also be allowed, for example by adding the key:
  `allow-query { key osac-caas-update; <hub-egress-network>; <resolver-networks>; };`
- The managed clusters' nodes, the hub and the clusters' clients resolve
  the zone: delegate it from the parent zone with NS records, or forward
  it to this server from the resolvers they use.
- Keep the SOA negative-caching TTL low (for example 60 seconds).
  Resolvers can look up `api.<cluster>` before its record exists and cache
  the negative answer for that long.

### Verifying the records

Query the primary directly with plain unsigned `dig` queries your network (see
`allow-query` above). Other resolvers can keep returning cached answers,
including after a deletion, until the record TTL (1800 seconds by default)
expires. `<cluster>` is the hosted cluster name and `<base>` the cluster base
domain, as shown in the cluster's API URL (`https://api.<cluster>.<base>`):

```bash
PRIMARY=192.0.2.53
CLUSTER=<cluster>   # hosted cluster name
BASE=<base>         # cluster base domain

dig @"$PRIMARY" "api.$CLUSTER.$BASE" A +norecurse +noall +comments +answer
dig @"$PRIMARY" "api-int.$CLUSTER.$BASE" A +norecurse +noall +comments +answer
dig @"$PRIMARY" "*.apps.$CLUSTER.$BASE" A +norecurse +noall +comments +answer
dig @"$PRIMARY" "_osac-publish-api.$CLUSTER.$BASE" TXT +norecurse +noall +comments +answer
dig @"$PRIMARY" "_osac-publish-ingress.$CLUSTER.$BASE" TXT +norecurse +noall +comments +answer
```

Check the authoritative (`aa`) flag and the `status:` in each response.
Query the literal wildcard owner (quoted so the shell does not expand it):
a concrete application name such as
`console-openshift-console.apps.<cluster>.<base>` can have an explicit
record that masks a missing or leftover `*.apps` record.

While the cluster exists, the A queries return `NOERROR` with the expected
addresses and both markers show `active:<N>`. After deletion, the A
queries must report `NXDOMAIN` or `NOERROR` with an empty answer section,
and both markers must show `revoked:<N>`. Authoritative `NXDOMAIN` or
`NOERROR` without the requested RRset is absence evidence. `REFUSED`,
`SERVFAIL` or a timeout is a failure to obtain evidence, not proof of
absence. Add `-p <port>` and `+tcp` as your `DNS_RFC2136_PORT` and
`DNS_RFC2136_PROTOCOL` require.

A manual query is diagnostic only. The controller releases the endpoint
IP and the finalizer only after the AAP job returns a confirmed
revoke-and-remove result: an authenticated `NOERROR` for the conditional
transaction plus a signed authoritative readback of the exact `revoked:N`
marker and the absence of every managed A RRset. A clean manual query does
not substitute for that matched cleanup evidence, and you must never
manually remove a revoked marker or clear the ClusterOrder finalizer to
unstick a deletion.

### Outage and restore recovery

- During a BIND outage, cluster creation stalls before publication and
  cluster deletion does not complete. This is intentional: OSAC fails
  closed, keeps the endpoint IP and finalizer held, and retries without a
  new tenant request. Restore BIND, then watch the normal retry.
- Restore the primary with its journal intact so marker state is current.
  Do not resume writes or release held IPs against a primary with
  unverified marker state, and never delete revoked markers to clean up.
- If updates succeed but the readiness probe cannot resolve the names,
  the publication job still fails its readiness gate: check `DNS_SERVER`,
  unsigned query permissions, delegation or forwarding, and cached
  negative answers.
- For a stalled cluster, correlate the ClusterOrder endpoint event
  (including `DNSPublishFailed`), the cleanup job state and the sanitized
  AAP job output. Fix configuration, access or zone policy without
  switching the backend, then watch the retry.

### Upgrade, downgrade and version skew

- Do not change the backend (`DNS_CLASS`), the zone (`DNS_ZONE`) or the
  base domain while live clusters depend on them. The installer rejects
  such a change while any Cluster exists. To migrate from another backend,
  delete the managed clusters through their current backend first and
  verify authoritative cleanup.
- Upgrade the installer chart, the ClusterOrder CRD and controller, the
  AAP automation content and the execution environment (it must contain
  `dnspython`) together, and keep the previous backend selected until all
  components agree on the generation contract and no job can use an older
  markerless BIND writer.
- Before downgrading to a version without RFC 2136 support, delete the
  managed clusters with the working backend and verify authoritative
  cleanup. Preserve revoked markers across the downgrade and across any
  primary restore. There is no record migration or automatic fallback.
- Rolling back to a Helm revision created before the DNS settings guard is
  not protected by it; delete every Cluster first.

### Troubleshooting

The driver's failure messages name the setting or permission to check
without exposing credentials or record data:

| Message category | Fix |
|------------------|-----|
| `Check the endpoint generation and predecessor.` | The persisted endpoint identity, generation or predecessor is missing or inconsistent. Check the ClusterOrder status and the dispatched job input |
| `Check the HostedCluster name, base domain and DNS_ZONE.` | The cluster name or base domain is malformed, or the record is outside the configured zone. Check `DNS_ZONE` and that it contains the cluster base domain |
| `Check DNS_RFC2136_KEY_NAME and DNS_RFC2136_KEY_SECRET.` | The key name or secret is missing or not valid base64. Copy the key file values exactly |
| `Check DNS_RFC2136_KEY_NAME, DNS_RFC2136_KEY_ALGORITHM and DNS_RFC2136_KEY_SECRET.` | The server rejected the TSIG signature. Check all three against the key the server knows |
| `REFUSED. Check the primary's DNS update and query policies.` | The key may not change these names, or the query was refused. Check `update-policy` and `allow-query` for the zone |
| `Check DNS_ZONE and the authoritative DNS_RFC2136_SERVER.` | The server is not authoritative for the zone (`NOTAUTH`/`NOTZONE`). Check the zone and server |
| `DNS prerequisite failed. Check generation and record ownership.` | BIND applied none of the changes: the marker did not match. Check the marker and the persisted generation if the operation keeps failing |
| `Could not verify the exact active marker on the primary.` / `Could not verify the published A RRset.` / `Could not verify DNS cleanup.` | Signed verification failed. Check the marker, the managed A RRsets and the authoritative query policy on the primary |
| `Check DNS_RFC2136_SERVER reachability with the configured transport.` | No answer. Check the server address, port, protocol and job-pod reachability |
| `Check DNS_RFC2136_SERVER ... literal address` / `Check DNS_RFC2136_PORT.` | The setting is malformed. Correct it in the installation values |
| `Install dnspython in the execution environment.` | The execution environment image is missing the `dnspython` dependency |

## DNS Interface

Each backend driver must implement two entry points:

- **`tasks/create.yaml`** — create or update a DNS record
- **`tasks/delete.yaml`** — delete a DNS record

The `dns.rfc2136.dns` role rejects these markerless entry points; it is
driven only by the generation-aware ClusterOrder jobs described in
[RFC 2136 Configuration (BIND)](#rfc-2136-configuration-bind).

Both receive the following variables:

| Variable | Type | Required | Default | Description |
|----------|------|----------|---------|-------------|
| `dns_zone` | str | yes | — | DNS zone to operate in |
| `dns_record_name` | str | yes | — | Fully qualified domain name |
| `dns_record_type` | str | no | `A` | Record type (`A` or `AAAA`) |
| `dns_record_value` | str | yes | — | Record value (IP address) |
| `dns_record_ttl` | int | no | `1800` | TTL in seconds |
| `dns_record_overwrite` | bool | no | `true` | Whether to overwrite an existing record |

The `delete` entry point only requires `dns_zone`, `dns_record_name`, and
`dns_record_type`.

## Adding a New DNS Backend

To add support for a new provider (e.g., Cloudflare):

1. Create a new collection at
   `collections/ansible_collections/dns/<provider>/roles/dns/` in the
   `osac-aap` repository.
2. Implement `tasks/create.yaml` and `tasks/delete.yaml` using the interface
   above.
3. Set `DNS_CLASS=dns.<provider>.dns` as an environment variable.

No changes to `dns.api` or any existing code are required.
