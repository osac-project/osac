# cluster_csi_install

Installs the OSAC CSI driver for one ClusterOrder. It runs from
`playbook_osac_install_cluster_csi.yml` (job template
`<prefix>-install-cluster-csi`), which the operator launches once per Ready
ClusterOrder.

## What it installs

- **Hub controller:** Helm release `osac-csi-controller` (mode
  `hubController`) in the hosted control plane namespace `<ns>-<hc>`, where
  `<ns>` and `<hc>` are `status.clusterReference.namespace` and
  `hostedClusterName`. Alongside it: the fulfillment credentials Secret
  (copied from the `osac-csi-driver` Keycloak client), the fulfillment
  ConfigMap, the CA bundle ConfigMap, and the kubeconfig Secret for the guest.
- **Guest node half:** Helm release `osac-csi-node` (mode `guestNode`) in
  `osac-csi` on the guest, through `osac.templates.osac_csi_storage`
  `install_driver`, and a token for the guest ServiceAccount
  `osac-csi-hub-controller` that the hub controller acts as. No fulfillment or
  storage vendor credential goes to the guest.

The job installs no storage vendor component. The cluster storage job adds
vendor node plugins to the `osac-csi-node` release from the tenant's tiers. A
rerun of this job keeps the release's `vendors` values, so it does not remove
those plugins.

## VAST NFS (`tasks_from: vast_nfs.yaml`)

The cluster storage job (`playbook_osac_create_tenant_cluster_storage.yml`)
includes this for a ClusterOrder with a VAST NFS tier, before it creates
StorageClasses. It enables the VAST NFS controller in the hub `osac-csi-backends`
release, unless that controller already runs, and adds the VAST NFS node plugin
to the guest's `osac-csi-node` release. Both use the chart version below. It does
nothing when the guest has no `osac-csi-node` release. If it fails, the job
provisions the cluster's other tiers, leaves the VAST NFS tiers without a
StorageClass, and fails.

## Inputs

- `osac_job_vars.resource`: the ClusterOrder. It needs the
  `osac.openshift.io/tenant` annotation, the
  `osac.openshift.io/clusterorder-uuid` label (the fulfillment Cluster id,
  passed to the hub controller as `controller.clusterID` so volumes record their
  owning Cluster), and `status.clusterReference.namespace` and
  `hostedClusterName`. The job fails before any change without the label.
- `osac_job_vars.admin_kubeconfig` (or top-level `admin_kubeconfig`): the guest
  cluster's admin kubeconfig.

The operator also sends `osac_job_vars.fulfillment_endpoint` and
`fulfillment_issuer_url`. The role ignores them: the endpoint is
`cluster_csi_install_fulfillment_endpoint`, and the issuer comes from the
installer's fulfillment ConfigMap.

`resource` may lack `kind` and `apiVersion`: the operator's CSI install
controller reads the ClusterOrder with an uncached API read, which returns no
TypeMeta. The role accepts a missing kind and refuses any kind other than
`ClusterOrder`, naming it.

## Main variables

See `defaults/main.yaml` and `meta/argument_specs.yaml` for all of them.

| Variable | Default | Purpose |
|---|---|---|
| `cluster_csi_install_fulfillment_endpoint` | `fulfillment-internal-api.<source ns>:8001` | Hub-internal fulfillment endpoint. The host name must match a SAN of the internal API certificate, because the controller verifies it with the hub CA. |
| `cluster_csi_install_fulfillment_ca_source_config_map` / `_ca_source_key` | `ca-bundle` / `bundle.pem` | Hub CA bundle, copied under the same key into `cluster_csi_install_fulfillment_ca_config_map` (`osac-csi-fulfillment-ca`) in `<ns>-<hc>`. The release sets `tls.useCABundle` with it. The job fails naming the ConfigMap and key if it is missing. |
| `cluster_csi_install_image` | `OSAC_CSI_DRIVER_IMAGE_REPOSITORY` / `_TAG` / `_PULL_POLICY`, set by `aap.csiCharts.driver.image` | Optional csi-driver image override for both halves, the default of the two extra values below. Empty keeps the chart's image. |
| `cluster_csi_install_controller_extra_values` | `image: cluster_csi_install_image`, or `{}` | Extra Helm values for the hub controller (for example `image.tag`). The computed values (mode, tenant, guest access, fulfillment) take precedence. |
| `cluster_csi_install_node_extra_values` | `image: cluster_csi_install_image`, or `{}` | Extra Helm values for the guest node release (for example `image.tag`). The computed values (mode, and the release's current `vendors`) take precedence, a `vendors` key here is dropped, and `install_driver` refuses its locked keys. |
| `cluster_csi_install_chart_ref` / `_chart_version` | `OSAC_CSI_DRIVER_CHART_REF` (else `oci://ghcr.io/osac-project/charts/csi-driver`) / `OSAC_CSI_DRIVER_CHART_VERSION` | csi-driver chart for both halves; it must support the `hubController` and `guestNode` modes. The release pipeline stamps both through `aap.csiCharts.driver`. The job fails when the version is empty. |
| `cluster_csi_install_backends_chart_ref` / `_chart_version` | `OSAC_CSI_BACKENDS_CHART_REF` (else `oci://ghcr.io/osac-project/charts/csi-backends`) / `OSAC_CSI_BACKENDS_CHART_VERSION` | csi-backends chart for the VAST NFS controller (`tasks_from: vast_nfs.yaml`), stamped through `aap.csiCharts.backends`. Required when that job enables the controller. |
