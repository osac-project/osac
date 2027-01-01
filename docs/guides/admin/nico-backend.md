# NICo backend for bare metal

The bare-metal fulfillment operator (BMF) reserves a Machine by writing the
BareMetalInstance (BMI) UID to the Machine label `osac.openshift.io/bmi-uid`.
The Machine ID in `spec.externalHostID` identifies that same host across
restarts and changes to the installation pool.

## Prepare the site

Use a dedicated pool and one NICo tenant for this installation. OSAC
enforces tenant access to API objects. All guests at a site share the
provider's network. Use this profile only where the provider supplies
the required isolation. Qualify physical boot, power and sanitization
before considering production use.

1. Use a NICo release with live Tray power reads (available in
   `v2.5.0-rc.1`). The `v2.3.5` and `v2.4.0` APIs support writes alone.
   Enable `capabilities.flow` with the matching Flow build from the site
   release. Verify the Machine BMC MAC maps to one compute Tray and that a
   fresh power read for its `controllerMachineId` agrees with hardware.
2. Give the OAuth service account `TENANT_ADMIN` in the tenant organization
   and `PROVIDER_ADMIN` in each owning provider organization. Verify the
   org-qualified roles. A provider administrator must also grant
   `targetedInstanceCreation` on the tenant account at **each** site.
3. Reserve the site-specific NICo Instance Type for the tenant. Label its
   Machines for this installation. Use healthy, unclaimed `Ready` Machines
   without an Instance, with no DPUs or with DPUs in NIC mode. Check Core
   health and recent heartbeats as well as Cloud inventory.
4. Prepare HostInband networking and exactly one `FLAT` VPC named
   `osac-provisioning` in that tenant and site. Check DHCP, DNS, guest
   reachability and access from the boot environment to the image and
   seed endpoints. AAP requests `autoNetwork=true` with no explicit
   interfaces. NICo selects the interfaces and assigns addresses.
5. Publish the site's `qcow-image` iPXE template with `image_url`,
   `image_sha` and `ds`. Use a bootable QCOW2 matching the Machine
   architecture and firmware. Verify the installer checks SHA-256 and the
   guest consumes the NoCloud seed. Use a stable, credential-free image URL.

## Configure the installer

Apply this overlay to the [installation values](../installation/customer-install-guide.md).
Replace the example fields and provide `bmf.nico.credentials.clientSecret`
through a protected values file or Helm `--set-file`. Restrict access to
release data and mounted Secrets. Keep rendered values out of logs.

```yaml
global:
  services:
    bmaas:
      enabled: true
  networking:
    provisioningEnabled: false
bmf:
  bcm:
    enabled: false
  netbox:
    enabled: false
  metal3:
    enabled: false
  testBackend:
    metal3:
      enabled: false
  nico:
    enabled: true
    url: https://nico.example.com
    org: osac
    siteId: "11111111-1111-4111-8111-111111111111"
    credentials:
      tokenUrl: https://sso.example.com/realms/nico/protocol/openid-connect/token
      clientId: osac-bmaas
    machinePoolSelector:
      pool: osac-east
```

Use the API base URL before `/v2/org`. The optional `siteId` limits
selection to one site. All pool labels must match. Use separate hardware
types for different sites. Disabling network provisioning is installation
wide. OSAC skips the tenant network handoff and reports no tenant IP.

Check the BMF deployment mounts `osac-inventory-config` and
`osac-management-config` (default names). The chart also supplies
`aap-nico-credentials` to the AAP configuration job. After bootstrap or
rotation, verify that both `osac-create-bare-metal-instance` and
`osac-delete-bare-metal-instance` use the same `osac-nico` credential.
Substitute your configured AAP prefix. Check the org, endpoints and client
ID without printing the client secret. Ensure both workers trust the site CA.

## Publish an offering

