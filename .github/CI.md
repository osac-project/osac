# How CI works

Three checks must pass before a pull request merges, and one approval must be on the commit that merges.

| Check | What it is | Where |
|---|---|---|
| `CI` | Everything cheap: linters, unit and integration tests, builds, chart checks, generated-code checks. Only the parts your change touches run. | `workflows/ci.yml` |
| `E2E` | The full-install end-to-end suites on a real cluster, about 100 minutes. | `workflows/e2e-pr.yml`, `workflows/e2e-queue.yml` |
| `jira-reference` | The title names a Jira issue (`OSAC-1234:`) or says `NO-ISSUE:`. Against a `release-X.Y` branch it starts with `[release-X.Y] ` first; against any other branch it has no such prefix. | `workflows/jira-reference.yml` |

The approval is a normal GitHub review from someone with write access (and from a code owner when you touch a path
that has one in `CODEOWNERS`: the CI definition under `.github/`, and any folder a team has claimed). A new commit drops it; a clean rebase or "Update branch" keeps it. The approval is also
what starts the E2E: it runs in parallel with `CI` and does not wait for it, and both must pass. When the
checks are green and the approval is there, the pull request goes into the merge queue by itself: the approval turns on
auto-merge (`e2e-pr.yml`, job `Auto-merge`). To keep one pull request from merging, choose "Disable auto-merge" on it (it stays off) or
convert it to a draft. The queue runs `CI` and
`E2E` again on the result of merging, so what lands is what was tested.

## BMaaS Netris

