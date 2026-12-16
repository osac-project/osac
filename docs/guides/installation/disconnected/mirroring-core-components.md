# Mirroring core components

## Aim

Mirror all OSAC dependency images and core component images into a
disconnected mirror registry using the `additionalImages` section of the
`oc-mirror` v2 `ImageSetConfiguration`. Installation procedures
are in [installation.md](installation.md).

> **Relationship to the main guide**: this page is the core components guide for the
> [OSAC Disconnected Mirroring Guide](README.md). It owns the single
> consolidated `additionalImages` inventory. It does not install Helm
> charts; installation belongs in [installation.md](installation.md).

> **Support scope**: This guide describes the disconnected deployment
> inventory; it is not a product support statement. Listing an image here does
> not make it a supported Red Hat product. For a productized installation, use
> a supported image and version approved for the product release.

## Prerequisites

| Check | Command / evidence |
| ----- | ------------------ |
| Operator packages and core component images selected for the chosen profile | The shared `ImageSetConfiguration` includes the OLM operator packages and the core images listed below. No post-apply handoff is required at this stage. |
| Mirror registry reachable and TLS-trusted from bastion | `status=$(curl -sS -o /dev/null -w '%{http_code}' https://<registry>:8443/v2/) && { [ "$status" = 200 ] \|\| [ "$status" = 401 ]; }` |
| `oc-mirror` v2 available on bastion | `oc-mirror version` |
| `helm` CLI available on workstation (bastion laptop) | `helm version` |
| Workstation has internet access to `ghcr.io` | `status=$(curl -sS -o /dev/null -w '%{http_code}' https://ghcr.io/v2/) && { [ "$status" = 200 ] \|\| [ "$status" = 401 ]; }` |
| SSH tunnel or sshuttle VPN from workstation to cluster API | `oc cluster-info` succeeds from workstation |
| `kubeconfig` configured for the disconnected cluster | `oc whoami --show-server` |

## Resources Required

| Resource | Minimum |
| -------- | ------- |
| Additional disk beyond operator mirroring | ~10 GiB for additional images |
| Network (connected side) | ~5 GiB download for core images |
| Bastion laptop | Internet + SSH access to cluster |

## ImageSetConfiguration Section

All `additionalImages` entries belong in the **single authoritative
ISC**.  The guides contribute entries to this ISC but never
maintain a separate copy.  Every image reference below uses a **fully
qualified registry FQDN** — no short image names.

### Image Reference

The following images are included according to scope. The metering
*service* is required for every deployment; the M360 adapter is optional
and disabled by default. Version tags are specified in the
ImageSetConfiguration below:

| Image | Registry | Purpose |
| ------- | ---------- | --------- |
| `ghcr.io/openbao/openbao` | ghcr.io | Per-tenant secret storage (Vault-compatible) |
| `quay.io/jetstack/trust-manager` | quay.io | CA bundle distribution |
| `quay.io/jetstack/trust-pkg-debian-bookworm` | quay.io | Base trust-store package |
| `quay.io/keycloak/keycloak` | quay.io | Identity provider |
| `quay.io/openshift/origin-cli` | quay.io | Helm hook jobs and EE image builds |
| `quay.io/sclorg/postgresql-18-c10s` | quay.io | OSAC database-init helper (digest-pinned) |
| `ghcr.io/osac-project/osac-operator` | ghcr.io | Core platform operator |
| `ghcr.io/osac-project/fulfillment-service` | ghcr.io | Resource lifecycle and Volume API |
| `ghcr.io/osac-project/envoy` | ghcr.io | OSAC Envoy build |
| `docker.io/envoyproxy/envoy` | docker.io | Upstream Envoy proxy (fulfillment-service default) |
| `ghcr.io/osac-project/osac-aap:0.6.0` | ghcr.io | AAP integration workload |
| `ghcr.io/osac-project/osac-ui` | ghcr.io | Web console |
| `ghcr.io/osac-project/bare-metal-fulfillment-operator` | ghcr.io | BMaaS fulfillment *(BMaaS only)* |
| `ghcr.io/osac-project/metering-service` | ghcr.io | Usage metering (mandatory) |
| `ghcr.io/osac-project/metering-m360-adapter` | ghcr.io | Metering M360 adapter (optional — mirror only if enabling M360 integration) |

### Dependency images

These images are consumed by the shared prerequisite services
such as trust management, identity, and databases.

```yaml
  additionalImages:
    - name: ghcr.io/openbao/openbao:2.6.2
    - name: quay.io/jetstack/trust-manager:v0.20.0
    - name: quay.io/jetstack/trust-pkg-debian-bookworm:20250419-deb12u2.0
    - name: quay.io/keycloak/keycloak:26.6.4
    - name: quay.io/openshift/origin-cli:4.20.0
    - name: quay.io/sclorg/postgresql-18-c10s@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2
```