Use the private API as an administrator. Set `PRIVATE_URL` to the service
origin, `AUTH_HEADERS` to a protected file with the bearer authorization
header, `TEMPLATE` to the shared bare-metal template name and `TYPE_UUID`
to the NICo Instance Type UUID. Supply the verified `IMAGE_URL` and
64-digit hex `SHA256`. Adapt the example hardware to match the pool. The type requires a
fabric port even with network provisioning disabled.

```bash
set -eo pipefail
create_shared() {
  curl --fail --silent --show-error --header "@$AUTH_HEADERS" \
    --header 'Content-Type: application/json' --data-binary @- \
    "$PRIVATE_URL/api/private/v1/$1" | jq -er '.id'
}

image=$(jq -n --arg url "$IMAGE_URL" --arg sha "$SHA256" '{
  metadata: {name: "east-linux", tenant: "shared"},
  spec: {source_type: "SOURCE_TYPE_HTTP_URL", source_ref: $url,
         sha256_digest: $sha, architecture: ["ARCHITECTURE_AMD64"],
         first_boot: {format: "DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG"}}
}' | create_shared disk_images)

hardware=$(jq -n --arg uuid "$TYPE_UUID" '{
  metadata: {name: "east-host", tenant: "shared"},
  spec: {host_label_selector: {match_labels: {instanceTypeId: $uuid}},
         hardware: {cpu: {architecture: "amd64", cores: 32, threads_per_core: 2},
                    memory: {total_gb: 256},
                    network_ports: [{name: "ens5", role: "fabric",
                                     type: "Ethernet", speed: "10Gbps"}]}}
}' | create_shared bare_metal_instance_types)

jq -n --arg image "$image" --arg hardware "$hardware" --arg template "$TEMPLATE" '{
  metadata: {name: "east-offer", tenant: "shared"},
  title: "East Linux host", description: "Dedicated site host",
  published: true, template: {name: $template, tenant: "shared"},
  fields: {disk_image: {locked: {id: $image}},
           instance_type: {locked: {id: $hardware}},
           ssh_key: {editable: {}}, user_data_source: {editable: {}},
           run_strategy: {editable: {}}}
}' | create_shared bare_metal_instance_catalog_items
```

Check host quota and offering visibility for each intended tenant.
The hardware selector uses the NICo UUID. The offering locks the OSAC
resource IDs. For CLI registration the equivalent selectors are
`--host-label "instanceTypeId=$TYPE_UUID"` on the hardware type and
`--source-type http-url --source-ref "$IMAGE_URL" --sha256-digest "$SHA256" --first-boot-format cloud-config`
on the DiskImage.

### First boot

