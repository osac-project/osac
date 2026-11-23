# VAST file storage on CaaS: CSP prerequisites

> **Status: Planned.** This guide lists what the Cloud Provider Admin (CSP)
> prepares on VAST so that OSAC can offer VAST NFS storage tiers on CaaS
> tenant clusters (CLaaS). The end-to-end flow is not delivered yet; see
> [Current limitations](#current-limitations). Tracked under
> [OSAC-7835](https://redhat.atlassian.net/browse/OSAC-7835).

In this profile the backend is [OSAC-managed](../ownership/osac-managed.md),
but the CSP prepares the tenant-level VAST resources and gives OSAC a
tenant-admin account scoped to one VAST tenant. OSAC never needs a VAST
cluster-admin account on this path. The scope is NFS only: VAST block tiers
are refused on CLaaS clusters (see [Troubleshooting](#troubleshooting)).

```text
CSP admin (on VAST, outside OSAC)            OSAC (hub)
  VAST tenant                                  VAST CSI controller for NFS
  tenant-admin account               ------>     creates and deletes one view,
  VIP pool + wildcard DNS                        quota and directory per volume,
  NFS view policy per tier                       as the tenant admin
  QoS policy per tier (optional)
  trash folder access (cluster-wide)         AAP
                                               creates the tier StorageClasses
                                               on the tenant cluster; no VAST calls

CLaaS tenant cluster workers
  mount <random-label>.<VIP pool DNS name>:<root export>/<volume>
  with no VAST credential
```

Each statement below says how it is known: **observed** (run against the
dev VAST 5.4.1 with tenant-admin credentials only), **code** (read in the
VAST CSI driver or OSAC source), or **decided** (a decision recorded for
this feature).

## Prerequisites

Complete these for each OSAC tenant before its CLaaS clusters use VAST NFS
tiers.

**On VAST (outside OSAC)**

- [ ] **A VAST tenant for the OSAC tenant.** Every VAST call OSAC makes for
      the tenant's volumes acts inside this tenant only (decided). Until the
      per-tenant record defined under
      [OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839) exists,
      OSAC sends the OSAC tenant name as the VAST tenant name, so the VAST
      tenant must have the same name as the OSAC tenant.
- [ ] **Trash folder access enabled on the VAST cluster** (VMS: Settings,
      Cluster, Features). The VAST CSI driver deletes NFS volume data
      through VAST's trash folder API. With trash folder access off, VAST
      rejects the delete ("Operation not permitted, trash folder disabled")
      and the volume's view and quota are left behind (observed). On the
      dev VAST 5.4.1 this is a cluster-wide setting, not a per-tenant one,
      and the tenant-admin account cannot read cluster settings (observed).
      VAST
      documents trash folder access as required for multi-tenant CSI use
      ([About VAST CSI Driver](https://docs.vastdata.com/develop/docs/about-vast-csi-driver-2-6),
      [Deploy VAST CSI Driver](https://docs.vastdata.com/develop/docs/deploy-vast-csi-driver-2-7)).
- [ ] **A tenant-admin account for that tenant**, whose role grants create,
      view, edit and delete on the Logical realm and nothing else. With
      only that role, views, view policies, quotas and QoS policies can be
      managed, and the VAST CSI driver's NFS create and delete calls
      succeed (observed in probes on 2026-11-18 and 2026-11-19 and in
      driver runs). The account cannot read `/clusters/`, `/tenants/`,
      `/roles/` or `/localproviders/`, so it cannot create tenants or read
      cluster settings; OSAC needs none of these (observed).
- [ ] **A VIP pool assigned to the tenant, with a DNS name the tenant's
      CLaaS workers can resolve and reach.** Workers mount from this DNS
      name without calling VAST (decided). Use the DNS name, not the pool
      name: with a pool name, the node plugin on the tenant cluster would
      have to call VAST and would need a credential there (code).
- [ ] **Wildcard DNS for that name (`*.<name>`).** The VAST CSI driver puts
      a random label in front of the VIP pool DNS name by default
      (`vip_pool_fqdn_random_prefix`, default true), and OSAC does not
      change that default, so a worker resolves `<label>.<name>` (code).
      A pool whose DNS answers only `*.<name>` mounted, and an unreachable
      address failed the mount within 5 seconds, naming the address
      (observed on 2026-11-21). A pool whose DNS answers only the bare name
      fails the mount (code).
- [ ] **An NFS view policy per tier, in the same VAST tenant as the VIP
      pool,** that allows NFSv3 (or NFSv4, if you want it). OSAC names the
      policy for each volume and does not create it. A view policy from
      another VAST tenant is refused with "No 'viewpolicy' found" and
      nothing is created (observed). In our runs the first mount attempt
      was refused ("mount(2): Operation not permitted") and the client fell
      back to NFSv3; that the view policy refused NFSv4 is an inference.
      Our runs used one view policy per tenant; one per tier was not
      exercised.
- [ ] **Root squash chosen per tier.** A view policy created with VAST's
      defaults (`nfs_read_write: ['*']`, root squash `['*']`) squashes
      root: a pod running as root on a worker writes files as 65534
      (nobody) (observed on a vendor node run, 2026-11-20). Set squash on
      each tier's view policy to match the workloads you expect on that
      tier.
- [ ] **NFS isolation between tenants:** host rules on the view policy that
      admit only that tenant's workers, or a VIP pool reachable only from
      that tenant's workers, or both. A tenant is cluster admin on its own
      CLaaS cluster and can mount any export it can reach without going
      through OSAC. With VAST's default view policy (`nfs_read_write: ['*']`)
      and a reachable VIP, a credential-free NFS node standing in for
      another tenant's worker mounted the share with read-write options (no
      write was attempted). With one network per tenant, the other tenant's
      worker could not reach the VIP and the mount timed out. A view policy
      naming a different host refused the mount. A host rule that admits
      one tenant's workers and refuses another's was not shown, because
      every test client reached VAST from one address (all observed).
- [ ] **Optional: one QoS policy per tier that has limits** (decided). OSAC
      attaches it to each volume's view by name; it does not create it.
      QoS policies were not exercised in our runs.
- [ ] **Versions:** VAST 5.3.3 or later and VAST CSI driver 2.6.3 or later.
      2.6.3 is the first driver version that accepts a tenant-admin account
      ([VAST CSI driver 2.6.3 release notes](https://docs.vastdata.com/develop/docs/vast-csi-driver-263-release-notes-2-6),
      [Deploy VAST CSI Driver](https://docs.vastdata.com/develop/docs/deploy-vast-csi-driver-2-7)).
      OSAC pins `vastdataorg/csi:v2.6.8`; our runs used VAST 5.4.1. For the
      order in which a service provider sets these up, see
      [Kubernetes CSI driver for VAST](https://docs.vastdata.com/docs/11-kubernetes-csi-driver-for-vast).

**Network**

- [ ] The hub can reach the VAST management endpoint (VMS) over HTTPS. If
      the tenant-admin account restricts the source addresses it accepts,
      include the hub's egress addresses.
- [ ] The tenant's CLaaS workers can reach the VIP pool's data network.

What is not a prerequisite:

- Host-level `rpcbind` and `rpc.statd` on the workers. NFSv3 locking fails
  without `rpc.statd` ("rpc.statd is not running but is required for remote
  locking", observed). The VAST NFS node that OSAC installs on the tenant
  cluster is to provide both through a sidecar, which starts each daemon
  only when the host does not already run it
  ([OSAC-7981](https://redhat.atlassian.net/browse/OSAC-7981)).
- A VAST credential on the tenant cluster. None is placed there.

### Verifying the prerequisites

These checks run against VAST or DNS today. They do not exercise OSAC.

Check the tenant-admin account and what it can see, from a host on the
hub's network (`curl` prompts for the password):

```shell
VMS=https://<vms-address>
TENANT=<vast-tenant-name>
ADMIN=<tenant-admin-username>

# Lists only this tenant's VIP pools
curl --fail -u "$ADMIN" -H "X-Tenant-Name: $TENANT" "$VMS/api/vippools/"

# The view policy for each tier exists in this tenant
curl --fail -u "$ADMIN" -H "X-Tenant-Name: $TENANT" \
  "$VMS/api/viewpolicies/?name=<view-policy-name>"

# Optional: the QoS policy for each tier exists
curl --fail -u "$ADMIN" -H "X-Tenant-Name: $TENANT" \
  "$VMS/api/qospolicies/?name=<qos-policy-name>"
```

Add `--cacert <ca-file>` if VMS uses a private certificate authority.

Check wildcard DNS from a worker of the tenant's CLaaS cluster. Any label
in front of the name must resolve to an address in the VIP pool:

```shell
oc debug node/<worker> -- chroot /host getent hosts test-label.<vip-pool-dns-name>
```

Trash folder access cannot be checked with the tenant-admin account. Check
it in VMS as a cluster administrator (Settings, Cluster, Features).

## Ownership boundaries

| Party | Creates and deletes |
|---|---|
| CSP, on VAST | The VAST tenant, the tenant-admin account, the VIP pool and its DNS, the view policies, the QoS policies, trash folder access |
| OSAC, through the VAST CSI controller for NFS on the hub | One directory, view and quota per volume, under the tier's root export, as the tenant admin |
| OSAC, through AAP | The tier StorageClasses on the tenant cluster, with the OSAC CSI driver as provisioner |

- AAP makes no VAST calls on this path. The StorageClass it creates carries
  only the tier and the tenant, with no VAST value and no secret reference.
- No VAST credential is placed on a tenant cluster. The workers mount using
  the root export and the VIP pool DNS name; the view, quota and tenant
  identifiers and the view policy stay on the hub.
- OSAC does not create, change or delete any CSP-prepared object, and
  cannot check the cluster-wide settings. A missing item shows up as a
  failed volume operation.

## Configuring storage in OSAC and onboarding tenants

Not delivered. How the CSP supplies the tenant-admin account and the per-tier
values (root export, view policy, VIP pool DNS name, QoS policy) to OSAC is
defined under [OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839).
Installing the OSAC CSI driver and the VAST NFS node on tenant clusters is
[OSAC-7841](https://redhat.atlassian.net/browse/OSAC-7841).

## Troubleshooting

| Symptom | Cause | Resolution |
|---|---|---|
| Volume deletion fails with "Operation not permitted, trash folder disabled"; the view and quota remain on VAST and the Volume reports `VendorNFSTrashDisabled` | Trash folder access is off on the VAST cluster | Enable trash folder access (VMS: Settings, Cluster, Features), then delete again |
| Volume creation fails with "No 'viewpolicy' found" | The named view policy does not exist in the tenant's VAST tenant, or belongs to another VAST tenant | Create the view policy in the same VAST tenant as the VIP pool |
| The NFS mount on a worker fails within about 5 seconds, naming an address | The VIP pool address is not reachable from the worker | Check routing from the worker to the VIP pool's data network |
| A pod running as root writes files owned by 65534 | Root squash is on in the tier's view policy (VAST's default) | Expected under the default policy. Change squash on the view policy if the tier's workloads need root writes |
| The ClusterOrder storage job fails with reason `csi_driver_not_registered` | The OSAC CSI driver is not installed on the tenant cluster | See [Current limitations](#current-limitations). Check with `oc get csidriver` on the tenant cluster |
| The ClusterOrder storage job fails with reason `vast_block_unsupported_on_caas`, "VAST block tiers are not supported on CLaaS clusters" | A VAST block tier is configured for the tenant | Expected: only VAST NFS tiers are supported on CLaaS. The job still creates the StorageClasses of the other tiers, but none for the VAST block tiers |

## Current limitations

- **Supplying the values to OSAC is not delivered.** The per-tenant record
  that carries the tenant-admin account, the VAST tenant name and the
  per-tier values is defined under
  [OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839). Until it
  exists, this guide describes prerequisites, not a working end-to-end
  procedure.
- **The API still requires admin credentials.** The StorageBackend API
  refuses an OSAC-managed backend without them ("credentials are required
  for OSAC-managed storage backends"). Accepting a backend registered with
  only an endpoint is expected under
  [OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839).
- **The OSAC CSI driver is not installed on tenant clusters by default.**
  The install runs as a separate job behind a flag that is off by default
  ([OSAC-7841](https://redhat.atlassian.net/browse/OSAC-7841)). Until it is
  enabled, a ClusterOrder with a VAST NFS tier fails with
  `csi_driver_not_registered`.
- **The OSAC CSI path does not work on a real deployment yet.** The OSAC CSI
  driver's Keycloak client cannot call the Fulfillment API
  ([OSAC-7986](https://redhat.atlassian.net/browse/OSAC-7986)).
- **VAST block tiers are refused on CLaaS clusters.** The storage job fails
  with reason `vast_block_unsupported_on_caas` and creates no StorageClass
  for them; NFS tiers still get theirs.
- **The OSAC-managed requirements still describe the VAST CSI operator.**
  The [Requirements](../ownership/osac-managed.md#requirements) list in
  OSAC-managed storage says the VAST provider automation installs the VAST
  CSI operator on the target cluster. That holds for VMaaS. On CLaaS
  clusters in this profile it does not; the OSAC CSI driver is used instead.
- **No migration for existing clusters.** CLaaS clusters provisioned earlier
  with the vendor VAST CSI driver are not moved to this profile.
- **Tenant deletion on VAST.** The VAST CSI driver's usage report creates a
  record in each VAST tenant it serves, and VAST 5.4.1 then refuses to
  delete that tenant without force removal (observed). The hub NFS
  controller is being changed to run with the usage report turned off
  ([OSAC-7976](https://redhat.atlassian.net/browse/OSAC-7976)).

## See also

- [OSAC-managed storage](../ownership/osac-managed.md#csp-prepared-tenant-resources-vast-file-storage-on-caas)
- [Responsibility matrix](../architecture/responsibility-matrix.md)
- [StorageBackend](../concepts/storagebackend.md)