The digest-pinned PostgreSQL entry is handled by an ImageDigestMirrorSet
(IDMS); the tagged entries are handled by an ImageTagMirrorSet (ITMS).
`oc-mirror` normally generates the matching resource type for each entry, but a
digest-pinned additional image can be omitted from the generated IDMS.
Step 2d validates and applies both kinds. After the mirror handoff, the
[digest-pinned additional-image check](prereqs.md#2-consume-the-mirror-handoff)
verifies this source before OSAC installation; add it to the reviewed IDMS if missing. Without that mapping the OSAC `db-init` pod falls back to
`quay.io` and stalls in `ImagePullBackOff`.

| Image | Version | Purpose |
| ----- | ------- | ------- |
| `openbao` | 2.6.2 | Per-tenant secret storage (Vault-compatible); hard runtime dependency |
| `trust-manager` | v0.20.0 | Distributes CA bundles across keycloak, osac, and postgres namespaces |
| `trust-pkg-debian-bookworm` | 20250419-deb12u2.0 | Base trust-store package consumed by trust-manager |
| `keycloak` | 26.6.4 | Identity provider; issues JWTs for all OSAC services |
| `origin-cli` | 4.20.0 | osac-aap EE image builds, osac-metering, kafka component of fulfillment-service |
| `postgresql-18-c10s` | (digest-pinned) | Primary relational database for fulfillment-service |

### OSAC core component images

A release uses the same version for the umbrella `osac` chart and every OSAC
subchart. For a 0.6.0 release, every OSAC component image uses the `0.6.0`
tag; third-party images (for example, Envoy) keep their own tags.

The examples use the final 0.6.0 release. If the final artifacts are not yet
published, use the approved 0.6.0 pre-release version consistently for the
chart and every OSAC component image, and record the exact version. Keep
third-party image tags unchanged.

Confirm the rendered image references against the released chart:

```bash
helm show values oci://ghcr.io/osac-project/charts/osac --version 0.6.0 > values-upstream.yaml
```

| Image | Tag | Condition |
| ----- | --- | --------- |
| `ghcr.io/osac-project/osac-operator` | `0.6.0` | Always |
| `ghcr.io/osac-project/fulfillment-service` | `0.6.0` | Always |
| `ghcr.io/osac-project/envoy` | `v1.33.0` | Always (envoy ingress driver) |
| `docker.io/envoyproxy/envoy` | `v1.37.1` | envoy driver (unused with `gatewayapi`) |
| `…/openshift-service-mesh/istio-pilot-rhel9` | (digest) | gatewayapi driver |
| `…/openshift-service-mesh/istio-proxyv2-rhel9` | (digest) | gatewayapi driver |
| `ghcr.io/osac-project/osac-aap` | `0.6.0` | Always |
| `ghcr.io/osac-project/osac-ui` | `0.6.0` | Always |
| `ghcr.io/osac-project/metering-service` | `0.6.0` | Always (mandatory) |
| `ghcr.io/osac-project/bare-metal-fulfillment-operator` | `0.6.0` | BMaaS only |

```yaml
    # --- OSAC core components (chart 0.6.0) ---
    - name: ghcr.io/osac-project/osac-operator:0.6.0
    - name: ghcr.io/osac-project/fulfillment-service:0.6.0
    - name: ghcr.io/osac-project/envoy:v1.33.0
    - name: docker.io/envoyproxy/envoy:v1.37.1
    # Gateway API driver only (CIO gateway data plane), digest-pinned
    # per OCP minor — see the note below. Kept commented so the
    # envoy-only inventory stays valid YAML: uncomment both entries and
    # replace <digest> with your OCP minor's values before mirroring.
    # - name: registry.redhat.io/openshift-service-mesh/istio-pilot-rhel9@<digest>
    # - name: registry.redhat.io/openshift-service-mesh/istio-proxyv2-rhel9@<digest>
    - name: ghcr.io/osac-project/osac-aap:0.6.0
    - name: ghcr.io/osac-project/osac-ui:0.6.0
    - name: ghcr.io/osac-project/metering-service:0.6.0
```

**Gateway API driver — the istio images are runtime pulls, not release
payload.** The CIO deploys istiod and the gateway data plane through an
embedded Helm chart, with image references pinned by the OCP minor.
They live under `registry.redhat.io/openshift-service-mesh/`, not the
payload registry, so mirroring the OCP release does not carry them. On
a cluster that mirrors OCP by the book and then sets
`gatewayapi.enabled=true`, the GatewayClass is accepted but the istiod
and gateway pods stay in `ImagePullBackOff`. Read the exact digests for
your OCP minor from a connected cluster of the same version that has
a Gateway deployed (any release using the `gatewayapi` driver counts;
without one the gateway Deployment does not exist — Red Hat support can
supply the digests for the OCP minor instead):

```bash
oc -n <istiod-namespace> get deploy <istiod-deployment> \
    -o jsonpath='{.spec.template.spec.containers[0].image}'
oc -n <gateway-namespace> get deploy <gateway-deployment> \
    -o jsonpath='{.spec.template.spec.containers[0].image}'
```

Use the namespaces the reference install actually used: the CIO
defaults to `openshift-ingress`, and an installer `GATEWAY_NAMESPACE`
override moves the gateway Deployment elsewhere.

The CIO gateway and Red Hat OpenShift Service Mesh are mutually
exclusive: the installer fails fast if a Service Mesh subscription is
present. Clusters that run Service Mesh for other workloads keep the
envoy driver, and with it the envoy images above stay "Always" for
them.

### Conditional images for BMaaS

Include only when `global.services.bmaas.enabled: true`:

```yaml
    # --- BMaaS only (conditional: global.services.bmaas.enabled) ---
    - name: ghcr.io/osac-project/bare-metal-fulfillment-operator:0.6.0
```

### Metering images

The metering **service** is mandatory for every deployment. The M360
**adapter** is optional and disabled by default
(`m360Adapter.enabled=false` in packaged values); mirror it only when
enabling M360 integration:

```yaml
    # --- OSAC metering service (mandatory) ---
    # metering-service is already listed in the core inventory above.
    # --- OSAC metering adapter (M360) — optional; uncomment when enabling M360 ---
    # - name: ghcr.io/osac-project/metering-m360-adapter:0.6.0
```

## Execution Steps

### Step 1 — Mirror images (connected bastion)

Include the `additionalImages` section in the unified `ImageSetConfiguration`
alongside the operators section from [mirroring-operators.md](mirroring-operators.md),
then run the canonical mirror command from
[mirroring-operators.md § Step 1](mirroring-operators.md#step-1--dry-run-connected-bastion)
(dry run first, then full mirror).

### Step 2 — Apply IDMS/ITMS (disconnected cluster)

Do not apply the raw generated files here. Run the OLM operator guide's canonical
[Step 2 sequence](mirroring-operators.md#step-2--apply-generated-cluster-resources-disconnected-cluster):
complete [Step 2a](mirroring-operators.md#2a-disable-default-catalog-sources),
[Step 2b](mirroring-operators.md#2b-verify-the-generated-catalogsource-name) and
[Step 2c](mirroring-operators.md#2c-merge-read-only-pull-credentials) first,
then run [Step 2d](mirroring-operators.md#2d-apply-generated-artifacts) to set
`NeverContactSource` on every entry in every generated IDMS and ITMS document,
validate **both** kinds before **any** apply, and apply the reviewed artifacts.

### Step 3 — Continue to disconnected prerequisites and installation

After the shared mirror and the OLM operator guide's apply gate, verify selected-tier package
manifests are visible and the selected Core images are present at their direct
mirror references in the approved administration-host mirror-read client
context. Require the [live-rule acceptance check](README.md#live-image-mirror-rules)
before handoff. Then complete
[the OLM operator guide's handoff verification](mirroring-operators.md#handoff-verification-mirror-handoff-check)
(CatalogSource and ClusterCatalog readiness, release signatures, and
MachineConfigPool convergence) and the
[Mirror handoff checklist](README.md#mirror-handoff-checklist). Selected-tier CSV
verification remains in `installation.md`
(Core=3, Core+VMaaS=6; BMaaS adds no operator package), after operator
installation.

This guide ends after mirror inventory and handoff verification. Continue to
[prerequisites and configuration](prereqs.md), then follow the
[OSAC Disconnected Installation Guide](installation.md). Do not install
operators, create operand resources, or install the OSAC chart from this
mirroring page.

## Mirror Validation Commands

```bash
# 1. Verify generated mirror policy resources are applied
oc get imagedigestmirrorset
oc get imagetagmirrorset
```

Installed services, OSAC Deployments, and Helm releases are verified in
[installation.md](installation.md), not in the mirroring guide.

## Known Gaps / Limitations

1. **OCI Helm chart mirroring not supported** — `oc-mirror` v2 can
   mirror Helm charts from local or repository-index sources via
   `mirror.helm`, but cannot pull OCI-format charts from a registry
   ([RFE-8713][rfe-8713]) or pass Helm values ([RFE-8748][rfe-8748]).
   On an internet-connected bastion laptop, pull the chart archive with
   `helm pull oci://ghcr.io/osac-project/charts/osac --version 0.6.0` and
   deliver it to the disconnected site; this is the recommended workaround for
   OSAC's OCI charts. If the final 0.6.0 chart is not published, use the
   approved pre-release version and record the exact tag.

2. **Optional `global.imageRegistry` override** — Starting with the 0.6.0
   charts, OSAC Helm charts accept an optional `global.imageRegistry` value.
   It is empty by default, which leaves every rendered image reference
   unchanged. When set, it replaces the
   registry host while preserving the repository path, tag, and digest.
   OpenShift disconnected installations should continue to use IDMS/ITMS for
   cluster-wide mirror resolution. `global.imageRegistry` is a release-scoped
   complement for standalone or non-OpenShift installations, and it does not
   rewrite images referenced by third-party operators or the OCP release
   payload. The mirrored CatalogSource must still be named
   `redhat-operators` because operator Subscriptions reference that source
   name.

3. **PostgreSQL pinned by digest** — The PostgreSQL image is referenced
   by digest (`@sha256:...`) rather than tag.  This ensures exact version
   matching but requires the IDMS (not ITMS) to handle resolution.

[rfe-8713]: https://issues.redhat.com/browse/RFE-8713
[rfe-8748]: https://issues.redhat.com/browse/RFE-8748
