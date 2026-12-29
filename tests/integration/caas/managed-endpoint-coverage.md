# OSAC-7926 managed CaaS endpoint coverage

The `managed-endpoint` Ginkgo label selects four cases in
`suites/cluster/managed_endpoints_test.go`. They create `ocp_small` through the
public Cluster API and observe the installed Fulfillment, operator, AWX and
provider fixtures. `networking-smoke` selects the separate manager dispatch
case in `suites/networking/`. The default, networking-disabled CaaS job still
runs the `ocp_ci_small` regression and excludes these four cases.

| Scenario ID | Production path and required observation |
|---|---|
| `managed-caas-endpoint-lifecycle` | Fulfillment reserves the ingress address and creates automatic API/ingress ExternalIPs and attachments; the operator runs `configure_guest_ingress`, DNS initialization (RFC 2136), DNS publication and removal through AWX. The test retains the first `EndpointsReady=True` watch event and requires the attachment and AWX job completion timestamps to precede it. It holds control-plane availability before endpoint publication, then holds worker detach to prove the Fulfillment ingress claim survives endpoint removal until worker and ClusterOrder cleanup. It checks authoritative DNS, physical worker attachment/DHCP jobs, backend state, provider cleanup and repeated Cluster deletion. |
| `managed-caas-policy-rejection` | Fulfillment's public Cluster Create rejects `auto_external_ip_attachment=false` for `ocp_small` without persisting a Cluster. |
| `managed-caas-ingress-dns-retry` | A per-owner DNS write fault fails the production ingress publication AWX job. The first Ready watch event must remain absent during the fault; after recovery an AWX retry publishes the records, and ordinary deletion removes them. |
| `managed-caas-partial-publication-cancel` | Both endpoint attachments are ready and API DNS is published while an ingress DNS write fails and retries. The first `EndpointsReady=True` event must remain absent. Deleting the Cluster before recovery must stop the pending publication and naturally remove both endpoints, DNS, worker attachments and backend state. |

Each scenario reports its ID, selected Fabric/Kubernetes managers and DNS
class. The successful path also reports AWX execution and authoritative DNS
state. `.github/ci-tests.yml` selects all four scenarios plus the networking
smoke case in five networking-enabled jobs: Netris+CUDN, Netris without a
Kubernetes Manager, AgentlessNet without a Kubernetes Manager, AgentlessNet+CUDN,
and Netris+CUDN with Route 53 DNS. The first four use RFC 2136. The
`networking-profiles.md` matrix names each overlay. The Route 53 fixture
implements the AWS record-change API used by the shipped Ansible role, and its
records are visible through the same authoritative DNS check.

Fulfillment's ingress allocator scans persisted Cluster specs for addresses in
use (`private_cluster_networking.go`). The teardown hold reads that stored spec
through the private API while the workers remain bound; the value it checks is
the allocation claim used by the next create request.

The following CaaS endpoint entry points have direct scenario observations:

| Owner | Entry point | Observation |
|---|---|---|
| Fulfillment | `private_clusters_server.go` Create/Delete and `cluster_reconciler_function.go` projection/deletion | Public API response, persisted Cluster/ClusterOrder, ingress claim during detach hold, eventual deletion and inventory release. |
| Operator | `clusterorder_networking.go` guest ingress, automatic endpoint and DNS lifecycle; `clusterorder_dns.go` RFC 2136 generation holds | First Ready watch version, conditions, endpoint resources, task status and real AWX jobs, DNS publication/removal. |
| Operator | `networkattachment_controller.go` physical worker attachment; network task engine | Ready attachment with DHCP lease, successful Fabric apply/query/delete jobs and AWX evidence. |
| AAP | `playbook_osac_cluster_endpoints.yml` and `osac.service.cluster_endpoints` role | Guest ingress, API and ingress DNS publication/removal, RFC 2136 initialization, failed/retried DNS job. |
| AAP | `playbook_osac_network_task.yml` | ExternalIP and physical worker attachment operations with AWX execution evidence and provider state. |
| Installer | networking manager and DNS class values/schema | Five supported overlays selected by CI; `scripts/test-networking-values.py` rejects `k8s_only`, `cudn_net` and VMaaS without a Kubernetes Manager. |

These Kind fixtures do not prove external provider or guest dataplane traffic.
Address replacement (`activate_replacement_public_dns_*`), a provider failure
during endpoint *removal*, and a tenant competing for the held ingress address
do not yet have deployed scenario coverage. Their existing component tests are
separate evidence. Hosted CI runs for all five profile rows and the all-service
gate tracked by [OSAC-7927](https://redhat.atlassian.net/browse/OSAC-7927)
must be reviewed before closing OSAC-7926.
