# OSAC Installer

This repository contains Kubernetes/OpenShift deployment configurations for the OSAC
platform, providing a fulfillment service framework for clusters and virtual machines.

> **Note:** Throughout this guide, `<project-name>` refers to your unique OSAC installation
> name, which is used as the namespace. Replace it with your chosen project name
> (e.g., `user1`, `team-a`, etc.).

## Overview

OSAC (Open Sovereign AI Cloud) provides a streamlined, self-service
framework for provisioning and managing OpenShift clusters and virtual machines. This
installer repository contains the Kubernetes/OpenShift deployment configurations needed
to deploy OSAC components on your infrastructure.

For detailed architecture, workflows, and design documentation, please refer to
[`docs/`](../docs/README.md) at the root of this repository.

The OSAC platform provides:

- **Self-service provisioning** for clusters and virtual machines through a governed API
- **Template-based automation** using Red Hat Ansible Automation Platform
- **Multi-hub support** allowing multiple infrastructure hubs to be managed by a single fulfillment service
- **API access** via both gRPC and REST interfaces for integration with custom tools

This installer uses Helm to manage deployments via an umbrella chart (`charts/osac/`)
with per-environment values files under `values/`.

### Podman Kind node PID limits

On creation and reuse, the installer raises configured Podman node PID limits
below `65536` to `65536`, preserving higher and unlimited settings on every node.
It verifies updates before installing infrastructure and stops on runtime errors.
Plain `dev` honors `KIND_EXPERIMENTAL_PROVIDER`; when unset, it selects Podman if
available, using the invoking user's existing connection. The dev-full/Mac wrapper
retains its existing runtime and connection handling. Docker and other providers
receive no PID-limit changes. Host and ancestor cgroup limits are not checked.

## OSAC Components

The OSAC platform relies on five core components to deliver governed self-service:

1. **Fulfillment Service:**
   The API and frontend entry point used to manage user requests and map them to specific
   templates.

2. **OSAC Operator:**
   An OpenShift operator residing on the Hub cluster (ACM/OCP-Virt). It orchestrates the
   lifecycle of clusters and VMs by coordinating between the Fulfillment Service and the
   automation backend.

3. **Console Proxy:**
   A Kubernetes aggregated API server that provides serial and VNC console access to
   ComputeInstance VMs. Deployed alongside the operator on each hub.

4. **Automation Backend (AAP):**
   Leverages the **Red Hat Ansible Automation Platform** to store and execute the custom
   template logic required for provisioning.

5. **Bare Metal Fulfillment Operator:**
   Kubernetes operator for managing bare-metal hosts. It watches **BareMetalInstance**
   custom resources and reconciles them to their desired state by claiming hosts
   directly from the inventory backends (Metal3, OpenStack, NetBox, BCM) via
   label-based host selectors.
   It also contains a Kubernetes controller that manages bare-metal hosts via OpenStack
   Ironic. It watches **BareMetalInstance** CRs (defined by the Bare Metal Fulfillment Operator)
   and reconciles power state with Ironic.

### Prerequisites & Setup

OSAC depends on a set of supporting components - a cluster management layer, an
identity provider, a message broker, storage, and so on. You have two options for each:

- **Reuse what you have.** The installer does not detect existing installations. To
  use a component you already run (for example cert-manager or AAP), disable the
  corresponding values flag.
