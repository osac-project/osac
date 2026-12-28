# NICo backend for bare metal

The bare-metal fulfillment operator (BMF) reserves a Machine by writing the
BareMetalInstance (BMI) UID to the Machine label `osac.openshift.io/bmi-uid`.
The Machine ID in `spec.externalHostID` identifies that same host across
restarts and changes to the installation pool.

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