The BMaaS Netris end-to-end test (a real Netris lab on an AWS box) runs only for changes that can affect it: the policy gives it
the `networking`, `shared`, `lab-common`, `bmaas` and `netris` filters of `filters/ci-filters.yml` (paths kept by hand). For such a change the
decision chooses it like any suite, the `E2E` check waits for it and counts it, and the merge queue runs it
(`e2e-queue.yml`); any other change does not run it.
Start it by hand on any pull request with the comment `/test bmaas-netris` (any member of the organization, any approval state), or by
checking its box in the E2E comment of the pull request; the suite has its own line, `E2E / BMaaS Netris Full Install`, and
the decision runs it through `workflows/e2e-pr-bmaas-netris.yml`, which calls `workflows/e2e-bmaas-netris-full-install.yml`. It can also be started from the Actions page
("E2E BMaaS Netris Full Install", Run workflow, with the pull request's number, repository, branch and commit). A label no longer
starts it. A new commit does not cancel a run that is already going.

## CaaS Netris

The CaaS Netris suite provisions a BMaaS-backed CaaS cluster on an explicit tenant VirtualNetwork, Subnet and
SecurityGroup, then verifies that each worker receives its primary address in that tenant subnet. It uses the `caas-ci`
profile with `values/caas-ci/netris.yaml` (which sets the AAP poll intervals of the operators to 5s). Like the other
Netris suites it runs only for changes that can affect it (the `networking`, `shared`, `lab-common`, `caas`, `bmaas`, `netris`
and `cudn-evpn` filters), counts in `E2E` and runs in the merge queue; start it by hand with `/test caas-netris` or its checkbox in the E2E
comment. It has its own line, `E2E / CaaS Netris Full Install`; the decision runs it through
`workflows/e2e-pr-caas-netris.yml`, which calls `workflows/e2e-caas-netris-full-install.yml`. It can also be started from
the Actions page (`e2e-caas-netris-full-install-caller.yml`, Run workflow, with the pull request's number).

The schedules of the three Netris suites on `main` are in osac-test-infra (`e2e-<service>-netris-full-install-caller.yml`):
CaaS runs ten times a day, VMaaS and BMaaS five times. They are non-gating and send a Slack alert on failure.

## BMaaS AgentlessNet

The BMaaS AgentlessNet suite deploys the SNO management cluster, OSAC with the BMaaS profile, and the containerlab fabric.
Start it on a pull request with `/test bmaas-agentless`; it is manual-only and does not block the regular `E2E` check.
The suite has its own `E2E / BMaaS Agentless Full Install` line and uses the AgentlessNet deploy workflow from
osac-test-infra. It stops after confirming the lab is ready; creating a BareMetalInstance is a separate follow-up suite.

## A merge queue entry that fails

The merge queue runs `CI` and the E2E suites on the same commit. When something that is required fails there, everything
that still runs for the entry is stopped at once, instead of the entry holding its place in the queue until the slowest
suite has ended (about 100 minutes). The job `result` of `e2e-queue.yml` (a shared workflow of osac-ci) watches the E2E
suites and the other required checks of the commit (`CI`, `jira-reference`; the unit and integration tests of every
component are jobs of the `CI` run). On the first failure it writes the required `E2E` check at once, `Failed: bmaas`
for a suite or `Cancelled: stopped, CI / <job> failed` when another workflow caused it, and cancels every run of the
commit that has not ended. GitHub then removes the entry. The jobs that were cancelled shut their clusters down after
that, which can take a few minutes, without holding the queue. Only the first failure is shown: the tests that were still
running are cancelled, so a second failure shows on the next attempt. Workflows that provide no required check (CodeQL,
dependency review) do not stop an entry. When every suite passed, `result` writes `E2E` as passed.

### A queued pull request that conflicts with an entry ahead of it

GitHub takes a queued pull request out when it does not merge, but not always at once, and it says only "merge conflict".
When a pull request is queued, the `E2E comment` workflow (`e2e-comment.yml`, the `queue-conflict` input of the shared
workflow of osac-ci) applies the entries ahead of it to the base branch in queue order and merges the pull request into the
result with `git merge-tree` (objects only: nothing is checked out or run). A conflict that comes from the entries ahead
takes the pull request out of the queue (`queue-conflict: remove`, set in `e2e-comment.yml`; `report` would only write it in
the job summary): its auto-merge is turned off, a new comment names the pull requests it conflicts with and the files, and
the `Merge queue` row of the status block says the same. Rebase on `main`, resolve the conflict and push; auto-merge turns
on again once the new commit is approved. Fulfillment migrations use [unique UTC timestamps](../fulfillment-service/internal/database/README.md#adding-a-migration),
so independent PRs do not need to edit a shared manifest.
A conflict with the base branch alone is GitHub's to
report, and an entry ahead that does not merge on its own is not blamed. The check is in the job summary of the
`E2E comment` run of the `enqueued` event: the decision keeps that run (it deletes every other run of the workflow) so the
summary can be read.

## Optional: full regression tests on a pull request

A pull request and merge queue entry get the sanity tests for VMaaS, CaaS, and BMaaS. The scheduled jobs run sanity and
regression every 5 hours on `main`, with each service's applicable reference tests. The Gateway API suite also runs
scheduled every 5 hours on `main`, installing with `INGRESS_DRIVER=gatewayapi` and running the VMaaS sanity tier
through the gateway, so driver coverage does not depend on the chart default (OSAC-8428). BMaaS runs its full service root
serially (`-n 0`), including sanity, regression, serial, and reference-marked tests. To validate a new or changed
regression test before it merges, select **<service> Full Install · sanity + regression** in the E2E comment or comment
`/test vmaas-full`, `/test caas-full`, or `/test bmaas-full`. The full selection uses the same suite job and check line as
the sanity selection, and it runs the same cohort as the service's schedule.

Scheduled runs are non-gating and send a Slack notification on failure. `wg-infra` owns workflow and runner failures; the
working group for the affected service owns test failures and their follow-up. The expanded BMaaS schedule's duration and
overlap behavior still need to be confirmed from a full run; the workflow does not currently serialize it against other
scheduled suites.

- Asking for the same thing while it runs does nothing. Asking for the other tier while one runs stops that run and starts
  the tier requested.
- A suite asked for by name runs again whatever it ended with; the bare `/test` only starts what has not passed.
- The decision never chooses a full variant, and the merge queue has no full-variant jobs. Automatic runs remain sanity
  only.
- Each policy variant uses `variant_of: <service>` and `tier: full`; the service's PR workflow passes the tier to its
  full-install wrapper.

## VMaaS Netris

The VMaaS Netris suite uses the `vmaas-ci` profile with `values/vmaas-ci/netris.yaml`
(which sets the operator's AAP status poll interval to 5s) and the Netris backend of
osac-test-infra. Like the BMaaS Netris suite it runs only for changes that can affect it (the
`networking`, `shared`, `lab-common`, `vmaas`, `netris` and `cudn-evpn` filters), counts in `E2E` and runs in the merge queue; start it by hand with `/test vmaas-netris` or its checkbox in
the pull request comment. The job runs `test_vmaas_networking.py` with `-x`, so it stops at
the first failed test: `test_00`..`test_13`, and
the single teardown test `test_14`. Its NAT and ExternalIP tests always run and fail with a
diagnosis when the lab has no external path, and the routed ExternalIPPool is checked by a
fixture. Removed from the suite: the ICMP SecurityGroup rule rejection, node service
isolation and the second-tenant automatic ExternalIP test, which are removed E2E requirements, not
moved coverage.

`test_12b`..`test_12d` bill an ExternalIP and a NATGateway on the module's own VMs, network and
routed pool. They send no traffic and skip when the metering echo adapter cannot be found. They run
beside other tests, because they mostly wait: `test_12d` and `test_12b` start with `test_09`, and
`test_12c` starts with `test_12`. The pool must have at least five free addresses.

## VMaaS Netris VAST

The VMaaS Netris VAST suite deploys the VMaaS Netris lab on a larger box (`m5n.metal`) that also runs the lab VAST appliance. It
runs only the storage tests (`tests/e2e/storage/vmaas/`), not the regular VMaaS networking tests: VM disks on the NFS and block tiers,
and a file that two guests share over NFS through their NAT gateway. It is manual-only: start it with `/test vmaas-netris-vast`.

## Stretched VMaaS/BMaaS networking

The stretched networking suite checks shared-subnet connectivity between a
ComputeInstance and a BareMetalInstance. It has no GitHub Actions workflow and
no line on the pull request: run it by hand against a Netris lab with
`make e2e INFRA=netris DEPLOY_SUITE=full TEST_SUITE=stretched` in
osac-test-infra, which uses the `full-ci` profile with
`values/full-ci/netris.yaml`. The broad Netris `full` suite excludes
`tests/e2e/networking/vmaas` and `tests/e2e/networking/bmaas` and includes
this test.

## Skipping the tests of one pull request (fast track)

For a change that cannot wait, a member of the team named in `fast_track.team` of `.github/e2e-policy.yml` can skip every test
of one pull request: Actions, **Fast track**, **Run workflow**, with the number of the pull request and a reason. Until the
policy has that key nobody may, and the workflow refuses. The refusals, what it does and what it does not are in osac-ci's
`docs/CALLERS.md` ("Fast track"); in short:

- The `E2E` check of the head commit passes, titled `Fast track: skipped by <login>: <reason>`; the suites that run are
  cancelled. The `CI` check is written as passed too, the same way (`fast_track.ci_check`: the form writes it with its own
  token, so GitHub attributes it to GitHub Actions, as the ruleset requires), after the runs of this workflow (`ci.yml`)
  for the commit are stopped: no CI run is needed, so with the review the pull request can be queued at once. The Jira
  check is not skipped. (Without `ci_check` the form runs `ci.yml` again, and its `plan` job finds the fast track and runs
  no tests.)
- The merge queue entry of the pull request is not tested either (`e2e-queue.yml`, and the `plan` job of `ci.yml`).
- The emergency override (`CI_GATING_ENABLED == 'false'`, which runs every check) wins over a fast track: the plan runs
  everything while it is on.
- It is for the commit it was run for: a new commit has no fast track. It does not approve the pull request, and a change to
  `.github/` or `CODEOWNERS` is never fast-tracked.
- The run belongs to the default branch, so it adds no row to a pull request; the title of the `E2E` check is the trace.

## Approvals after a rebase, and pull requests from forks

- A clean rebase, or "Update branch", keeps the approval and moves it to the new head. A rebase that needs conflict
  resolution drops it, even when the diff is the same, so the pull request needs a new approval.
- For a pull request from a fork, only a person with write access starts the `E2E`: the approval of CodeRabbit or of the
  OSAC CI bot does not count, because the `E2E` runs the fork's code with the repository's secrets.
- For a pull request from someone outside the organization, a person with triage access or above also adds the
  `ok-to-test` label (before approving, or re-run the failed `E2E` job after), or the suites refuse the fork.

## Which tests a directory needs

A change under a directory runs the parts below, and a part that applies has to pass before `CI` does: there is no way
to merge around it (only an organization admin bypassing the rule). Everything else shows as skipped inside the run. Every
change also runs `pre-commit` and `dependency-review`. `ci-tests.yml` and `filters/ci-filters.yml` are the source.

| Directory | Required parts of `CI` |
|---|---|
| `fulfillment-service/` | Go and proto checks, Python checks, unit tests, integration test, Helm chart lint |
| `osac-operator/` | unit tests and image build, integration test, Helm chart lint and CRD sync |
| `bare-metal-fulfillment-operator/` | unit tests and image build, integration test, Helm chart lint and CRD sync |
| `osac-aap/` | `ansible-lint`, integration test, Helm chart lint |
| `osac-installer/` | integration test, Helm chart lint |
| `osac-metering/` | unit tests (service, adapters, schema), Helm chart lint |
| `osac-ui/` | generated TypeScript types, unit tests, lint (the UI and its Go proxy), typecheck; installer Helm chart lint for `osac-ui/charts/` |
| `osac-csi-driver/` | Helm chart lint only (its Go tests are not run in CI yet) |
| `proto/` | generated-code check, and the tests of the components that use it |
| `tests/integration/caas/` | static and chart checks with internal unit tests, deployed CaaS Kind integration test |
| `tests/integration/maas/` | deployed OSAC WorkloadCluster integration across Fulfillment, operator and a Kind ManagedCluster API |
| `tests/e2e/` and the E2E workflows | the `E2E` suites the change affects (`e2e-policy.yml`) |

The CaaS and MaaS Kind integration tests run in `CI`; the MaaS suite uses a
test ManagedCluster API rather than deployed ACM controllers. They are separate
from full-install `E2E`.

## A test suite that repeats on a pull request

A suite in `ci-tests.yml` that sets `pr_repetitions` runs that many times, in parallel, on a pull request. Today that is
only the fulfillment-service integration test: five executions over the same commit, so a test that fails once in a while is
caught before the change merges. Every repetition must pass: one failure fails `CI` like any other suite, and the five
repetitions expand into ten matrix rows -- two Fulfillment groups share each repetition label, so a failed row names
its group. The `plan` jobs in
`ci.yml` and `integration-tests.yml` expand the configured `fulfillment_group_count` into group numbers, without running Go.
Each Fulfillment runner receives only its group number and discovers its area assignment after Go setup. Discovery is
quiet on success and prints diagnostics on failure. Two groups mean ten Fulfillment runners per PR, two in the merge queue
and two per integration flake repetition. Other test kinds have no Fulfillment dependency. `.github/scripts/plan_fulfillment_it.py` multiplies discovered area counts by the
weights in `.github/scripts/fulfillment_it_weights.json`; new areas default to weight 1. The planning summary shows raw
counts and weighted scores. Recalibrate the weights when test fixtures or per-test costs change. Flake reports keep
test runs and matrix entries separate, checking every expected group and repetition. The merge queue, the scheduled
and manual runs of `integration-tests.yml` and the flake-detection campaigns keep one execution per suite.

Fulfillment CI limits infrastructure installation and test preparation to 15 minutes each. Service-only tests have a
60-minute Ginkgo deadline and a 65-minute step limit; networking and BMaaS-disabled phases have 5-minute Ginkgo deadlines
and 10-minute step limits. Compute-storage has a 10-minute Ginkgo deadline and a 15-minute step limit. Each runner keeps
the 120-minute job limit. CI sets `FULFILLMENT_GINKGO_TIMEOUT` for the Make invocation; an unset value preserves each
phase's local default. Ginkgo deadlines include compilation and suite setup/cleanup; step limits also include deployment.

A rule that a change must also add or change tests is not enforced: `CI` checks that the tests which exist pass.

## Quarantining a flaky test

A test that fails at random can be quarantined without touching its code or this repository: add an entry to
`quarantine/quarantine.yml` of osac-test-infra in a pull request there. The entry names the suite, the test, a ticket and the
team that fixes it; the test stays quarantined until they do. The file explains each field and starts empty. The list is not
in this repository on purpose: a change to it would need a pull request here with a full CI and E2E run, could not be fast
tracked (`.github/` never is), and merging it would make the merge queue rebuild every entry behind it. A list-only pull
request in osac-test-infra runs no E2E suite.

- **How the list is read.** The Go gate fetches it from the main branch of osac-test-infra only after a suite has failed (a
  green run makes no request), and the E2E tests fetch it when they start; a change takes effect when its pull request merges,
  plus up to about five minutes of GitHub's raw file cache. A job that already started keeps the list it read, and a rerun of
  an old commit uses today's list. If the file cannot be fetched or does not validate, nothing is quarantined: the Go gate
  keeps the failing exit code and the E2E tests block as they do without a list (a warning says why). `OSAC_QUARANTINE_LIST`
  (a file or an https URL) replaces the source, for a trial. The E2E hook also needs `.github/scripts/quarantine_gate.py`:
  a run that has only a copy of `tests/` (the workflows of osac-test-infra overlay `tests/` onto their checkout) must bring
  that script along, and without it a warning says that nothing is quarantined.

- **A quarantined test still runs, but its failure does not fail the check.** A failed Go spec of the unit and integration
  suites is listed in the job summary (test, ticket, owner, age) and the job stays green. `.github/scripts/quarantine_gate.py`
  decides after the run from the JUnit report that Ginkgo writes: the job passes only when every failed spec is quarantined.
  A compile error, a timeout (of the suite, or of a single spec), an interrupted or aborted spec, focused specs, a failed
  `BeforeSuite`, a missing report or any other failing spec still fails it. The gate also
  reads Ginkgo's own list of failed suites and counts the failed Go test functions, so a plain Go test that fails next to a
  quarantined spec (in another package, or in the package of the suite) still fails the job,
  and a recursive run must pass `--keep-going` (the unit step does) so that no suite is left unrun after a failure. A quarantined
  `tests/e2e` test runs as an expected failure: `xfailed` when it fails, `xpassed` when it passes. pytest applies that to every
  phase of the test, so an error in one of its fixtures (set-up or tear-down) is ignored too.
- **Where it applies:** the Go unit suites of `ci-tests.yml` (`go-unit:<dir>`, which includes osac-csi-driver), the unit tests of
  osac-operator and bare-metal-fulfillment-operator (`go-unit:osac-operator`, `go-unit:bare-metal-fulfillment-operator`; their
  build workflows run them with `ginkgo run -r` through `make test GO_TEST=...`, while a plain `make test` is still `go test`),
  the Ginkgo integration suites (`it-fulfillment-service`, `it-osac-operator`, `it-bare-metal-fulfillment-operator`, `it-caas`)
  and every full-install suite of `tests/e2e` (`e2e`). Not covered: the Helm, shell and metering-contract tests.
- **Flake detection ignores the list** (`OSAC_QUARANTINE=off`), so its report keeps showing the quarantined test and tells when
  it is stable again. A quarantined test that is renamed no longer matches and fails again: change the entry with the rename.
- **Remove the entry when the test is fixed.** The job summary shows the age of each entry.

## Operator integration Kind node image

CI jobs that create a Kind cluster pull the node image from the public `quay.io/osac-project/kind-node` repository.
When bumping Kind or adding a Kubernetes version, coordinate the mirror update with an authorized maintainer for that
repository. Use the dedicated Quay publishing robot `osac-project+kind-mirror` for the copy. CI pulls anonymously.

Take the node image **index digest** from the [upstream Kind release notes](https://github.com/kubernetes-sigs/kind/releases)
for the Kind version being installed, or for the Kubernetes version a job pins itself. The Docker Hub tag can move
independently of the release. Keep previous tags and their pinned images available while older commits and merge queue
runs can still use them. If a destination tag already exists, reuse it only if the digest matches. Choose an unused
tag for a different digest.

Kind v0.31.0's default image is Kubernetes 1.35.0. These jobs in [`workflows/tests.yml`](workflows/tests.yml) pin
`quay.io/osac-project/kind-node:v1.35.0@sha256:452d707d4862f52530247495d180205e029056831160e22870e37e3f6c1ac31f`:

- operator, fulfillment, bare-metal fulfillment, and the installer smoke test set `KIND_NODE_IMAGE` on the
  `install-infra` step. `osac-installer/scripts/lib.sh` passes it to `kind create cluster` when it is non-empty.
- the MaaS setup step sets `KIND_NODE_IMAGE`. `tests/integration/maas/run-kind.sh` passes it to `kind create cluster`
  when it is non-empty.
- the AAP integration step sets `KIND_NODE_IMAGE`. The AAP scripts that call `kind create cluster` pass it when it is
  non-empty: `osac-aap/tests/integration/setup_test_env.sh`,
  `osac-aap/tests/integration/run_storage_target_routing_tests.sh`, and `osac-aap/tests/coverage/run_role_targets.sh`.
- the installer preflight step sets the `node_image` input of `helm/kind-action`. That action creates the cluster, so
  `KIND_NODE_IMAGE` never reaches it. One step covers the Helm v4.2.2, v3.22.0, and v3.18.0 jobs.

A local run leaves `KIND_NODE_IMAGE` unset and keeps Kind's own default. `build-image.yaml` and `build-bmf-image.yaml`
install the Kind binary and do not create a cluster.

CaaS keeps Kubernetes 1.32.8. `osac-installer/kind-config-dev-caas.yaml` sets the node image, and that field selects the
image for `kind create cluster`. The [Kind v0.30.0 release notes](https://github.com/kubernetes-sigs/kind/releases/tag/v0.30.0)
publish `kindest/node:v1.32.8@sha256:abd489f042d2b644e2d033f5c2d900bc707798d075e8186cb65e3f1367a9d5a1`. An anonymous
`skopeo inspect --raw` of that digest returns an index with the same hash. `quay.io/osac-project/kind-node:v1.32.8`
is not published yet, so the config file still names `kindest/node:v1.32.8`. After the 1.32.8 copy below succeeds and
the tag check matches, change that image line to
`quay.io/osac-project/kind-node:v1.32.8@sha256:abd489f042d2b644e2d033f5c2d900bc707798d075e8186cb65e3f1367a9d5a1`.
Keep CaaS on 1.32.8.

The first example copies the [Kind v0.31.0 default image](https://github.com/kubernetes-sigs/kind/releases/tag/v0.31.0).
Run each copy with authorized write access after checking the destination tag. `--all` copies the index and all its
platform images. `--preserve-digests` makes the copy fail if the registry or client would change a digest.

```bash
tag=v1.35.0
digest=sha256:452d707d4862f52530247495d180205e029056831160e22870e37e3f6c1ac31f
mirror=quay.io/osac-project/kind-node
skopeo copy --all --preserve-digests --src-no-creds \
  "docker://docker.io/kindest/node@$digest" "docker://$mirror:$tag"
```

In the same shell, use Skopeo's anonymous mode to verify that the raw index fetched by digest and by tag has the
expected hash. Skopeo's `docker://` transport rejects a reference containing both a tag and a digest. Check the
exact tag-and-digest reference in the Docker CI run described below.

```bash
(
  set -euo pipefail
  check_dir=$(mktemp -d)
  trap 'rm -rf -- "$check_dir"' EXIT
  for ref in "$mirror@$digest" "$mirror:$tag"; do
    skopeo inspect --no-creds --raw "docker://$ref" > "$check_dir/index.json"
    printf '%s  %s\n' "${digest#sha256:}" "$check_dir/index.json" | sha256sum --check
  done
  jq -e '[.manifests[].platform | "\(.os)/\(.architecture)"] |
    index("linux/amd64") != null and index("linux/arm64") != null' "$check_dir/index.json"
)
```

For the CaaS image, repeat the copy and the check with `tag=v1.32.8` and
`digest=sha256:abd489f042d2b644e2d033f5c2d900bc707798d075e8186cb65e3f1367a9d5a1`, then update
`kind-config-dev-caas.yaml`.

Update each pin's tag and digest together. On a clean Docker runner with an empty image cache and no registry
credentials, verify that `docker pull --platform linux/amd64 "$mirror:$tag@$digest"` succeeds. Run the changed jobs on
the candidate commit: operator, fulfillment, bare-metal fulfillment, installer smoke, MaaS, AAP, and installer
preflight. Confirm each Kind control-plane node uses the pinned image and the job passes. Run CaaS after its 1.32.8
image is on Quay and the config file points at that digest. When the change enters the merge queue, confirm those jobs
pass there on the merge commit as well.

## What you see on a pull request

`CI` is one check. Open it to see which parts ran: a part your change does not touch shows as skipped inside that run,
not as a separate check.

`E2E` is a check, and it always says why it is where it is (with a spinner while it waits or runs):

| The check says | What to do |
|---|---|
| Waiting for an approval | Ask for a review. CodeRabbit's approval or a person with write access starts the E2E (on a pull request from a fork only a person with write access does); the author cannot approve their own pull request. |
| CI failed | Fix CI and push; the E2E does not start on a commit whose cheap checks have already failed. |
| Changes requested | The reviewer's request has to be resolved first. |
| Draft | Mark the pull request ready. |
| Running | Open the check for the run. |
| Not affected by this change | Docs, tests or other files no suite exercises. Nothing runs. |

The E2E runs once for a commit. To run it again for the same commit, re-run the finished run from the Actions page
(`E2E for pull requests`); a new commit runs it again by itself. A fix pushed after the approval needs a new review,
because a push drops the approval, and then runs the E2E once.

## Dependency updates

Dependabot and Konflux pull requests are approved by the `osac-ci` bot account when every commit is the bot's own (plain,
signed) and only dependency files changed (a sweep every 15 minutes, run from the osac-ci repository, so the approval
comes within about a quarter of an hour). Anything else gets a person.

## Changing the pipeline

- **Which parts run for which paths:** `filters/ci-filters.yml` is the one place. `ci.yml` has a `plan` job that reads it.
- **Add a check:** write it as a reusable workflow (`on: workflow_call`, no path logic inside), add a filter for it to
  `ci-filters.yml`, add a job to `ci.yml` that runs when the filter matched, and add that job to the `needs` of `CI`.
- **Which suites a change needs:** `e2e-policy.yml` (suite, the name of its line on the pull request, and the filters that
  decide it). `e2e-pr.yml` and `e2e-queue.yml` read it; `e2e-pr.yml` reads it from the default branch, never from the pull
  request. A suite whose filters the change does not match does not run and has no line, so a suite for one area (such as
  netris) costs the other pull requests nothing.
- **Add an E2E suite:** (1) an entry in `e2e-policy.yml` with its `suite` id, a `check` name (`E2E / <Suite> Full Install`)
  and its `filters` / `filters_any`; (2) its workflow `e2e-<suite>-full-install.yml`; (3) one job named after the suite id in
  `e2e-queue.yml` (copy the `vmaas` job) and, for pull requests, a run-of-its-own workflow `e2e-pr-<suite>.yml` (copy
  `e2e-pr-vmaas.yml`, see below). The line on the pull request follows that run (waiting for a runner, running, then passed
  or failed, with a link to its log); a suite the policy did not pick does not run and has no line.
- A `manual_only` suite is never selected automatically and has no merge-queue job: it starts only from `/test <suite id>`
  or its checkbox. Its pull-request workflow still goes in both `workflow_run` allowlists below.
- **A suite as a run of its own:** every suite (its policy job names a `workflow:`: `e2e-pr-vmaas.yml`, `e2e-pr-caas.yml`, `e2e-pr-bmaas.yml`,
  `e2e-pr-bmaas-netbox.yml`, `e2e-pr-bmaas-netbox-full.yml`, `e2e-pr-bmaas-netris.yml`,
  `e2e-pr-bmaas-agentless.yml`, `e2e-pr-vmaas-netris.yml`, `e2e-pr-caas-netris.yml`, `e2e-pr-caas-vm-netris.yml`,
  `e2e-pr-vmaas-netris-vast.yml`, `e2e-pr-gatewayapi.yml`) is not a job of `e2e-pr.yml`: the decision starts that workflow with `workflow_dispatch` for the approved commit, so a failed suite can be
  run again at once (GitHub's Re-run of its run, or `/test vmaas`) without waiting for the others, and the `E2E` check is
  still the sum of the suites' lines. The workflow takes the inputs `repo`, `sha`, `pr-number` (and ignores `fork-pr-author`
  and `fork-pr-author-association`, which the decision also sends), names its run
  `"E2E suite · <suite id> · #<pr> · <sha>"` (the format is how its end is recognised), starts with the shared `verify` job
  of osac-ci (`suite-inputs.yml`: the commit must be the head of the pull request; the fork author and association come
  from the pull request) and calls the suite's `e2e-<suite>-full-install.yml` with `needs: verify`. Its name goes into the
  `workflow_run` list of `e2e-pr.yml` and of `e2e-pr-rerun.yml`. Automatic suites also run in the merge queue; manual-only
  suites do not. To add a suite, copy
  `e2e-pr-vmaas.yml` (CaaS has the `tier` input to copy), add `workflow:` to its policy job, list the workflow's name in
  `e2e-pr.yml` and `e2e-pr-rerun.yml`, and add its `e2e-queue.yml` job unless it is `manual_only`.
- **Run again with GitHub's button:** the new attempt of a suite's run sends `workflow_run` `in_progress` and no `requested`, so
  `e2e-pr.yml` never hears of it. `e2e-pr-rerun.yml` (a workflow of its own, because `in_progress` is also sent for every job
  of CI) listens to `in_progress` of the eleven suite workflows and calls the shared workflow of osac-ci: the suite's line says
  `Running`, linked to the job of the new attempt, and a failed `E2E` check says `Waiting: <suite> running again` until the
  attempt ends, which `e2e-pr.yml` adds up as before. The first attempt of each suite also starts it; it ignores that.
- **The decision and the `E2E` check** (approval, CI result, the wording above) and the queue plan are the shared
  workflows of [osac-project/osac-ci](https://github.com/osac-project/osac-ci); `e2e-pr.yml` and `e2e-queue.yml` here are
  thin callers that keep the triggers and the suite jobs. The bot sweep runs from osac-ci itself (no file here). A member of the organization can start suites by hand with the comment `/test` (the suites the change needs) or
  `/test vmaas caas` (those suites), or from the comment the decision keeps on a pull request written by a member
  (a checkbox per suite; any approval state, a draft and a fork of a member included; a pull
  request by someone outside the organization gets no comment). `/test bmaas-netris` starts the BMaaS Netris suite;
  `/test bmaas-agentless` starts the BMaaS AgentlessNet deployment; `/test vmaas-netris` starts the separate VMaaS Netris suite;
  `/test vmaas-netris-vast` starts that suite with the lab VAST appliance;
  `/test caas-netris` runs CaaS with bare-metal workers. `/test caas-vm-netris` runs the VM worker suite on a 112 GiB hub only when requested.
  Each suite requires its dedicated lab. The rules they apply
  are one page:
  osac-ci `docs/RULES.md`. The callers pin a full commit of an osac-ci release (the tag in a comment); the Dependabot group
  `osac-ci` opens one pull request per release, reviewed by wg-infra.
- **Emergency:** setting the repository variable `CI_GATING_ENABLED` to `false` makes `CI` run every part.
- `workflow_run` lists workflows by exact name. `e2e-pr.yml` lists `CI`, `E2E review relay`, `E2E comment` and the eleven `E2E <Suite> PR suite` workflows
  (`e2e-pr-rerun.yml` lists the same eleven); renaming any of them needs both lists changed.
- Changes to `.github/workflows`, `.github/actions`, `.github/scripts`, `.github/filters` and `CODEOWNERS` need a code
  owner's approval.

## Gateway API

The Gateway API suite installs with `INGRESS_DRIVER=gatewayapi` (the
CIO-managed Gateway API) instead of the bundled Envoy, and runs the
ingress-facing sanity selection through it: the JWT auth chain (including
the invalid-token rejection), the API contract, and the self-subject
access review -- the tests whose traffic crosses the gateway, about three
minutes on top of the cluster install. It runs when the change matches a
path in the `gatewayapi-ingress` filter of `ci-filters.yml`, like the
Netris suites run for networking changes: it counts in the `E2E` check
and runs in the merge queue; a change that matches no path in the filter
does not run it. `/test gatewayapi` starts
it by hand. It reuses the VMaaS full-install machinery (osac-test-infra)
with its `ingress-driver` and `test-paths` inputs.
