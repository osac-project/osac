# Verify tenant identity and subscriber access

Production customer migration stays on the provider API until operators verify
identity, authorization, and subscriber access in the configured OSAC deployment.
The local mapping check uses files only. A passing report leaves the live gate
pending.

## Prepare and check the mapping

1. In an approved location, take complete inventories of the provider
   Organizations, OSAC Tenants, and provider Subscriptions in the affected
   migration group. Include unmapped subscriptions in the inventory. For each
   subscription, use its stored organization ID. Check the inventory totals and
   resolve any incomplete export before proceeding.
2. Independently verify the owner of each organization and tenant against the
   authoritative ownership record. Record an opaque reference to the specific
   customer relationship in each inventory as `ownerRef`. Organizations and
   tenants can use the same reference only when the ownership evidence
   identifies that pair. Resolve shared or conflicting references with the
   accountable owners before review. Display names, email domains, labels, and
   a delegated account's tenant scope do not establish ownership.
3. Record the proposed pairings in a local JSON manifest. Have a reviewer
   independently check both inventories and compare the pairings with their
   source evidence. Keep the manifest and source records in restricted storage.
   Use the [synthetic passing manifest](fixtures/mapped.json) for the four
   required collections and fields. The [hold fixture](fixtures/hold.json)
   exercises unmapped subscriptions and ambiguous pairings.

The checker runs from this directory with Python 3.10 or newer.

```sh
uv run --offline --no-project python verify_mapping.py fixtures/mapped.json
uv run --offline --no-project python verify_mapping.py fixtures/hold.json
```

Exit 0 confirms that the supplied organization and tenant IDs pair one to one,
that the two ownership inventories agree, and that the supplied subscriptions are
covered. Exit 1 holds the entire affected group. Exit 2 means the manifest could
not be checked and the group stays on the provider API. Reports contain counts,
collection names, one-based row numbers and issue codes. They omit IDs and
ownership references. Review the completeness and authenticity of the inputs
separately.

Keep subscriptions with missing or ambiguous identity on their original source.
The current routing configuration switches a resource group as a whole. Keep
the entire group on provider when the checker or live rehearsal cannot verify
all affected subscriptions.

## Rehearse the switch and rollback

Use an approved integration deployment, known existing subscriptions, and
authorized test identities. Include a subscriber entitled to the mapped
organization's model, a subscriber for an unmapped organization, and a separate
customer without that model entitlement. Verify each test identity's tenant
scope and entitlement separately from the ownership records. Use the same
existing entitlement, target model, and expected result across phases. Confirm
that the unrelated customer can authenticate and exercise a model it is entitled
to so an expired or broken session cannot count as isolation evidence.

1. **Before switching.** Record the working provider routing configuration.
   Confirm an entitled subscriber can get a valid inference response for the
   mapped organization. Confirm the unmapped subscriber retains its existing
   inference path. Confirm the unrelated customer's request is denied and
   returns no model output. Capture sanitized evidence for each result.
2. **During the switch.** Pause affected writes and reconcile outstanding work
   at the service that accepted it. Verify the replacement source can read the
   same approved customer and subscription identities. In the integration
   deployment, switch only a fully mapped group or a group with proven
   per-customer isolation. Keep unmapped customers on their original path.
   Repeat the same inference and isolation checks. A loss of expected access,
   new access for the unrelated customer, an ambiguous result, or an
   unreconciled operation requires rollback with writes paused.
3. **After rollback.** Restore the recorded provider routes with writes still
   paused. Verify that reads and outstanding work use the original source.
   Repeat all inference and isolation checks, including the unmapped customer.
   Keep writes paused if the original outcomes are not restored. Resume writes
   only after the rollback evidence is reviewed and outstanding work is
   reconciled.

Use actual authorized inference responses as the evidence. A successful
configuration read or a visible customer name cannot establish inference access.
Record an inconclusive result as a hold. Do not record prompts, response bodies,
tokens, authorization headers, customer details, or raw request logs in the
release record.

## Release evidence

Keep detailed source records in restricted storage. The release record uses
only non-identifying evidence references.

| Evidence field | Record |
| --- | --- |
| Deployment and code revision | Approved environment alias, tested revision, and UTC run time |
| Mapping evidence | References to both authoritative inventories and the independent review, plus the checker report |
| Configuration | Redacted references to the original, switched and restored routing snapshots |
| Affected writes | Pause verified, outstanding operation reconciliation result, and source used |
| Authorized accounts | Non-identifying approved account aliases and verification of scope and entitlement |
| Inference and isolation | Complete the matrix below with result, UTC time and redacted evidence reference |
| Rollback | Restored routing and access outcomes, write pause state, and reviewer |
| Release decision | Hold or approved, reviewer and approval reference |

| Case | Expected | Before switch | After switch | After rollback |
| --- | --- | --- | --- | --- |
| Mapped subscriber and existing model entitlement | Valid inference response | Pending | Pending | Pending |
| Unmapped subscriber and its existing entitlement | Valid inference response through the original source | Pending | Pending | Pending |
| Unrelated customer requesting the mapped customer's model | Access denied, no model output | Pending | Pending | Pending |
| Unrelated customer using its own entitled model | Valid inference response | Pending | Pending | Pending |

Mark the after-switch column as held if the full group stays on provider.
Complete live validation in the configured deployment before authorizing a
production switch. The local fixtures provide mapping evidence only.
