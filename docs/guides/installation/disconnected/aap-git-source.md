# Prepare the AAP Git Source

- [Prepare the AAP Git Source](#prepare-the-aap-git-source)
  - [1. OSAC persona → Git administrator](#1-osac-persona--git-administrator)
  - [2. Git administrator publication contract](#2-git-administrator-publication-contract)
  - [3. Git administrator → OSAC persona](#3-git-administrator--osac-persona)
  - [4. Delivery gate and failure flow](#4-delivery-gate-and-failure-flow)
  - [5. Day 2 and alternative servers](#5-day-2-and-alternative-servers)

This guide follows the [installation prerequisites](prereqs.md) and precedes [operators and shared infrastructure](operators.md) for OSAC **0.6.0**. The OSAC persona supplies the release source identity; the Git administrator publishes it and returns the internal Git URL. This guide does not install operators or create the AAP instance.

The source is the **full `osac-project/osac` monorepo**, including `osac-aap/`. A mirrored execution-environment image does not deliver the Git project. Use the [canonical installation guide](../customer-install-guide.md) for configuration semantics, and the site's normal Git hosting procedure for server administration.

## 1. OSAC persona → Git administrator

Read the unchanged defaults of the actual downloaded `0.6.0` chart from prerequisites:

```bash
helm show values "$OSAC_CHART_DIR" | yq -er '.aap.configAsCode.projectGitBranch'
```

Expected: one full, lowercase 40-character commit. Reject a branch name, short SHA or missing value; never derive the source pin from the EE tag or umbrella version.

| Input | Required contract |
| --- | --- |
| `OSAC_CHART_DIR` | Exact protected prerequisite-handoff path to the downloaded/extracted `0.6.0` chart; consume unchanged in the chart-default check |
| Release / source | `0.6.0`; `https://github.com/osac-project/osac` |
| `AAP_COMMIT` | Exact full commit from `aap.configAsCode.projectGitBranch` in the actual chart's defaults |
| Required tree | Full repository at that commit with `osac-aap/` present as a tree, not a subtree-only replacement repository |
| `AAP_RELEASE_REF` | `refs/heads/osac-aap-0.6.0-5bdd094f5f9d`; advertised ref must resolve to `AAP_COMMIT` |
| Provenance | Approved chart identity/defaults binding and independently authenticated transfer provenance/checksum for the complete source bundle |
| Probe context | Approved existing cluster namespace/egress path and exact mirrored EE containing Git; do not depend on a not-yet-created AAP instance or operator namespace |

Release-source cross-check only: the `osac/v0.6.0` source resolves to the release build-stamp commit, not the runtime AAP source commit. The published chart pins `5bdd094f5f9d1487ee1ef1224e929161b799e215`. If the value read from the downloaded chart differs, stop for release-owner review; do not substitute a Git tag or an image tag for the chart-derived source commit.

## 2. Git administrator publication contract

| Bastion reference parameter | Required value / constraint |
| --- | --- |
| Bare repository | `/srv/git/osac.git`; serve only this reviewed repository, not all of `/srv/git` |
| Service identity | Dedicated `osacgit`; read-only service access, no receive-pack or unaudited writer |
| Service name | `osac-git-daemon.service`; internal listener only; retain SELinux enforcement |
| Protocol / returned URL | `git://<bastion-internal-ip>:9418/osac.git` for the site-approved anonymous reference |
| Network scope | TCP `9418` from approved actual cluster egress sources only; never a globally open port |
| Existing deployment | Review repository, ownership, listener and unit before adoption; no blind replacement or restart |

`git://` has **no transport authentication or encryption**. Explicit site approval, independent trusted provenance and restricted ingress are mandatory; a colocated checksum is not authentication. If site policy rejects this reference, stop; never embed credentials in a URL.

> **0.6.0 chart constraint:** for Git, the closed `aap.configAsCode` schema (`additionalProperties=false`) exposes only `projectGitUri`/`projectGitBranch`, not SCM credential, SSH key, token or CA-trust fields. The URI and branch are chart values; production credentials and private-CA trust are configured out-of-band.
> Authenticated alternatives require out-of-band Controller credential/trust configuration, outside the supported Helm contract.

### Production HTTPS source and private CA trust

The unauthenticated `git://` reference above is for the disconnected reference
installation. For production, use the site's internal GitLab or Gitea. HTTPS
with a read-only project access token is the target shape; SSH uses a read-only
deploy key. The 0.6.0 bootstrap constraint below determines whether the source
can require authentication during the initial installation.

TLS trust for the Git clone is consumed by the AAP **control-plane execution
environment** that runs the project update. It is not read from the OSAC
`ca-bundle`, and adding the CA only to `aap.configAsCode.eeImage` (the job
execution environment) does not cover the project update.

If GitLab uses a private CA:

1. Build a control-plane EE from the AAP-supported EE and add the internal CA,
   using the exact EE image shipped with the installed AAP release:

   ```dockerfile
   FROM registry.redhat.io/ansible-automation-platform-26/ee-supported-rhel9:<exact-aap-ee-tag>
   COPY internal-ca.crt /etc/pki/ca-trust/source/anchors/internal-ca.crt
   RUN update-ca-trust
   ```

   Use the exact control-plane EE image and tag from the installed AAP release;
   the `26` stream above is only the release family.

2. Push it to the approved internal registry and configure AAP to use it as
   the control-plane execution environment. This is an AAP administrator
   action; the 0.6.0 chart does not expose a control-plane EE or SCM CA value.

**Fresh-install ordering (0.6.0):** with chart-managed AAP, `helm install`
creates the instance and its bootstrap post-install hook performs the first
project sync before you can change the control-plane EE. A private-CA HTTPS
source therefore has no supported chart-managed first-install sequence on
0.6.0. Use one of:

- an existing AAP instance using the full external-AAP configuration:
  `aap.aap.instance.enabled: false`, `aap.bootstrap.enabled: false`,
  `aap.apiToken.create: false`, and
  `aap.instanceGroups.publishTemplates.enabled: false`, with the external
  Controller URL and token Secret set as described in the
  [externally managed AAP configuration](../customer-install-guide.md#42-configuring-the-helm-values).
  The external instance's control-plane EE must already trust the Git CA, and
  its config-as-code bootstrap runs through that external-AAP path; or
- an unauthenticated read-only HTTPS/`git://` endpoint reachable by the
  default control-plane EE (the reference install).

With `aap.bootstrap.enabled: false`, the chart bootstrap does not run: setting
`projectGitUri`/`projectGitBranch` in Helm does not update an existing external
project. Before installation, the AAP administrator must set that project's SCM
URL to the returned `projectGitUri`, configure a refspec that fetches the pinned
commit or its release ref, and sync it to the full `AAP_COMMIT`; otherwise the
post-install revision check fails.

Do not rely on configuring the EE while the bootstrap hook waits. A future
chart release that accepts a control-plane EE or a pre-created project removes
this limit.

**Bootstrap authentication constraint (0.6.0):** the AAP bootstrap creates the
project with an empty `scm_credential` and requests its first sync with
`wait: true`. A private HTTPS repository that requires authentication cannot
complete that first sync; the 0.6.0 chart has no value or pre-bootstrap hook
for an SCM credential. For a private repository, use one of:

- an unauthenticated read-only HTTPS (or `git://`) endpoint restricted to the
  approved cluster egress sources, with the CA trust above;
- an OSAC release that supports the archive source (`projectArchiveUri` on
  `main`; not in the 0.6.0 release chart); or
- a product change that wires an SCM credential or a pre-created AAP project
  into the bootstrap.

Do not claim that a private authenticated HTTPS source is supported by the
0.6.0 chart.

For an unauthenticated HTTPS source, run the scratch-repo `git fetch` shown
under "Repository readiness check" below from a cluster probe that uses the
approved control-plane EE image and CA trust, against the returned
`projectGitUri`.

At post-install acceptance, after the AAP instance exists, verify the source
and TLS trust with a Controller project update:

- Trigger a project update for the configured AAP project from the Controller
  UI or API.
- Require the update to complete successfully and its revision to equal
  `AAP_COMMIT`.
- Inspect the project-update output for `x509: certificate signed by unknown
  authority` or authentication errors. The update runs in the control-plane
  EE, so a successful revision proves source access and CA trust.

For a CA-only precheck, the AAP administrator can run this inside the actual
control-plane EE container selected from the installed AAP instance:

```bash
GIT_HOST=gitlab.example.com  # replace with the host from the returned projectGitUri
curl -sS -o /dev/null -w '%{http_code}\n' "https://${GIT_HOST}"
```

Select the control-plane EE container/image explicitly; do not assume the
first container in the task Pod is the EE. Do not disable verification or
place the token in the URL or shared logs.

SCM credentials are out-of-band: the 0.6.0 `aap.configAsCode` schema exposes
only `projectGitUri`/`projectGitBranch`, not a token, SSH key or CA field. Do
not embed credentials in the URL. For SSH, trust the GitLab host key in the
control-plane EE's `known_hosts` and use a read-only deploy key.

**Repository readiness check:** the chart pins `projectGitBranch` to the full
40-character commit, and the AAP bootstrap configures the project refspec from
that value. `git ls-remote` alone is not proof that the internal server can
serve the commit.

On the bastion, verify the repository is complete:

```bash
git -C /srv/git/osac.git rev-parse --is-shallow-repository   # must print false
```

From the cluster execution context, verify the exact commit is fetchable in a
scratch Git repository. Run only the block that matches the returned
`projectGitUri`.

Reference `git://` source:

```bash
(
  : "${AAP_COMMIT:?Set AAP_COMMIT to the full chart-derived commit before this probe}"
  scratch=$(mktemp -d) || exit 1
  trap 'rm -rf "$scratch"' EXIT
  git -C "$scratch" init -q
  git -C "$scratch" fetch git://<bastion-internal-ip>:9418/osac.git "$AAP_COMMIT"
)
```

Production HTTPS source (unauthenticated read-only endpoint):

```bash
(
  : "${AAP_COMMIT:?Set AAP_COMMIT to the full chart-derived commit before this probe}"
  : "${AAP_PROJECT_GIT_URI:?Set the full projectGitUri returned in the handoff}"
  scratch=$(mktemp -d) || exit 1
  trap 'rm -rf "$scratch"' EXIT
  git -C "$scratch" init -q
  git -C "$scratch" fetch "$AAP_PROJECT_GIT_URI" "$AAP_COMMIT"
)
```

For a production HTTPS source, use the HTTPS fetch line above with the
control-plane EE CA trust. For a private repository, the 0.6.0 bootstrap
constraint above applies; an unauthenticated `git ls-remote` cannot
authenticate it.

A shallow bare clone rejects the fetch with `shallow roots are not allowed to
be updated` even when the commit object is present locally. Publish a complete
repository, not a shallow mirror. For `git daemon`, set
`uploadpack.allowReachableSHA1InWant=true` (and `allowAnySHA1InWant` when the
commit is reachable only from an unadvertised ref). A branch or tag at the
commit is useful for humans but does not replace this check: the chart pins the
SHA, and AAP fetches that refspec.

Serializing publishers across administration hosts using the Git service owner's authority. Stage and verify a complete repository before first publication; create a missing release ref with an atomic absent-ref precondition. An existing ref is acceptable only if it already equals the full expected commit. Never force-update it, replace a repository being read, or remove refs used by another installation. Service restarts and firewall changes require the Git administrator's normal approval.

## 3. Git administrator → OSAC persona

| Returned field | Consumer contract |
| --- | --- |
| `projectGitUri` | Exact approved internal Git URL, reachable from the disconnected cluster execution context |
| `projectGitBranch` | Full `AAP_COMMIT`, **not** the advertised branch name or its 12-character suffix |
| Authentication / trust | Reference `git://`: explicit `none` plus site approval. 0.6.0 install: an unauthenticated read-only HTTPS endpoint whose server CA is trusted by the control-plane EE. A private authenticated HTTPS/SSH source needs an SCM credential that the 0.6.0 chart cannot configure, so it is unsupported until a chart release wires one. No credential bytes in the URL or handoff file. |
| Network / publication confirmation | Approved egress path, repository identity, immutable ref → full commit, complete-tree/provenance verification and owner confirmation |
| Private handoff | `aap-git-handoff.txt`, bound to the same run, chart identity, source commit, endpoint and validation time; retain protected runtime evidence, export only allowlisted outcomes |

The OSAC persona inserts the returned URL into `aap.configAsCode.projectGitUri` and the unchanged full commit into `aap.configAsCode.projectGitBranch` in protected `values-osac.yaml`. Review the diff, fresh render and image/Secret contracts; checkpoint the intentional values change without overwriting the original prerequisite digest. The AAP instance/license/TLS configuration remains in [operators.md](operators.md).

## 4. Delivery gate and failure flow

The delivery gate is a manual evidence gate. It validates only; it never configures the Git service/firewall or changes the source ref. Any temporary cluster probe requires explicit approval and UID-scoped cleanup.

Accept the handoff only after chart/provenance, complete-tree, and cluster-workload fetch/advertised-ref verification agree on the exact commit. For a production HTTPS source, run this pre-handoff fetch from the approved
cluster context with the control-plane EE CA trust:

```bash
(
  : "${AAP_COMMIT:?Set AAP_COMMIT to the full chart-derived commit before this probe}"
  : "${AAP_PROJECT_GIT_URI:?Set the full projectGitUri returned in the handoff}"
  scratch=$(mktemp -d) || exit 1
  trap 'rm -rf "$scratch"' EXIT
  git -C "$scratch" init -q
  git -C "$scratch" fetch "$AAP_PROJECT_GIT_URI" "$AAP_COMMIT"
)
```

Require success and record the exact `AAP_PROJECT_GIT_URI` and `AAP_COMMIT`. An unauthenticated `git ls-remote` is not a private-repository check. If the source is private and the credential cannot be attached before bootstrap, 0.6.0 cannot install it; stop rather than relying on a post-install credential. A bastion-only check or raw log line is insufficient. Keep endpoints, credentials, and raw logs private; retain the fixed failure class, duration, and run correlation for diagnosis.

Worked flow: the persona supplies the chart-derived commit/ref; the Git administrator stages the full repository and returns the approved URL plus auth/network confirmation. The persona validates delivery, updates the two values and checkpoints, then starts `operators.md`; that guide rechecks source readiness at entry/final acceptance. Actual AAP project synchronization and synchronized revision remain post-install acceptance, not this preflight result.

Failure flow: a timeout returns to DNS/firewall/actual-egress ownership; a SHA mismatch returns to the Git publisher; missing `osac-aap/` or failed provenance returns to source preparation. Stop before accepting the handoff; do not fall back to GitHub, a public probe image or a floating branch. Revalidate only after owner correction; retain the last valid handoff or none, never a partially written success record.

## 5. Day 2 and alternative servers

For the next OSAC release, repeat chart-derived selection and publish a **new** release-specific immutable ref under the same serialization/preconditions. Preserve old refs and active readers, then revalidate the endpoint and approve a new values checkpoint. Never repoint an old release ref or compatibility alias to make an upgrade pass.

For a release that wires an SCM credential, an approved Gitea or GitLab server
over HTTPS with a read-only project credential is the supported shape; see
[Production HTTPS source and private CA trust](#production-https-source-and-private-ca-trust)
for the control-plane EE trust and credential requirements. The 0.6.0 chart
does not wire one, so its supported install shape remains an unauthenticated
read-only HTTPS endpoint with the server CA trusted by the control-plane EE.
The unauthenticated `git://` reference is for the disconnected reference
installation, not production. The bastion path, service identity/unit and TCP
9418 apply only to that anonymous reference, not those alternative services. A
server migration requires a new endpoint/trust review and delivery check even
when the commit is unchanged.
