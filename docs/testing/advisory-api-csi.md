# Advisory public API and CSI checks

The advisory API and CSI workflow selects each job by path for pull requests
and merge groups. It reports findings, failures and timeouts in its own logs
and summaries, outside the required `CI` workflow.

## Public protobuf API compatibility

The advisory job runs `buf breaking` v1.50.0 against the generated `proto/public`
API, comparing the pull request or merge-queue checkout with the event's full
base SHA. This check is separate from the required generated-code drift check.
The snapshots preserve each side's Buf dependencies and apply the pinned
`FILE` rule to the public module. They omit the workspace's lint configuration.

The runner verifies a clean fixture and a same-package proto file rename that
must produce `FILE_NO_DELETE` under `FILE`. Fixture commands have one-minute
deadlines. The production comparison has five minutes within the 15-minute
advisory job. An incomplete fixture or scan prevents a clean result.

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

The workflow allows 90 minutes for the command inside a 120-minute job. Success, failure
and timeout duration are summarized. A timeout or runner/setup problem is
reported as `INCOMPLETE`; it does not change the required `CI` result. The
target is not included in the shared unit-test workflow used by schedules,
nightlies and releases.
