# Draft message to the deployment owner

Could you help validate a candidate VM create/delete race against the target VMaaS deployment?
The fork branch contains DST and a portable reproducer in `docs/testing/dst-discovery-timeout/`.

The real OSAC controller removes its finalizer in a simulation where a launch response is lost and the accepted AAP job remains hidden beyond two minutes.
This is not yet a confirmed real-AAP defect. We need to establish launch commit/visibility behavior and the deployed VM provider's late-write protection.
The shared engine documentation explicitly relies on provider tombstones for work appearing after finalizer removal.

Please provide the exact Controller/gateway builds, OSAC/collection/EE revisions, label-on-launch configuration, OSAC principal permissions, and route timeout/retry/read-routing settings.
Please also identify any provider tombstone or deletion fence and where it prevents late VM writes.
Share sensitive configuration and correlated identities privately, with tokens, cookies, kubeconfigs, secret bodies, job extra_vars, and private endpoints redacted.

On an explicitly authorized disposable deployment/tenant, please test these separately:

1. Drop the launch response after authoritative Controller commit.
2. Let the client time out before launch commit, then establish whether the request later commits or rolls back.

Correlate each run by unique attempt label, job ID, request ID, ComputeInstance API ID and UID.
Capture launch/commit/rollback, repeated OSAC-principal label-list status/results, admin job detail and labels, cancellation acknowledgement/terminal state, and last VM-resource write versus finalizer removal.
Use server-side evidence for commit timing. Distinguish route queueing from Controller transaction delay.
Continue until delayed work is accounted for. One successful run would not establish a hard two-minute upper bound.

The detailed procedure and interpretation table are in `validation-plan.md` beside this message.
Please return the redacted timeline, exact target versions, instrumentation, and any supported product guarantee for commit/rollback or visibility.
If instrumentation cannot establish commit timing, please mark that unknown rather than infer it from the timeout or job creation field.

No production behavior was changed, and no local AAP was created or started for this work.
