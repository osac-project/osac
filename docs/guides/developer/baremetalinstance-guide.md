# Provisioning a Bare Metal Instance with a DiskImage

This guide shows how to publish a QCOW2 disk artifact, register it as a
`DiskImage`, and select that `DiskImage` when creating a `BareMetalInstance`.
It uses the OSAC CLI for all OSAC operations.

## Prerequisites

- The `osac` CLI is installed and authenticated.
- A tenant has a published BareMetalInstance CatalogItem and the caller can
  create BareMetalInstances from it.
- A registry that the provisioning environment can reach contains (or can
  contain) the disk artifact. Configure registry credentials in the
  provisioning environment when the registry is private.
- An existing whole-disk QCOW2 image is available locally. OSAC bare metal
  provisioning requires an image with a complete partition table, all required
  partitions, and a bootloader; root-partition-only images are not supported.
- A registered SSH public-key Secret is available, or user data supplies the
  instance's access credentials. The registered Secret may hold a single key
  or a bundle of several keys.

## 1. Publish the disk artifact

`DiskImage.spec.source_ref` identifies an OCI registry artifact. It is a
reference only: registering a DiskImage does not fetch or inspect the image
artifact. Ensure the registry, artifact, architecture, and credentials are
usable by the provisioning backend before offering the image to users.

Publish a QCOW2 artifact with metadata identifying the disk format and platform:

```bash
export REGISTRY="registry.example.com"
export REPOSITORY="osac/rhel9"
export TAG="9.4"
export QCOW2="./rhel-9.4-x86_64.qcow2"

oras push -a disktype=qcow2 --artifact-platform linux/amd64 \
  "$REGISTRY/$REPOSITORY:$TAG" "$QCOW2"
```

