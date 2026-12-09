# Metering and billing

**Audience:** the administrator who runs OSAC and connects it to a billing
system.

OSAC measures tenant usage and publishes it to Kafka, the message log that
carries the events. A tenant is one customer's isolated part of OSAC. Your
billing system reads the events, applies prices, and issues invoices. For the
Kafka settings metering needs, see the [Kafka
configuration](../installation/kafka-configuration.md) guide.

## What metering publishes

Metering runs a round every 60 seconds by default. In each round it sends one
usage event for each billable resource and meter, with the quantity since the
previous event. A meter is what metering measures, such as a running VM's
seconds or a volume's provisioned capacity. Metering covers six resource types
with seven meters. A running VM sends one `compute` event; a bare-metal host can
send `allocation` and `consumption`. A resource outside a billable state sends
nothing.

Each event covers one interval and carries one signed quantity: positive for
usage that happened, negative for a correction that takes usage back.

Events go to the tenant's topic. A topic is a named, append-only log in Kafka.
The topic is `osac.metering.heartbeat.<tenant>`. Each event is a CloudEvent, a
standard wrapper with headers, a JSON body, and an `id` that a resend repeats.

The contract reference lists every resource type, meter, unit, billable state,
billing dimension, and event field. It also states the reading rule. A billing
dimension is a name and value pair, such as an instance type.

- [Metering usage event contract](../../../osac-metering/docs/contract/reference.md)

CI regenerates the reference from the metering code and fails on a stale copy.

Metering keeps three things internal: the raw event log `osac.events.<tenant>`,
the dead-letter topics that hold rejected events, and its database. Only
metering's own components read them.

## Grant a reader

A reader is an outside system with its own Kafka credentials and read-only
access to every billable tenant's heartbeat events. Each entry in
`metering.readers` is one reader, and one reader covers every billable tenant. A
second billing system is a second entry. Add its name to the list in the values
file for the `osac` release, the installer values:

```yaml
metering:
  readers:
    - name: billing-reader
```

The grant covers the whole topic prefix, so a new tenant needs no chart change.
Apply the values with the installer; see the [Helm deployment
guide](../installation/helm-deployment-guide.md).

The chart, the Helm package that installs OSAC, creates one Strimzi `KafkaUser`
for each entry. Strimzi runs Kafka, and a `KafkaUser` is one Kafka account with
its own credentials. Each user gets this access:

| Access | Scope |
|---|---|
| Read and describe | Topics whose name starts with `osac.metering.heartbeat.` |
| Read | Consumer group named after the reader (`billing-reader` in the example) |
| Denied | `osac.metering.heartbeat.system` and `osac.metering.heartbeat.shared` |

A consumer group stores how far a reader has read for each topic partition.
Kafka calls that position the group's offset. Each heartbeat topic has one
partition, so the group stores one position per tenant. One grant gives one
credential and one group, named after the reader. The credential is read-only.

The reader finds tenants by listing topics with the prefix, or by subscribing to
`^osac\.metering\.heartbeat\..*` and filtering `system` and `shared`. The deny
ACLs keep those two platform topics out of the grant.

Reader names are unique lowercase DNS names of at most 253 characters. OSAC
reserves the `osac-` and `osac.` prefixes, and the `fulfillment-service`
KafkaUser name.

For every chart value, see the [metering chart
README](../../../osac-metering/charts/osac-metering/README.md).

Hand the reader three values separately: the broker's bootstrap address, the
shared OSAC CA certificate, and its password. The bootstrap address is the host
and port the reader connects to. Strimzi writes the password into a Kubernetes
Secret named after the reader, in the Kafka namespace. Keep all three outside
the repository.

To grant a reader, add the entry and apply the installer values again.

To revoke it, remove the entry and apply them again. Strimzi deletes the
KafkaUser, its password Secret, and its permissions. No OSAC service restarts.
New connections fail.

A reader that is already connected is denied on its next fetch once the broker
applies the removal. It can finish the records it has already fetched. To stop
it at once, stop the reader process. One removal blocks new access to every
tenant at once.

### One credential reads every tenant

One credential reads every billable tenant's heartbeat events, so a leaked
credential exposes every tenant's usage. The platform tenants `system` and
`shared` and the shared MaaS inference topic `osac.metering.inference` are
outside the grant.

Offboarding stops new usage. Deleting its resources publishes a final correction
after the delete, so read it before the final invoice. Its heartbeat topic and
records stay readable. There is no per-tenant revoke. Stopping the reader cuts
off every tenant.

Keep the password in the reader's own secret store. Restrict the network path to
the broker. To rotate the password, revoke the reader and grant it again. The
consumer group and its offset stay, so the next run reads the increment. Audit
who holds it.

### Watch the consumer's lag

