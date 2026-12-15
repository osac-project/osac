# Release candidate report

The release candidate workflow turns existing full-install e2e results into
one evidence report for a release. The report is advisory: a human still
decides whether the release is accepted.

## What it does

- validates the commit SHA and runs the report builder's unit tests before
  starting any e2e run;
- calls the VMaaS, CaaS and BMaaS full-install e2e workflows for one commit;
- records each suite's result and the shared run URL;
- derives the release sign-off checklist from those results;
- writes `release-report.json` and `jira-comment.md` to a workflow artifact.

## What it does not do

- It does not post to Jira. A future adapter can consume `jira-comment.md`.
- It does not run the UI suite, which is not wired into CI.
- It does not create bugs from failures.
- It does not approve or reject the release.

## Run it

Dispatch `release-candidate` with `rc-id`, `version` and `sha`. `sha` must be a
40-character lowercase hex commit. `tier` is optional and defaults to `full`
for sanity and regression; use `tier: sanity` for a quick check. See the
[integration testing policy](../INTEGRATION-TESTING.md) for tier definitions.

The workflow writes the report to the `release-report-<rc-id>` artifact. It
never writes to Jira.

## Run it locally

From the repository root, write `rc/rc.json`, then run:

```bash
python3 .github/scripts/release_report.py collect \
  --suite vmaas=success --suite caas=success --suite bmaas=failure \
  --run-url https://github.com/example/runs/1 --out rc/runs.json
python3 .github/scripts/release_report.py build \
  --rc rc/rc.json --runs rc/runs.json --out dist
```

`build` takes an optional `--failures` file; the workflow does not supply one
yet. The descriptor the workflow writes:

```json
{
  "id": "0.6.0-rc1",
  "version": "0.6.0",
  "sha": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
  "tier": "full",
  "required_suites": ["vmaas", "caas", "bmaas"]
}
```

## Checklist rules

- Backend QE validation: every declared backend suite passed; not applicable
  when no backend suite is declared.
- UI QE validation: not applicable unless `ui` is in `required_suites`.
- Critical regression: tier is `full`, the declared backend suites passed, and
  no failure is classified as `product`.
- Failures classified: not applicable without failure data; a missing, null,
  blank or `unknown` classification is untriaged.
- Execution evidence: every declared suite has a run and a non-blank run URL.
- Blocking defects and the QE recommendation are marked manual and draft.

## Recommendation

- `not_ready`: a required suite did not run or did not pass, a product failure
  exists, a failure is untriaged, or execution evidence is missing.
- `ready_with_known_issues`: every hard check passed but another checklist item
  is unsatisfied, such as a `sanity`-tier run for a release candidate.
- `ready`: no checklist item is unsatisfied; the manual decisions remain open
  for the release captain.

The value is always marked as a draft.

## Limits

The workflow does not yet supply failure classifications, so
`failures_classified` is not applicable and the product-failure and untriaged
branches do not fire in the shipped pipeline. `--failures` supports local runs
and a later producer.

The e2e workflows delegate to `osac-test-infra` and do not emit JUnit. The
report records run URLs and job results, not per-test counts.