The `disktype=qcow2` annotation and platform metadata in this command identify
the artifact as a Linux QCOW2 image. The `--artifact-platform` option is
experimental in ORAS 1.3; check the [ORAS push documentation](https://oras.land/docs/commands/oras_push/)
for version-specific behavior. For an immutable artifact selection, record the
manifest digest reported by `oras push` and use
`oci://$REGISTRY/$REPOSITORY@sha256:<digest>` as the source reference. Use a
tag reference when you intend the selected artifact to change if the tag is
updated.

## 2. Register and discover the DiskImage

`BareMetalCPUSpec.architecture` (`spec.hardware.cpu.architecture`) is a string
accepting exactly `amd64`, `arm64`, and `s390x`. Aliases, uppercase, and
surrounding whitespace are rejected. A Cloud Provider Admin can create a type
with labels matching the provider's inventory:

```bash
osac create baremetalinstancetype --name standard-amd64 \
  --cpu-cores 4 --cpu-architecture amd64 --memory-total-gb 16 \
  --cpu-threads-per-core 1 --network-port data-0:fabric:Ethernet:10Gbps \
  --host-label hardware=standard
```

Create a named OSAC DiskImage. The CLI defaults `--source-type` to `registry`
and `--guest-os-family` to `linux`; `--architecture` is required and may be
repeated for a multi-architecture artifact. These flags accept canonical names
case-insensitively. `DiskImageSpec.architecture` is an enum list: raw JSON/YAML
uses `ARCHITECTURE_AMD64`, `ARCHITECTURE_ARM64`, or `ARCHITECTURE_S390X`
(protobuf values 1, 2, 3); human-readable architecture labels are lowercase.

```bash
osac create diskimage \
  --name rhel-9-4-amd64 \
  --source-ref "oci://$REGISTRY/$REPOSITORY:$TAG" \
  --guest-os-family linux \
  --architecture amd64

osac get diskimages
osac get diskimages rhel-9-4-amd64 -o yaml
```

The DiskImage name or ID can be used in a `DiskImageReference`. When a name is
used without an explicit scope, OSAC resolves an image in the instance tenant
first and then the shared tenant. Use the returned ID when a name could be
ambiguous. An image in another tenant is not a valid dependency for the
instance, even if a caller can otherwise discover it.

## 3. Create the BareMetalInstance with the OSAC CLI

A BareMetalInstance must have an effective `spec.disk_image`. Set it with
`--disk-image` or use a CatalogItem that provides a valid
`fields.disk_image` default. The old `spec.image` field is reserved and must
not be sent. `disk_image` is immutable after creation.

Use `--disk-image` with a DiskImage name or ID. The command requires a
CatalogItem; it has no `--image` or `--image-source-type` flags. For this example,
`standard-bare-metal` must select an `amd64` type and permit caller-selected
images. If the image is locked, omit `--disk-image`, even for the same image.

Register an SSH public key as a Secret before using it. The required data key is
`public_key`; Secret data remains immutable after creation. The value may hold
one key or a bundle of up to 10 OpenSSH public keys, one per line, at most
16 KiB total — every non-blank line must parse as a complete supported key
(`ssh-rsa`, `ssh-ed25519`, `ecdsa-sha2-nistp256/384/521`).

```bash
osac create secret \
  --name worker-login-key \
  --type ssh-public-key \
  --from-file public_key="$HOME/.ssh/id_ed25519.pub"
```

An unqualified `--ssh-key` value (a bare Secret name) resolves in the tenant's
default (root) project. A qualified value, `--ssh-key
'name=<secret-name>,project=<project-name>'`, selects any project of the
instance's tenant, including projects other than the instance's own. Shared
SSH-key Secrets are rejected. The removed inline `spec.ssh_public_key`
raw-key field is reserved; requests that still send it are rejected.

```bash
osac create baremetalinstance \
  --name worker-0 \
  --catalog-item standard-bare-metal \
  --disk-image rhel-9-4-amd64 \
  --ssh-key worker-login-key
```

## Validation, lifecycle, and deletion

OSAC resolves the DiskImage reference before creating the instance. The
following outcomes apply to direct selections and to an effective CatalogItem
default. Reference visibility and image lifecycle checks precede architecture
comparison:

| Situation | Result |
|---|---|
| Reference is missing or empty after CatalogItem defaults | `InvalidArgument` |
| Reference cannot be resolved in the instance or shared tenant | Existing reference error: `InvalidArgument` with a reference-validation field error, or `NotFound` from scoped resolution |
| DiskImage is `AVAILABLE` and architecture-compatible | Create succeeds |
| DiskImage is `DEPRECATED` and architecture-compatible | Create succeeds with a warning |
| DiskImage is `OBSOLETE` | `FailedPrecondition` |
| Delete is requested for a DiskImage still referenced by a BMI or CatalogItem | `FailedPrecondition`; the deletion is blocked |

Deprecated-image warning details are available in the gRPC Create response.
The CLI prints them to stderr as `Warning: ...`; the REST Create endpoint
returns only the BareMetalInstance object and omits warnings. Warnings
describe accepted input; they do not indicate that OSAC inspected or can
retrieve the artifact behind `source_ref`.

## Architecture compatibility

Creating a BareMetalInstance compares the effective type's CPU architecture
with the selected DiskImage's entire architecture list after caller, CatalogItem,
and template selection. A DiskImage that lists multiple CPU architectures is allowed to be used with a type that
matches any of the listed architectures. CaaS requests through private BareMetalInstance Create
receive the same check. This compares declarations; it does not establish image
content correctness, physical inventory compatibility, or VM image compatibility.

| Rejected request | Error | Correction |
|---|---|---|
| Instance Create or concrete CatalogItem Create/Update selects a mismatched pair | `InvalidArgument`, `INCOMPATIBLE_DISK_IMAGE_ARCHITECTURE` | Select a compatible image or type |
| DiskImage Update removes an architecture needed by an active instance or concrete CatalogItem pair | `FailedPrecondition`, `DISK_IMAGE_ARCHITECTURE_IN_USE` | Retain the architecture or replace dependent resources |
| Template Update changes its type incompatibly with an inheriting CatalogItem's image | `FailedPrecondition`, `INCOMPATIBLE_DISK_IMAGE_ARCHITECTURE` | Select a compatible type or replace dependent CatalogItems |

Dependency checks include non-deleted catalogs across tenants including unpublished
CatalogItems.

BareMetalInstanceType hardware and existing instance type/image/template selections
are immutable: replace the resource to change them.

BMaaS resolves the SSH-key Secret during Create and reconciliation. The
instance stores only the canonical `SecretReference`; it never stores resolved
public-key bytes. The Secret must have type `SSH_PUBLIC_KEY` and a non-empty
`public_key` value, and it must live in the instance's tenant: an empty
reference project selects the tenant's default (root) project, and an
explicit reference project selects any project of that tenant, including
projects other than the instance's own. Shared
SSH-key Secrets are rejected. A Secret holding a bundle of keys is admitted
when the instance type's effective template is the bare-metal host
provisioning template (`osac.templates.bm_host_provisioning`) — every key is
rendered onto the host, one metadata entry per key — while instance types
resolving to any other template require a Secret with a single public key.
Deleting a referenced
Secret is allowed, but a future reconciliation can then fail permanently
unless the instance already has materialized `sshPublicKey` data in its BMFO
object.

## CatalogItem defaults

CatalogItems express DiskImage policy under `fields.disk_image` and registered
BMaaS SSH-key policy under `fields.ssh_key`; templates do not supply a
BareMetalInstance DiskImage default. A locked policy always
supplies the selected image. An editable policy with a `default_value` supplies
it only when the caller omits `spec.disk_image`.

```yaml
fields:
  disk_image:
    editable:
      default_value:
        name: rhel-9-4-amd64
```

CatalogItem Create and Update validate the selected image. `OBSOLETE` and
out-of-scope images are rejected. A `DEPRECATED` image is accepted with a
warning. See [Catalog items](../../../fulfillment-service/docs/CATALOG_ITEMS.md)
for the complete field-policy rules.

## Networking

The API field `spec.network_attachments` is plural, but a BareMetalInstance
supports one attachment and cannot change it after creation. Without
`--network-attachment`, OSAC uses the tenant's default Subnet and SecurityGroup
and the first `fabric` port on the BareMetalInstanceType. Set `interface` to
choose a port.

The Subnet must be `READY`. See the [networking guide](networking-guide.md)
for tenant Subnet and SecurityGroup setup. When provider networking is enabled,
host and Fabric Manager prerequisites are in the
[installation guide](../installation/customer-install-guide.md#44-installing-with-provider-networking);
that guide also states current BMaaS provider-networking support.

```bash
osac create baremetalinstance \
  --name worker-0 \
  --catalog-item standard-bare-metal \
  --disk-image rhel-9-4-amd64 \
  --ssh-key worker-login-key \
  --network-attachment subnet=tenant-subnet,interface=data-0,security-groups=web \
  --external-ip-attachment

osac get baremetalinstances worker-0 -o yaml
osac delete baremetalinstance worker-0
```

> **Note:** The `--network-attachment` flag uses the format
> `subnet=<name-or-id>[,interface=<port>][,security-groups=<sg1>,<sg2>]`.
> `interface` and security groups are optional. At most one
> `--network-attachment` is supported. In the API, send a single
> `network_attachments` entry with `subnet` and optional `interface` and
> `security_groups`.

`--external-ip-attachment` asks OSAC to select an available ExternalIPPool and
create an ExternalIP with an ExternalIPAttachment.

When provider networking is enabled, OSAC provisions the host on the
provisioning network, connects the selected port to the tenant Subnet, and
power-cycles for tenant DHCP. After lease discovery, OSAC enables requested
external access to the primary tenant address. On deletion, it removes external
access and the network attachment before deprovisioning and releasing the host.

If a same-project FabricDomain lists the assigned host in `spec.servers`,
deleting the BareMetalInstance returns `FailedPrecondition` without starting
deletion. Delete the FabricDomain first, then retry.

### Network status

Network setup progress and many network failures appear in `NETWORK_READY`.
Some network failures also stamp the tenant's `PROVISIONED` condition with the
same reason (for example `NetworkAttachmentFailed`, `NetworkHandoffFailed`, or
`IPDiscoveryFailed`). Host allocation failures appear only on `PROVISIONED`
with reason `HostAllocationFailed`. If allocation failed because the selected
port's MAC mapping is missing or invalid, the operator-managed BMI's
`.status.conditions` records `SelectedPortMACUnavailable`; ask a Cloud Provider
Admin to correct the mapping (see the
[installation guide](../installation/customer-install-guide.md#24-credentials-and-external-services)),
then delete the failed BMI and create a new one.

| Reason | Meaning and action |
|---|---|
| `Progressing`, `PoweringOff`, `PoweringOn` | Setup is in progress. Wait. |
| `NetworkAttachmentFailed` | Attachment failed. Check the Subnet and port. |
| `NetworkHandoffFailed` | Host handoff failed. |
| `LeasePending` | OSAC is waiting for a tenant DHCP lease. Wait. |
| `IPDiscoveryFailed` | OSAC could not discover the tenant address. |
| `Offboarding`, `NetworkDetaching`, `Deleting` | Cleanup is in progress. Wait; do not force deletion. |
| `PowerOffFailed` | Cleanup could not power off the host. Do not force deletion. |
| `ProvisioningDisabled` | Provider networking was skipped. Host lifecycle remains available, but tenant interface moves, IP discovery, routing, and ExternalIP access are skipped. |
| `IPDiscovered` | Network setup is complete. No action is needed. |
| `NetworkSetupFailed` | Network setup failed. |

## References

- [BMaaS networking design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md) — Full technical design and implementation details
- [Installing with provider networking](../installation/customer-install-guide.md#44-installing-with-provider-networking) — Support status and administrator prerequisites
- [Networking guide](networking-guide.md) — Tenant Subnets and SecurityGroups