Lag is the number of records a consumer still has to read. The alert is opt-in.
Enable `kafka.exporter.enabled` in the `osac-infra` release. The setting enables
Strimzi's Kafka Exporter, a PodMonitor that tells Prometheus where to scrape it,
and the `MeteringConsumerLag` alert.

The rule checks two things: lag above `kafka.exporter.lagThreshold` (default 15
records) and a 15-minute change that has not fallen. That condition must hold
for another 15 minutes, so a stalled consumer shows up in about half an hour. A
consumer that is catching up stays quiet, even while it is far behind. The
series names the group and the topic, so growing lag on one topic shows which
tenant is behind.

The alert covers the external readers and the metering adapters, the OSAC
programs that deliver events to billing systems. It covers heartbeat topics
only; `osac.metering.inference` is outside it. A consumer that never connected
has no lag series, so this alert cannot detect it. Check that the group exists
after the first run.

## Read the events

Sum every usage event that shares one key: `tenant_id`, `resource_type`,
`resource_id`, meter, component, and billing dimensions. Resource is the type
and id together; dropping either merges different objects. The component is the
billable line the meter feeds, and it stays in the key even when it equals the
meter name.

A correction is one of those events with a negative quantity, so the sum is the
billable total. Match a correction to the usage it corrects by the same key. A
correction is built in a later round, so it has its own id. The quantity, id,
and interval can differ from the event it corrects.

| Property | What it means for a reader |
|---|---|
| Topics | One per tenant, named `osac.metering.heartbeat.<tenant>` |
| Partitions | One per topic, so Kafka stores the records in one ordered log |
| Delivery | At least once; a repeat carries the same CloudEvent `id` |
| Deduplication | Drop an `id` you have already seen; a repeat carries the same id |
| Retention | How long Kafka keeps records. `topics.retentionMs`, a metering chart value, defaults to `-1`, which keeps every record |
| Compaction | Kafka keeps only the latest record for each key. Off; metering refuses a compacted topic |
| Retries and failures | The reader must implement retries and failure handling |

Retention also sets metering's recovery window. A database restore can re-read
the records Kafka still holds. A finite retention bounds how far back a restore
can go.

Each event states its schema version, the version of the field layout it uses. A
published version never changes. A new field becomes a new version with its own
effective date. The reference lists every version. When a reader meets an
unknown CloudEvent type, it should alert and keep the event in the topic. The
example stops with an error and leaves the event uncommitted, so the next run
reads it again.

## Billing integration

OSAC measures. The billing system prices, applies taxes and discounts, and
issues invoices. Each event carries quantities and dimensions. Rates stay in the
billing system.

Two paths connect them:

