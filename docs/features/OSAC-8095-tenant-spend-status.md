# Tenant spend status

OSAC answers whether a tenant can still spend and how much is left. One read
returns the funding mode, the balance, the remaining percentage, the
provider-reported state, the provisioning-eligibility signal and the freshness
of the answer. A prepaid wallet and a postpaid budget use the same read; only
the funding mode differs.

The read belongs to OSAC-8095 and is part of the billing integration described
in the [metering and billing guide](../guides/admin/metering-and-billing.md).

## What the read reports

| Field | Meaning |
|---|---|
| `scope` | The scope the status covers. Always tenant scope today. |
| `tenant` | The tenant the status covers. |
| `funding_mode` | `PREPAID_WALLET` for money already settled, `POSTPAID_BUDGET` for a ceiling on future spend. |
| `balance` | The remaining funds as provider-reported decimal text and an uppercase three-letter currency. Absent when the provider sends none. |
| `ceiling` | The amount the funds are measured against, such as the wallet's funded amount or the budget ceiling. Absent when the provider reports none. |
| `remaining_percentage` | The remaining funds as a percentage of the ceiling. Absent when there is no ceiling. |
| `remaining_percentage_source` | `PROVIDER` when the provider sent the percentage, `DERIVED` when OSAC computed it from balance and ceiling. |
| `state` | `FUNDED`, `LOW`, `DEPLETED` or `UNKNOWN`, as the provider reported it. |
| `unknown_reason` | Why the status is `UNKNOWN`. Unset for every other status. |
| `provisioning_eligibility` | `ELIGIBLE` for `FUNDED` and `LOW`, `NOT_ELIGIBLE` for `DEPLETED`, `UNKNOWN` otherwise. A signal for later features, not an enforcement decision. |
| `retrieved_at` | When the provider answered. Absent when the provider was not asked. |
| `staleness` | The age of the provider's answer at response time. |

Amounts are provider values. OSAC never invents an amount or a currency, and it
never derives `LOW` from an amount; threshold evaluation is a separate feature.
An unknown balance is absent, never zero. Only a provider-reported zero balance
is `DEPLETED`.

## Read model

Every response comes from one provider read made during the request. Nothing is
stored and nothing is cached, so there is no poller, no new table and no stale
copy to reconcile.

1. The read resolves the tenant's active billing assignment.
2. It resolves the assignment's billing account to its provider-native account
   reference, the address of the wallet in the provider.
3. It reads the provider once and normalizes the answer.

A tenant without an active billing assignment still gets a successful answer:
status `UNKNOWN` and reason `NO_ACTIVE_BILLING_ASSIGNMENT`. A deployment without
billing answers `UNKNOWN` and reason `NOT_CONFIGURED` without calling a provider.

## Who can read it

The read is available on both APIs:

```
GET /api/fulfillment/v1/spend_status/{tenant}
GET /api/private/v1/spend_status/{tenant}
```

The request carries a `scope` query parameter. Tenant scope is served and unset
reads as tenant scope. Project scope is rejected with `INVALID_ARGUMENT` and the
reason `SPEND_STATUS_PROJECT_SCOPE_UNSUPPORTED`, so project funding can be added
later without changing the response shape.

A Tenant Admin reads their own tenant only. Platform administrators, including
holders of the `cloud-provider-admin` realm role, hold total visibility and read
any tenant. Other tenant roles get no grant. A caller without total visibility
who cannot see the tenant gets `NotFound`, the same answer as a Get of any other
tenant's object.

This is the one billing read with a public tenant-scoped surface. Every other
billing service stays private and admin-only. That difference is deliberate: a
tenant sees the figure that decides whether its next order is allowed, while
account discovery, assignments and provider administration stay with the cloud
provider administrator.

## Unknown reasons

| Reason | When |
|---|---|
| `NOT_CONFIGURED` | No billing provider is configured on the deployment. |
| `NO_ACTIVE_BILLING_ASSIGNMENT` | The tenant has no active billing assignment, so no account to read. |
| `UNSUPPORTED` | The configured provider does not implement the spend-status capability. |
| `PROVIDER_UNAVAILABLE` | The provider was asked and failed to answer, including an answer without a retrieval time. |
| `PROVIDER_REPORTED` | The provider was asked and answered that it does not know. |

The reasons separate a deployment gap from a provider gap, so a provider outage
is never mistaken for available credit and a missing capability is never
mistaken for an outage. Unknown is distinct from zero in both directions: the
balance is empty only when the provider did not report one, and a balance the
provider did report is kept even when the state is unknown.

The read fails instead of answering for a request that cannot address a tenant.
An empty tenant is `InvalidArgument`. An unknown tenant and the built-in
`shared` and `system` tenants are `NotFound`. Project scope is rejected with
`InvalidArgument` and its stable reason.

## Provider capability

The billing adapter declares the operations it implements.
`BillingProviderStatuses.Get` reports that declaration. A provider with wallet
reads reports `PRICING` and `SPEND_STATUS`. A provider without them reports the
capability absent, and a spend-status read then returns `UNKNOWN` with reason
`UNSUPPORTED` instead of a provider failure or a synthesized value.

## Command line

```bash
osac get spendstatus [TENANT]
```

The tenant argument is optional and defaults to the selected tenant. The command
sends one Get on the public API, or on the private API when the login was made with
`osac login --private`, and prints these columns:

```
TENANT  FUNDING-MODE  BALANCE  REMAINING-%  STATUS  ELIGIBILITY  RETRIEVED  AGE
```

`-o json` and `-o yaml` print the same values through protojson, with snake-case
field names. The command rejects keys, `--filter` and `--watch`. The scope is
always tenant, so there is no scope flag.

## Freshness and the overdraft window

The maximum age of an answer is the response time of the live provider read.
Every response states when the provider answered and how old that answer was at
response time.

The overdraft window is the latency from a unit of consumption to the balance
reflecting it. Its OSAC-side read component can be measured with the
deterministic billing fake, which scripts a known balance and answers the read
without a provider. Its provider-side settlement component needs a live M360
tenant and is not measurable in this repository. Until that measurement runs,
the provider-side window is open.

## Provider support and test doubles

The M360 adapter reads the provider's wallet collection and selects the wallet
of the tenant's billing account. The documented wallet shape is not confirmed
against a live tenant, so the mapping is best-effort and marked unverified. A
contract test runs against a live tenant under the existing `M360_TEST_API_URL`,
`M360_TEST_API_KEY` and `M360_TEST_TENANT` gate and skips when the gate is
unset. See the [M360 adapter README](../../fulfillment-service/internal/billing/m360/README.md).

Without a provider, two doubles cover every state:

- `internal/testing/billingfake` is an in-process fake with per-account wallet
  data for funded, low, depleted and unknown, and a scenario switch for an
  unsupported provider.
- [`cmd/billing-stub`](../../fulfillment-service/cmd/billing-stub/README.md)
  serves the same scenario over in-cluster HTTPS, so a lab or demo deployment
  runs the real M360 adapter against deterministic wallet states.

## Limits

This feature reads. It does not evaluate thresholds, send low-balance
notifications, block an order, suspend running resources, hold funds against a
balance, or write to a wallet. Project-scoped and hybrid funding are not served.
The Red Hat Cost Management adapter is a separate feature. The UI proto bindings
stay pinned; the UI slice lands on the billing console work.
