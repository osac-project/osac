# OSAC Helm Deployment Guide

This guide provides an administrator procedure for installing the prerequisite
Operators and infrastructure layer (phase 1) from a monorepo checkout, then
installing the matching published `osac` chart (phase 2) on a clean, connected
OpenShift cluster. If your cluster already has the prerequisites, see the
[customer install guide](https://github.com/osac-project/osac/blob/main/docs/guides/installation/customer-install-guide.md)
to install just the published `osac` chart.

The Fulfillment Service and metering require Kafka. Metering is always deployed.
To use an existing broker, complete the [external Kafka configuration
guide](kafka-configuration.md), including its credentials, TLS trust, and
permissions, before installing the platform chart.

## Table of contents

- [Requirements](#requirements)
- [How It Works](#how-it-works)
  - [Phase 1a: `osac-deps`](#phase-1a-osac-deps)
  - [Phase 1b: `osac-infra`](#phase-1b-osac-infra)
  - [Phase 2: `osac`](#phase-2-osac)
  - [Post-Install Hooks](#post-install-hooks)
  - [Seeding ClusterVersions](#seeding-clusterversions)
- [Installing](#installing)
  - [Prepare values files](#prepare-values-files)
  - [Prepare external PostgreSQL](#prepare-external-postgresql)
  - [Storage class](#storage-class)
  - [Phase 1a: install prerequisite Operators](#phase-1a-install-prerequisite-operators)
  - [Phase 1b: install shared infrastructure](#phase-1b-install-shared-infrastructure)
  - [Phase 2: install the OSAC platform](#phase-2-install-the-osac-platform)
- [Phase-1 Parameters](#phase-1-parameters)
- [EVPN host networking (VMaaS)](#evpn-host-networking-vmaas)
- [Separate VMaaS workload cluster](#separate-vmaas-workload-cluster)
- [When Prerequisites Already Exist](#when-prerequisites-already-exist)
  - [How Toggles Affect Operands](#how-toggles-affect-operands)
  - [Skipping Phase 1 Entirely](#skipping-phase-1-entirely)
- [MCP endpoint](#mcp-endpoint)
- [Development-Only Values](#development-only-values)
  - [Infra chart (`osac-infra`) values](#infra-chart-osac-infra-values)
  - [Instance chart (`osac`) values](#instance-chart-osac-values)
- [Infrastructure Configuration](#infrastructure-configuration)
  - [Keycloak Route with Public Ingress Certificates](#keycloak-route-with-public-ingress-certificates)
- [Uninstall](#uninstall)
- [Troubleshooting](#troubleshooting)
  - [AAP Bootstrap Failing](#aap-bootstrap-failing)
  - [Fulfillment Pods CrashLooping](#fulfillment-pods-crashlooping)
  - [Helm Install Timeout](#helm-install-timeout)
  - [Template Publish Hook Failing](#template-publish-hook-failing)
  - [Hook Job Failed](#hook-job-failed)
  - [An Operator CSV Never Reaches `Succeeded`](#an-operator-csv-never-reaches-succeeded)
  - [`helm dependency build` or an OCI Pull Fails](#helm-dependency-build-or-an-oci-pull-fails)

## Requirements

| Requirement | Details |
|-------------|---------|
| OpenShift | 4.17+ with cluster-admin access |
| CLI tools | `oc`, Helm 4 for Kubernetes versions it supports; Helm 3.17.x or 3.18.x for OpenShift 4.17 (Kubernetes 1.30), `git` |
| External Keycloak with tenant identity providers | Keycloak 26.8.0 or later. Earlier versions do not apply OSAC's hide-on-unresolved-organization setting. The bundled chart uses 26.8.4. See the [Keycloak version requirement](../keycloak-configuration.md#keycloak-version-requirement). |
| Network | Outbound access to github.com, ghcr.io, quay.io, and registry.redhat.io. Building the `osac-infra` dependency also requires Helm workstation access to topolvm.github.io and netbox-community.github.io. |
| AAP license | Subscription manifest (`license.zip`) from [Red Hat Customer Portal](https://access.redhat.com/) |

## How It Works

OSAC installs through three ordered Helm releases: Phase 1a, Phase 1b, and
Phase 2. Each release prepares resources required by the next. This order is
required because Helm validates all templates before applying any — a
template that references a CRD must have that CRD already registered on the
cluster.

### Phase 1a: `osac-deps`

Installs OLM Operator Subscriptions for cert-manager, AAP, LVMS, MetalLB, CNV,
and MCE. Post-install hooks wait for each operator's CSV to succeed and its
CRDs to register. Each operator is gated by a values toggle.

### Phase 1b: `osac-infra`

Creates infrastructure resources and operator operands after the required CRDs
are available: CertManager CR, ClusterIssuer, CA certificates, trust-manager
Bundle, Keycloak, LVMCluster, HyperConverged, MetalLB IPAddressPool, controller
credentials, bundled PostgreSQL (development only), and bundled OpenBao
(development only).

### Phase 2: `osac`

Installs OSAC: operator, fulfillment-service, AAP bootstrap, UI. All
prerequisite issuers, credential Secrets, and CRDs must already exist.
The `osac` chart creates its database configuration Secrets and Certificate
resources in this phase; cert-manager populates their client-certificate
Secrets.

The chart's APIs are served by one of two ingress drivers — the bundled
Envoy proxy (default) or, on OpenShift, the cluster's own CIO-managed
Gateway API. Selecting `gatewayapi` for the Phase 2 release also
requires the cluster-scoped GatewayClass in the Phase 1b step — set
`gatewayapi: {enabled: true}` in `my-infra-values.yaml`, or pass
`--set gatewayapi.enabled=true` on the Phase 1b `helm install`
command (the installer path spells it
`INFRA_HELM_ARGS='--set gatewayapi.enabled=true'`). Nothing else in
the phased flow changes. See the
[ingress drivers guide](ingress-drivers.md) for the driver comparison,
prerequisites, and the installer bridge the `gatewayapi` driver uses.

### Post-Install Hooks

After phase 2, Helm runs post-install (and post-upgrade) hooks that
finalize the deployment:

| Hook | Weight | What it does |
|------|--------|-------------|
| `seed-cluster-versions` | 10 | Optionally seeds shared DiskImages and ClusterVersions |
| `osac-publish-templates` | 20 | Publishes cluster templates (CaaS, MaaS), compute instance templates (VMaaS), bare-metal instance templates, and add-on operators (CaaS) to the fulfillment catalog |

`seed-cluster-versions` runs before `osac-publish-templates` so referenced
ClusterVersions are available when templates are published.

**Template publishing** (`osac-publish-templates`): An init container
waits for the fulfillment REST gateway to be healthy (up to 600s),
then launches the `osac-publish-templates` AAP job template and polls
until it completes. Helm blocks until this hook succeeds, so
`helm install` and `helm upgrade` will not report success until
templates are available. The underlying Ansible role uses a PATCH/POST
pattern, making re-publish on upgrade safe and idempotent.

This hook is enabled by default
(`aap.instanceGroups.publishTemplates.enabled: true`). CaaS and MaaS
depend on it for cluster templates and add-on operators; VMaaS depends
on it for compute instance templates. Set `enabled: false` only when
no enabled service depends on hook-published templates — currently a
BMaaS-only deployment — or when all required templates are provisioned
separately:

```yaml
aap:
  instanceGroups:
    publishTemplates:
      enabled: false
```

### Seeding ClusterVersions

Set `clusterVersions.enabled: true` to add cluster versions during installation.
The hook also requires `global.services.caas.enabled: true`; ClusterVersions are
CaaS catalog resources and are not seeded for BMaaS-only or VMaaS-only installs.
Set `image` to the OpenShift release image and `diskImage` to a compatible Red
Hat Enterprise Linux CoreOS (RHCOS) boot disk for the workers. A version marked
`default: true` requires a `diskImage`.

Use `SOURCE_TYPE_REGISTRY` with an `oci://` reference, or `SOURCE_TYPE_HTTP_URL`
with a direct HTTP(S) download URL and the disk image's `sha256Digest`.

```yaml
clusterVersions:
  enabled: true
  versions:
  - version: "4.22.0"
    image: quay.io/openshift-release-dev/ocp-release:4.22.0-multi
    default: true
    diskImage:
      name: rhcos-4-22
      sourceType: SOURCE_TYPE_REGISTRY
      sourceRef: oci://quay.io/osac-project/rhcos:4.22.0
      architecture: [ARCHITECTURE_AMD64]
```

The example uses a development image. For production, supply your own
compatible RHCOS image. `architecture` defaults to `[ARCHITECTURE_AMD64]`;
`ARCHITECTURE_ARM64` and `ARCHITECTURE_S390X` are also accepted. Versions other
than the default may omit `diskImage`.

On retry, HTTP 409 retains existing named records without updating their image
or default selection. Choose a new DiskImage name when changing immutable image
parameters; use the API to update existing ClusterVersion references or default
selection. All other API errors fail the hook and print the response. The new
fields and validation are exposed through the chart JSON Schema for the
Enclave Wizard; plugin schema adoption and live Wizard rendering require
separate verification.

## Installing

Select an exact umbrella chart version using
[What is released](customer-install-guide.md#11-what-is-released) in the
customer install guide. Replace `<chart_version>` below with that version,
without a tag prefix. For an umbrella release, `osac/v<VERSION>` is the GitHub
Release tag and checkout tag. The separate `osac-release/v<VERSION>` tag is a
release-only marker. Nightly source tags also use `osac/v`. If you already set
`OSAC_RELEASE_VERSION` while following that guide, keep the same value. Use the
same shell session for the remaining commands.

Before setup for an existing `osac-infra` release, check its installed values:

```console
helm get values osac-infra -n osac-infra
```

Set `NS` below to the recorded `osacNamespace`; if no override is listed, the
chart default is `osac`. The setup creates the AAP license Secret in `NS`, so
set the correct value first. Changing `osacNamespace` during an upgrade makes
Helm remove the old namespace and Kubernetes deletes its contents.

The license Secret is required only for chart-managed AAP with
`aap.bootstrap.enabled: true` (the default). For external AAP with its
bootstrap job disabled, skip `AAP_LICENSE_FILE` and the two Secret commands
below; external AAP administrators manage their AAP license, and the local
Secret is not used.

```bash
export OSAC_RELEASE_VERSION="<chart_version>"
export OSAC_CHART="oci://ghcr.io/osac-project/charts/osac"
git clone https://github.com/osac-project/osac.git
cd osac
git checkout "osac/v${OSAC_RELEASE_VERSION}"
cd osac-installer

# For an upgrade, use the installed osacNamespace (default: osac).
export NS=osac
export DOMAIN=$(oc get ingresses.config/cluster -o jsonpath='{.spec.domain}')
export OCP_VERSION=$(oc get clusterversion version -o jsonpath='{.status.desired.version}' | cut -d. -f1,2)
# Only for chart-managed AAP with a bootstrap job:
export AAP_LICENSE_FILE=/path/to/license.zip

oc create namespace "$NS" --dry-run=client -o yaml | oc apply -f -
# Only for chart-managed AAP with a bootstrap job:
oc create secret generic config-as-code-manifest-ig --from-file=license.zip="$AAP_LICENSE_FILE" -n "$NS" --dry-run=client -o yaml | oc apply --server-side -f -
oc label secret config-as-code-manifest-ig osac.openshift.io/project=osac-aap -n "$NS" --overwrite
```

### Prepare values files

From `osac-installer/`, create two deployment-specific values files before
running Helm:

| Values file | Used by | Configures |
|---|---|---|
| `my-infra-values.yaml` | Phase 1a (`osac-deps`) and phase 1b (`osac-infra`) | Operator subscriptions and shared infrastructure resources |
| `my-values.yaml` | Phase 2 (`osac`) | OSAC services and per-instance settings |

Example profiles under `osac-installer/values/` illustrate chart values and
feature combinations. Use them as references and adapt settings to your
deployment and cluster; infrastructure values inform `my-infra-values.yaml`,
and instance values inform `my-values.yaml`. Many profiles are tailored to
development or evaluation. Some profiles enable test Keycloak fixtures, bundled
PostgreSQL, and bundled OpenBao. Set
`keycloak.devFixtures.enabled: false` outside evaluation environments, change
the Keycloak bootstrap passwords, and disable `bundledPostgres` and
`bundledVault` for production deployments. Production deployments must provide
an external database and Vault-compatible secret store; see the [customer
install guide](https://github.com/osac-project/osac/blob/main/docs/guides/installation/customer-install-guide.md)
and [secrets management configuration guide](secrets-management-configuration.md).
The full external-PostgreSQL/-OpenBao wiring (connection Secrets, mTLS
certificates, values) is in the
[external services support guide](external-services-support-guide.md).
The customer install guide also explains how to configure `my-values.yaml` for
the services you plan to deploy. Check the LVMS device configuration and
MetalLB address range against your cluster. For VMaaS, set `cnv.enabled: true`
when this release should install and manage OpenShift Virtualization. Keep it
`false` when administrators manage an existing CNV installation, and confirm
that installation is ready on the workload cluster.

### Prepare external PostgreSQL

For production, prepare PostgreSQL 18 or later before phase 2. The following
steps apply to the umbrella `osac` chart:

1. Provision a server with a hostname that resolves from the cluster and
   accepts connections from OSAC pods on port 5432. Configure a TLS server
   certificate that covers this hostname. The chart uses `sslmode=verify-full`;
   its database clients must trust the server certificate through the CA
   chain in their client-certificate Secrets' `ca.crt` key.

2. Configure PostgreSQL to trust client certificates issued by
   `service.certs.issuerRef`. The pre-installation hook authenticates as
   `postgres`, using a certificate with that common name, and creates the
   `osac_service` and `osac_metering` roles and databases. Allow that identity
   to connect to the `postgres` database and create roles and databases.
   Allow the application identities `osac_service` and `osac_metering` to
   authenticate with their matching client certificates and access their
   respective databases.

3. In the `my-values.yaml` created above, set the external server's hostname:

   ```yaml
   dbInit:
     host: postgres.example.com
   ```

   Replace `postgres.example.com` with your server's hostname. Keep
   `bundledPostgres.enabled: false` in both values files for production.
   The chart uses `dbInit.host` for the initialization hook and the
   generated application connection URLs.

4. Let the umbrella chart create `osac-db-config` and
   `osac-db-metering-config`. Its Certificate resources cause cert-manager
   to create `osac-db-client-cert` and `osac-db-metering-client-cert`.
   Do not pre-create these four Secrets for a fresh umbrella installation.

**Manual component installation**

The [Fulfillment Service installation guide](../../../fulfillment-service/docs/INSTALL.md)
retains manual PostgreSQL operator setup, database Secret creation, and
standalone `fulfillment-service` Helm installation procedures. Follow that
procedure for a standalone service installation. When using its PostgreSQL
setup examples for the umbrella chart, adapt authentication and permissions
to the certificate-based initialization and application identities above.

**Adopting existing resources**

For an intentional migration, `--take-ownership` lets Helm adopt existing
resources that the chart renders. It skips ownership metadata checks;
Helm then manages the database configuration Secrets using chart values,
and cert-manager reconciles the client-certificate Secrets. Back up the
existing configuration and coordinate the transfer with its current owner.
Adoption does not preserve custom connection data independently of the chart.
The Helm 4 `--force-conflicts` flag handles field conflicts and does not
replace this ownership transfer. The phase-2 command below does not enable
`--take-ownership`.

### Storage class

OSAC components create PVCs in both install phases, so make the intended
`StorageClass` the default before Phase 1. `osac-infra` creates a PVC for
Keycloak by default and for bundled PostgreSQL or OpenBao when enabled; Phase 2
workloads may also need storage. The charts do not select a class per PVC.
Check the available classes and which one is default with:

```bash
oc get storageclass
```

The default class is marked `(default)` in the output. The Phase 2 validation
hook warns when no default class exists, but PVCs created in Phase 1 may
already be `Pending`.

`lvms.enabled` and `topolvm.enabled` are both `false` by default, so you do not
need to set them explicitly when using an existing provisioner. Set
`lvms.enabled: true` when using LVMS to provide VMaaS storage; LVMS is not a
CaaS prerequisite because hosted control planes use the hub's default
`StorageClass` (see the [customer install guide](customer-install-guide.md)).
Set `topolvm.enabled: true` only for the Kind `dev-full` local CSI setup; its
TopoLVM storage class is not the cluster default.

Here, `lvms.enabled` controls infrastructure installation and configuration.
The separate Phase 2 `osac` chart value registers the local backend and tier;
the AAP opt-in for OSAC CSI StorageClasses on SNO VMaaS is described in
[Local LVMS CSI StorageClasses](../../../osac-aap/README.md#local-lvms-csi-storageclasses).

### Phase 1a: install prerequisite Operators

Before upgrading an existing release, inspect its effective values:

```bash
helm get values osac-deps -n osac-deps --all
```

Set `LVMS_ENABLED` to match `lvms.enabled` in this cluster's values file. Set
`LVMS_SUBSCRIPTION_EXPECTED` to `true` when an LVMS Subscription should exist,
including one managed outside this release; otherwise set it to `false`. For
an existing release, preserve the installed `lvms.enabled` value:

```bash
LVMS_ENABLED=true # Change to false when lvms.enabled is false.
LVMS_SUBSCRIPTION_EXPECTED="$LVMS_ENABLED"
# Override to true if an external Subscription should be checked.
```

When `LVMS_SUBSCRIPTION_EXPECTED` is `true`, check the LVMS Subscription
channel. Skip this check when LVMS is disabled and no Subscription should
exist:

```bash
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    oc get sub lvms-operator -n openshift-storage --ignore-not-found \
        -o jsonpath='channel={.spec.channel}{"\n"}'
fi
```

Set `lvms.enabled: false` only when LVMS is installed and managed outside the
existing `osac-deps` release. This prevents Helm from rendering resources in
`openshift-storage`. When upgrading an existing release, preserve its current
`lvms.enabled` value; disabling LVMS when the release manages it removes its
namespace and Subscription and can disrupt storage. The same values file is
used for `osac-infra`, so disabling LVMS also skips its configuration hook and
leaves the existing `LVMCluster` in place. Use `--take-ownership` only for
existing resources this release is intended to manage.

For an existing release that manages LVMS, use the recorded
`lvms.channel` from `helm get values osac-deps -n osac-deps --all` as
`LVMS_CHANNEL_OVERRIDE` if the Subscription is missing or omits
`.spec.channel`. Use `stable-$OCP_VERSION` for a new release only when neither
the Subscription nor the `osac-deps` Helm release exists.

```bash
LVMS_CHANNEL_OVERRIDE="${LVMS_CHANNEL_OVERRIDE:-}"
LVMS_CHANNEL=""
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    LVMS_SUBSCRIPTION=$(oc get sub lvms-operator -n openshift-storage \
        --ignore-not-found -o name) || exit 1
    if [ -n "$LVMS_SUBSCRIPTION" ]; then
        SUBSCRIPTION_CHANNEL=$(oc get sub lvms-operator -n openshift-storage \
            -o jsonpath='{.spec.channel}') || exit 1
        if [ -n "$SUBSCRIPTION_CHANNEL" ]; then
            LVMS_CHANNEL="$SUBSCRIPTION_CHANNEL"
        else
            LVMS_CHANNEL="$LVMS_CHANNEL_OVERRIDE"
        fi
        if [ -z "$LVMS_CHANNEL" ]; then
            echo "Set LVMS_CHANNEL_OVERRIDE to the installed Subscription channel." >&2
            exit 1
        fi
    else
        OSAC_DEPS_NAMESPACE=$(oc get namespace osac-deps \
            --ignore-not-found -o name) || exit 1
        if [ -z "$OSAC_DEPS_NAMESPACE" ]; then
            LVMS_CHANNEL="stable-$OCP_VERSION"
        elif HELM_STATUS_OUTPUT=$(helm status osac-deps -n osac-deps 2>&1); then
            LVMS_CHANNEL="$LVMS_CHANNEL_OVERRIDE"
            if [ -z "$LVMS_CHANNEL" ]; then
                echo "Set LVMS_CHANNEL_OVERRIDE to the installed lvms.channel value." >&2
                exit 1
            fi
        else
            HELM_STATUS_EXIT=$?
            if [[ "$HELM_STATUS_OUTPUT" == *"release: not found"* ]]; then
                LVMS_CHANNEL="stable-$OCP_VERSION"
            else
                printf 'Could not check Helm release osac-deps:\n%s\n' \
                    "$HELM_STATUS_OUTPUT" >&2
                exit "$HELM_STATUS_EXIT"
            fi
        fi
    fi
else
    LVMS_CHANNEL="stable-$OCP_VERSION"
fi
```

For a new release, leave `LVMS_CHANNEL_OVERRIDE` empty. When LVMS is disabled,
the block skips the Subscription lookup.

```bash
helm upgrade --install osac-deps ./charts/osac-deps \
    -n osac-deps --create-namespace \
    -f my-infra-values.yaml \
    --set lvms.channel="$LVMS_CHANNEL" \
    --take-ownership \
    --wait --timeout 30m
```

When `LVMS_SUBSCRIPTION_EXPECTED` is `true`, confirm the LVMS Subscription
channel and state:

```bash
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    oc get sub lvms-operator -n openshift-storage \
        -o jsonpath='channel={.spec.channel} state={.status.state}{"\n"}'
fi
```

### Phase 1b: install shared infrastructure

Build the `osac-infra` chart dependencies before installing the chart. Run this
from `osac-installer/`; Helm downloads them from the TopoLVM and NetBox Helm
repositories even when their charts are disabled. The machine running Helm
must be able to reach both repositories.

```bash
helm repo add topolvm https://topolvm.github.io/topolvm --force-update
helm repo add netbox https://netbox-community.github.io/netbox-chart/ --force-update
helm dependency build ./charts/osac-infra
```

When `keycloak.enabled: true` (the default), the chart renders the
`osacNamespace` namespace and Keycloak credential resources. This guide creates
that namespace earlier to store the AAP license secret, so pass
`--take-ownership` to let `osac-infra` adopt it. If Keycloak is disabled, the
chart skips this namespace resource, so this particular ownership reason does
not apply.

Use the installed values from the earlier check to preserve `lvms.channel`,
`keycloak.hostname`, `keycloak.route.publicIngress`, `keycloak.route.hostname`,
`keycloak.uiUrl`, and `bundledVault.keycloakIssuerUrl` in
`my-infra-values.yaml`. The `--set` options below override that file, so remove
or change them to match the installed values. When bundled OpenBao is enabled, its issuer URL must match
Keycloak's external issuer, including any custom hostname.

When bundled Keycloak is enabled, it mounts the ConfigMap named by
`certs.caBundle.configMap` from the `keycloak` namespace and reads its
`bundle.pem` key. When `caIssuer.enabled: true`, the Phase 1b hook applies a
trust-manager `Bundle` that reconciles same-named ConfigMaps in the
`osac-infra`, `keycloak`, and OSAC release namespaces. This can replace roots
in directly managed ConfigMaps. Before changing `caIssuer.enabled` on an
existing `osac-infra` release, check whether it owns the `default-ca`
`ClusterIssuer` and `default-ca-cert` `Certificate`. Disabling the toggle
removes those resources; if Keycloak certificates use `default-ca`, plan an
issuer migration first to avoid interrupting certificate renewal. For an
existing `Bundle`, first copy the full `bundle.pem` data from each target
ConfigMap to a replacement ConfigMap with a different name in each affected
namespace. Update each consumer to use its replacement and verify that every
replacement is available. Removing or changing the `Bundle` can delete its
target ConfigMaps. Only after the replacements are ready, change or remove the
`Bundle` so it no longer targets those ConfigMaps, then set
`caIssuer.enabled: false` before Phase 1b. On a clean cluster, create the
`keycloak` and `osac-infra` namespaces before applying their
administrator-managed ConfigMaps.
Although Phase 1b can create `osac-infra` with `--create-namespace`, create it
beforehand so its ConfigMap is available before installation. The Phase 1b
command uses `--take-ownership` to adopt the chart-rendered `keycloak`
namespace. Before adoption, check whether an existing `keycloak` namespace is
owned or used by another integration. An existing release with Keycloak
enabled manages both the `keycloak` namespace and the namespace named by
`osacNamespace`. Disabling `keycloak.enabled` or uninstalling the release
removes these namespaces, and Kubernetes deletes their contents, including
administrator-managed ConfigMaps. Preserve those resources and check for other
consumers before changing ownership or disabling Keycloak. Provide a
`bundle.pem` ConfigMap in both
namespaces before Phase 1b when the enabled services consume it. The OSAC chart
uses a separate ConfigMap in the OSAC release namespace; before Phase 2, provide
it under the name configured by
`service.certs.caBundle.configMap`. Keep that name aligned with
`certs.caBundle.configMap`. For a custom name, also configure the related
consumer values listed in
[Section 5 of the customer install guide](customer-install-guide.md#5-helm-chart-configuration-parameters).

An administrator-managed `bundle.pem` must include every CA its consumers need.
Include the CA for the OSAC service certificates (`service.certs.issuerRef`)
and the Kafka broker whenever either is not already trusted by another CA in
the bundle. Also include private OIDC provider CAs and any other private
endpoints their consumers use. With the chart-managed bundle, set
`keycloak.oidcIdpTrust.caPem` to add a private OIDC provider CA; that setting
does not replace the other roots required by an administrator-managed bundle.
Keep the bundle current as CA certificates change. After updating an
administrator-managed bundle, wait until the OSAC release namespace's ConfigMap
contains the new `bundle.pem`, then restart the OSAC operator before switching
certificates. The operator loads this CA bundle at startup for Fulfillment API
TLS regardless of `global.fulfillmentTrust.enabled`, which only controls the
separate trust reconciler. If Keycloak uses the changed CA for an outbound OIDC
provider, ensure it reloads its truststore. A Phase 1b upgrade rolls out
Keycloak when the chart manages the bundle; after updating an
administrator-managed bundle, restart Keycloak.

Before Phase 1b on OpenShift, set `keycloak.uiUrl` to the bundled OSAC UI's
HTTPS Route URL on this cluster; the command below passes it with `--set`. For
the default `osac` namespace, the URL is
`https://osac-ui-osac.<cluster-ingress-domain>`. In a separate-workload layout,
use the management cluster's ingress domain. If you customize the UI Route,
replace the `--set` value below with your URL, or remove that argument and keep
`keycloak.uiUrl` in `my-infra-values.yaml`; the `--set` value wins over the
file. Keep it aligned with `ui.externalHostname` in Phase 2. If you skip it, the
realm keeps the chart's local-development default and browser login fails at
Keycloak with `Invalid parameter: redirect_uri`. See
[Keycloak osac-ui redirect URIs](#keycloak-osac-ui-redirect-uris).

Set `KEYCLOAK_ISSUER_URL` below to the exact issuer URL in Keycloak's token
`iss` claim. The example uses the default bundled Keycloak hostname. For
external Keycloak or a custom hostname, replace it with the matching issuer
URL. The command-line `--set` value overrides
`bundledVault.keycloakIssuerUrl` in `my-infra-values.yaml`; remove that argument
if you want the values file to supply the issuer.

For bundled Keycloak with MCP enabled, set `global.mcp` in
`my-infra-values.yaml` before the command below. Use the same canonical public
URL in both the infrastructure and instance releases:

```yaml
global:
  mcp:
    enabled: true
    publicURL: https://mcp.example.com/
    exchangeClientID: https://mcp.example.com/
```

The upgrade hook creates the exchange client if it is absent, updates an
existing client's configuration, and synchronizes its secret with the
installer-managed exchange secret.

```bash
KEYCLOAK_ISSUER_URL="https://keycloak-keycloak.$DOMAIN/realms/osac"
helm upgrade --install osac-infra ./charts/osac-infra \
    -n osac-infra --create-namespace \
    -f my-infra-values.yaml \
    --set osacNamespace="$NS" \
    --set lvms.channel="$LVMS_CHANNEL" \
    --set keycloak.hostname="https://keycloak-keycloak.$DOMAIN" \
    --set keycloak.route.publicIngress=true \
    --set keycloak.route.hostname="keycloak-keycloak.$DOMAIN" \
    --set keycloak.uiUrl="https://osac-ui-$NS.$DOMAIN" \
    --set "bundledVault.keycloakIssuerUrl=$KEYCLOAK_ISSUER_URL" \
    --take-ownership \
    --wait-for-jobs --timeout 30m
```

When bundled Keycloak is enabled, `osac-infra` reconciles the `osac-api`
client scope, its audience mapper, and the scope's first-party client
assignments during install and upgrade, and a second hook reconciles the
`osac-notifications` client. This repairs an existing realm without
re-importing it; Keycloak skips the startup import whenever the `osac` realm
already exists. When `keycloak.enabled` is `false`,
configure the same scope, mapper, and default-scope assignment in the external
realm, and create the `osac-notifications` client and its credentials Secret
yourself — see the external-realm steps below. If MCP token exchange fails,
inspect the Keycloak hook job logs; the exchanged token must contain the
`osac-api` audience.

For a configured bundled MCP installation, after the credential-copy hook
completes, synchronize the exchange credential into the OSAC namespace. Set
`MCP_EXCHANGE_CREDENTIALS_SECRET` to the value configured as
`global.mcp.exchangeClientSecret.name`; the bundled hook uses
`osac-mcp-exchange-credentials`. If `fulfillment-mcp-server` already exists,
restart it because the server reads that credential only at startup. On a fresh
install, Phase 2 creates the server with the current credential, so no restart
is needed:

```bash
set -euo pipefail
MCP_EXCHANGE_CREDENTIALS_SECRET="${MCP_EXCHANGE_CREDENTIALS_SECRET:-osac-mcp-exchange-credentials}"
keycloak_secret="$(oc get secret keycloak-client-secrets -n keycloak \
    -o jsonpath='{.data.osac-mcp-exchange}')"
if [[ -z "$keycloak_secret" ]]; then
    echo "No MCP exchange credential is configured; skipping MCP verification"
    exit 0
fi
if oc get secret "$MCP_EXCHANGE_CREDENTIALS_SECRET" -n "$NS" \
    --ignore-not-found -o name | grep -q .; then
    mcp_secret="$(oc get secret "$MCP_EXCHANGE_CREDENTIALS_SECRET" -n "$NS" \
        -o jsonpath='{.data.client-secret}')"
else
    mcp_secret=""
fi
if [[ "$mcp_secret" != "$keycloak_secret" ]]; then
    (
        mcp_secret_file="$(mktemp)"
        trap 'rm -f "$mcp_secret_file"' EXIT
        chmod 600 "$mcp_secret_file"
        printf '%s' "$keycloak_secret" | base64 -d > "$mcp_secret_file"
        oc create secret generic "$MCP_EXCHANGE_CREDENTIALS_SECRET" \
            --from-file=client-secret="$mcp_secret_file" \
            -n "$NS" --dry-run=client -o yaml | oc apply -f -
    )
fi
mcp_server_resource="$(oc get deployment fulfillment-mcp-server -n "$NS" \
    --ignore-not-found -o name)"
if [[ -n "$mcp_server_resource" ]]; then
    oc rollout restart deployment/fulfillment-mcp-server -n "$NS"
    oc rollout status deployment/fulfillment-mcp-server -n "$NS" --timeout=5m
else
    echo "fulfillment-mcp-server is not installed yet; Phase 2 will start it"
fi
```

For an external realm, create a client scope named `osac-api` with
`include.in.token.scope` set to `false`. Add the `osac-api-aud` audience mapper
to that scope with type `oidc-audience-mapper`, protocol `openid-connect`,
consent not required, `included.custom.audience` set to `osac-api`, and
`access.token.claim` set to `true`. Assign `osac-api` as a default client scope
on `osac-cli`, `osac-ui`, `osac-admin`, `osac-ui-backend`, and
`osac-csi-driver`. Also assign it to the confidential MCP token-exchange client
whose client ID is the canonical MCP public URL ending in `/`.

Create or update that exchange client with client authentication enabled and
standard flow, direct access grants, and service accounts disabled. Enable
standard token exchange, allow full scope, and assign `groups`, `basic`,
`username`, `organization`, `roles`, and `osac-api` as its default client
scopes. Store its client secret in the Secret named by
`global.mcp.exchangeClientSecret.name`. Set
`MCP_EXCHANGE_CREDENTIALS_SECRET` to that same value. For example, from a shell
where `oc` is logged in, `NS` contains the target namespace, and
`MCP_EXCHANGE_CLIENT_SECRET` contains the Keycloak client secret:

```bash
: "${MCP_EXCHANGE_CREDENTIALS_SECRET:?Set it to global.mcp.exchangeClientSecret.name}"
mcp_secret_file="$(mktemp)"
trap 'rm -f "$mcp_secret_file"' EXIT
chmod 600 "$mcp_secret_file"
printf '%s' "$MCP_EXCHANGE_CLIENT_SECRET" > "$mcp_secret_file"
oc create secret generic "$MCP_EXCHANGE_CREDENTIALS_SECRET" \
    --from-file=client-secret="$mcp_secret_file" \
    -n "$NS" --dry-run=client -o yaml | oc apply -f -
```

The MCP server reads this credential only at startup. If it is already
installed, restart it after changing the Secret and wait for the rollout:

```bash
if oc get deployment fulfillment-mcp-server -n "$NS" \
    --ignore-not-found -o name | grep -q .; then
    oc rollout restart deployment/fulfillment-mcp-server -n "$NS"
    oc rollout status deployment/fulfillment-mcp-server -n "$NS" --timeout=5m
else
    echo "fulfillment-mcp-server is not installed yet; Phase 2 will start it"
fi
```

For an external realm, the always-deployed notifications service also needs a
Keycloak client. Create a confidential `osac-notifications` client with client
authentication and service accounts enabled — standard flow, implicit flow,
direct access grants, and redirect URIs disabled — plus a client-level
audience mapper that adds `osac-api` to access tokens; the bundled definition
in `osac-installer/charts/osac-infra/files/realm.json` is the reference shape.
No realm role is involved: fulfillment binds the client by its verified token
identity — the deployment issuer, the `osac-api` audience, the client ID, and
the `service-account-osac-notifications` username. Point
`notifications.fulfillment.issuerUrl` in `my-values.yaml` at the external
issuer (the chart default targets the bundled Keycloak hostname) and create
the `osac-notifications-credentials` Secret — the name and the
`client-id`/`client-secret` keys the chart's
`notifications.fulfillment.credentials` values read — before Phase 2; with
`keycloak.enabled: false` no `osac-infra` hook creates it. For example, from a
shell where `oc` is logged in, `NS` contains the target namespace, and
`NOTIFICATIONS_CLIENT_SECRET` contains the Keycloak client secret:

```bash
: "${NOTIFICATIONS_CLIENT_SECRET:?Set it to the osac-notifications client secret}"
oc create secret generic osac-notifications-credentials \
    --from-literal=client-id=osac-notifications \
    --from-literal=client-secret="$NOTIFICATIONS_CLIENT_SECRET" \
    -n "$NS" --dry-run=client -o yaml | oc apply -f -
```

The notifications service reads this credential only at startup. If it is
already installed, restart it after changing the Secret and wait for the
rollout:

```bash
if oc get deployment osac-osac-notifications -n "$NS" \
    --ignore-not-found -o name | grep -q .; then
    oc rollout restart deployment/osac-osac-notifications -n "$NS"
    oc rollout status deployment/osac-osac-notifications -n "$NS" --timeout=5m
else
    echo "osac-notifications is not installed yet; Phase 2 will start it"
fi
```

### Phase 2: install the OSAC platform

Use Helm 4 when it supports your cluster's Kubernetes version. Helm 4 is
incompatible with OpenShift 4.17's Kubernetes 1.30; use Helm 3.17.x or 3.18.x
for OpenShift 4.17. For other cluster versions, choose a Helm 3 minor that
supports the cluster's Kubernetes version; see the
[Helm 3 version-skew documentation](https://helm.sh/docs/v3/topics/version_skew/).
Helm 3.17.0 is the minimum version required for `--take-ownership` and for
installing a chart pinned by content digest (`oci://...@sha256:...`).

Before running the Phase 2 command, when the web console is enabled (the
default), set `ui.auth.oidcIssuerURL` in `my-values.yaml` to the same fully
resolved URL as `service.auth.issuerUrl`. The UI chart requires this explicit
URL; it does not inherit the service value or expand templates. For bundled
Keycloak, use `https://keycloak-keycloak.<cluster-domain>/realms/osac`,
replacing `<cluster-domain>` with the actual cluster domain. For external
Keycloak, use the realm issuer URL configured in `service.auth.issuerUrl`. See
the [customer install guide](customer-install-guide.md#42-configuring-the-helm-values).

When MCP is enabled, set its required values in `my-values.yaml` before Phase 2.
Use the complete [`global.mcp` example](#mcp-endpoint) and keep `publicURL` and
`exchangeClientID` aligned with the Phase 1 infrastructure values. The
exchange Secret named by `global.mcp.exchangeClientSecret.name` must exist
before Phase 2; the bundled infrastructure hook uses
`osac-mcp-exchange-credentials` by default.

For an evaluation install with bundled OpenBao, also set the required
`service.vault` values from
[Instance chart (`osac`) values](#instance-chart-osac-values): a
`keycloakClientId`, a `lifecycleRole`, the matching `keycloakIssuerUrl`, and
the `fulfillment-controller-credentials` reference. The chart fails at render
while `keycloakClientId` or `lifecycleRole` is empty.

In-place upgrades are supported only between patch releases within the same
OSAC minor version. Do not use this command for a minor-version change; follow
the customer install guide's
[minor-version migration requirements](customer-install-guide.md#444-settings-fixed-at-installation).

Before upgrading an existing release, compare its recorded overrides from
`helm get values osac -n "$NS"` with `my-values.yaml`. Carry every intentional
override into the file, including any `service.vault.endpoint` override and
the installed `global.clusterDomain`, `service.externalHostname`,
`service.internalHostname`, and `ui.externalHostname`. The default
`service.auth.issuerUrl` and `service.idp.url` derive from
`global.clusterDomain`, so preserve that value. The `--set` options below
override values in the file. Make `$DOMAIN` match the installed domain or
remove the domain option and keep its value in `my-values.yaml`; remove or
adjust the hostname options to preserve existing API endpoints. Set
`ui.externalHostname` to the installed UI Route host
(`oc get route osac-ui -n "$NS" -o jsonpath='{.spec.host}'`) and keep it
aligned with `keycloak.uiUrl`; if the two differ, remove the option and keep
the installed value in `my-values.yaml`. Keep `ui.auth.oidcIssuerURL` aligned
with the resolved `service.auth.issuerUrl`.

```bash
helm upgrade --install osac \
    "$OSAC_CHART" \
    --version "$OSAC_RELEASE_VERSION" \
    -n "$NS" --create-namespace \
    -f my-values.yaml \
    --set global.clusterDomain="$DOMAIN" \
    --set service.externalHostname="fulfillment-api-$NS.$DOMAIN" \
    --set service.internalHostname="fulfillment-internal-api-$NS.$DOMAIN" \
    --set ui.externalHostname="osac-ui-$NS.$DOMAIN" \
    --wait --timeout 40m
```

On Helm 4, every later upgrade of the `osac` release, including
`helm upgrade --install`, must include `--server-side=true --force-conflicts`.
This also applies when upgrading a release installed with Helm 3: Helm 4's
default `--server-side=auto` follows the previous release's client-side apply
method, while `--force-conflicts` requires server-side apply. After
installation, the AAP operator owns `app.kubernetes.io/managed-by` on the `osac-aap` custom
resource. Helm 3 does not support `--force-conflicts`.

`my-infra-values.yaml` configures `osac-deps` and `osac-infra`; see
[Phase-1 Parameters](#phase-1-parameters) below. For Phase 2,
`my-values.yaml` contains per-service configuration, its full parameter
reference, and verification steps; see the
[customer install guide](https://github.com/osac-project/osac/blob/main/docs/guides/installation/customer-install-guide.md).

## Gateway API ingress (experimental)

The default ingress driver is the bundled Envoy proxy. As an alternative,
`INGRESS_DRIVER=gatewayapi` serves the same traffic through the OpenShift
Gateway API: the CIO-managed Istio gateway (Sail, no OLM operator) owns
`openshift-ingress`, and an installer-managed bridge hooks the OSAC Services
to the Gateway's Service. Internal callers (the fulfillment controller,
REST gateway, MCP server and UI proxy) dial the Gateway's own Service
directly (OSAC-9197) — the CIO reconciles its endpoints on Pod
replacement, so those callers need no bridge. OpenShift only — on Kind/dev
the Envoy Gateway above stays.

Prerequisites beyond the usual `oc`, Helm and git:

* **OpenShift 4.22 or later** — the driver renders `BackendTLSPolicy/v1`,
  which the cluster's Gateway API bundle provides from 4.22.
* **GNU Make 4.4 or later** — the install-time values gate passes exported
  variables to `$(shell)` calls, which older makes (RHEL 9 ships 4.3) do
  not support. The gate stops with an explicit error naming the version.
* **`uv`** — the gate's values checker (`scripts/check-gateway-address.py`)
  runs under `uv`, fetching PyYAML from PyPI on first run. Air-gapped hosts
  need the dependency pre-seeded.

Installation is two steps, one per release:

```bash
# Phase 1b: enable the Gateway API machinery in osac-infra
make install-infra PLATFORM=openshift PROFILE=<profile> NS=<ns> \
  INFRA_VALUES=my-infra-values.yaml \
  INFRA_HELM_ARGS='--set gatewayapi.enabled=true'

# Phase 2: select the driver
make install-osac PLATFORM=openshift PROFILE=<profile> NS=<ns> \
  INFRA_VALUES=my-infra-values.yaml \
  INSTANCE_VALUES=my-values.yaml INGRESS_DRIVER=gatewayapi \
  INTERNAL_GATEWAY_CLASS_NAME=<private-class>
```

(`INTERNAL_GATEWAY_CLASS_NAME` names the private GatewayClass serving
the internal hostname — a class whose load balancer is unreachable from
outside the provider network. The install fails closed without it;
single-network labs may set `INTERNAL_SHARED_INGRESS=true` instead.
See the [ingress drivers guide](ingress-drivers.md#the-private-gateway-for-the-internal-hostname-osac-8612).)

(`<profile>` and `<ns>` are the same values every install target needs;
see the Makefile's input validation for the accepted spellings. Pass
`INFRA_VALUES` in Phase 2 as well: the installer's PostgreSQL
prerequisite check reads it, so it must see the same infra values file
Phase 1 installed with.)

(Make selects profile values files by default, so pass
`INFRA_VALUES`/`INSTANCE_VALUES` explicitly when your prepared
`my-infra-values.yaml`/`my-values.yaml` carries settings such as
`gatewayapi.enabled: true` — the `--set` form alone is what the preflight
error suggests when the GatewayClass is missing.)

With an **external Keycloak**, note that the `install-osac` recipe on
OpenShift always passes `--set ui.auth.oidcIssuerURL` with the bundled
Keycloak's route URL, and the `--set` wins over `my-values.yaml`. The make
path therefore suits bundled-Keycloak installs; for an external Keycloak,
follow the [external services
guide](external-services-support-guide.md) — its install flow keeps the
UI's issuer aligned with `service.auth.issuerUrl`.

The Gateway identity comes from installer variables, not the values file:

| Variable | Default | Meaning |
|---|---|---|
| `INGRESS_DRIVER` | `envoy` | `gatewayapi` selects this driver. |
| `GATEWAY_NAME` | `osac-gateway-$(NS)` | Gateway name; namespaces longer than 32 characters need an explicit shorter name (the CIO appends the GatewayClass to the Service name, 63-char cap). |
| `GATEWAY_NAMESPACE` | `openshift-ingress` | Where the CIO runs gateways. |
| `GATEWAY_CLASS_NAME` | `openshift-default` | The CIO-managed GatewayClass. |

Keep `service.ingress.gatewayapi.gatewayAddress` **empty** in this mode:
the installer's bridge owns the wiring, and a chart-managed static address
conflicts with it. The values gate checks every values file and overlay
before install and fails with the offending file named; the same gate is
skipped on uninstall so a stale setting cannot block teardown.

## Phase-1 Parameters

The same values file (`my-infra-values.yaml`) is passed to both `osac-deps`
and `osac-infra`. Keys a chart doesn't recognize are ignored.

| Parameter | Description | Default |
|---|---|---|
| `catalogSource` | OLM `CatalogSource` used by the phase-1 Operator `Subscription` resources. Override it when the cluster uses a mirrored catalog instead of the default Red Hat catalog. | `redhat-operators` |
| `catalogSourceNamespace` | Namespace of `catalogSource`. | `openshift-marketplace` |
| `certManager.enabled` | Creates the cert-manager Operator `Subscription` and the CA and trust resources. | `true` |
| `certManager.channel` | Update channel for `openshift-cert-manager-operator`. | `stable-v1` |
| `trustManager.enabled` | Deploys the vendored trust-manager. | `true` |
| `trustManager.upstream.enabled` | Uses an already-installed trust-manager instead of the vendored one. | `false` |
| `caIssuer.enabled` | Creates the `default-ca` `ClusterIssuer` and the `ca-bundle` `ConfigMap`. | `true` |
| `aapOperator.enabled` | Creates the AAP Operator `Subscription`. | `true` |
| `aapOperator.channel` | Update channel for the AAP Operator. | `stable-2.6-cluster-scoped` |
| `cnv.enabled` | Creates the OpenShift Virtualization `Subscription` and the `HyperConverged` custom resource when this release manages CNV. For VMaaS, leave it `false` when administrators manage CNV separately. | `false` |
| `cnv.channel` | Update channel for OpenShift Virtualization. | `stable` |
| `evpn.enabled` | Configures OpenShift host networking for VMaaS CUDN EVPN; requires OpenShift 4.22 or later. Leave disabled on Kind. | `false` |
| `lvms.enabled` | Creates the LVM Storage `Subscription` and worker-scoped `LVMCluster`, using the configured `optionalPaths`. It does not create those devices. | `false` |
| `lvms.channel` | Update channel for LVM Storage. Set it to `stable-<cluster_minor>` at installation. | `stable-4.22` |
| `lvms.deviceSelector.optionalPaths` | Explicit worker-device allowlist. The chart default is a development placeholder; `vmaas-ci` and `bmaas-ci` allowlist `/dev/sda`, `/dev/sdb` and `/dev/vdb` for their standard and Netris SNO environments. `caas-ci` uses `/dev/sda`, `/dev/sdb` and `/dev/vdb`; Netris `full-ci` uses `/dev/vdb`. Every listed path that is an empty disk may be used. | `[/dev/sample-osac-disk]` |
| `metallb.enabled` | Creates the MetalLB `Subscription`, the `caas-address-pool` `IPAddressPool`, and the `L2Advertisement`. | `false` |
| `metallb.channel` | Update channel for MetalLB. | `stable` |
| `mce.enabled` | Creates the standalone multicluster engine `Subscription`, agent configuration, and temporary Assisted image bridge. Enable it for CaaS unless RHACM or an existing MCE installation provides it. | `false` |
| `mce.channel` | Update channel for multicluster engine. | `stable-2.17` |
| `mce.imageService.enabled` | Creates and runs the Assisted Image Service. Keep enabled until the Assisted discovery-artifact fix is released and verified. | `true` |
| `mce.imageOverrides` | Temporary four-image MCE 5.0 Assisted operand bridge used until a stable MCE 5.0 catalog is available. Rendered only when `mce.enabled` is `true`. | Four pinned Assisted image entries |
| `mce.osImages` | RHCOS live-ISO entries for agent discovery. | `[]` |
| `kafka.enabled` | Creates the Streams for Apache Kafka `Subscription` and the Kafka custom resource. Enable when the installer should provide Kafka for fulfillment and metering. Keep `false` for an existing broker and follow [Kafka configuration](kafka-configuration.md). | `false` |
| `kafka.replicas` | Kafka broker replica count. | `3` |
| `kafka.storage.size` | Kafka broker storage size. | `100Gi` |
| `kafka.version` | Kafka version. | `4.2.0` |
| `kafka.metadataVersion` | Kafka metadata version. | `4.2-IV0` |
| `keycloak.enabled` | Deploys the bundled Keycloak and the `osac` realm in the `keycloak` namespace. | `true` |
| `keycloak.adminUsername` | Keycloak bootstrap admin user name. Change this value. | `admin` |
| `keycloak.adminPassword` | Keycloak bootstrap admin password. Change this value. | `admin` |
| `keycloak.defaultUserPassword` | Password seeded for the built-in realm users. | `foobar` |
| `keycloak.devFixtures.enabled` | Seeds fixed, known passwords for the built-in test users. Must be `false` outside of evaluation. | `false` |
| `keycloak.route.hostname` | External route host name for Keycloak. The installation sets it. | `""` |
| `keycloak.route.publicIngress` | Changes the Keycloak route from `passthrough` to `reencrypt` for clusters with publicly trusted ingress certificates. See [Infrastructure Configuration](#infrastructure-configuration). | `false` |
| `keycloak.uiUrl` | Browser-facing OSAC UI URL registered for the `osac-ui` client's redirect URIs, `rootUrl`, and `webOrigins`. Required on OpenShift when bundled Keycloak and the UI are enabled; set it to the UI Route, `https://osac-ui-<namespace>.<cluster-domain>`. The default targets the kind `dev-full` UI, so an unset value makes login fail with `Invalid parameter: redirect_uri`. See [Keycloak osac-ui redirect URIs](#keycloak-osac-ui-redirect-uris). | `http://ui.osac.localhost:8080` |
| `keycloak.images.keycloak` | Keycloak image. | `keycloak:26.8.4` |
| `keycloak.images.postgres` | Keycloak database image. | `postgresql-18-c10s` |
| `osacNamespace` | Namespace that the `osac` platform release uses. `osac-infra` stamps cross-namespace resources with it. Set it to your namespace. | `osac` |
| `bundledPostgres.enabled` | Deploys bundled PostgreSQL for development and evaluation. It is not intended for production. | `false` |
| `bundledPostgres.database.name` | Bundled database name. | `service` |
| `bundledPostgres.database.user` | Bundled database owner. | `service` |
| `bundledVault.enabled` | Deploys an in-cluster OpenBao secret store for development and evaluation. Disabled by default; enable only with `bundledVault.keycloakIssuerUrl` set. Not intended for production. | `false` |
| `bundledVault.keycloakIssuerUrl` | Keycloak OIDC issuer URL used to configure OpenBao JWT authentication. Required when `bundledVault.enabled` is `true`; on OpenShift, use the external Route URL that matches the issuer in Keycloak tokens. | `""` |
| `bundledVault.podSecurityContext` | Pod-level `securityContext` for the OpenBao deployment. Defaults to `{runAsNonRoot: true}` with no hardcoded UID so OpenShift's restricted-v2 SCC can allocate from the namespace range. Override with a fixed UID (e.g. `runAsUser: 100`) on platforms that require one. | `{runAsNonRoot: true}` |
| `cliImage` | The `oc` image that the chart hook jobs use. | `origin-cli:4.20.0` |

## EVPN host networking (VMaaS)

Platform administrators can use the following Helm procedure to prepare
EVPN host networking. Coordinate it with the fabric administrators
before installing OSAC with provider networking enabled. The customer guide
requires the resulting host configuration and BGP readiness; administrators
can follow their environment's procedure to prepare those prerequisites.

Set the `evpn` values in the same infra values file passed to `osac-deps` and
`osac-infra`. The installer configures the OpenShift side of the VMaaS CUDN
EVPN connection in this order:

1. It enables FRR, route advertisements, routing via host, and global IP
   forwarding in the cluster network operator. This restarts OVN-Kubernetes
   once while it applies the network settings.
2. It installs the NMState operator when requested and applies the `nmstate`
   singleton.
3. It creates one `NodeNetworkConfigurationPolicy` per configured node. The
   policy adds each supplied uplink address and creates the `evpn-vtep0` dummy
   interface with that node's VTEP address.
4. It creates the `tenant-vtep` VTEP used by the CUDN.
5. It creates each node's underlay BGP `FRRConfiguration` and a raw FRR
   configuration that activates the EVPN address family.
6. It creates a `RouteAdvertisements` resource selecting CUDNs labelled
   `evpn: "true"`.
7. It waits for every configured node-to-fabric BGP session to become
   Established when `waitForEstablished` is enabled.

The cluster admin supplies the OpenShift node names and the NMState operator
channel. The fabric admin supplies the per-node cabling details: uplink
interface, optional uplink address, fabric peer address, and peer ASN. The
fabric admin also assigns the VTEP range, each node VTEP address, and the node
ASN, and configures the matching VTEP range and node ASN on the fabric. If a
node has a different ASN, set its `nodes[].asn`; otherwise the installer uses
`bgp.asn`. `bgp.acceptPrefixes` comes from the fabric admin and lists remote
fabric loopback ranges; the installer accepts only /32 routes within them.

| Value | Meaning and source |
|---|---|
| `evpn.enabled` | Enables EVPN host setup on OpenShift; requires OpenShift 4.22 or later. Keep `false` on Kind. |
| `evpn.nmstate.install` | Installs the NMState operator subscription; set `false` when it is already installed. |
| `evpn.nmstate.channel` | NMState operator channel supported by the cluster. |
| `evpn.configureClusterNetwork` | Applies the cluster network operator settings. It triggers one OVN-Kubernetes restart. |
| `evpn.vtepCIDR` | Required VTEP address range, assigned with the fabric admin. |
| `evpn.bgp.asn` | Required default node ASN, assigned with the fabric admin. |
| `evpn.bgp.acceptPrefixes` | Required fabric loopback IPv4 ranges supplied by the fabric admin. Only /32 routes are accepted. |
| `evpn.bgp.activeActive` | Optional; defaults to `false`. Set `true` to allow up to 16 eligible IPv4 paths (`as-path multipath-relax`). Numbered uplinks must provide their static `address`; the installer sets each interface's NMState `prefix-route-metric` to `100` so FRR sees equal connected-route costs. Unnumbered peers use IPv6 link-local next hops and retain node-provided route costs. |
| `evpn.bgp.activeBackup` | Optional; defaults to `false` and is mutually exclusive with `activeActive`. Requires each node to have exactly one uplink with `role: active` and at least one with `role: backup`. When EVPN is enabled, a `permit 1` entry on each frr-k8s-managed per-neighbor IPv4 unicast inbound route-map matches remote VTEP `/32` routes and sets local preference to 200/100, and a `permit 1` entry on the backup outbound route-map prepends the node ASN three times. L2VPN EVPN route-maps apply the same preferences without prefix matching. |
| `evpn.bgp.waitForEstablished` | Fails installation if a configured BGP session does not become Established. When `evpn.bgp.bfdProfile` is set, the hook also waits for BFD to report `Up` on every peer. |
| `evpn.bgp.timeoutSeconds` | Maximum wait per BGP session. |
| `evpn.bgp.bfdProfile` | Optional FRR-K8s BFD profile applied to every EVPN uplink peer; empty disables BFD. Underlay peers are directly connected, so BFD runs in single-hop mode (UDP 3784). |
| `evpn.bgp.bfdReceiveInterval` | BFD receive interval in milliseconds. |
| `evpn.bgp.bfdTransmitInterval` | BFD transmit interval in milliseconds. |
| `evpn.bgp.bfdDetectMultiplier` | BFD detection multiplier. |
| `evpn.nodes[].name` | Kubernetes node name from the cluster admin. Add one entry for every VMaaS node. |
| `evpn.nodes[].vtepIP` | Unique address inside `vtepCIDR`, assigned with the fabric admin and configured on the fabric. |
| `evpn.nodes[].asn` | Optional node ASN override, assigned by the fabric admin. Defaults to `evpn.bgp.asn`. |
| `evpn.nodes[].uplinks[].interface` | Node interface name for a cable to a fabric leaf, supplied by the fabric admin. |
| `evpn.nodes[].uplinks[].address` | IPv4 CIDR for a numbered uplink. It can be omitted when already configured, except in active-active mode, which needs it to set the connected-subnet route metric. The fabric admin supplies it. |
| `evpn.nodes[].uplinks[].peerAddress` | IPv4 address of the connected fabric BGP peer, supplied by the fabric admin. |
| `evpn.nodes[].uplinks[].unnumbered` | Set `true` to use an interface-based unnumbered BGP neighbor; omit `address` and `peerAddress`. frr-k8s generates the IPv4 unicast `<peer>-in`/`<peer>-out` maps for the interface and they carry the IPv4 policy; the generated IPv6 deny lists apply to IPv6 unicast only, so RFC 5549 IPv4 routes and their IPv6 link-local next hops are unaffected. The chart does not add IPv6 prefix-lists. |
| `evpn.nodes[].uplinks[].peerASN` | ASN of the connected fabric peer, supplied by the fabric admin. |
| `evpn.nodes[].uplinks[].role` | `active` or `backup`; required for every uplink when `evpn.bgp.activeBackup` is enabled. |

For active/backup mode, assign roles explicitly on each neighbor:

```yaml
evpn:
  enabled: true
  vtepCIDR: 192.168.51.0/24
  bgp:
    asn: 4209999999
    acceptPrefixes: [192.168.52.0/24]
    activeBackup: true
  nodes:
    - name: worker-0
      vtepIP: 192.168.51.1
      uplinks:
        - interface: ens5f0
          address: 169.254.133.0/31
          peerAddress: 169.254.133.1
          peerASN: 4200300002
          role: active
        - interface: ens5f1
          address: 169.254.133.2/31
          peerAddress: 169.254.133.3
          peerASN: 4200300003
          role: backup
```

When the management cluster runs VMs and this procedure prepares its EVPN host
networking, set `evpn.enabled: true` in the phase-1 values used on that cluster.
For the separate-cluster layout documented below, provider networking is
disabled on the management cluster; set `evpn.enabled: false` for a new release
and preserve the current settings on upgrades until the release owner plans a
change. EVPN host preparation on the workload cluster is optional in this
layout. If administrators use this procedure there, pass its `evpn` values to
the workload cluster's Phase 1b install. See
[Separate VMaaS workload cluster](#separate-vmaas-workload-cluster).

OSAC provider networking with VMs on a separate cluster is not supported in
this release. Use this layout with provider networking disabled.

Add a node by adding it to `evpn.nodes` and rerunning the phase 1b
`helm upgrade --install osac-infra` command. Remove a node by deleting its
entry and rerunning that command when at least one configured node remains.
The chart deletes that node's NNCP and `FRRConfiguration` resources. To remove
the final configured node, set `evpn.enabled: false` and `evpn.nodes: []`,
then rerun the phase 1b command against the cluster that owns this
`osac-infra` release and its EVPN resources. That upgrade does not run the EVPN
cleanup hook, so run the labeled EVPN deletion commands below after the upgrade
succeeds, with `KUBECONFIG` pointing to the same cluster. Deleting the NNCP does
not remove its interface addresses from the node, so remove stale addresses
separately when needed.

Uninstalling `osac-infra` does not remove the EVPN resources or revert the
cluster network operator patch. Helm removes the configure-EVPN ServiceAccount
and RBAC resources on uninstall. To remove the labeled EVPN resources manually:

```bash
oc delete routeadvertisements,vteps -l osac.openshift.io/evpn=true
oc delete frrconfigurations -n openshift-frr-k8s -l osac.openshift.io/evpn=true
oc delete nncp -l osac.openshift.io/evpn=true
```

The `nmstate/nmstate` custom resource is a shared NMState Operator singleton.
Do not delete it as part of routine EVPN cleanup. Only remove it after cluster
administrators confirm that no other integration depends on it:

```bash
oc delete nmstate nmstate
```

Restore the cluster network operator settings separately if the cluster no
longer needs them. The VTEP range, the fabric loopback ranges and the uplink
ranges must not overlap tenant address space. Add them to
`global.networking.excludedIpv4Cidrs` in the `osac` chart.

For phase 2 with chart `0.6.0`, use the complete
[CUDN EVPN with Netris example](customer-install-guide.md#cudn-evpn-with-netris).
Set `global.networking.fabricManager: netris` and
`global.networking.k8sManager: cudn_evpn`. The umbrella chart renders both
manager registrations automatically. Set
`operator.networkManagers.enabled: false` to suppress legacy subchart
registrations; do not add duplicate Netris or CUDN EVPN entries there.
Configure Netris coordinates and credentials in
`aap.instanceGroups.networkFulfillment.config` and `.secret`.
The old expert NetworkClass block and `k8s_only` selection do not apply to
`0.6.0`. Networking selection and the provider-provisioning switch are fixed
at the first installation; a successful Helm render does not verify the fabric.

### Unnumbered BGP and active-backup ACLs

Unnumbered neighbors use the interface name instead of an address:
`unnumbered: true` makes the chart omit `address` and `peerAddress` and passes
`interface: <name>` to frr-k8s, which forms the session over IPv6 link-local
addresses and exchanges IPv4 routes with RFC 5549 next hops. Unnumbered peers
work with `activeActive`, with `activeBackup`, and with BFD. The same ACL
layout applies:

- `EVPN-REMOTE-VTEPS` is the chart-owned prefix-list built from
  `evpn.bgp.acceptPrefixes` with `ge 32 le 32`. Its `permit 1` entry in each
  frr-k8s `<interface>-in` route-map sets local preference 200 on the active
  neighbor and 100 on backups.
- The frr-k8s `<interface>-inpl-ipv4` prefix-list is the generated accept
  filter. It stays in `permit 3` and still gates which fabric routes may be
  accepted; the chart does not replace it.
- The frr-k8s `<interface>-allowed-ipv4` prefix-list is the generated
  advertise filter (the node VTEP `/32`). The backup's merged
  `<interface>-out permit 1` prepends the node ASN three times.

```yaml
evpn:
  enabled: true
  vtepCIDR: 10.200.255.0/24
  bgp:
    asn: 4209999999
    acceptPrefixes: [10.200.0.0/16]
    activeBackup: true
    bfdProfile: evpn-underlay
  nodes:
    - name: worker-0
      vtepIP: 10.200.255.1
      uplinks:
        - interface: ens5f0
          role: active
          unnumbered: true
          peerASN: 4200300002
        - interface: ens5f1
          role: backup
          unnumbered: true
          peerASN: 4200300003
```

The resulting ACLs and merged route-maps are:

```frr
ip prefix-list EVPN-REMOTE-VTEPS seq 1 permit 10.200.0.0/16 ge 32 le 32
ip prefix-list ens5f0-inpl-ipv4 seq 1 permit 10.200.0.0/16 le 32 ge 32
ip prefix-list ens5f1-inpl-ipv4 seq 1 permit 10.200.0.0/16 le 32 ge 32
!
route-map ens5f0-in permit 1
 description EVPN active uplink IPv4 unicast inbound
 match ip address prefix-list EVPN-REMOTE-VTEPS
 set local-preference 200
exit
route-map ens5f0-in permit 3
 match ip address prefix-list ens5f0-inpl-ipv4
exit
!
route-map ens5f1-in permit 1
 description EVPN backup uplink IPv4 unicast inbound
 match ip address prefix-list EVPN-REMOTE-VTEPS
 set local-preference 100
exit
route-map ens5f1-in permit 3
 match ip address prefix-list ens5f1-inpl-ipv4
exit
!
route-map ens5f1-out permit 1
 description EVPN backup uplink IPv4 unicast outbound
 match ip address prefix-list ens5f1-allowed-ipv4
 set as-path prepend 4209999999 4209999999 4209999999
exit
```

Active-backup policy applies to both supported address families. IPv4 unicast
VTEP routes get the per-prefix local preference through the merged
`<peer>-in`/`<peer>-out` maps; L2VPN EVPN routes get the same preference through
`EVPN-ACTIVE-IN` and `EVPN-BACKUP-IN`, and the backup prepends through
`EVPN-BACKUP-OUT`. A node therefore prefers the active leaf for both underlay
VTEP reachability and EVPN route selection, and falls back to the backup leaf
when the active path is lost.

### Active-active BGP

`evpn.bgp.activeActive: true` adds multipath settings to the underlay BGP
router. Use it with two or more uplinks that reach equal-cost fabric paths:

```yaml
evpn:
  enabled: true
  vtepCIDR: 10.200.255.0/24
  bgp:
    asn: 4209999999
    acceptPrefixes: [10.200.0.0/16]
    activeActive: true
    bfdProfile: evpn-underlay
  nodes:
    - name: worker-0
      vtepIP: 10.200.255.1
      uplinks:
        - interface: ens5f0
          address: 169.254.133.0/31
          peerAddress: 169.254.133.1
          peerASN: 4200300002
        - interface: ens5f1
          address: 169.254.133.2/31
          peerAddress: 169.254.133.3
          peerASN: 4200300002
```

The chart adds this to the node's underlay router:

```frr
router bgp 4209999999
 bgp bestpath as-path multipath-relax
 address-family ipv4 unicast
  maximum-paths 16
 exit-address-family
```

FRR still installs only paths that satisfy its other multipath checks, so the
fabric must present equal-cost paths with compatible attributes. BFD is
optional but recommended: a failing uplink is withdrawn from the multipath
group as soon as BFD detects it.

### BFD

BFD is opt-in. Set `evpn.bgp.bfdProfile` to a profile name and, optionally,
the timer values. Use a name that other FRRConfigurations on the node do not
define, or define it with identical timers: frr-k8s merges every selected
configuration and rejects conflicting duplicate profile names.

```yaml
evpn:
  bgp:
    bfdProfile: evpn-underlay
    bfdReceiveInterval: 300
    bfdTransmitInterval: 300
    bfdDetectMultiplier: 3
```

For a numbered peer the resulting FRR configuration is:

```frr
neighbor 169.254.133.1 remote-as 4200300002
neighbor 169.254.133.1 update-source 169.254.133.0
neighbor 169.254.133.1 bfd
neighbor 169.254.133.1 bfd profile evpn-underlay
!
bfd
 profile evpn-underlay
  receive-interval 300
  transmit-interval 300
  detect-multiplier 3
```

Numbered underlay peers are directly connected by construction: the chart
assigns the peer-facing address on the uplink and uses it as the update source.
The chart therefore does not set `ebgp-multihop`, and FRR runs single-hop BFD
(UDP 3784). Do not configure multihop BFD on the fabric side; both peers must
use the same BFD mode. Unnumbered peers also use single-hop BFD over the IPv6
link-local address.

When a BFD profile is set and `evpn.bgp.waitForEstablished` is true (the
default), the configure-EVPN hook requires `bfdStatus: Up` on every peer before
the install succeeds, in addition to `bgpStatus: Established`. If BFD never comes up, the hook exits with the peer
entry number and the non-sensitive status values, so check the fabric side and
the `evpn` values.

### Resulting FRR configuration for active/backup

frr-k8s writes its own per-neighbor `<peer>-in`/`<peer>-out` route-maps into
`address-family ipv4 unicast` and applies them after the chart's raw block, so
the chart merges its active/backup entries into those generated maps instead of
attaching maps of its own. For the numbered active/backup example above the
node ends up with this
configuration (the OVN-managed `router bgp ... vrf` instance is omitted):

```frr
ip prefix-list 169.254.133.1-allowed-ipv4 seq 1 permit 192.168.51.1/32
ip prefix-list 169.254.133.1-inpl-ipv4 seq 1 permit 192.168.52.0/24 ge 32 le 32
ip prefix-list 169.254.133.3-allowed-ipv4 seq 1 permit 192.168.51.1/32
ip prefix-list 169.254.133.3-inpl-ipv4 seq 1 permit 192.168.52.0/24 ge 32 le 32
ip prefix-list EVPN-REMOTE-VTEPS seq 1 permit 192.168.52.0/24 ge 32 le 32
!
ipv6 prefix-list 169.254.133.1-allowed-ipv6 seq 1 deny any
ipv6 prefix-list 169.254.133.1-inpl-ipv4 seq 2 deny any
ipv6 prefix-list 169.254.133.3-allowed-ipv6 seq 1 deny any
ipv6 prefix-list 169.254.133.3-inpl-ipv4 seq 2 deny any
!
route-map 169.254.133.1-out permit 1
 match ip address prefix-list 169.254.133.1-allowed-ipv4
exit
!
route-map 169.254.133.1-out permit 2
 match ipv6 address prefix-list 169.254.133.1-allowed-ipv6
exit
!
route-map 169.254.133.1-in permit 1
 description EVPN active uplink IPv4 unicast inbound
 match ip address prefix-list EVPN-REMOTE-VTEPS
 set local-preference 200
exit
!
route-map 169.254.133.1-in permit 3
 match ip address prefix-list 169.254.133.1-inpl-ipv4
exit
!
route-map 169.254.133.1-in permit 4
 match ipv6 address prefix-list 169.254.133.1-inpl-ipv4
exit
!
route-map 169.254.133.3-out permit 1
 description EVPN backup uplink IPv4 unicast outbound
 match ip address prefix-list 169.254.133.3-allowed-ipv4
 set as-path prepend 4209999999 4209999999 4209999999
exit
!
route-map 169.254.133.3-out permit 2
 match ipv6 address prefix-list 169.254.133.3-allowed-ipv6
exit
!
route-map 169.254.133.3-in permit 1
 description EVPN backup uplink IPv4 unicast inbound
 match ip address prefix-list EVPN-REMOTE-VTEPS
 set local-preference 100
exit
!
route-map 169.254.133.3-in permit 3
 match ip address prefix-list 169.254.133.3-inpl-ipv4
exit
!
route-map 169.254.133.3-in permit 4
 match ipv6 address prefix-list 169.254.133.3-inpl-ipv4
exit
!
route-map EVPN-ACTIVE-IN permit 10
 description EVPN active uplink inbound
 set local-preference 200
exit
!
route-map EVPN-BACKUP-IN permit 10
 description EVPN backup uplink inbound
 set local-preference 100
exit
!
route-map EVPN-BACKUP-OUT permit 10
 description EVPN backup uplink outbound
 set as-path prepend 4209999999 4209999999 4209999999
exit
!
route-map EVPN-ACTIVE-OUT permit 10
 description EVPN active uplink outbound
exit
!
router bgp 4209999999
 no bgp ebgp-requires-policy
 no bgp default ipv4-unicast
 bgp graceful-restart preserve-fw-state
 no bgp network import-check
 neighbor 169.254.133.1 remote-as 4200300002
 neighbor 169.254.133.1 update-source 169.254.133.0
 neighbor 169.254.133.3 remote-as 4200300003
 neighbor 169.254.133.3 update-source 169.254.133.2
 !
 address-family ipv4 unicast
  network 192.168.51.1/32
  neighbor 169.254.133.1 activate
  neighbor 169.254.133.1 allowas-in origin
  neighbor 169.254.133.1 route-map 169.254.133.1-in in
  neighbor 169.254.133.1 route-map 169.254.133.1-out out
  neighbor 169.254.133.3 activate
  neighbor 169.254.133.3 allowas-in origin
  neighbor 169.254.133.3 route-map 169.254.133.3-in in
  neighbor 169.254.133.3 route-map 169.254.133.3-out out
 exit-address-family
 !
 address-family l2vpn evpn
  neighbor 169.254.133.1 activate
  neighbor 169.254.133.1 allowas-in origin
  neighbor 169.254.133.1 route-map EVPN-ACTIVE-IN in
  neighbor 169.254.133.1 route-map EVPN-ACTIVE-OUT out
  neighbor 169.254.133.3 activate
  neighbor 169.254.133.3 allowas-in origin
  neighbor 169.254.133.3 route-map EVPN-BACKUP-IN in
  neighbor 169.254.133.3 route-map EVPN-BACKUP-OUT out
  advertise-all-vni
 exit-address-family
exit
```

On the inbound side, `permit 1` matches the remote VTEP `/32` routes from
`acceptPrefixes` and sets local preference 200 or 100; every other prefix falls
through to `permit 3`, which keeps the frr-k8s `acceptPrefixes` filter, and then
to the implicit deny. Each additional `acceptPrefixes` entry adds another
`inpl-ipv4` sequence, and the fabric or OVN-Kubernetes may add further accepted
ranges such as the VTEP network. On the outbound side only `permit 1` matches,
so the node advertises its own VTEP `/32` and the backup prepends its ASN three
times.
`EVPN-ACTIVE-IN`/`EVPN-BACKUP-IN` set the same preferences for every L2VPN EVPN
route without matching a prefix. The `permit 2`/`permit 4` entries match the
frr-k8s IPv6 deny-any lists, so they never pass an IPv6 route; the IPv6
prefix-lists only filter IPv6 unicast and do not affect IPv4 routes or their
RFC 5549 link-local next hops. Unnumbered peers use the same layout with the
interface name in place of the peer address (`ens5f0-in`, `ens5f1-out`, and so
on).

### Adding CA roots to the shared bundle at runtime

The `ca-bundle` trust-manager Bundle includes the `ca.crt` key from every
Secret in the `cert-manager` namespace labeled
`osac.openshift.io/ca-bundle=additional`. Create one Secret per CA root:

```bash
oc create secret generic partner-ca \
    --namespace cert-manager \
    --from-file=ca.crt=/path/to/partner-root.pem
oc label secret partner-ca osac.openshift.io/ca-bundle=additional \
    --namespace cert-manager
```

Trust-manager adds matching Secrets to the `ca-bundle` ConfigMaps in the
`osac-infra` and OSAC namespaces, and in `keycloak` when Keycloak is enabled.
The next `osac-infra` install or upgrade applies the selector to the Bundle.
After that, creating, updating, labeling, or deleting a matching Secret
updates the bundle without another Helm upgrade. The source must contain only
public CA certificates in `ca.crt`; the Bundle selects that key specifically.
During CA rotation, keep both roots in the source until certificates and
clients have moved to the new root.

For Keycloak's outbound OIDC provider trust, set
`keycloak.oidcIdpTrust.caPem` with `--set-file` when installing or upgrading
`osac-infra`. The chart creates a labeled Secret in `cert-manager` from that
value. On install or upgrade, the CA bundle hook waits for trust-manager to
publish the current bundle before updating Keycloak's truststore checksum and
waiting for its rollout. Trust-manager updates from labeled Secret changes
outside Helm do not restart Keycloak automatically; apply them with an
`osac-infra` upgrade or restart Keycloak after the bundle updates:

```bash
oc rollout restart deployment/keycloak-service --namespace keycloak
```
## Separate VMaaS workload cluster

Run the OSAC management services on one OpenShift cluster and the virtual
machines on another. The clusters must have different API server addresses.
The workload API endpoint in the remote kubeconfig must resolve and be reachable
from the OSAC operator, AAP workers, and Console Proxy workloads on the
management cluster. Workstation-only access is insufficient; use direct
connectivity or a supported proxy or tunnel configured for those workloads.
The administrator installing phase 1 on each cluster and phase 2 on the
management cluster needs `cluster-admin` access. Disable CaaS and BMaaS. The
operator refuses to start with a remote kubeconfig when either the cluster
controller or the bare-metal-instance controller is enabled. Keep
`global.networking.provisioningEnabled: false` in the phase-2 values; provider
networking with VMs on a separate cluster is not supported in this release.

The remote workload kubeconfig is a separate credential from the account used
to install the charts. Use a dedicated workload-cluster service account and
grant the narrowest permissions validated for the enabled OSAC controllers
and AAP VM workflows. The OSAC operator guide documents the remote Storage
controller's cluster-scoped `get`, `list`, and `watch` permission on
`storage.k8s.io/storageclasses`; it does not define a complete least-privilege
role for every remote VM workflow. The kubeconfig is stored in a Secret on the
management cluster and mounted into the operator and AAP; the console proxy
also reads the labeled Secret. Restrict Secret access to the OSAC workloads
and cluster administrators.

Create the workload kubeconfig Secret on the management cluster before phase
2. The Secret contents and the console-proxy label are described in
[VMaaS dedicated cluster](../../../osac-operator/docs/vmaas-dedicated-cluster/README.md).
VMaaS with VMs on a separate workload cluster is not fully supported in this
release; see [Section 9.4 of the customer install
guide](customer-install-guide.md#94-not-supported).

**Workload cluster.** Point `KUBECONFIG` at the workload cluster and refresh
`OCP_VERSION` for this cluster. Set `LVMS_ENABLED` to the `lvms.enabled` value
in `my-workload-infra-values.yaml`. For existing releases, inspect both
releases' values and repeat the Phase 1a value and Subscription checks with
this kubeconfig. Use this cluster's recorded `lvms.channel` for
`LVMS_CHANNEL_OVERRIDE` when needed, then rerun the Phase 1a channel-selection
block before running Phase 1a and Phase 1b. Do not reuse the other cluster's
LVMS channel; set or clear `LVMS_CHANNEL_OVERRIDE` for this cluster before
rerunning the block. Before Phase 1b, set `NS` from this cluster's
`osac-infra` `osacNamespace`; for a new release, use the value in the values
file or the default `osac`.

```bash
export OCP_VERSION=$(oc get clusterversion version -o jsonpath='{.status.desired.version}' | cut -d. -f1,2)
LVMS_ENABLED=true # Set to the value in my-workload-infra-values.yaml.
LVMS_SUBSCRIPTION_EXPECTED="$LVMS_ENABLED"
# Override to true if an external Subscription should be checked.
```

For an existing release, inspect overrides and computed values on this cluster
before setting `LVMS_CHANNEL_OVERRIDE` and running the channel-selection block:

```bash
helm get values osac-deps -n osac-deps
helm get values osac-infra -n osac-infra
helm get values osac-deps -n osac-deps --all
helm get values osac-infra -n osac-infra --all
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    oc get sub lvms-operator -n openshift-storage --ignore-not-found \
        -o jsonpath='channel={.spec.channel}{"\n"}'
fi
```

After checking an existing release, set `LVMS_CHANNEL_OVERRIDE` to this
cluster's recorded `lvms.channel` if the Subscription is missing or omits
`.spec.channel`. If no override is needed, clear a value carried over from
another cluster. The assignment below preserves a value you set and defaults
to empty when it is unset:

```bash
LVMS_CHANNEL_OVERRIDE="${LVMS_CHANNEL_OVERRIDE:-}"
```

Set `NS` from this cluster's `osacNamespace` before Phase 1b. For an upgrade,
use the recorded value; for a new release, use the value in
`my-workload-infra-values.yaml` or the default `osac`:

```bash
export NS=osac
```

In `my-workload-infra-values.yaml`, set `cnv.enabled: true` when this release
should install and manage OpenShift Virtualization on the workload cluster. If
administrators manage an existing CNV installation, keep `cnv.enabled: false`
and confirm that installation is ready before proceeding. The Phase 1a command
uses `--take-ownership`; with CNV enabled, Helm can adopt the rendered
`openshift-cnv` namespace and other CNV resources. Uninstalling `osac-deps`
can then delete those resources. Keep CNV disabled to preserve an
administrator-managed installation. Enable `lvms` if LVM Storage needs to be
installed on that cluster. Keep `evpn.enabled: false` when the workload cluster
uses the default pod network. If it uses CUDN EVPN, enable
`evpn` and configure phase 1b as described in
[EVPN host networking (VMaaS)](#evpn-host-networking-vmaas). This configures
host networking only; it does not enable OSAC provider networking across
clusters.
For a new workload-cluster release, set `certManager.enabled`,
`trustManager.enabled`, and `caIssuer.enabled` to `false`; the latter two remain
enabled by default even when `certManager` is disabled. Also disable
`aapOperator`, `keycloak`, `mce`, `kafka`, and `bundledVault`. For an existing
release, inspect and preserve its installed values for all these settings,
especially `aapOperator.enabled` and `mce.enabled`. Changing a release-managed
setting can remove or alter existing operators, namespaces, and services;
change it only as part of a planned migration. In particular, changing
`certManager.enabled` can remove its managed namespaces and disrupt certificate
issuance. Run
[Phase 1a](#phase-1a-install-prerequisite-operators) and
[Phase 1b](#phase-1b-install-shared-infrastructure) against that kubeconfig,
replacing `-f my-infra-values.yaml` with `-f my-workload-infra-values.yaml`
in both commands.
Do not install the `osac` chart on this cluster.

**Management cluster.** Point `KUBECONFIG` at the management cluster and
refresh `OCP_VERSION` for this cluster. Set `LVMS_ENABLED` to the
`lvms.enabled` value in `my-management-infra-values.yaml`. After switching back
from the workload cluster, recheck the management cluster's release values and
Subscription; do not reuse the workload cluster's `NS` or LVMS channel. Use
this cluster's recorded `lvms.channel` for `LVMS_CHANNEL_OVERRIDE` when needed,
then rerun the Phase 1a channel-selection block before running the Phase 1a
and Phase 1b commands. Set or clear the override for this cluster; for a new
release, use the `osacNamespace` in `my-management-infra-values.yaml` or the
default `osac`.

```bash
export OCP_VERSION=$(oc get clusterversion version -o jsonpath='{.status.desired.version}' | cut -d. -f1,2)
export DOMAIN=$(oc get ingresses.config/cluster -o jsonpath='{.spec.domain}')
LVMS_ENABLED=true # Set to the value in my-management-infra-values.yaml.
LVMS_SUBSCRIPTION_EXPECTED="$LVMS_ENABLED"
# Override to true if an external Subscription should be checked.
```

For existing releases, recheck overrides and computed values on this cluster
before setting `LVMS_CHANNEL_OVERRIDE` and running the channel-selection block:

```bash
helm get values osac-deps -n osac-deps
helm get values osac-infra -n osac-infra
helm get values osac-deps -n osac-deps --all
helm get values osac-infra -n osac-infra --all
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    oc get sub lvms-operator -n openshift-storage --ignore-not-found \
        -o jsonpath='channel={.spec.channel}{"\n"}'
fi
```

After checking an existing release, set `LVMS_CHANNEL_OVERRIDE` to this
cluster's recorded `lvms.channel` if the Subscription is missing or omits
`.spec.channel`. If no override is needed, clear a value carried over from
another cluster. The assignment below preserves a value you set and defaults
to empty when it is unset:

```bash
LVMS_CHANNEL_OVERRIDE="${LVMS_CHANNEL_OVERRIDE:-}"
```

Set `NS` to the management cluster's `osac-infra.osacNamespace` from its
recorded values for an upgrade; for a new release, use the value in
`my-management-infra-values.yaml` or the chart default `osac`:

```bash
export NS=osac
```

Create the AAP license Secret on the management cluster after setting `NS`,
only for chart-managed AAP with `aap.bootstrap.enabled: true`. Set
`AAP_LICENSE_FILE` to the local path of the license file if needed, then run:

```bash
oc create namespace "$NS" --dry-run=client -o yaml | oc apply -f -
oc create secret generic config-as-code-manifest-ig \
    --from-file=license.zip="$AAP_LICENSE_FILE" -n "$NS" \
    --dry-run=client -o yaml | oc apply --server-side -f -
oc label secret config-as-code-manifest-ig \
    osac.openshift.io/project=osac-aap -n "$NS" --overwrite
```

For external AAP with its bootstrap job disabled, skip the Secret commands
above; the management cluster does not read the local license Secret in that
configuration.

Create a separate `my-management-infra-values.yaml` for its prerequisites.
The values below are an example for a new management-cluster release, with the
certificate stack enabled and CNV and EVPN disabled. Before upgrading existing
phase-1 releases, inspect their current values and carry each release's
intentional settings into the values used for its upgrade:

```bash
# Recorded user-supplied overrides
helm get values osac-deps -n osac-deps
helm get values osac-infra -n osac-infra
if [ "$LVMS_SUBSCRIPTION_EXPECTED" = true ]; then
    oc get sub lvms-operator -n openshift-storage --ignore-not-found \
        -o jsonpath='channel={.spec.channel}{"\n"}'
fi

# Computed values, including chart defaults
helm get values osac-deps -n osac-deps --all
helm get values osac-infra -n osac-infra --all
```

Without `--all`, Helm shows the values recorded as overrides. With `--all`, it
also shows the installed chart's defaults. Compare computed values with the
target versions' defaults in
`osac-installer/charts/osac-deps/values.yaml` and
`osac-installer/charts/osac-infra/values.yaml` before choosing upgrade values.
Preserve intentional settings, but do not copy old chart defaults as explicit
overrides when you want the target chart's defaults to take effect.

If the releases' current values differ, use a separate values file for each
release. Do not replace existing release values with the defaults in this
example. In particular, retain `lvms.enabled: true` in phase-1 values if it is
enabled. Plan intentional toggle changes with the release owner. For an
existing management-cluster release, retain its current `cnv.enabled` and
`evpn.enabled` values unless its owner plans a migration. Changing
`cnv.enabled` from `true` to `false` can remove release-managed resources,
including the `openshift-cnv` namespace, and disrupt workloads. Before
disabling EVPN on an existing release, check whether its `osac-deps` release
manages NMState (`evpn.enabled: true` and `evpn.nmstate.install: true`).
Disabling EVPN in this case can remove the `openshift-nmstate` namespace and
Subscription. Inspect other NMState consumers, including management-cluster
workloads, and coordinate any change with the release owner. Set
`keycloak.uiUrl` in this file to the management cluster's actual UI Route URL
before Phase 1b. With `NS=osac`, its default host is `osac-ui-osac.<DOMAIN>`;
replace `<DOMAIN>` with the value from the command above:

The Phase 1 commands also have `--set` arguments, which override values from
the files passed with `-f`. When preparing upgrades, check `osacNamespace`,
`lvms.channel`, and the Keycloak hostname and Route settings
(`keycloak.hostname`, `keycloak.route.publicIngress`, and
`keycloak.route.hostname`). Remove any
conflicting `--set` arguments or change them to match the settings you intend
to preserve. Confirm these effective values before running Phase 2.

```yaml
certManager:
  enabled: true
trustManager:
  enabled: true
caIssuer:
  enabled: true
cnv:
  enabled: false # New release only; preserve the existing value on upgrades.
evpn:
  enabled: false # New release only; preserve the existing value on upgrades.
keycloak:
  uiUrl: https://osac-ui-osac.apps.example.com
```

If cert-manager is already installed and will remain administrator-managed,
follow [When Prerequisites Already Exist](#when-prerequisites-already-exist)
before the first Phase 1a install and set `certManager.enabled: false` in this
values file. The Phase 1a command uses `--take-ownership`; with
`certManager.enabled: true`, Helm can adopt the existing `cert-manager` and
`cert-manager-operator` namespaces and the rendered operator resources.
With `certManager.enabled: false`, create the `cert-manager` namespace before
Phase 1b, even if administrator-managed cert-manager runs elsewhere. When
`caIssuer.enabled: true`, the chart places its `Issuer` and `Certificate` in
`cert-manager`; configure the controller's cluster resource namespace as
`cert-manager` so it can resolve the `default-ca` Secret referenced by the
`ClusterIssuer`. The Keycloak Route patch hook also reads that Secret from
`cert-manager`. This chart has no setting to change the namespace. Changing an
existing cert-manager controller's cluster resource namespace does not move
Secrets used by `ClusterIssuer` resources. Copy those Secrets to the new
namespace before changing the setting, or certificate issuance and renewal may
fail. If the controller's cluster resource namespace must remain
different from `cert-manager`, use an administrator-managed `default-ca` issuer
and set `caIssuer.enabled: false`; see
[When Prerequisites Already Exist](#when-prerequisites-already-exist).

For a new release, run phase 1a and phase 1b, replacing
`-f my-infra-values.yaml` with `-f my-management-infra-values.yaml` in both
commands. When upgrading existing releases, pass the values files that preserve
each release's settings. The Phase 2 `helm upgrade --install osac` command
upgrades the `osac` Helm release. In-place upgrades are supported for patch
releases within the same OSAC minor version; see the
customer install guide's [supported upgrade
scope](customer-install-guide.md#444-settings-fixed-at-installation). For these
upgrades, preserve the existing `global.networking.provisioningEnabled`,
`global.networking.fabricManager`, `global.networking.k8sManager`,
`global.services.*`, `global.quota.enabled`, and NetworkClass settings in
`my-values.yaml`. Set `global.quota.enabled=true` to keep quota enforcement on
after an upgrade.
`provisioningEnabled` cannot change after installation; changing it prevents
the Fulfillment Service from starting. The `create-network-class` hook rejects
changed manager selections or NetworkClass defaults, capabilities, or address
plan. A service-toggle change can also fail the check if it changes the derived
address plan or violates a service constraint. Before upgrading, compare the
stored NetworkClass with the networking values in
`my-values.yaml`; see the customer install guide's
[NetworkClass check](customer-install-guide.md#446-checking-the-networkclass).
Use the remote workload kubeconfig values from the customer install guide as
well; they are separate from the NetworkClass settings. The Secret must exist
in the OSAC namespace before `helm upgrade --install osac`. For production,
keep `lvms.enabled: false` in the phase-2 `my-values.yaml`, including when the
workload cluster uses LVMS.
Storage administrators must prepare the StorageBackend, StorageTier, and tenant
storage configuration; installing the LVM Storage Operator and its operand does
not register an OSAC storage offering. See the
[storage documentation](../../storage/README.md), especially the
[tenant storage onboarding guide](../../storage/guides/tenant-onboarding.md).
The automatic local-storage registration hook is for development and CI only; see
[Evaluation only](customer-install-guide.md#92-evaluation-only).

## When Prerequisites Already Exist

If prerequisite Operators or infrastructure already exist outside the
phase-1 Helm releases and will remain administrator-managed, set their
toggles to `false` in `my-infra-values.yaml` before the first install. For an
existing `osac-deps` or `osac-infra` release, preserve its current values
instead of applying the defaults below. Disabling an enabled toggle removes
resources managed by that release. In particular, retain
`lvms.enabled: true` in phase-1 values when it is enabled, and plan intentional
changes with the release owner. If every component listed below already exists,
skip phase 1 entirely and install only the `osac` chart — see the
[customer install guide](https://github.com/osac-project/osac/blob/main/docs/guides/installation/customer-install-guide.md).

`keycloak.enabled` defaults to `true` and is omitted from the values example
below. Leave it enabled for a fresh bundled Keycloak installation. If an
external Keycloak will remain administrator-managed, set
`keycloak.enabled: false` in the phase-1 values before Phase 1b; otherwise,
Phase 1b adopts the `keycloak` namespace with `--take-ownership`.

For an initial install where these prerequisites remain administrator-managed,
use:

```yaml
certManager:  { enabled: false }
trustManager: { enabled: false }
caIssuer:     { enabled: false }
aapOperator:  { enabled: false }
cnv:          { enabled: false }
lvms:         { enabled: false }
metallb:      { enabled: false }
mce:          { enabled: false }
```

### How Toggles Affect Operands

- Even with `certManager.enabled: false`, the `osac` chart's install preflight
  (check `cert-manager-crds`) requires the `certificates.cert-manager.io` CRD. Any cert-manager
  distribution satisfies it.
- Disabling `cnv.enabled` skips the `HyperConverged` custom resource.
  Disabling `lvms.enabled` skips an `LVMCluster` custom resource that uses
  device class `vg1`, thin pool size 90 percent, and overprovision ratio 10.
  The chart-managed `vg1` uses worker-node selection and the configured
  `optionalPaths`; no device setup is included. The default is a placeholder.
  `vmaas-ci` and `bmaas-ci` list `/dev/sda`, `/dev/sdb` and `/dev/vdb` to support
  their standard and Netris SNO environments; `caas-ci` lists `/dev/sda`,
  `/dev/sdb` and `/dev/vdb`, and Netris `full-ci` sets `/dev/vdb` for its OCP VM. The standard
  environment has an OS disk and an empty disk, and Linux can give either one
  the name `sda`. LVMS skips a disk that has partitions or a filesystem and may
  use every other listed path that exists on a selected worker, so use these
  profiles only where exactly one listed disk is empty. If no listed path is
  usable, LVMS may remain degraded and storage provisioning unavailable rather
  than discover other disks.
  Disabling `metallb.enabled` skips an `IPAddressPool` custom resource named
  `caas-address-pool` with the fixed range `192.168.100.240` to
  `192.168.100.250`. If you already run the Operator, keep the toggle `false`
  and create your own operand. Edit the `IPAddressPool` after installation to
  use an address range that is valid for your network.
- MCE is disabled by default. Set `mce.enabled: true` when this installation
  owns standalone MCE for CaaS agent-based cluster provisioning. Leave it
  `false` when RHACM or an existing MCE installation owns that lifecycle. The
  disabled state also suppresses the default Assisted image override
  `ConfigMap` and its MCE 5.0 compatibility RBAC; the chart does not modify the
  existing installation.
- When `default-ca` is administrator-managed, set `caIssuer.enabled: false` so
  `osac-infra` does not render or adopt the `default-ca` `ClusterIssuer` and
  `default-ca-cert` `Certificate`. This also disables the chart-managed
  self-signed `Issuer`, CA-bundle hook, and Keycloak Route patch hook when
  `keycloak.route.publicIngress` is enabled. Provide any required issuer
  separately. If an existing trust-manager `Bundle` still targets
  administrator-managed ConfigMaps, remove or change it so it no longer
  reconciles those ConfigMaps. Before Phase 2, provide the ConfigMap named by
  `service.certs.caBundle.configMap` in the OSAC release namespace, and set
  `service.certs.issuerRef` in `my-values.yaml` to an existing `ClusterIssuer`
  or `Issuer` for the OSAC service certificates.
- `certs.issuerRef` selects the issuer for certificates used by Kafka, bundled
  PostgreSQL, and OpenBao. If any of these are enabled and no `default-ca`
  ClusterIssuer will exist, set
  `certs.issuerRef.kind` and `certs.issuerRef.name` to a `ClusterIssuer`
  available cluster-wide or an `Issuer` present in each enabled certificate's
  namespace. Bundled Keycloak certificates always use a `ClusterIssuer` named
  `default-ca`, regardless of `certs.issuerRef`. When bundled Keycloak is
  enabled, provide that issuer or leave `caIssuer.enabled: true` so Phase 1b
  creates it. An administrator-managed `default-ca` must issue the chart's
  Keycloak certificates for their requested names: the database server
  certificate for `localhost` and `keycloak-database`, the TLS certificate for
  `keycloak`, `keycloak.keycloak.svc.cluster.local`, and the configured Route
  hostname, and a database client certificate with client-auth usage. The
  `keycloak-database-server-cert` Secret must include `ca.crt`, which PostgreSQL
  uses to trust the client certificate; issue that client certificate from a
  CA trusted by this `ca.crt`.
- `keycloak.enabled: false` requires a pre-configured Keycloak with the `osac`
  realm, clients, and roles already set up.

On a shared cluster, do not change cluster-scoped prerequisites without the
agreement of the cluster owner.

The chart-managed LVMS allowlist is intended for development and CI. Production
customers who manage LVMS should leave `lvms.enabled: false` and configure
their own `LVMCluster` device selector. This change does not alter the separate
manual prerequisite manifest or remote-cluster bootstrap path.

### CaaS ACM registration policy

Regular CaaS clusters are not registered with ACM; AI MaaS clusters are.
No tenant-side setting is required.

- **OSAC-managed MCE:** Set `mce.enabled: true` in the infrastructure values.
  The infrastructure hook applies the policy and waits for the local HyperShift
  agent to finish rolling out with auto-import disabled.
- **Existing MCE/RHACM:** Keep `mce.enabled: false`. Ask the hub administrator
  to add or update this entry in `spec.customizedVariables` on
  `AddOnDeploymentConfig` `multicluster-engine/hypershift-addon-deploy-config`,
  preserving other entries:

  ```yaml
  - name: autoImportDisabled
    value: "true"
  ```

On an existing hub, the administrator must verify that the HyperShift agent
Deployment serving CaaS has `DISABLE_AUTO_IMPORT=true` in its agent container
and that its rollout is complete before enabling provisioning. AAP jobs do not
read or change this policy. Recheck the rollout after changing the shared policy
or agent configuration. The setting affects every HostedCluster served by that
agent, not just OSAC's clusters. Existing ACM registrations are not removed.

### Skipping Phase 1 Entirely

Safe only when the cluster already provides everything that the two phase-1
charts create and the `osac` release depends on.

**Phase 1a provides:**

- The `certificates.cert-manager.io` CRD.
- The AAP Operator.
- The service Operators you need: OpenShift Virtualization, LVM Storage,
  MetalLB, multicluster engine, and Streams for Apache Kafka.

**Phase 1b provides:**

- The `default-ca` `ClusterIssuer`.
- trust-manager and the shared `ca-bundle` `ConfigMap`.
- Keycloak with the `osac` realm.
- The `fulfillment-controller-credentials` and `keycloak-client-secrets`
  Secrets, which an `osac-infra` postinstallation hook creates.
- An operand custom resource for each Operator you use.
- For a production deployment, a prepared external PostgreSQL server and
  `dbInit.host` set in the phase-2 values file. The `osac` chart and
  cert-manager create the database Secrets during phase 2. See
  [Prepare external PostgreSQL](#prepare-external-postgresql).
- For a production deployment, an external Vault-compatible store. Complete
  the [secrets management configuration guide](secrets-management-configuration.md)
  before installing the `osac` chart.

If any of these is missing, run the phase-1 installations with the matching
toggles set to `false`.

## MCP endpoint

The supported installer contract for the Model Context Protocol endpoint is
`global.mcp`. The previous `service.mcp` values are no longer accepted.
The retired `keycloak.mcpResourceURL` and
`keycloak.devFixtures.mcpResourceURL` values are rejected as well.

```yaml
global:
  mcp:
    enabled: true
    publicURL: https://mcp.example.com/
    issuerURL: https://keycloak.example.com/realms/osac
    audience: osac-api
    exchangeTokenEndpoint: https://keycloak.example.com/realms/osac/protocol/openid-connect/token
    exchangeClientID: https://mcp.example.com/
    exchangeClientSecret:
      name: osac-mcp-exchange-credentials
      key: client-secret
    trust:
      mode: configMap
      configMap: ca-bundle
    replicas: 2
    resources:
      requests:
        cpu: 50m
        memory: 128Mi
      limits:
        cpu: 500m
        memory: 512Mi
    limits:
      requestSize: 1Mi
      concurrency: 100
      timeout: 30s
```

`publicURL` must be the canonical HTTPS root URL and include the trailing
slash. `exchangeClientSecret` is a reference to an existing Kubernetes Secret;
the credential value is never stored in Helm values. `trust.mode` accepts
`configMap` or `system`. Use `configMap` with the shared `ca-bundle` unless the
MCP server image already trusts the issuer and Fulfillment API roots.

Disabled installs render no MCP workload, route, runtime metadata, or client
registration. To migrate an opt-in `service.mcp` deployment, move the values to
`global.mcp`, set `publicURL` to the previous external HTTPS root URL, and
provide the exchange token endpoint, client ID, Secret reference, and trust
source explicitly. Rollback restores the prior chart revision and its values;
it does not delete existing Fulfillment resources.

The Kind development overlay is:

```bash
make install PLATFORM=kind PROFILE=dev NS=osac \
  INFRA_VALUES_EXTRA='--values values/dev/mcp.yaml' \
  EXTRA_HELM_ARGS='--values values/dev/mcp.yaml'
```

The infrastructure and instance phases are separate Helm releases. Apply the
same overlay to both so Keycloak development fixtures and the MCP workload use
one enablement decision.

## Development-Only Values

Disable these for any real deployment.

### Infra chart (`osac-infra`) values

| Value | Default | What it does |
|-------|---------|-------------|
| `bundledPostgres.enabled` | `false` | Deploys bundled PostgreSQL for development and evaluation. It is not intended for production. |
| `bundledVault.enabled` | `false` | Deploys an in-cluster OpenBao secret store for development and evaluation. Development profiles enable it. For a manual evaluation install, also set `bundledVault.keycloakIssuerUrl`. |
| `bundledVault.keycloakIssuerUrl` | `""` | External Keycloak issuer URL used by OpenBao JWT authentication. Required when bundled OpenBao is enabled; it must match the `iss` claim in Keycloak tokens. |
| `topolvm.enabled` | `false` | Installs the pinned TopoLVM CSI chart for Kind `dev-full`. Keep it disabled when using an existing cluster `StorageClass`. It uses an external `lvmd` service and disposable `vg1`; the profile exposes the non-default `topolvm-provisioner` StorageClass. |
| `netbox.enabled` | `false` | Deploys the NetBox community chart as a bare-metal inventory backend for the `bmaas_netbox` development and CI flavor. Not for production. On OpenShift it also creates an edge-terminated `Route` named `netbox` in the `osac-infra` namespace. OpenShift assigns the host, and HTTP is redirected to HTTPS. A post-install hook seeds the API token Secret in the OSAC namespace. |

The upgrade does not migrate data from the previous bundled PostgreSQL instance.
Back up any data you need before upgrading.

### Instance chart (`osac`) values

| Value | Default | What it does |
|-------|---------|-------------|
| `hubAccess.enabled` | `false` | Creates hub-access SA/RBAC and registers local cluster as a hub. Only for environments where fulfillment-service and hub are the same cluster. |
| `lvms.enabled` | `false` | Development and CI only. Registers the `local` LVMS StorageBackend and StorageTier in Fulfillment. Keep `false` in production; administrators prepare storage registration and tenant configuration. This instance-chart value is separate from the infrastructure toggle that installs LVM Storage. |

For an evaluation install with bundled OpenBao, pair the Phase 1b `osac-infra`
values with the Phase 2 `osac` values. Replace `<cluster-domain>` with the
cluster ingress domain and keep both issuer URLs aligned with Keycloak's
external issuer:

```yaml
# my-infra-values.yaml (osac-infra)
bundledVault:
  enabled: true
  keycloakIssuerUrl: https://keycloak-keycloak.<cluster-domain>/realms/osac
```

```yaml
# my-values.yaml (osac)
service:
  vault:
    keycloakIssuerUrl: https://keycloak-keycloak.<cluster-domain>/realms/osac
    keycloakClientId: osac-controller
    lifecycleRole: lifecycle
    credentials:
      - secret:
          name: fulfillment-controller-credentials
          items:
            - key: client-secret
              param: client-secret
```

The `osac` chart defaults `service.vault.keycloakClientId` and
`service.vault.lifecycleRole` to empty, and the service templates fail at
render while either one stays empty. The evaluation installation provides the
`osac-controller` Keycloak client, its `fulfillment-controller-credentials`
Secret, and a bundled OpenBao that accepts the `lifecycle` role; set the client
ID, role, and Secret reference in the `osac` values file. The reference maps
the Secret's `client-secret` key to the Vault `client-secret` parameter without
putting the credential value in the values file.

## Infrastructure Configuration

### Keycloak Route with Public Ingress Certificates

For clusters with publicly-trusted wildcard ingress certificates (e.g.,
production OpenShift clusters with Let's Encrypt), you can configure Keycloak's
Route to use `reencrypt` termination instead of `passthrough`. Set the same
public hostname in both values:

```yaml
# my-infra-values.yaml
keycloak:
  hostname: "https://keycloak-keycloak.apps.<cluster-domain>"
  route:
    publicIngress: true
    hostname: "keycloak-keycloak.apps.<cluster-domain>"
```

Replace `<cluster-domain>` with the cluster's ingress domain. The install command
above sets the same public hostname and enables `publicIngress`.

**How it works:**

- `passthrough` (default): Browser connects directly to Keycloak's internal
  TLS cert (self-signed CA).
- `reencrypt`: Router presents the cluster's public ingress cert to browsers,
  then re-encrypts traffic to Keycloak's internal TLS endpoint using the CA
  cert.

**Requirements:**

- `caIssuer.enabled: true` (default) — The hook depends on cert-manager's CA
  bundle.
- The `osac-infra-patch-keycloak-route` hook Job automatically sets
  `destinationCACertificate` at install/upgrade time.

When `caIssuer.enabled: false`, the chart does not render this Route patch
hook. For a `reencrypt` Route, set `destinationCACertificate` to the CA
certificate that signs Keycloak's serving certificate. Keep it current and
update it whenever that certificate or its issuer changes; the chart will not
set or refresh it in this mode.

**When to use:**

- Production clusters where browser cert warnings are unacceptable.
- Environments with corporate CA or Let's Encrypt ingress certs.

### Keycloak osac-ui redirect URIs

Keycloak validates the browser's `redirect_uri` against the `osac-ui` client's
`redirectUris` and does **not** resolve relative entries against the Route
hostname, so the UI's real URL has to be known at realm-import time:

```yaml
# my-infra-values.yaml
keycloak:
  uiUrl: https://osac-ui-osac.apps.example.com  # scheme://host[:port], no path
```

The scheme must be `https`. Plain `http` is accepted only for the
local-development hosts `localhost`, `*.localhost` and `127.0.0.1` (the chart
default is the kind `dev-full` UI, `http://ui.osac.localhost:8080`); for any
other host the `resolve-realm-secrets` initContainer fails the install rather
than register a redirect URI that would return the authorization code
unencrypted.

`keycloak.uiUrl` is substituted into the `osac-ui` client's `rootUrl`,
`redirectUris` (`/callback` and `/*`) and `webOrigins` by the
`resolve-realm-secrets` initContainer. `make install-infra` sets it
automatically on OpenShift from the cluster ingress domain
(`https://osac-ui-<NS>.<DOMAIN>`), and `make install-osac` pins
`ui.externalHostname` to the same host so the Route matches. The chart default
targets the kind `dev-full` UI HTTPRoute.

If the value does not match the URL the browser actually uses, login fails at
Keycloak with `Invalid parameter: redirect_uri`. `make helm-validate` runs
`scripts/validate-keycloak-ui-redirect-uris.py`, which fails if the client ever
regains relative redirect URIs.

## Uninstall

When `keycloak.enabled: true` (the default), the `osac-infra` release owns the
`osacNamespace` after adopting it. Uninstall the `osac` release first, as shown
below. Uninstalling `osac-infra` then deletes that namespace and any resources
still inside it. When Keycloak is disabled, `osac-infra` does not render or own
that namespace, so uninstalling the release leaves it in place.

```bash
helm uninstall osac -n "$NS"
helm uninstall osac-infra -n osac-infra
helm uninstall osac-deps -n osac-deps
```

The CRDs are retained (`helm.sh/resource-policy: keep`). To remove them:

```bash
oc delete crd -l app.kubernetes.io/part-of=osac
```

The repository script `osac-installer/scripts/teardown.sh` also removes the
prerequisite Operators and their namespaces. Do not run it on a shared
cluster. For more information, see "Tearing Down OSAC" in
[`osac-installer/README.md`](https://github.com/osac-project/osac/blob/main/osac-installer/README.md).

## Troubleshooting

### AAP Bootstrap Failing

```bash
oc logs -f job/osac-aap-bootstrap -n ${NAMESPACE}
oc get secret config-as-code-manifest-ig -n ${NAMESPACE}  # license exists?
```

### Fulfillment Pods CrashLooping

```bash
oc logs deployment/fulfillment-grpc-server -n ${NAMESPACE}
```

Common causes: missing `fulfillment-db` secret, cert-manager certificates
not issued (`oc get certificate -n ${NAMESPACE}`), missing controller
credentials.

### Helm Install Timeout

The AAP bootstrap hook can take 10-40 minutes. Monitor with:

```bash
oc logs -f job/osac-aap-bootstrap -n ${NAMESPACE}
```

### Template Publish Hook Failing

The `osac-publish-templates` post-install hook must complete for Helm to
report success. If it fails, cluster templates may be missing or incomplete
(on upgrade, previously published templates may still exist).

**Check hook pod status and logs:**

```bash
oc get pods -n ${NAMESPACE} | grep publish-templates
oc logs job/osac-publish-templates -n ${NAMESPACE} -c wait-for-fulfillment  # init container
oc logs job/osac-publish-templates -n ${NAMESPACE} -c publish-templates     # main container
```

**Common causes:**

- **Fulfillment service not ready** - The init container polls
  `https://fulfillment-rest-gateway:8000/healthz` for up to 600s. If it
  times out, check that the fulfillment service pods are running and the
  `fulfillment-rest-gateway` Service exists.
- **AAP token missing or empty** - The main container reads the `osac-aap-api-token`
  Secret and fails if the token is absent or empty. Verify the secret exists
  and contains a valid token:
  `oc get secret osac-aap-api-token -n ${NAMESPACE} -o jsonpath='{.data.token}' | base64 -d`.
- **AAP job template not found** - The `osac-publish-templates` job template
  must exist in AAP. Verify via AAP UI or API after the bootstrap job
  completes.
- **AAP job failure** - The hook logs include the AAP job stdout on failure.
  Check AAP for the job run details.

The hook has `backoffLimit: 6` and `activeDeadlineSeconds: 1300`. After
6 retries or 1300s, the Job fails and Helm reports the install as failed.

### Hook Job Failed

Failed hook pods are preserved for debugging (`hook-succeeded` delete
policy). Check logs:

```bash
oc get pods -n ${NAMESPACE} | grep -v Running | grep -v Completed
oc logs <failed-pod> -n ${NAMESPACE}
```

### An Operator CSV Never Reaches `Succeeded`

```bash
oc get subscription,installplan,csv -n <operator_namespace>
oc get pods -n openshift-marketplace
oc get packagemanifest | wc -l
```

`ImagePullBackOff` on the marketplace catalog pods, or an empty
`packagemanifest` list, means the cluster pull secret can't authenticate to
`registry.redhat.io`. Refresh `openshift-config/pull-secret` and delete the
failed marketplace pods. The Streams for Apache Kafka `Subscription` uses a
manual install plan; approve its `InstallPlan` in the `osac-kafka` namespace.

### `helm dependency build` or an OCI Pull Fails

For Phase 1b's TopoLVM and NetBox dependencies, run
`helm dependency build ./charts/osac-infra` from `osac-installer/`. Helm
downloads the declared dependencies from `topolvm.github.io` and
`netbox-community.github.io` during this step, even when `topolvm.enabled` and
`netbox.enabled` are `false`. The disabled dependencies are not installed.
This repository access is needed from the machine running Helm, not from the
cluster at runtime.

Phase 2 installs the published `osac` chart from GHCR; it does not use the
local chart directory or require a monorepo checkout. OCI pulls require
outbound access to `ghcr.io`. A `not found` error on
`oci://ghcr.io/osac-project/charts/osac` usually means an incorrect or
unavailable version. Confirm that `OSAC_RELEASE_VERSION` matches the selected
umbrella release and check whether Helm can retrieve that chart:

```bash
helm show chart "$OSAC_CHART" --version "$OSAC_RELEASE_VERSION"
```

---

Looking for the `make` wrapper or the contributor value profiles? Those are
contributor tooling, not part of a real install — see the
[OSAC CI and Development Reference](https://github.com/osac-project/osac/blob/main/docs/guides/installation/developer-ci-reference.md).