- Use the M360 adapter when your billing system is M360. Set
  `metering.m360Adapter.enabled` to `true` and configure its API URL and key
  Secret. It forwards the heartbeat topics and the shared MaaS inference topic
  `osac.metering.inference` to the M360 Usage API. A reader built from
  `metering.readers` reads heartbeat topics only. [OSAC-3784](https://redhat.atlassian.net/browse/OSAC-3784)
  tracks the rest of the billing work: pricing plans, cost models, and draft
  invoices.
- Build your own reader when you need another billing system. Start from the
  worked example below.

### External billing account id

The event publisher stamps each event with the tenant's private
`spec.external_billing_id` and billing state, and metering copies the token to
the heartbeat's `external_billing_account_id` while the state is `CONNECTED`
and the token is non-empty. `CONNECTED` means the tenant's current assignment
was validated against an `ACTIVE` billing account. Metering also copies the
token when billing is off, the state is `BILLING_NOT_CONFIGURED`, and the
tenant carries an explicit `spec.external_billing_id`; that case needs no
assignment. The field is omitted otherwise: when the tenant has no current
assignment and billing is on (`NOT_ASSIGNED`), when its assignment is
`PENDING` or `FAILED`, when the account is not active (inactive or unknown), when the token is empty,
and when the tenant has no billing state. A manual `spec.external_billing_id`
without an assignment is omitted when billing is on, because the state is then
`NOT_ASSIGNED`.

A current assignment decides the state even when billing is turned off
afterwards. If a tenant was linked while billing was configured, its
`CONNECTED` assignment keeps sending the token until the assignment is
replaced or closed.

Roll out every fulfillment event-publisher pod before metering. An event from a
pod that predates this change carries no billing state. Metering then clears the
stored state and drops the token until the tenant's next event carries one.

A manual `spec.external_billing_id` must be unique. The API rejects a value that
another tenant or a billing account already uses, and an assignment is refused
when its account's token is already set on another tenant.

The value is the assignment's provider-agnostic attribution token, not the
tenant id or a provider-native account id.

The token is limited to 256 characters. An assignment create or update with a
longer token fails with gRPC `INVALID_ARGUMENT`, and the error names the tenant
external billing ID field and its limit. Discovery uses the same limit when it
copies a linked account's provider token into the tenant. A tenant whose stored
token fails this check is skipped with a warning and keeps its previous token,
so one bad token does not stop discovery for other accounts or count as a
provider outage. The billing provider stays the source of truth: the walk
completes and stores every account it can, and only the affected tenant's token
stays behind until the assignment or the provider value is fixed.

Any reader granted the heartbeat topics can read the copied value. Treat it as
a routing label the billing system uses to route the charge. Reassignment
affects only heartbeats produced afterward; already published events keep the
value they carried.

## Worked example

The `billing-reader` example is a Go program. It reads the heartbeat topics,
drops repeated ids, sums each key, and prints the billable totals. Its README
has the grant, the build, the Job manifest, and the commands:

- [Billing reader example](../../../osac-metering/adapters/examples/billing-reader/README.md)

To run it:

1. Add `billing-reader` to `metering.readers` and apply the installer values.
2. Copy the `ca-bundle` ConfigMap into the Kafka namespace, build the example
   image, and apply its Job there.
3. Read the Job log. A first run with no committed offset prints all retained
   history. Later runs print only records after the committed offset; the
   running total is the first log plus each later log. A run that errors before
   it commits leaves the offset unchanged, so the next run repeats the range.

The example's unit tests use a fixture that totals 110 seconds of `compute` for
`vm-7`.

The example is a starting point for a production reader. It lists the heartbeat
topics once at startup, so a tenant created after it starts is read on the next
restart. It keeps its seen ids in memory, so a restart forgets them. It commits
its offsets to the consumer group after the bill prints. A production reader
stores its seen ids durably and re-lists or watches for new topics.

## Billing provider

The fulfillment service prices the catalog from one billing provider. Set
`global.billing.provider` and `global.billing.tuning` in the installer
values; the chart turns each value into a command-line flag of the
fulfillment gRPC server:

| Value | Flag | Default and bounds |
|---|---|---|
| `provider.key` | `--billing-provider` | Required; `m360` is the only key |
| `provider.baseUrl` | `--billing-base-url` | Required; HTTPS for any host, HTTP only for a loopback host |
| `provider.credentialSecret` | `--billing-credential-file` | Required; chart mounts the Secret key and passes its path |
| `provider.caSecret` | `--billing-ca-file` | Optional; rendered only when set |
| `tuning.retryCount` | `--billing-retry-count` | 3; 0 or more retries after the first attempt |
| `tuning.pricingBreaker.failureThreshold` | `--billing-pricing-breaker-failure-threshold` | 5; 1 or more |
| `tuning.pricingBreaker.failureWindowSeconds` | `--billing-pricing-breaker-failure-window-seconds` | 30; 1 to 9223372036 |
| `tuning.pricingBreaker.openSeconds` | `--billing-pricing-breaker-open-seconds` | 30; 1 to 9223372036 |

The schema enforces the required fields and bounds before rendering, so a
missing `key`, `baseUrl`, or `credentialSecret`, a key other than `m360`, a
credential in values, or an out-of-range tuning value fails the install. The
breaker opens after `failureThreshold` failed pricing requests within
`failureWindowSeconds`, stays open for `openSeconds`, then allows one probe.

These variables render only when `global.billing.provider` is set. Leave the
provider unset and the chart renders no billing configuration at all; the
catalog-pricing cache settings below are separate and always render.

Only `provider.key` also reaches the event publisher, set there as the
`--billing-provider` flag and read for presence alone to choose the state a
tenant without an assignment reports. The base URL, credential and tuning
flags stay on the gRPC server.

The credential never lives in values: name an existing Secret key in
`credentialSecret`, and the chart mounts it into the gRPC server and passes
only the file path. `caSecret` names an existing Secret holding PEM roots the
service trusts on top of the system roots.

If no `--billing-provider` is set, the provider state is `NOT_CONFIGURED`.
A provider that is named but cannot be used, from incomplete settings to an
empty or unreadable credential file or a CA bundle with no certificate, stays
configured and reports `UNAVAILABLE`, as does one whose health check fails.

## Spend status

The fulfillment service can report one tenant's remaining funds. It asks the
configured billing provider, so a prepaid wallet and a postpaid budget use the
same read; only the funding mode differs.

A Tenant Admin reads their own tenant. A Cloud Provider Admin reads any tenant.
Other tenant roles get no access. A caller who cannot see the tenant gets
`NotFound`. The read exists on both APIs:

- `GET /api/fulfillment/v1/spend_status/{tenant}` on the public API.
- `GET /api/private/v1/spend_status/{tenant}` on the private API.

The request carries a `scope` query parameter. Tenant scope is served. Project
scope fails with `INVALID_ARGUMENT` and the reason
`SPEND_STATUS_PROJECT_SCOPE_UNSUPPORTED`.

From the command line:

```bash
osac get spendstatus [TENANT]
```

The tenant argument defaults to the selected tenant. The table shows the
tenant, funding mode, balance, remaining percentage, status, eligibility,
retrieval time and age. `-o json` and `-o yaml` print the same values.

The status is `FUNDED`, `LOW`, `DEPLETED` or `UNKNOWN`. OSAC never derives
`LOW` from an amount; threshold evaluation is a separate feature. An unknown
status is never shown as zero or as funded. It carries one of these reasons:

| Reason | Meaning |
|---|---|
| `NOT_CONFIGURED` | The deployment has no billing provider. |
| `NO_ACTIVE_BILLING_ASSIGNMENT` | The tenant has no active billing assignment, so no account to read. |
| `UNSUPPORTED` | The configured provider does not implement the spend-status capability. |
| `PROVIDER_UNAVAILABLE` | The provider was asked and failed to answer. |
| `PROVIDER_REPORTED` | The provider was asked and answered that it does not know. |

A provider that does not implement wallet reads reports the capability absent,
and the read returns `UNKNOWN` with reason `UNSUPPORTED`.
`BillingProviderStatuses.Get` shows whether the configured provider supports
the read.

The read is read-through: every response comes from a provider read made during
the request, and nothing is stored or cached. The maximum age of an answer is
therefore the response time of that live read. The response states when the
provider answered and how old the answer was at response time.

The overdraft window is the latency from a unit of consumption to the balance
reflecting it. Its OSAC-side read component is measured with the deterministic
billing fake: reading one spend status through the real M360 adapter over the
loopback stub costs about 75 microseconds on the reference build machine
(`go test -bench BenchmarkGetSpendStatus ./internal/billing/m360`), so with
read-through a changed balance is visible on the next read almost immediately as
far as OSAC's cost is concerned. Its provider-side settlement component is
measured only against a live M360 tenant, so it is not measured yet; M360 is the
only provider, and its wallet shape is not confirmed against a live tenant.
Until that measurement runs, treat the full window as open.

## Catalog pricing cache

The fulfillment service keeps two catalog answers in memory for a short time, so
a busy deployment does not re-read its database or call the billing provider on
every request. The first is the metered catalog inventory behind
`CatalogPricingInputs.List`, the distinct service, dimension, and value rows
derived from the VMaaS and CaaS catalog items. It is an administrator gap-check
view and contains no prices. The second is provider rate card items, the prices
your billing system publishes for one OSAC service. Both caches answer while no
pricing provider is configured, so these settings apply to every installation,
with or without billing.

The two caches use fixed intervals in this release: 30 seconds for the catalog
inventory and 300 seconds for provider rate card items. They are not set through
the installer values.

An interval bounds staleness. After you edit a catalog item, at most 30 seconds
pass before a `CatalogPricingInputs.List` read reflects the edit. After a rate
card changes in the billing system, at most 300 seconds pass before a provider
rate-card read returns the new prices. The rate-card interval is longer because
each miss calls the provider.

The service bounds each detached refresh, not the caller's read. A request that
misses starts a fill that keeps running even when every waiting request has
gone away. That fill gets half the cache interval, capped at 15 seconds for the
catalog inventory cache and 120 seconds for the provider rate card. A fill that
needs longer fails, so the read that started it fails with it and the next read
starts a new one. The service also bounds how many of these refreshes run at
once: at most four detached refreshes are in flight at once in each fulfillment
service process, however many distinct services and currencies requests ask
for. A refresh that cannot take one of those slots before its budget runs out
fails like one that ran too long, so the read that started it fails and the
next read starts a new one.

## Provider rate cards and the catalog

`CatalogPricingInputs.List` reports the dimensions and values your catalog items
offer. `ProviderRateCardItems.List` reports the provider's rate-card rows and,
for each one, the dimension it prices. Compare the two to find billable
dimensions the provider does not price, and provider rows that price nothing in
your catalog.

The dimension names are the pairing key, and they must match exactly: a row's
`dimension` and its conditions use the same names your catalog uses, such as
`instance_type`, and OSAC compares them verbatim, without translating one
vocabulary into the other. A condition that names a dimension your catalog never
reports matches nothing, so the row comes back with an empty
`catalog_item_matches`. The dimension a row prices is reported separately and
does not narrow that list: a row whose `dimension` is a name your catalog never
uses still lists the catalog items its conditions accept, and comparing the two
lists is what shows the mismatch. Aligning the provider's names with your
catalog is part of configuring the provider.

`catalog_item_matches` names the catalog items a row applies to. A row with
several conditions on one repeated field, such as `additional_disk_size_gib` and
`additional_storage_tier`, must have all of them on the same disk, and likewise
on the same node set. An item whose policy lets a tenant add any disk or node set
matches anyway, because every such combination is requestable.
