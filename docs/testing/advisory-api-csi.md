# Advisory public API and CSI checks

The public API compatibility check and CSI `make test` run as path-scoped
advisory jobs. Findings, failures and timeouts are reported in their job logs
and summaries. Neither job is in the required `CI` job's dependency list.

## Public protobuf API compatibility

The advisory job runs `buf breaking` v1.50.0 against the generated `proto/public`
API, comparing the pull request or merge-queue checkout with the event's full
base SHA. This check is separate from the required generated-code drift check.
It keeps each side's Buf dependencies and breaking rules, while removing lint
configuration and the repository-local lint plugin from the temporary public
module snapshots.

The runner verifies a clean fixture and a known-bad fixture that changes a
field's type and expects `FIELD_SAME_TYPE`. It labels fixture or parsing
problems `INCOMPLETE` or `UNVERIFIED`; only a valid zero-finding comparison
reports clean. Fixture commands have one-minute deadlines and the production
comparison has a five-minute deadline within the 15-minute advisory job.

Run from the repository root with Buf v1.50.0, `yq` and `jq` on `PATH`, using
the exact full SHA of the base branch for the pull request:

```bash
BASE_SHA="$(git rev-parse origin/main)" # replace with the pull request's base SHA
bash tools/advisory-buf-breaking.sh "${BASE_SHA}"
```

## CSI `make test`

Changes that match the CSI code and unit-test filters also select the
documented `make -C osac-csi-driver test` target. The existing required Ginkgo
suite remains in place. The Make target covers unit and CSI sanity tests using
a fake vendor and fulfillment stub; it does not cover a real storage backend
or close the tracked real-backend gap.

Run from the repository root:

```bash
make -C osac-csi-driver test
```

CI allows 90 minutes for the command inside a 120-minute job. Success, failure
and timeout duration are summarized. A timeout or runner/setup problem is
reported as `INCOMPLETE`; it does not change the required `CI` result.
