# OSAC-7925 PR verification

Tested the networking profiles from commit `22afd6153637db617b7a8945dc4d5b95626e3b91` in isolated Kind clusters. The two expected-rejection profiles passed. The positive profiles did not complete successfully.

## Results

| Check | Result | Notes |
|---|---|---|
| `make -C tests/integration/caas check unit` | Pass | CaaS lint, chart checks, and all 16 Ginkgo suites passed after the local fixture fixes. |
| `PROFILE=vmaas-no-kubernetes-manager` | Pass | Rejected at installer rendering with the expected missing Kubernetes Manager message. |
| `PROFILE=vmaas-agentless-cudn-evpn` | Pass | Rejected at NetworkClass resolution with the expected network type mismatch. The profile setup installed fake `VirtualMachine` and `VirtualMachineInstance` CRDs. |
| `PROFILE=bmaas-agentless-net` | Incomplete / blocked | Reached NetworkClass readiness and verified the BMF deployment. AWX returned HTTP 404 for network job launches; its database contained no network job templates. The Ginkgo preparation spec was interrupted after 9m52s rather than waiting on a 20-minute deadline. |
| `PROFILE=vmaas-netris-cudn-evpn` | Fail before OSAC deployment | The Netris fake advertises an `http://` service URL; chart validation requires `https://`. |
| `pre-commit run --files ...` | Pass | All changed files passed applicable hooks. |
| `make -C tests/integration/caas lint` | Pass | CaaS Go lint passed after formatting the namespace-scoped fixture changes. |
| `git diff --check`, `bash -n` | Pass | No whitespace errors or shell syntax errors. |

The profile runner cleaned up all generated Kind clusters. The checks cover the listed local CaaS harness changes on top of the stated source commit; they had not yet been committed at verification time.

## Follow-up required

The positive profiles are not verified. Fix AWX network-template provisioning and provide an HTTPS Netris test endpoint (or TLS-enabled fake), then rerun both positive profiles. The successful rejection tests do not prove end-to-end provisioning.