For SSH key injection, declare the format on the DiskImage. Use plain
`#cloud-config` with the default account for [cloud-init](https://cloudinit.readthedocs.io/en/latest/reference/modules.html#ssh).
Without a key, AAP passes user data through unchanged. AAP reads the
BMI-owned Secret and leaves its contents intact.

[Ignition](https://coreos.github.io/ignition/supported-platforms/) requires
a separately qualified site template `qcow-ignition` with exactly
`image_url`, `image_sha` and `ignition_url` and no required artifacts.
Its installer must verify the image, make networking available early and
supply `ignition.config.url` for first boot using the NICo user-data URL.
Use `--first-boot-format ignition --first-boot-version 3.5.0` and matching
Ignition JSON for the `core` account. Version `3.4.0` is also supported.
The stock NoCloud template cannot provide this boot path.

## Request and operate a host

As a tenant, use your public API login and a public SSH key.

```sh
osac get baremetalinstancecatalogitems
osac create secret --name login-key --type ssh-public-key \
  --from-file public_key="$HOME/.ssh/id_ed25519.pub"
osac create secret --name first-boot --type user-data --from-file userdata=cloud-init.yaml
osac create baremetalinstance --name worker-0 --catalog-item east-offer \
  --ssh-key login-key --user-data-secret first-boot --run-strategy Always
osac get baremetalinstances worker-0 -o yaml
```

Omit the user-data Secret and its flag for key-only provisioning. Wait for
`Provisioned` and `Ready`. Verify the installed image, guest login and user
data at the provider-assigned address separately.

Run `osac edit baremetalinstance worker-0` for each power operation. Set
`spec.run_strategy` to `BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED` to stop
or `BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS` to start. To reboot a running
host, increment `spec.restart_trigger` once and wait for
`status.restart_trigger` to match. Check the same Machine and Instance
after reboot. Run `osac delete baremetalinstance worker-0` to release it.

## Trace a request

1. Find the BMI in the BMF namespace. Compare its UID, `spec.externalHostID`
   and `status.provisioningJobs` with the Machine claim and AAP job.
   Check the Machine's site, NICo tenant and Instance ID.
2. For a rejected image, check the HTTP(S) source, digest, architecture and
   first-boot declaration. Registry sources belong to registry workflows.
   Correct immutable fields by registering a new image. Check the site
   template, the per-BMI Operating System's parameters and site sync,
   then the Instance named `osac-bmi-<UID>` and its VPC.
3. If power is unconfirmed, inspect the pending request, site workflow,
   provider role, Tray mapping and Flow. Compare a fresh reading with
   physical power. Allow reconciliation to observe completion before
   asking for another change. A REST timeout can leave a workflow running.

## Release flow

1. On deletion, BMF stops issuing power requests. NICo owns power during
   sanitization. The `osac.openshift.io/pending-power` annotation records an
   unconfirmed request for diagnostics.
2. BMF asks Ansible Automation Platform (AAP) to cancel any running create
   job and waits for it to stop before starting the delete job.
3. AAP checks the live BMI, its Machine claim, and the Instance referenced
   by the Machine. The Instance must match the UID, Machine, site and
   configured NICo tenant. AAP deletes that Instance and waits for NICo to
   clear the association and report the Machine `Ready`.
4. AAP removes the tenant's per-BMI Operating System. The site VPC and
   provider-published images stay in place.
5. After cleanup succeeds, BMF clears its own claim and removes the
   finalizers. An interrupted cleanup resumes against the same Machine.

With `global.networking.provisioningEnabled=false`, BMF skips network
attachment, handoff, IP discovery and offboarding. It still records hardware
MAC addresses for host identification.

## Recovering an uncertain create

A create job records the Machine ID in the BMI annotation
`osac.openshift.io/nico-create-attempt` before sending a create request.
A retry observes the same Machine. An empty association cannot rule out a
request still in flight. While the outcome is unknown, deletion retains
the claim and finalizers. See the BMI's `DeprovisionTemplateComplete`
condition and `status.provisioningJobs` for the latest attempt.

1. Verify the deleting BMI's UID and saved Machine ID against the claim.
   Check the tenant's Instances for that UID, the NICo site workflow and
   the Core allocation record for that Machine.
2. If the Instance is present, allow AAP to verify and delete it. If the
   association is stale, wait for inventory to converge. Investigate any
   ownership conflict before taking action.
3. If the workflow has ended, Core confirms there is no allocation,
   the Machine is `Ready` and no create can still complete, an administrator
   can clear the attempt annotation on the **deleting** BMI. First ensure
   the create job has stopped. Use a resource-version precondition to avoid
   overwriting a concurrent update.

```sh
kubectl -n "$namespace" get baremetalinstance "$bmi" -o yaml
# After the checks above, use the resource version you inspected.
kubectl -n "$namespace" annotate baremetalinstance "$bmi" \
  --resource-version="$resource_version" osac.openshift.io/nico-create-attempt-
```

The next delete attempt checks availability, removes the per-BMI image
definition and returns control to BMF. Leave the finalizers and Machine
claim in place for BMF to clear.

## References

- [NICo BMaaS design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7195-nico-bmaas-integration/design.md)
- [BMaaS with provider networking disabled](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md#provider-networking-disabled)