- **Let the installer deploy it.** Components not present on the cluster can be
  installed automatically by `make install-infra` when the corresponding values flag is
  enabled. Refer to the [Installer-Managed Components](#openshift-installer-managed-components)
  table below for additional information.

For reference or manual installation, the [`prerequisites/`](prerequisites/) directory
contains example manifests for some components.

> **Warning: Cluster-Wide Impact** If you are using a shared cluster or are not the
> primary administrator, **do not apply these manifests without consultation.** The
> installer and the `prerequisites/` manifests modify cluster-wide settings. Coordinate
> with your cluster administrators before proceeding.

### OpenShift Hard Prerequisites

These must be satisfied before running the installer. Where a row names a values
flag, the installer can provide that requirement instead.

| **Category** | **Requirement** | **Notes** |
| --------------- | ----------------- | ---------------------- |
| **Platform** | Red Hat OpenShift Container Platform (OCP) 4.17 or later | Must have cluster admin access to the hub cluster. |
| **Cluster Management** | Red Hat Advanced Cluster Management (RHACM) 2.17+ | Required for Hosted Control Planes (CaaS). If you want to use RHACM, it must be pre-installed. Otherwise, the installer can deploy a standalone MCE instance — see `mce.enabled` in the [Installer-Managed Components](#openshift-installer-managed-components) table. |
| **CLI Tools** | `oc` (OpenShift CLI) v4.17+<br>`helm` v3.x<br>`git` | Ensure all CLIs are available in your `PATH`. |
| **Container Registry Access** | `registry.redhat.io` and `quay.io` | Verify credentials and pull secrets are valid in the target cluster namespace. |
| **Network / DNS** | Cluster ingress and DNS configured | Required for external access to the fulfillment API, Keycloak, and AAP UI. OpenShift's default ingress controller and wildcard DNS (`*.apps.<domain>`) satisfy this. |
| **Storage** | Dynamic storage class available (e.g., `ocs-storagecluster-cephfs`, `lvms-vg1`) | Required for persistence of OSAC components. If no dynamic storage class exists, the installer can provision one — see `lvms.enabled` in the [Installer-Managed Components](#openshift-installer-managed-components) table. |
| **Permissions** | Cluster-admin access to deploy operators and create CRDs | Limited-access users can only deploy into namespaces configured by the admin. |
| **License Files** | `license.zip` (AAP subscription manifest) | Must be placed in your values directory (e.g., `values/<env>/license.zip`). |
| **Internet Access** | Outbound access to GitHub, `ghcr.io`, and the Helm repositories `https://topolvm.github.io/topolvm` and `https://netbox-community.github.io/netbox-chart/` | Required during installation and updates to fetch chart dependencies, OCI charts, and releases. |
| **Kafka** | Kafka connection | Required on install (preflight check `kafka-access`; a warning on upgrade). Enable `kafka.enabled`, or configure the `service.kafka.connection` ConfigMap/Secret sources for an external broker — see [kafka-configuration.md](../docs/guides/installation/kafka-configuration.md). |
| **Networking Fabric Manager** | A Fabric Manager registration name (e.g., `netris`, `agentless_net`), applied by the admin | Required for bare metal provisioning (CaaS). See [Networking Configuration](#networking-configuration). |

### OpenShift Installer-Managed Components

The installer can deploy the following components by setting the corresponding value
in your infra values file. It does not detect existing installations: if you already
run one of them, disable its flag.

| **Component** | **Values flag** | **Default** | **Bring your own** |
| ------------- | --------------- | ----------- | ------------------ |
| **Keycloak** (authentication / IdP) | `keycloak.enabled` | `true` | The bundled Keycloak is the only supported path via `make install`. The Makefile overrides always derive the issuer URL from the cluster domain (`keycloak-keycloak.$(DOMAIN)/realms/osac`), so disabling this flag and setting `keycloak.hostname` alone does not wire up an external Keycloak. There is no supported values-only path for an external Keycloak. |
| **AAP** (Ansible Automation Platform 2.6, pinned to a specific operator version; the installer approves the initial InstallPlan, and newer versions are not installed automatically) | `aapOperator.enabled` | `true` | Configure instance groups in `aap.instanceGroups`. To use an external AAP instead, see [Using an External AAP Instance](#using-an-external-aap-instance). |
| **cert-manager** | `certManager.enabled` | `true` | Disable if cert-manager is already installed on the cluster. |
| **Kafka** (AMQ Streams / Strimzi) | `kafka.enabled` | `false` | Enable to deploy an in-cluster Kafka. Leave disabled and configure an external broker via [kafka-configuration.md](../docs/guides/installation/kafka-configuration.md). |
| **LVMS** (local volume storage) | `lvms.enabled` | `false` | Enable to deploy LVM Storage as the dynamic storage backend. |
| **MetalLB** (bare-metal load balancer) | `metallb.enabled` | `false` | Enable if the cluster has no load balancer. Not needed on OpenShift clusters with cloud provider LB support. |
| **MCE** (MultiCluster Engine) | `mce.enabled` | `false` | Enable only when this installation owns the MCE lifecycle. Leave disabled when RHACM or an existing MCE is already present. |
| **CNV / OCP-Virt** (VMaaS only) | `cnv.enabled` | `false` | Enable to deploy OpenShift Virtualization for VM as a Service. |
| **trust-manager** | `trustManager.enabled` | `true` | Set `trustManager.upstream.enabled: true` if trust-manager is already installed on the cluster. Setting `trustManager.enabled: false` also drops the chart's trust-manager Certificate and Issuer. |
| **EVPN** (FRR routing, NMState) | `evpn.enabled` | `false` | Enable for EVPN networking. Set `evpn.nmstate.install: false` when the NMState operator is already installed. |

## Installation

### Obtaining an AAP License (Subscription Manifest)

The AAP license is a **Subscription Manifest** (a `.zip` file), not a key file. To
obtain it:

1. **Log in** to the [Red Hat Customer Portal](https://access.redhat.com/).
2. **Navigate** to **Subscriptions** > **Subscription Allocations**.
3. **Create or select an allocation:** If you haven't created one, click
   "New Subscription Allocation" and set the type (usually "Satellite 6.x").
4. **Add entitlements:** Click on your allocation, go to the **Subscriptions** tab,
   and add your Ansible Automation Platform subscriptions.
5. **Download:** Click **Export Manifest** to download the `.zip` file.

Place the downloaded `license.zip` file in your values directory (e.g., `values/dev/license.zip`).

### Pre-Installation Steps

#### 1. Build Chart Dependencies

In the `osac` mono-repo, component charts are sibling directories referenced via
`file://` in the umbrella `Chart.yaml`. Build dependencies before installing:

```bash
make helm-deps
```

Infrastructure installation and chart validation download the TopoLVM version pinned in
[`charts/osac-infra/Chart.yaml`](charts/osac-infra/Chart.yaml) if its
archive is missing. Downloaded chart archives are ignored by Git.
`make helm-deps` builds only the OSAC and devstack dependencies;
`make helm-component-deps` builds the component chart dependencies used by the
standalone render checks. Helm requires
the TopoLVM archive when rendering or installing `osac-infra`, even when
`topolvm.enabled` is false; the applicable targets prepare it automatically.

#### 2. Populate Local Secrets

Ensure your values directory contains the necessary secret files:

- **AAP License:** Place `license.zip` in `values/<env>/`
- **Pull Secret:** Place `pull-secret.json` in `values/<env>/`

### Installation

OSAC installs in three phases via `make install`. Each phase's outputs are
the next phase's inputs — this is required because Helm validates all templates
before applying any, and later phases depend on CRDs and secrets that earlier
phases create. See [docs/helm-deployment-guide.md](docs/helm-deployment-guide.md)
for a detailed explanation.

```bash
# Full install (infra + osac)
make install PLATFORM=openshift PROFILE=<profile> NS=<namespace>

# Or run phases individually:
make install-infra PLATFORM=openshift PROFILE=<profile> NS=<namespace>   # Infrastructure (operators, certs, Keycloak)
make install-osac  PLATFORM=openshift PROFILE=<profile> NS=<namespace>   # OSAC application
```

| Variable | Description |
| ---------- | ------------- |
| `PLATFORM` | `kind` or `openshift` (required) |
| `PROFILE` | `dev`, `dev-full`, `vmaas-ci`, `bmaas-ci`, `caas-ci`, or `full-ci` (required; `dev-full` is kind only) |
| `NS` | Target namespace (required) |
| `EXTRA_HELM_ARGS` | Extra `--set`/`--set-string` args for the OSAC chart only |
| `KIND_FAKE_CRDS` | Install placeholder APIs on Kind (default `true`); native-provider suites set `false` |
| `DRY_RUN=1` | Render all releases from `make install` with `helm template`; no cluster connections or cluster commands are used |
| `DRY_RUN_CLUSTER_DOMAIN` | Cluster ingress domain required for an OpenShift dry run |
| `DRY_RUN_OCP_VERSION` | OpenShift major.minor version required for an OpenShift dry run, e.g. `4.20` |

To preview the full Kind install without making cluster changes:

```bash
make install PLATFORM=kind PROFILE=dev NS=osac DRY_RUN=1
```

For OpenShift, provide the cluster-specific values explicitly because dry-run
mode does not query the cluster:

```bash
make install PLATFORM=openshift PROFILE=vmaas-ci NS=osac DRY_RUN=1 \
  DRY_RUN_CLUSTER_DOMAIN=apps.example.com DRY_RUN_OCP_VERSION=4.20
```

`DRY_RUN=1` routes the composite target through `helm template` for every
release. It skips Kind cluster creation, `oc`/`kubectl` operations, and the
dev-full host setup script. Since `helm template` does not connect to a cluster,
no Kubernetes resources are changed. The generated manifests are printed to
the terminal; `EXTRA_HELM_ARGS` still applies to the OSAC chart. Do not include a
Helm `--dry-run` flag in `EXTRA_HELM_ARGS`; rendering is intrinsic to this mode.

`EXTRA_HELM_ARGS` is parsed as a shell-word list without shell evaluation:
whitespace separates arguments, and single quotes, double quotes and
backslashes group or escape characters, but `$(...)`, backticks, `$VAR`
references and globs stay literal. Let your shell expand them before `make`
runs (the examples in this file quote values for that reason). Unlike
`EXTRA_HELM_ARGS`, the `INFRA_VALUES_EXTRA` and `INSTANCE_VALUES_EXTRA` values
file lists are expanded unquoted by the recipe, so a path containing
whitespace cannot be passed through them.

#### Disconnected installations (mirror registry)

Every Helm-rendered OSAC image can be redirected to a local mirror with
`global.imageRegistry`. When the value is empty (the default), image
references are unchanged. When set, the original registry host is replaced
while the repository path, tag, and digest are preserved:

```text
ghcr.io/osac-project/osac-operator:0.6.0
  -> mirror.example.com:8443/osac-project/osac-operator:0.6.0

quay.io/sclorg/postgresql-18-c10s@sha256:...
  -> mirror.example.com:8443/sclorg/postgresql-18-c10s@sha256:...
```

On OpenShift, prefer `ImageDigestMirrorSet`/`ImageTagMirrorSet` for
cluster-wide mirroring, including OLM catalogs and operator images. Use
`global.imageRegistry` when the Helm release itself must carry the mapping:
Kind/upstream Kubernetes, standalone charts, tenant-side releases, or
installations that do not own the cluster-wide image configuration. The two
can coexist; the default empty value leaves IDMS/ITMS installs unchanged.

The value is a registry host with an optional path and no scheme, for example
`mirror.example.com:8443` or `mirror.example.com:8443/osac`. Single-label
hosts require an explicit port (for example `registry:5000`), and repository
path segments must be lowercase. Keep individual image values at their
original upstream references and let the chart apply the prefix; pre-applying
it would double the prefix or break the repository path.

Set it in both installer values files so it reaches every release:

```yaml
# values/<env>/infra.yaml: osac-infra and osac-deps
global:
  imageRegistry: mirror.example.com:8443
```

```yaml
# values/<env>/instance.yaml: osac and, for dev-full, osac-devstack
global:
  imageRegistry: mirror.example.com:8443
```

Mirror each image under the same repository path and tag or digest shown in
the rendered manifests. For a digest-pinned image, mirror by digest as well;
retagging a digest-pinned image changes its identity and breaks the pull.

The mirror registry must be reachable from every cluster node. Add its CA to
the cluster-wide trust bundle (`image.config.openshift.io/cluster`
`additionalTrustedCA` or the node trust store) and add its credentials to the
cluster pull secret (or link a pull secret to the workload service accounts).
The charts do not create registry credentials.

Known limitations:

- NetBox (an `osac-infra` dependency) honors `global.imageRegistry`, but its
  Bitnami subcharts refuse substituted images unless you explicitly opt in to
  `netbox.global.security.allowInsecureImages=true`. That opt-in disables
  Bitnami's image-source validation for the whole NetBox release, including
  its PostgreSQL/Valkey subcharts, so keep the mirror mapping exact and
  digest-pinned. Keep the flag enabled for as long as the mirrored references
  are in use; reverting it makes the next NetBox install fail the same
  image-source validation. NetBox's Helm test pod bypasses the
  shared image helper; set
  `netbox.test.image.repository=<registry>/busybox` as well. For example:

  ```yaml
  netbox:
    global:
      security:
        allowInsecureImages: true
    test:
      image:
        repository: mirror.example.com:8443/busybox
  ```

- TopoLVM does not honor `global.imageRegistry`. When enabling it, set
  `topolvm.image.repository=<registry>/topolvm/topolvm-with-sidecar` (and any
  `topolvm.image.csi.*` sidecar images you override).
- The AWX operator subchart used by `osac-devstack` hardcodes
  `quay.io/ansible/awx-operator` and `gcr.io/kubebuilder/kube-rbac-proxy`.
  Mirror those two images and rewrite the subchart, or install it from a
  mirrored copy.
- Prerequisite charts and operators installed outside these charts
  (cert-manager, trust-manager, Envoy Gateway, Strimzi, AAP, LVMS, CNV, MCE,
  MetalLB) pull their own images and catalog content. Mirror them with the
  standard OpenShift disconnected procedure and point their chart values or
  `CatalogSource` objects at the mirror.
- User-supplied artifacts are not rewritten, including
  `DiskImage.spec.source_ref`, OpenShift release images referenced by
  cluster orders, and operator-generated operand images. Mirror those through
  the standard OpenShift disconnected workflow.
- The static manifests under [`prerequisites/`](prerequisites/) are applied
  directly with `oc`, not rendered by Helm; update their image references to
  the mirror when using that path instead of the charts.

The render tests verify chart output, not a deployed mirrored installation.
Real image pulls, `--wait` failures, and post-install hooks through a mirror
remain an open verification gap tracked in
[`docs/testing/osac-installer.md`](../docs/testing/osac-installer.md).

#### Two-cluster VMaaS installation (OpenShift)

Use `install-multicluster` when OSAC management services run on one cluster and
VM workloads run on another. The target prepares LVMS, OpenShift Virtualization,
and remote access on the workload cluster, then installs OSAC on management.
During `install-osac`, the installer uses the supplied workload kubeconfig to
create the remote-access Secret after the management namespace exists, then
mounts it into the operator and configures AAP with its name and key.
The `vmaas-ci` profile is required because remote mode cannot run the CaaS
cluster controller in the same operator instance.

```bash
make install-multicluster \
  PLATFORM=openshift PROFILE=vmaas-ci NS=osac \
  KUBECONFIG=/path/to/management.kubeconfig \
  REMOTE_KUBECONFIG=/path/to/workload.kubeconfig
```

`KUBECONFIG` selects the management cluster and is forwarded to the regular
installer targets; if it is already exported in your shell, omit that Make
argument. `REMOTE_KUBECONFIG` selects the workload cluster. Both clusters must
be distinct OpenShift clusters with cluster-admin access. The target requires
the AAP license at
`values/vmaas-ci/license.zip`. `REMOTE_STORAGE_CLASS` defaults to `lvms-vg1`;
`REMOTE_KUBECONFIG_SECRET_NAME` and `REMOTE_KUBECONFIG_SECRET_KEY` default to
`osac-remote-kubeconfig` and `kubeconfig`. The management cluster keeps its
LVMS configuration for OSAC Hub needs. The workload cluster gets its own LVMS
and CNV setup for VM workloads. The staged kubeconfig uses the API server from
`REMOTE_KUBECONFIG` by default.
Set `REMOTE_API_ADDRESS` only when management-cluster workloads need a different
reachable endpoint; the installer verifies the generated kubeconfig can
authenticate before staging it.

Prepare the workload cluster independently when you want to separate that work
from the management installation:

```bash
make prepare-remote-cluster NS=osac \
  REMOTE_KUBECONFIG=/path/to/workload.kubeconfig

make install-infra PLATFORM=openshift PROFILE=vmaas-ci NS=osac \
  KUBECONFIG=/path/to/management.kubeconfig \
  INFRA_VALUES_EXTRA="-f values/vmaas-ci/multicluster-infra.yaml"

make install-osac PLATFORM=openshift PROFILE=vmaas-ci NS=osac \
  KUBECONFIG=/path/to/management.kubeconfig \
  REMOTE_KUBECONFIG=/path/to/workload.kubeconfig
```

`prepare-remote-cluster` only changes the workload cluster and needs no
management kubeconfig. `install-osac` creates the management Secret after
confirming the target namespace exists; it also sets the operator and AAP chart
values for remote-cluster mode. The combined `install-multicluster` target runs
these steps in order and validates the inputs once for the whole flow: the two
phase targets are invoked with the same values, so their own copies of the
input-validation gate are skipped instead of repeating every render.

The staged `osac-remote-access` service-account token requests a 365-day
lifetime (`--duration=8760h`); the workload API server may cap the issued
lifetime. The token is not renewed automatically. Before it expires, rerun the
`make install-osac` command above with the current workload kubeconfig. This
mints a replacement token and updates the management-cluster Secret. The
operator watches the mounted kubeconfig and restarts when it changes;
subsequent AAP jobs use the updated Secret.

The existing `make install ...` command continues to install a single-cluster
OSAC deployment. `scripts/setup-remote-cluster.sh prepare` prepares only the
workload cluster. Without arguments, the script retains the existing
post-install configuration flow.

#### CaaS integration tests

```bash
make test PLATFORM=kind PROFILE=dev NS=osac SUITE=caas
```

See the [CaaS guide](../tests/integration/caas/README.md).

#### Full local dev environment (`PROFILE=dev-full`, kind only)

`PROFILE=dev` on kind stands up only the control plane (cert-manager,
envoy-gateway, PostgreSQL, Keycloak, OpenBao, fulfillment-service, operator) —
the same footprint the integration tests use. `PROFILE=dev-full` is a **superset**:
it runs that identical chart-based install, then layers on everything needed for
the end-to-end "create a VM from the UI" experience:

```bash
make install PLATFORM=kind PROFILE=dev-full NS=osac
```

New dev-full clusters use Kind's default node image. On Apple Silicon, before
installing the `osac-devstack` release, the installer checks that the API
server reports v1.36 or later and that all Kind nodes are `arm64`; these are
prerequisites for the ARM compatibility policy. If an existing cluster's API
server is older, upgrade its Kubernetes version or recreate it; if its nodes
are not `arm64`, recreate the cluster:

```bash
make uninstall PLATFORM=kind PROFILE=dev-full NS=osac
make install PLATFORM=kind PROFILE=dev-full NS=osac
```

Recreating dev-full also removes its disposable TopoLVM storage.

Linux dev-full does not run this compatibility check and does not require
Kubernetes v1.36.

The ARM compatibility policy is enabled only on Apple Silicon dev-full
installations, after the installer confirms all Kind nodes report `arm64`. The
binding applies to OSAC tenant namespaces, where the dev-full flow creates VM
resources. It removes SMM and Hyper-V domain settings from KubeVirt VM creates
and updates. Existing VMs are unchanged until they are updated or recreated
after the policy is installed. Linux dev-full and `PROFILE=dev` do not install
the policy.

The devstack release uses client-side apply so AWX can manage its resources.
On Helm 4, the installer passes `--server-side=false` without
`--force-conflicts`; combining these flags prevents initial AWX CRD creation.
Helm 3 uses its default client-side behavior. The OSAC platform release retains
its separate Helm 4 server-side conflict handling.

Rerunning the install reuses the existing Kind cluster and its TopoLVM storage.
If node containers are stopped (for example, after a host reboot), the installer
prepares TopoLVM, starts those nodes through the selected container runtime, and
waits for the Kubernetes API before proceeding with Helm. Running nodes are
left running, and existing kubelet credentials are retained.

On Apple Silicon, `make install` builds and loads the dev-full OSAC images
natively after installing infrastructure and before deploying the charts. This
keeps the chart image references unchanged while avoiding registry architecture
gaps. The build covers operator, fulfillment, metering, AAP execution
environment, and UI images. It also builds the ARM64 OpenShift CLI dependency
used by the AAP image. Set `CONTAINER_TOOL=docker` when using Colima so the
build and Kind cluster use the same Docker context:

```bash
make install PLATFORM=kind PROFILE=dev-full NS=osac CONTAINER_TOOL=docker
```

The `kind-build-load-images` target runs the same native builds and loads when a
dev-full cluster already exists and only the local images need refreshing:

```bash
make kind-build-load-images PLATFORM=kind PROFILE=dev-full NS=osac \
  CONTAINER_TOOL=docker
```

`kind-load-images` remains available to load already-built images without
rebuilding. On Apple Silicon, the AAP execution environment builds natively as
`linux/arm64`; no multi-architecture build is needed for a local Kind cluster.
After changing a component, use its `image-build` target followed by
`kind-load-images`, or rebuild and load all five images with
`kind-build-load-images`. Loaded images are restarted only for workloads that
use one of the local image references. Component image-load targets default to
`PROFILE=dev-full`; use `PROFILE=dev` for an ordinary Kind cluster. Image
loading checks the required tools and cluster availability without requiring
KVM or the virtualization install tools. `CONTAINER_TOOL` selects the runtime
unless `KIND_EXPERIMENTAL_PROVIDER` is set.

Mac `dev-full` also prepares a separate ARM64 Fedora guest disk from a pinned
upstream container-disk digest. Its boot configuration includes `pci=nomsi` to
avoid the PCI interrupt hang seen with nested virtualization on Apple Silicon.
The build customizes the disk offline using a software-emulated libguestfs
appliance; it does not need working nested KVM. The first build downloads the
image and customization tools. Later builds reuse the container build cache.

`install-devstack`, including when run by `install`, prepares and loads
`localhost/osac-dev/fedora-arm64:pci-nomsi-v1` into every Kind node. CDI's node
pull method uses the loaded image with its `IfNotPresent` policy. The local
catalog registers it as `fedora-mac-arm64`, advertising ARM64 only, and makes it
the editable default for `linux-vm`. Rerunning the catalog hook updates this
default on an existing deployment; it does not replace existing VM disks.
To refresh only the development guest image:

```bash
make kind-prepare-fedora-image PLATFORM=kind PROFILE=dev-full NS=osac
```

This preparation runs only for Apple Silicon `kind/dev-full`. Linux development
and product deployments keep their existing images. Custom images selected by
the user are not modified. A running guest still requires nested KVM support
from the Mac container runtime; the image workaround does not provide it.

#### Netris + CUDN EVPN CI overlays

Netris networking is an overlay on the service profile, not a separate
deployment profile. The Netris CI workflows layer one values file after the
base profile:

| Deployment suite | Base profile | Netris overlay | `k8sManager` |
| --- | --- | --- | --- |
| VMaaS | `vmaas-ci` | `values/vmaas-ci/netris.yaml` | `cudn_evpn` |
| BMaaS | `bmaas-ci` | `values/bmaas-ci/netris.yaml` | none |
| Full and stretched | `full-ci` | `values/full-ci/netris.yaml` | `cudn_evpn` |

The overlay enables provider networking and selects the managers. Supply the
site-specific settings in a private values file, which the Netris backend of
osac-test-infra generates as `netris-runtime.yaml` (gitignored):

```yaml
global:
  networking:
    excludedIpv4Cidrs:
    - 192.0.2.0/24        # management, provisioning and node networks
aap:
  instanceGroups:
    networkFulfillment:
      config:
        NETRIS_CONTROLLER_URL: "https://netris.example.com"
        NETRIS_SITE_ID: "1"
        NETRIS_TENANT_ID: "1"
      secret:
        NETRIS_PASSWORD: "<password>"
```

```bash
make install PLATFORM=openshift PROFILE=vmaas-ci NS=osac \
  INFRA_VALUES_EXTRA="-f evpn.private.yaml" \
  INSTANCE_VALUES_EXTRA="-f values/vmaas-ci/netris.yaml -f netris-secrets.local.yaml"
```

With `evpn.enabled: true` in an infra values file, the installer configures the
OpenShift side of EVPN: FRR, route advertisements, NMState, per-node uplink and
VTEP addresses, the `tenant-vtep`, and fabric BGP sessions. Replace the sample
node, interfaces, addresses, and ASNs with values from the cluster and fabric
admins:

```yaml
evpn:
  enabled: true
  nmstate:
    install: true
    channel: stable
  configureClusterNetwork: true
  vtepCIDR: 10.200.255.0/24
  bgp:
    asn: 4209999999
    acceptPrefixes:
      - 10.200.0.0/16
    activeActive: false
    activeBackup: false
    waitForEstablished: true
    timeoutSeconds: 900
  nodes:
    - name: worker-0
      vtepIP: 10.200.255.1
      uplinks:
        - interface: ens6
          address: 169.254.133.2/31
          peerAddress: 169.254.133.3
          peerASN: 4200300002
```

Set `evpn.bgp.activeActive: true` to enable FRR's `as-path multipath-relax`
and `maximum-paths 16` for IPv4 unicast. For numbered uplinks, also set each
`address` to the interface's static CIDR. The chart sets each interface's
NMState `prefix-route-metric` to `100`, so FRR resolves those peers at equal
IGP cost without adding duplicate static routes. Unnumbered peers use IPv6
link-local next hops and retain the node's route costs. The default `false`
restores NMState's default metric and removes any obsolete metric routes.
FRR still installs only paths that meet its other multipath eligibility checks.

For active/backup forwarding, set `evpn.bgp.activeBackup: true` instead; it is
mutually exclusive with `activeActive`. Set `role: active` or `role: backup`
on every node uplink; each node needs exactly one active neighbor and at least
one backup. frr-k8s attaches its own per-neighbor `<peer>-in` and `<peer>-out`
route-maps in `address-family ipv4 unicast` and applies them after the chart's
raw block, so the chart adds a `permit 1` entry to those generated maps instead
of attaching route-maps of its own: the inbound entry matches remote fabric VTEP
`/32` routes from `acceptPrefixes` and sets local preference to 200 on active
neighbors or 100 on backups, and the backup outbound entry prepends the node ASN
three times. L2VPN EVPN route-maps apply the same preferences without prefix
matching so they cover every EVPN route, and the active peer gets an explicit
outbound map as well. The L2VPN EVPN address family also activates the EVPN
neighbors and advertises VNIs.

frr-k8s treats interface-based unnumbered neighbors as dual-stack and generates
IPv6 deny prefix-lists for them. Those lists filter IPv6 unicast routes only:
RFC 5549 IPv4 routes are accepted through the IPv4 unicast `<peer>-in` map, and
IPv6 link-local next hops are resolved independently of the route-map policy.
The chart does not add or modify any IPv6 prefix-list.

```yaml
evpn:
  enabled: true
  vtepCIDR: 10.200.255.0/24
  bgp:
    asn: 4209999999
    acceptPrefixes: [10.200.0.0/16]
    activeBackup: true
  nodes:
    - name: worker-0
      vtepIP: 10.200.255.1
      uplinks:
        - interface: ens5f0
          peerAddress: 169.254.133.1
          peerASN: 4200300002
          role: active
        - interface: ens5f1
          peerAddress: 169.254.133.3
          peerASN: 4200300003
          role: backup
```

Active-backup policy covers both address families: the merged IPv4 unicast
`<peer>-in` entry prefers the active neighbor for remote VTEP `/32` routes, and
`EVPN-ACTIVE-IN`/`EVPN-BACKUP-IN` do the same for L2VPN EVPN routes. The backup
prepends the node ASN on both outbound paths.

Unnumbered peers accept the same policy. The ACLs are `EVPN-REMOTE-VTEPS`
(chart-owned, built from `acceptPrefixes`) and the frr-k8s generated
`<interface>-inpl-ipv4` and `<interface>-allowed-ipv4` lists:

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

BFD is opt-in. Set `evpn.bgp.bfdProfile` (and optionally the timer values) to
attach a profile to every uplink peer:

```yaml
evpn:
  bgp:
    bfdProfile: evpn-underlay
    bfdReceiveInterval: 300
    bfdTransmitInterval: 300
    bfdDetectMultiplier: 3
```

The chart does not set `ebgp-multihop` on numbered underlay peers, so FRR uses
single-hop BFD (UDP 3784) on those directly connected links and on unnumbered
IPv6 link-local links. Configure the fabric side for single-hop BFD as well.
When a BFD profile is set and `evpn.bgp.waitForEstablished` is true (the
default), the configure-EVPN hook waits for `bfdStatus: Up` in addition to
`bgpStatus: Established`.

The Netris fabric side stays external: the fabric admin configures the links,
VTEP range, and switch-side node ASN. VMs use the cluster DNS that
OVN-Kubernetes DHCP gives on the primary network, and OSAC configures no
per-resource DNS. Bare metal gets its resolver (default 8.8.8.8) from the
default DHCP option set of the Netris installation, a provider install step.

On top of `dev`, `dev-full` adds virtualization, AWX, and seeded test data using
the `osac` and `osac-devstack` releases plus `scripts/dev-full/`:

- **Virtualization** — Multus CNI + bridge plugin, KubeVirt (operator + CR, `l2bridge`
  binding), CDI
- **AWX** — the open-source AAP backend the operator drives: awx-operator + instance,
  configured with an inventory, a project (`github.com/osac-project/osac.git`,
  playbooks under `osac-aap/`), all 35 production job templates assigned to the
  OSAC AAP execution environment, production-named inventory groups backed by
  localhost on Kind, a Kubernetes credential, and the `awx-token` secret the operator reads.
  That execution environment is built from `osac-aap/collections/requirements.yml`,
  including `vastdata.vms`; dev-full pulls `ghcr.io/osac-project/osac-aap:latest`
  unless a locally built image with that tag has been loaded into Kind.
- **OSAC UI** — deployed by the tracked `osac-ui` chart dependency in the
  `osac-devstack` release; the release adds a Kind-only Gateway API `HTTPRoute`
  to the shared Envoy Gateway and disables the OpenShift Route.
- **Seeded catalog** — a `fedora` disk image, `u1-small/medium/large` instance types,
  the `osac.templates.ocp_virt_vm` template, and a `linux-vm` catalog item (shared/global
  objects; networking is per-tenant and auto-provisioned, see below)
- **Ready-to-use tenant** — `provision-tenant.sh` creates a DB tenant (`tenant1`) via the
  private gRPC Tenants API, a matching enabled Keycloak organization, and adds the dev
  users (`tenant1_user`, `tenant1_admin`) as organization members so their tokens carry
  the `organization` claim needed to create resources. Creating the tenant auto-provisions
  its default VirtualNetwork + Subnet + SecurityGroup via tenant onboarding, so those are
  ready without manual seeding.

Both Kind profiles set `global.networking.provisioningEnabled: false`, so
networking resources reconcile as `ProvisioningDisabled` without a fabric
provider or Netris credentials. In this mode, KubeVirt VMs run in the Tenant
namespace on Kind's default pod network with masquerade. The dev-full hook does
not wait for provider-created Subnet namespaces or CUDNs. This supports local
UI-to-VM development; fabric networking, ExternalIP routing, and NAT require a
provider-enabled cluster and are not exercised by Kind dev-full.

**Prerequisites** (`dev-full` checks these with `scripts/dev-full/kind-runtime.sh check`):

- **Both Kind profiles** need `python3` on `PATH` for `make install-infra` and
  full deployments.
- A **rootful** container runtime, because KubeVirt chowns `/dev/kvm`:
  - **Linux host** — rootful Podman (using `sudo` or an accessible rootful socket) or Docker.
    Makefile targets and installation scripts prompt for your sudo password when
    authentication is needed, including after credentials expire during an
    install. Rootless Podman, including the socket started by
    `systemctl --user start podman.socket`, cannot provide the TopoLVM loop device
    and volume group used by this profile.
  - **macOS** — Docker Desktop or Podman Desktop. For Podman, start its machine and
    verify `podman info` succeeds before installing.
- **Apple Silicon image builds** — `uv`, required to build the local AAP
  execution environment. The dev-full preflight checks for it before creating
  the Kind cluster.
- **`/dev/kvm`** present (Linux), **`fs.inotify.max_user_instances >= 256`**, and
  `kind`, `helm`, `kubectl`, `jq`, `curl`, and `openssl` on `PATH`
- Override runtime detection with `KIND_EXPERIMENTAL_PROVIDER=docker|podman`.
  On Apple Silicon, an explicit `CONTAINER_TOOL=docker|podman` selects the same
  runtime for installer operations when `KIND_EXPERIMENTAL_PROVIDER` is unset;
  the latter takes precedence when both are provided.

For a Podman-backed install, select Podman explicitly and use a rootful Podman
runtime on Linux:

```bash
export CONTAINER_TOOL=podman
export KIND_EXPERIMENTAL_PROVIDER=podman
make install PLATFORM=kind PROFILE=dev-full NS=osac
```

On Apple Silicon, the container runtime's Linux VM may not expose `/dev/kvm`.
In that case the launcher remains Pending with
`Insufficient devices.kubevirt.io/kvm`. Check the runtime before testing VMs:

```bash
podman machine ssh -- ls -l /dev/kvm
```

The runtime must expose working nested virtualization. KubeVirt v1.9.1 on
ARM64 permits only the `host-passthrough` CPU model, so enabling software
emulation does not provide a working fallback for that version.

`dev-full` installs TopoLVM as the tenant `local` storage backend. Before Kind
is created, `kind-runtime.sh` prepares a disposable sparse disk (20 GiB by
default), the `vg1` volume group, and an external `lvmd` process. Set
`TOPOLVM_BACKING_SIZE` in the script's environment to a positive byte count or
integer binary size such as `40G` to change the disk size. Make forwards the
same setting when it invokes the script:

```bash
TOPOLVM_BACKING_SIZE=40G make install PLATFORM=kind PROFILE=dev-full NS=osac
```

Changing the configured size requires removing the existing dev-full Kind
cluster and its local storage before reinstalling. Linux stores these at
`/var/lib/osac-dev-full/topolvm` on the host. Docker Desktop and Podman Desktop
store them at the same path inside the selected Linux VM. Podman Desktop needs
a rootful machine; switch the machine to rootful mode in Podman Desktop and
restart it before installing.

The local storage helper detects the device-mapper block-device major inside
the selected container runtime and grants access to that major. Rerunning
`make install-infra PLATFORM=kind PROFILE=dev-full NS=osac` recreates an
existing `lvmd` helper whose image or device rule does not match, preserving
the backing disk and volume group. The helper image disables LVM's
`activation/udev_rules` and `activation/udev_sync` settings because no udev
daemon runs inside it; LVM creates device nodes and symbolic links directly.

After updating local storage scripts, refresh the helper and verify its settings:

```bash
KIND_PROFILE=dev-full KIND_EXPERIMENTAL_PROVIDER=podman \
  bash scripts/dev-full/kind-runtime.sh create-cluster osac-dev \
  kind-config-dev-full.yaml "$HOME/.kube/osac-dev-kind-root.kubeconfig"
sudo podman exec osac-dev-full-topolvm-lvmd \
  lvmconfig --type full activation/udev_rules activation/udev_sync
```

Both settings should report `0`. Use your existing cluster name and kubeconfig
path if they differ; the wrapper reuses that cluster.

The `topolvm-provisioner` StorageClass is not the cluster default. Kind's
`standard` class remains the default for dev-stack components such as AWX
PostgreSQL. OSAC registers the existing `local` storage tier. AWX's storage
templates create a tenant-labeled class for that tier, and the operator passes
the tenant's resolved class to compute provisioning. When reusing storage after
a container-runtime reboot, the setup helper reactivates the existing logical
volumes after checking that the volume group belongs to its backing file.
The devstack grants CDI read-only access to Kind's placeholder OpenShift Route
API. Without that permission, CDI's informer cache cannot synchronize and
DataVolumes remain without PVCs, leaving VMs in `ErrorPvcNotFound`.
Local AWX jobs receive `OSAC_STORAGE_CONFIG_NAMESPACE` from the selected OSAC
namespace so they can find storage config Secrets without a mounted
service-account namespace file.

Kind mounts are fixed when the cluster is created. If `install-infra` finds an
existing cluster without the required dev-full TopoLVM mounts, it stops with an
instruction to recreate the cluster and leaves it intact. Run the dev-full
uninstall and install sequence to recreate it. Uninstalling dev-full also stops
`lvmd` and removes the `vg1` backing file and volumes; treat this local storage
as disposable.

After installation, check the classes and TopoLVM workloads:

```bash
kubectl get storageclass standard topolvm-provisioner
kubectl get pods -n osac-infra -l app.kubernetes.io/name=topolvm
```

To exercise provisioning, create a PVC with a pod that consumes it. The class
uses `WaitForFirstConsumer`, so the PVC binds after a pod is scheduled:

```bash
kubectl apply -n osac -f - <<'EOF'
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: topolvm-smoke
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: topolvm-provisioner
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: topolvm-smoke
spec:
  containers:
    - name: test
      image: busybox:1.36
      command: ["sh", "-c", "touch /data/smoke && sleep 3600"]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: topolvm-smoke
EOF
kubectl wait --for=condition=Bound pvc/topolvm-smoke -n osac --timeout=5m
kubectl wait --for=condition=Ready pod/topolvm-smoke -n osac --timeout=5m
kubectl delete pod,pvc topolvm-smoke -n osac
```

On an Apple Silicon Mac, either Kind profile automatically builds an arm64
replacement for `quay.io/openshift/origin-cli:4.20.0` with the selected
container runtime and loads it into the kind cluster before installing Helm
charts. No manual image setup is required.

`dev-full` uses the normal `ghcr.io/osac-project/...:latest` image references, so
the rendered deployment does not need a development-only registry name. The
profile uses `IfNotPresent`: Kubernetes uses an image loaded in the node and does
not pull it again, while still allowing a partial deployment to pull an image
that has not been built locally.

**Endpoints** (via the kind port mappings; every `*.localhost` name resolves to
127.0.0.1 automatically, so no `/etc/hosts` editing is needed):

- OSAC UI — `http://ui.osac.localhost:8080`
- AWX UI — `http://awx.awx.localhost:8080` (admin password:
  `kubectl -n awx get secret awx-admin-password -o jsonpath='{.data.password}' | base64 -d`)
- Keycloak — `https://keycloak.osac.localhost:8443`
- OSAC API — `https://fulfillment-api.osac.localhost:8443` (TLS Passthrough, SNI via Envoy)

**Log in** to the UI as `tenant1_user` (or `tenant1_admin`). The password is the
Keycloak dev-fixtures `default-user-password`:
`kubectl -n keycloak get secret keycloak-admin-credentials -o jsonpath='{.data.default-user-password}' | base64 -d`.
Both users are members of the `tenant1` organization, so they can immediately create
compute instances on the auto-provisioned default network.

Tear down everything (including the kind cluster, via the same runtime wrapper):

```bash
make uninstall PLATFORM=kind PROFILE=dev-full NS=osac
```

#### Configure Values

Each profile has two values files under `values/<profile>/`:

```bash
mkdir -p values/<project-name>
cp values/dev/infra.yaml values/<project-name>/infra.yaml
cp values/dev/instance.yaml values/<project-name>/instance.yaml
# Edit to match your cluster (see values file comments for guidance)
```

Prerequisites (cert-manager, AAP, LVMS, MetalLB, CNV, MCE) are installed
automatically by Phase 1. Each is gated by a values toggle (e.g.,
`certManager.enabled: true`). See [prerequisites/README.md](prerequisites/README.md)
for details on what each prerequisite provides. For a custom MetalLB
**IPAddressPool**, see [MetalLB address pool](#metallb-address-pool) below.

Standalone MCE is disabled by default. Set `mce.enabled: true` in the
infrastructure values when this installation owns its lifecycle; the `caas-ci`
profile does so explicitly. Leave it `false` when RHACM or an existing MCE
installation owns the lifecycle. The disabled state also suppresses the
temporary Assisted image override resources. With OSAC-owned MCE, the existing
hook disables agent-wide HyperShift auto-import while preserving other MCE
settings, then waits for the agent rollout. On existing hubs the administrator
configures and verifies that policy before enabling CaaS. AAP doesn't read or
change the policy; it registers only opted-in templates. See
[CaaS ACM registration policy](../docs/guides/installation/helm-deployment-guide.md#caas-acm-registration-policy)
for setup and shared-hub implications.

#### MetalLB address pool

MetalLB supplies **LoadBalancer** IPs for CaaS (hosted control planes and
similar services). Phase 1 installs the operator when `metallb.enabled: true`
in your infrastructure values; the `osac-infra` chart applies the
`caas-address-pool` **IPAddressPool** and runs the configure-metallb hook after
the operator is ready.

**Custom pool (recommended for production):** set explicit addresses in
`values/<project-name>/infra.yaml`. The chart default is
`192.168.100.240-192.168.100.250`; replace it with unused IPs on your node
L2 network. Each entry follows MetalLB `spec.addresses` syntax:

- IPv4 **CIDR** (for example `10.20.30.0/28`)
- **Inclusive range** (for example `10.20.30.100-10.20.30.110`)
- A **single** address as **`/32`** (for example `10.20.30.50/32`)

```yaml
metallb:
  enabled: true
  addresses:
    - 10.20.30.100-10.20.30.110
    - 10.20.30.200/32
```

Leave `derivePoolFromNodeIP: false` (the default) so the hook keeps this pool
after install. Verify the pool on the cluster:

```bash
oc get ipaddresspool caas-address-pool -n metallb-system -o yaml
```

**Optional node-derived range (labs and CI):** when every node shares a subnet
and you want the pool built from the first node's **InternalIP**, set
`derivePoolFromNodeIP: true` and optionally adjust the last octets (defaults
`240` and `250`). The hook patches the pool to
`{subnet}.poolRangeStart-{subnet}.poolRangeEnd`. `poolRangeStart` must be less
than `poolRangeEnd`. The `caas-ci`, `full-ci`, and `vmaas-ci` profiles enable
this for automated environments; production installs should use explicit
`addresses` instead.

```yaml
metallb:
  enabled: true
  derivePoolFromNodeIP: true
  poolRangeStart: 240
  poolRangeEnd: 250
```

#### AAP Configuration

AAP instance groups carry backend credentials for provisioning jobs.
Configure via Helm values under `aap.instanceGroups.*` in your values file.

See [docs/aap-configuration.md](docs/aap-configuration.md) for details.

#### Using an External AAP Instance

The installer deploys and configures AAP by default. If AAP is already running
elsewhere, you can point OSAC at it instead. This requires changes in both the
infra values file and the instance values file.

**In `infra.yaml`** (passed to `install-infra`):

```yaml
aapOperator:
  enabled: false   # leave enabled only when this release should own the AAP operator Subscription
```

**In `instance.yaml`** (passed to `install-osac`):

```yaml
aap:
  aap:
    instance:
      enabled: false     # do not create the AnsibleAutomationPlatform CR
  bootstrap:
    enabled: false       # the bootstrap job only targets the bundled AAP (see below)
  apiToken:
    create: false        # do not run the create-api-token hook (see below)
  instanceGroups:        # rendered as ConfigMaps/Secrets in the OSAC namespace only
    publishTemplates:
      enabled: false     # the hook only dials the bundled AAP (see below)
    clusterFulfillment:
      enabled: true
      config:
        # provider-specific keys; see docs/aap-configuration.md
      secret:
        # sensitive keys (e.g. cloud credentials)

operator:
  aap:
    url: "https://<external-aap-controller>/api/controller"
    tokenSecret:
      name: osac-aap-api-token
      key: token
    insecureSkipVerify: "false"

# Include this block when BMaaS is enabled. BMF has its own AAP URL and does
# not inherit operator.aap.url.
bmf:
  env:
    aapUrl: "https://<external-aap-controller>/api/controller"
    aapInsecureSkipVerify: "false"
```

The `create-api-token` hook waits for the bundled AAP admin-password Secret
and dials the local AAP gateway. It must be disabled when using external AAP
or the installation will stall waiting for resources that never appear.

**Create the API token Secret manually** before `install-osac`. The hook
normally creates this Secret. The operators read the token only at startup, so
after creating it late or rotating it, restart `deployment/osac-operator` (and
`deployment/bmf-operator-controller-manager` when BMaaS is enabled) in the
`osac` namespace:

```bash
oc create secret generic osac-aap-api-token \
  --from-file=token=/secure/osac-aap-api-token \
  -n osac
```

Generate the token from your external AAP's web UI under
**Users → <admin> → Tokens → Add**, or via its API.

The bootstrap job and the `osac-publish-templates` hook cannot target an external
AAP. Both derive the AAP hostnames from `aap.aap.instance.name` (in-cluster
Service names), and the bootstrap job waits for the
`<aap.aap.instance.name>-admin-password` Secret that only exists for the bundled
instance. The `aap.bootstrap.gateway.hostname` and
`aap.bootstrap.controller.hostname` values are not used by any template. Keep both
disabled as shown above, and configure the objects the bootstrap job would
otherwise create on your external AAP yourself: project, execution environment,
inventory, instance groups, and job templates (including
`<operator.aap.templatePrefix>-publish-templates`, run once after installation).

With bootstrap disabled, `aap.instanceGroups.*` values only render ConfigMaps and
Secrets in the OSAC namespace; they do not create instance groups in the external
AAP. Job pods of the external container groups need matching ConfigMaps and Secrets
in the cluster and namespace where they run, exposed through each group's
`pod_spec_override`.

For the complete external AAP workflow, see the externally managed AAP part of the
[customer installation guide](../docs/guides/installation/customer-install-guide.md#42-configuring-the-helm-values). For the `aap.instanceGroups.*` keys, see
[docs/aap-configuration.md](docs/aap-configuration.md).

#### Networking Configuration

Networking is configured under `global.networking`: `provisioningEnabled`
(fixed at installation), `excludedIpv4Cidrs`, the required `fabricManager`
(the name in the provider's Fabric Manager registration), `k8sManager`
(`cudn_evpn`, required with VMaaS), and `networkClass` (tenant defaults,
east-west capabilities and the optional address plan). Network manager
settings and credentials go in `aap.instanceGroups.networkFulfillment.config`
and `.secret`. The admin applies the Fabric Manager registration ConfigMap;
it is not a Helm value.

See [docs/network-backend.md](docs/network-backend.md) for the values, the
checks a rollout runs, and the CI profiles.

#### DNS Backend Configuration (CaaS)

DNS record management uses a pluggable backend. The default is **AWS Route 53**.

See [docs/dns-backend.md](docs/dns-backend.md) for backend details, the
interface contract, and how to add a new provider.

#### Verify

```bash
helm status osac -n <project-name>
oc get pods -n <project-name>
oc logs -f job/osac-aap-bootstrap -n <project-name>
```

#### Upgrading

```bash
helm upgrade osac charts/osac/ \
  --namespace <project-name> \
  --values values/<project-name>/values.yaml \
  --force-conflicts \
  --timeout 40m \
  --wait
```

On Helm 4, `--force-conflicts` is required: the AAP operator takes field
ownership of `app.kubernetes.io/managed-by` on the `osac-aap` CR. Omit the
flag on Helm 3.

The post-upgrade hook re-publishes cluster templates automatically. This is
idempotent - existing templates are updated via PATCH while new templates
are created via POST.

#### Uninstalling

```bash
make uninstall
```

> **Note:** CRDs are preserved after uninstall (they have the
> `helm.sh/resource-policy: keep` annotation). To remove them manually:
> `oc delete crd -l app.kubernetes.io/part-of=osac`

#### Makefile Targets

Native Linux container-engine hosts can opt in to temporary inotify preparation
before creating clusters or running workloads with many filesystem watchers:

```bash
make ensure-inotify
```

This raises only `fs.inotify.max_user_instances` to a floor of 512 and verifies
the result. Equal or higher values are preserved. The change is not persisted
to `/etc/sysctl.d/`; repeat preparation after a host restart if needed. Raising
the limit requires root or already-authorized passwordless `sudo -n`; a host
that already meets the floor needs neither. This is general host preparation,
not an installation prerequisite: normal install and test targets do not run
it automatically.

Run this command on the actual native Linux container-engine host. Automated
tuning refuses non-Linux systems, remote engine endpoints, named Podman
connections and Docker contexts, because local procfs cannot establish their
host's readiness. Prepare the Linux engine host manually in those cases. The
helper follows the Kind runtime's selection: `KIND_EXPERIMENTAL_PROVIDER`
overrides Podman-first auto-detection (Docker otherwise). For a Docker target,
it checks `docker context show` before reading or changing the limit, including
the context persisted by `docker context use`. A local Unix `DOCKER_HOST`
overrides that persisted context; an explicit `DOCKER_CONTEXT` is still refused.
For Podman, `podman info` must report a recognized client transport mode.
Native local mode ignores unused saved connections. API mode requires a
resolved local Unix URI: an explicit `CONTAINER_HOST` takes precedence over
the saved default connection. SSH/TCP transports, failed metadata queries,
and unknown or unresolved transport metadata are refused before checking
even an already-sufficient limit. Unix API sockets are supported; API mode
alone does not imply a remote host. Persisted connection names, URIs and
metadata-query diagnostics are never printed. Docker selection never queries
Podman, and Podman selection never queries Docker.
For example,
`make ensure-inotify KIND_EXPERIMENTAL_PROVIDER=docker` selects Docker even
when Podman is also installed. The target passes the selected provider through
an exported environment value, not shell-source interpolation; only `docker`
and `podman` are accepted. Context names and context-query diagnostics are not
printed. The helper reports an error if the value cannot be read, raised or
verified. Write-command stdout is suppressed and arbitrary stderr is never
printed. Fixed diagnostic categories distinguish read-only filesystem,
invalid argument, permission denied, sudo policy plugin failure and sudo
authorization denial; unrecognized errors report a generic write failure.
A passwordless-sudo hint appears only for a recognized password-required
diagnostic. Other write errors are not assumed to be authorization failures.

```bash
make install       PLATFORM=... PROFILE=... NS=...  # Full install (infra + osac)
make install-infra PLATFORM=... PROFILE=... NS=...  # Infrastructure only
make install-osac  PLATFORM=... PROFILE=... NS=...  # OSAC application only
make kind-load-images PLATFORM=kind PROFILE=dev-full NS=... # Load existing images
make uninstall     PLATFORM=... PROFILE=... NS=...  # Full uninstall
make test          PLATFORM=... PROFILE=... NS=... SUITE=...  # Integration tests
make test PLATFORM=kind PROFILE=dev NS=osac SUITE=compute-storage # API/operator disk handoff
make validate-inputs PLATFORM=... PROFILE=... NS=... # Offline input validation (no cluster changes)
make helm-lint                                       # Lint all charts
make helm-template       # Dry-run render all templates
make mce-render-test                                  # Verify disabled MCE defaults and CaaS enablement
make input-validation-test                             # Test the upfront input-validation gate
make helm-validate                                   # Lint + template (full validation)
make sync-charts         # Rebuild chart dependencies (legacy alias; runs helm dependency build)
```

#### Input validation

Every installation target (`install`, `install-infra`, `install-osac`,
`install-devstack`, `install-multicluster`) first runs `validate-inputs`:
an offline `helm template` of the installer's own applicable charts:
`osac-infra` and `osac`, plus `osac-deps` on OpenShift and `osac-devstack`
for Kind's `dev-full` profile. Each receives the same profile values files
and chart-specific overrides as the installation (`INFRA_HELM_ARGS`,
`EXTRA_HELM_ARGS`, or `DEVSTACK_HELM_ARGS` as applicable), including the
same read-only OpenShift lookups for the cluster domain and version.
Separate external releases installed on Kind (`cert-manager`, `trust-manager`,
`envoy-gateway`, and `strimzi-cluster-operator`) are not rendered by this gate.
(With `DRY_RUN=1`, `install` renders offline via
`install-dry-run` and skips the gate — the dry run is itself an offline
render. Because `install-dry-run` calls `helm template` directly rather
than through the gate, it does not suppress Helm's message: a failing dry
run prints Helm's raw error, which can echo the rejected value, to the
terminal or CI log.) Invalid values — wrong types, negative numbers where only
zero-or-positive is allowed, unknown keys in schema-closed sections —
fail the install before any namespace, secret, or release is created,
and before any readiness wait. Unknown-key rejection depends on the
section, in both charts: some sections are closed (for example
`global.fulfillmentTrust`), while others — `osac-infra`'s `keycloak`
and `topolvm`, or resource blocks like `operator.resources.requests`
— remain open, so a typo there is accepted rather than rejected.
The failure names the offending field. Helm's own message is suppressed
because it can echo the rejected value, so for the constraints these
schemas add themselves the gate also prints the violated constraint:
`aap.bootstrap.backoffLimit` and the `bundledVault.podSecurityContext`
POSIX IDs must be integers zero or greater, `runAsUser: 0` is rejected
unless `runAsNonRoot` is explicitly `false`, and `global.fulfillmentTrust`
rejects unknown keys. A numeric field's text covers both its type and its
minimum, because the field path alone cannot say which one failed. Other
schema failures name the field only. Fix the reported field and retry.

The bmaas-netbox-ci profile gets its NetBox token Secret from the infra
chart's seed hook. The gate trusts that hook only when the same command
installs the infra chart (`install`, `install-infra`, or
`install-multicluster`). A standalone `make install-osac` instead requires
either the token Secret the osac chart reads to already exist in the cluster
or a token supplied through `bmf.netbox.tokenValue`; without either, the gate
fails before the namespace and license Secret are created rather than
letting `helm upgrade` fail later.

These checks reject values earlier releases accepted: a negative
`aap.bootstrap.backoffLimit` or `bundledVault.podSecurityContext` ID,
`runAsUser: 0` with the default `runAsNonRoot: true`, and unknown keys
under `global.fulfillmentTrust`. Update overlays that set them before
upgrading.

The gate validates static inputs only. It does not check that the cluster is
ready for the installation: prerequisites that must already exist (issuers,
storage classes, CRDs) are verified by the render-time install preflight
during `helm upgrade`, and resources the installer itself creates are allowed
to become ready afterwards. `make validate-inputs` runs the same validation
standalone without installing.

Remote-cluster inputs are part of the gate: with `REMOTE_KUBECONFIG` set,
`REMOTE_KUBECONFIG_SECRET_NAME` and `REMOTE_KUBECONFIG_SECRET_KEY` are
checked against the Kubernetes Secret name/key grammars before any cluster
mutation, and the osac-chart render carries the same remote kubeconfig
`--set-string` arguments the installation applies. The gate also rejects an
unreadable kubeconfig file; the file is parsed and staged into its Secret
only at install time.

### Monitor Progress

`SUITE=compute-storage` builds and deploys the current Fulfillment and operator
images against an existing Kind infrastructure install. It checks disk Volume
IDs and StorageClass mappings through the API, database, real controllers and
an AAP HTTP recorder. It runs no playbooks or storage provisioning. This phase
also runs as part of `SUITE=fulfillment`; see the
[coverage and prerequisites](../docs/INTEGRATION-TESTING.md#computeinstance-disk-handoff-osac-6685).

```bash
# Monitor pod creation and startup
$ watch oc get -n <project-name> pods
```

Once `helm install` completes successfully (including all post-install hooks),
OSAC is ready for use. Cluster templates are published automatically by a
post-install hook that runs after the AAP bootstrap job.

## OSAC CLI: Setup & Usage

To install the CLI and register a hub, follow these steps:

### 1. Install the Binary

Download the latest release and make it executable.

```bash
# Adjust URL for the latest version as needed
$ curl -L -o osac \
    https://github.com/osac-project/fulfillment-service/releases/latest/download/osac_Linux_x86_64
$ chmod +x osac

# Optional: Move to your path
$ sudo mv osac /usr/local/bin/
```

### 2. Log in to the Service

Authenticate with the fulfillment API. You will need the route address and a valid
token generation script.

```bash
$ osac login \
    --address <your-fulfillment-route-url> \
    --token-script "oc create token fulfillment-controller -n <project-name> \
    --duration 1h --as system:admin" \
    --insecure
```

> **Tip:** Retrieve your route URL using: `oc get routes -n <project-name>`

### 3. Register the Hub

To allow the OSAC operator to communicate with the fulfillment service, you must
obtain the kubeconfig and register the hub. The script located at
`scripts/create-hub-access-kubeconfig.sh` demonstrates how to generate the kubeconfig
for a hub.

```bash
# Generate the kubeconfig
$ ./scripts/create-hub-access-kubeconfig.sh

# Register the Hub
$ osac create hub \
    --kubeconfig=kubeconfig.hub-access \
    --id <hub-name> \
    --namespace <project-name>
```

### 4. Use the CLI

Once configured, you can use the OSAC CLI to manage clusters and virtual machines.
For detailed usage instructions and command reference, see
[OSAC-CLI-HOWTO.md](OSAC-CLI-HOWTO.md).

## Accessing Ansible Automation Platform

After deployment, you can access the AAP web interface to monitor jobs and manage automation:

### Get the AAP URL

```bash
oc get route -n <project-name> | grep osac-aap
```

> **Note:** The main AAP URL will be something like: `https://osac-aap-<project-name>.apps.your-cluster.com`

### Get the AAP Admin Password

```bash
# Extract the admin password
$ oc extract secret/osac-aap-admin-password -n <project-name> --to -
```

### Login to AAP

- Open the AAP controller URL in your browser
- Username: `admin`
- Password: (from the previous step)

### AAP API Token

The OSAC operator requires an API token to communicate with AAP. The
`create-api-token` Helm hook creates this automatically during `make install-osac`.
The token is stored in the `osac-aap-api-token` Secret.

## Tearing Down OSAC

To completely remove an OSAC deployment and all its prerequisites, use the teardown script:

```bash
# Using defaults (namespace: osac)
$ ./scripts/teardown.sh

# Or specify your namespace
$ INSTALLER_NAMESPACE=<project-name> ./scripts/teardown.sh

# Include all optional services in teardown (must match what was used during setup)
$ EXTRA_SERVICES=true INSTALLER_NAMESPACE=<project-name> ./scripts/teardown.sh
```

The script removes resources in reverse order:

1. OSAC CRs (while operator is running for finalizer processing)
2. Helm release and project namespace
3. Keycloak
4. AAP operator
5. Multicluster Engine and AgentServiceConfig (if `MCE_SERVICE=true`)
6. OpenShift Virtualization (if `VIRT_SERVICE=true`)
7. LVMS storage service (if `STORAGE_SERVICE=true`)
8. MetalLB ingress service (if `INGRESS_SERVICE=true`)
9. CA issuer, trust-manager, and cert-manager
10. Stale API services and CRD cleanup

> **Warning:** This removes **all** prerequisite operators and their namespaces. If other
> workloads on the cluster depend on these operators (e.g., cert-manager, MetalLB), do not
> run this script. Instead, manually uninstall:
>
> ```bash
> helm uninstall osac -n <project-name>
> oc delete namespace <project-name>
> ```

## Troubleshooting

### Common Issues

1. **cert-manager not ready**: Ensure cert-manager operator is installed and running
2. **Certificate issues**: Check cert-manager logs and certificate status
3. **ImagePullBackOff errors**: Verify registry credentials and image string
4. **Cluster templates missing or incomplete**: Cluster templates are published
   automatically by a Helm post-install hook (`osac-publish-templates`). If
   `osac get clustertemplates` returns missing or unexpected results, check the
   hook pod logs:
   `oc logs job/osac-publish-templates -n <project-name>`.
   See [docs/helm-deployment-guide.md](docs/helm-deployment-guide.md#template-publish-hook-failing)
   for details.

### Debug Commands

```bash
# Check certificate status
$ oc describe certificate -n <project-name>

# Check pod events
$ oc describe pod -n <project-name> <pod-name>

# Check service endpoints
$ oc get endpoints -n <project-name>

# View component logs
$ oc logs -n <project-name> deployment/fulfillment-service -c server --tail=100

# Get all events in namespace
$ oc get events -n <project-name> --sort-by=.metadata.creationTimestamp
```

## Support

For issues and questions:

- Check the troubleshooting section above
- Review component logs for error messages
- Verify prerequisites are properly installed
- Open issues in the [osac-project/osac](https://github.com/osac-project/osac) repository

## License

This project is licensed under the [Apache License 2.0](https://www.apache.org/licenses/LICENSE-2.0).
