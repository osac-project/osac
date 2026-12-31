# NICo BMaaS qualification

## Machine-a-Tron, 2026-12-28

**Partial. Hardware qualification remains pending.** One of two simulated
Machines was free. The other had an existing allocation and stayed out of
the test. No physical Machine or bootable guest was used.

The lab ran Core `nico-core-debian:b5`, Cloud `nico-rest-api-src:api8093`,
workflow `nico-rest-workflow:latest`, Flow `nico-flow-src:f1` and
`machine-a-tron:latest`. These are deployment tags. They do not establish
release versions or live Tray support.

The candidate BMF reconciler used an isolated Kubernetes namespace and
the lab's NICo APIs. A local adapter ran the Ansible playbooks directly.
The shared OSAC services and Controller stayed on their installed builds.
Only test-owned setup resources were removed.

| Check | Outcome | Observation |
| --- | --- | --- |
| Candidate install and catalog | Pending | Helm render and API examples passed locally. The two E2E tests collected and skipped outside the configured candidate profile. |
| Tenant, site, pool and claim | Passed | The matching Machine carried the BMI UID. BMF saved its ID before the playbook ran. |
| Network and image preparation | Passed | The playbook selected the site-local Flat VPC and the per-BMI Operating System reached Ready and Synced. The test URL and digest were placeholders. |
| Targeted create | Blocked | Cloud reported Ready and usable. Core reported BMC exploration and heartbeat failures. The Instance request returned HTTP 412. No Instance appeared. |
| Failure handling | Passed | After verifying no active allocation, a repeat rejection failed the job immediately, cleared the attempt marker and kept the claim. |
| Cleanup after rejection | Passed | The delete job removed the owned Operating System. BMF released the claim after Ready and completed finalization. Original labels, existing network and occupied host were preserved. The temporary VPC, reservation and type were removed after the run. |
| Boot, SSH, user data and HostInband | Pending | No installed guest. Neither NoCloud nor Ignition was qualified. |
| Tenant isolation, live Tray power, reboot and sanitization | Pending | Requires allocated disposable Machines. A free Machine after rejection cannot demonstrate sanitization. |
| Lost create response and power timeout | Local only | Controller tests covered late association and a timed-out power request across reconciliation. Neither interruption ran on hardware. |

## Machine-a-Tron preflight, 2026-12-30 to 2026-12-31

**Guest and hardware qualification pending.** The single-node OpenShift
cluster and NICo services were available after DNS recovery. The candidate
BMF was absent, so the installation and tenant workflows did not run.

The dedicated worker resolved its NICo tenant and read the free Machine
with its infrastructure provider. The tenant account was Ready with
targeted creation enabled only for the simulator site. The Tray power
request returned HTTP 200 without a usable `actual.state`.

One Machine remained allocated. Neither Machine matched the candidate
pool or had an Instance Type. The tenant lacked the provisioning Flat VPC.
No Instance was released, no guest was reinstalled and no power action
was attempted. Live OS ownership and cleanup still require validation.

## Complete a hardware run

Follow the [site guide](../../../../docs/guides/admin/nico-backend.md)
and the [candidate test instructions](README.md). Use two disposable hosts.
Record immutable build IDs for OSAC, Controller content, NICo Core, Cloud
and Flow. Record the site, host type, image name, digest, architecture,
firmware and first-boot format. Keep credentials and user data out of
the report.

1. Run the setup test and check both tenants can see only the intended
   catalog resources. Record the effective backend, selector and site.
2. Run the tenant workflow for each supported guest. Correlate both BMI
   UIDs with their Machine claims, AAP jobs, Operating Systems, Instances
   and VPC. Confirm the installed image, SSH, first-boot marker and
   HostInband address in the guest.
3. Compare stop, start and reboot with independent physical observations
   and fresh Tray readings. Verify the guest boot ID changes on reboot
   while the Machine and Instance IDs stay fixed.
4. Record the site sanitization workflow, Machine readiness and release
   timestamps. Verify the per-BMI objects disappear and the VPC and
   second tenant's workload survive deletion.
5. On a provider test site with controlled interruption support, observe
   a lost create response and a power timeout separately. Record the site
   workflow and Core allocation before and after retry and deletion.
   Verify no duplicate Instance or power write, no release on ambiguous
   create, and eventual release after NICo completes cleanup. Follow the
   [recovery procedure](../../../../docs/guides/admin/nico-backend.md#recovering-an-uncertain-create)
   for an unresolved outcome.

For each row above, add the result, UTC observation time and a link to
sanitized evidence. Retain blocked checks with the exact missing capability.
