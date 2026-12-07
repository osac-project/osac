# StorageBackend

A StorageBackend registers a storage system with OSAC. It is the
administration unit that records *what* storage is available and *how* it is
operated. Backends are created and managed by the Cloud Provider Admin through
the private API; tenants never interact with backends directly.

```text
StorageBackend "netapp-prod"
   provider: csp-managed
        │
        │ referenced by
        ▼
   one or more StorageTiers
```

One backend can back many tiers. For example, a single NetApp cluster with a
shared storage virtual machine (SVM) can expose `gold`, `silver`, and `bronze`
tiers that all reference the same backend.

## Ownership mode

The required `spec.provider` string determines how the backend is managed.

| Field | OSAC-managed (`vast` or `pure`) | CSP-managed (`csp-managed`) |
|---|---|---|
| Who operates the storage | OSAC provisions and manages it | The Cloud Provider Admin operates it |
| `endpoint` | Required | Omit |
| `credentials` | Optional for VAST NFS, required otherwise | Omit |
| StorageClass lifecycle | Created and deleted by OSAC | Created and managed by the CSP |

The provider is immutable after creation. Create a new backend to change
ownership. Register externally managed NetApp storage with `csp-managed`.
The API rejects `netapp` as a StorageBackend provider. The API accepts
`csp-managed` independently of the storage vendor. The supported CSP-managed
Dev Preview profile is shared NetApp block storage on VMaaS. See
[the profile guide](../guides/csp-managed-netapp-shared.md).

The `lvms` provider key is reserved for deployment-managed local storage.

## Fields

| Field | Description |
|---|---|
| `provider` | Required, immutable routing key: `vast`, `pure`, `csp-managed`, or deployment-managed `lvms`. |
| `description` | Free-text description. |
| `endpoint` | Management endpoint of the storage system. Required for OSAC-managed backends. Omit for CSP-managed backends. |
| `credentials` | Backend-wide management credentials. See the ownership table above. |

## Credentials

Credentials authenticate against the storage system's *management* API. They
consist of a `username` and exactly one of:

- `password`: an inline value, or
- `passwordSecret` in protobuf JSON (`password_secret` in REST JSON): a
  reference to a Secret of type `VALUE` in the same tenant, whose `value`
  data key holds the password.

Validation rules:

- For OSAC-managed VAST, register the endpoint alone for CLaaS NFS. You can register the backend before creating a tenant or supplying tenant credentials.
- For OSAC-managed VAST, an NFS tier accepts a backend with or without credentials. A block tier requires backend-wide credentials, including when an existing tier changes to block.
- Other supported OSAC-managed providers require both an endpoint and backend-wide credentials.
- CSP-managed backends reject a management endpoint and any credentials,
  including Secret references.

Before attaching an endpoint-only VAST backend to an NFS tier in a running
deployment, make sure the operator and AAP can use tenant-supplied VAST
credentials. Creating the tier triggers tenant storage reconciliation.

### Rotation

An OSAC-managed VAST backend can gain its first login or drop its last login
while no active tier references it. Once a tier uses the backend, the admin can
still rotate the login. Changing between the two credential modes requires
removing or reassigning every active tier that references it first.

To rotate credentials on an OSAC-managed backend, update the backend (or the
referenced Secret) through the private API. OSAC resolves the current
credential value whenever it provisions storage, so the next reconciliation
uses the new value; already-provisioned resources are not recreated.

For CSP-managed backends, credential management happens entirely outside OSAC.

## Status

| State | Meaning |
|---|---|
| `READY` | The backend is registered and available. |

## Managing backends

After logging in to the private API as a Cloud Provider Admin, run the CLI
from any directory.

```bash
# OSAC-managed VAST for CLaaS NFS, registered before tenant onboarding
osac create storagebackend --name vast-nfs \
  --provider vast --endpoint https://vast.example.com

# OSAC-managed VAST with backend-wide credentials for block or NFS
osac create storagebackend --name vast-prod \
  --provider vast \
  --endpoint https://storage.example.com:8443 \
  --username osac-provisioner \
  --password '<password>'

# CSP-managed backend backed by NetApp storage
osac create storagebackend --name netapp-prod --provider csp-managed

osac describe storagebackend netapp-prod
```

Use a dedicated, least-privilege management account for OSAC-managed
backends rather than a shared administrator identity. The example uses a
placeholder password. The private API also accepts a Secret reference as the
password source. See the [private API examples](../../../fulfillment-service/README.md#csp-managed-storage-backends).

### Upgrading from the ownership flag

On upgrade, the database migration converts backends with the former
`csp_managed` or `cspManaged` field set to `true` to `provider: csp-managed`
and removes their stored endpoint and credentials. Update older API
requests to send `spec.provider` and remove the retired field. Replace the
old `--csp-managed` flag and vendor provider value with `--provider csp-managed`
in CLI scripts.

## See also

- [StorageTier](storagetier.md): how tiers reference a backend
- [Ownership models](../ownership/osac-managed.md): what each mode means in
  practice
- [Storage control plane](../architecture/control-plane.md): how backends
  flow through OSAC components
