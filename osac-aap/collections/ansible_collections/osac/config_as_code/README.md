# Ansible Collection - osac.config_as_code

This role defines the configuration as code of AAP to run the Ansible playbooks
that are part of OSAC.

## Credentials

Since AAP runs in an OpenShift cluster, we expect the required credentials to be
passed as environment variables. These environment variables are defined as
`Secrets` in OpenShift, and used by a container group.

AAP uses separate container groups for config-as-code, cluster fulfillment,
networking operations, compute-instance operations, and storage operations.

### Config-as-code environment variables

In order to reconcile the configuration of AAP, the following environment
variables are used (injected from the configured config-as-code Secret, named
`config-as-code-ig` by default, or the pod where applicable):

| Variable | Description | Default |
|----|----|----|
| `NAMESPACE` | OpenShift namespace (injected by the pod) | — |
| `AAP_INSTANCE_NAME` | Name of the AAP instance | `osac-aap` |
| `AAP_HOSTNAME` | URL of the AAP instance to be configured | `http://` + `AAP_INSTANCE_NAME` |
| `AAP_USERNAME` | Username to authenticate against AAP | `admin` |
| `AAP_PASSWORD` | Password to authenticate against AAP (injected from `osac-aap-admin-password` when running in-cluster) | — |
| `AAP_VALIDATE_CERTS` | Whether to validate the SSL certificate behind `AAP_HOSTNAME` (`true`/`false`) | `true` |
| `AAP_ORGANIZATION_NAME` | The AAP organization that should be created | `osac` |
| `AAP_PROJECT_NAME` | Name of the project to be created | value of `NAMESPACE` |
| `AAP_PREFIX` | Prefix used to create resources in AAP | `AAP_ORGANIZATION_NAME` |
| `AAP_PROJECT_GIT_URI` | Git repository URL for the AAP project | `https://github.com/osac-project/osac.git` |
| `AAP_PROJECT_GIT_BRANCH` | Git branch to use for the project | `main` |
| `AAP_PROJECT_ARCHIVE_URI` | Optional archive URL instead of git (e.g. tarball) | — |
| `AAP_EE_IMAGE` | Registry URL of the execution environment image | `ghcr.io/osac/osac-aap:latest` |
| `AAP_OSAC_SERVICE_ACCOUNT` | Kubernetes ServiceAccount for the cluster-fulfillment, compute-instance-operations, networking-operations, storage-operations, and bare-metal-fulfillment job pods. The config-as-code, publish-templates, and fulfillment-trust-sync pods use their own accounts. | `osac-sa` |
| `LICENSE_MANIFEST_PATH` | Path to the license manifest file to register the AAP instance ([Red Hat account](https://access.redhat.com/management/subscription_allocations)) | `/var/secrets/config-as-code-manifest/license.zip` |
| `REMOTE_CLUSTER_KUBECONFIG_SECRET_NAME` | Name of the secret holding the kubeconfig for the remote cluster (compute instance and storage operations; not supported with provider networking enabled) | — |
| `REMOTE_CLUSTER_KUBECONFIG_SECRET_KEY` | Key within that secret for the kubeconfig file | `kubeconfig` |
| `OSAC_PUBLISH_TEMPLATES_ENABLED` | Whether the periodic **publish-templates** schedule is enabled in Controller (`true`/`false`) | Helm sets this from `instanceGroups.publishTemplates.enabled`; if unset for a manually managed deployment, `true` |
| `NETWORKING_HUB_NAME` | Name of the hub whose kubeconfig networking jobs mount as `/var/run/secrets/osac/clusters/<name>`. Helm sets it only with a secondary Kubernetes Manager; without it nothing is mounted | — |
| `NETRIS_CA_CONFIGMAP` | Optional customer-created ConfigMap name containing `bundle.pem`; config-as-code uses it to render the networking worker's CA mount | — |

These variables must be defined in the configured config-as-code Secret
(`configAsCode.secret`, default `config-as-code-ig`) in the namespace where AAP
is deployed.

`NETRIS_CONTROLLER_URL`, `NETRIS_VALIDATE_CERTS`, and all Netris manager
settings are read directly from `network-fulfillment-ig` by networking jobs.
The installer validates the URL and certificate-validation flag. When
`NETRIS_CA_CONFIGMAP` is configured, the networking worker mounts its
`bundle.pem` read-only at `/etc/netris/ca/bundle.pem` and sets `NETRIS_CA_PATH`.
The generic networking playbook selects the Netris protected strategy for
Netris tasks, which rejects launch-time overrides of these transport inputs.
Customers create the CA ConfigMap in the AAP namespace; the installer does not
copy certificate contents into the execution-environment image.

With a secondary Kubernetes Manager (`global.networking.secondaryK8sManager`)
the networking jobs need a kubeconfig for the hub that authenticates as the
service account `osac-remote-access` of the OSAC namespace:

- The chart creates the account, its `cluster-admin` binding, the token Secret
  `osac-remote-access-token` and the ConfigMap `network-cluster-kubeconfigs`,
  whose kubeconfig names the mounted token file. Every role in the networking
  instance group can read the token.
- The token does not expire, so nothing renews it. To replace it, delete
  `osac-remote-access-token` and run `helm upgrade` again.
- The file name is `instanceGroups.networkFulfillment.hubName` (default `hub`).
  Set it when the hub was registered under another name; otherwise the jobs fail
  with "No kubeconfig is available for cluster <name>" and are retried.
- With an external AAP, add such a kubeconfig to the external container group
  yourself, mounted as `/var/run/secrets/osac/clusters/<hub name>`.

The content of license manifest file must be set in a secret named
`config-as-code-manifest-ig` as `license.zip` in the namespace where AAP is
deployed.

Note: since the container group is configured to run in the same namespace as
the AAP instance, the admin credentials to log against AAP are injected into the
pod.

### Cluster fulfillment environment variables

Here we need to define all the credentials required by the cluster fulfillment
use case, e.g.:

- `AWS_*`: AWS credentials
- `OS_*`: OpenStack credentials
- ...whatever in needed
- `SERVER_SSH_KEY`: Private key used to SSH into bare-metal servers (base64-encoded)
- `SERVER_SSH_BASTION_KEY`: Private key used to SSH into the bastion host (base64-encoded). Required only when `SERVER_SSH_BASTION_HOST` is configured

These variables must be defined in a secret named: `cluster-fulfillment-ig` in
the namespace where AAP is deployed.

The cluster fulfillment needs to access the Kube API of the cluster it runs on,
so the configured AAP service account (`AAP_OSAC_SERVICE_ACCOUNT`, default
`osac-sa`) must exist with enough rights.

### Networking environment variables

Networking jobs read the settings and credentials of the network managers from
the ConfigMap and Secret named `network-fulfillment-ig` in the AAP namespace.
Keys are prefixed with the registration name in upper case. Consult the
selected manager's owner documentation for its settings.

For Netris, place `NETRIS_CONTROLLER_URL`, `NETRIS_VALIDATE_CERTS`,
`NETRIS_USERNAME`, `NETRIS_SITE_ID`, `NETRIS_TENANT_ID`,
`NETRIS_MGMT_VPC_ID`, and other manager settings in the ConfigMap; place
`NETRIS_PASSWORD` in the Secret. Set `NETRIS_CA_CONFIGMAP` to the name of a
ConfigMap containing `bundle.pem` in the AAP namespace. Helm copies this value
from `instanceGroups.networkFulfillment.config` to both the network manager
configuration and the config-as-code Secret. For manually managed deployments,
set the same key in the `network-fulfillment-ig` ConfigMap and the
`config-as-code-ig` Secret; config-as-code reads it from that Secret to mount
the CA bundle in its networking worker. See the
[config-as-code environment variables](#config-as-code-environment-variables)
section and
[`config/base/configmap-network-fulfillment-ig-example.yaml`](../../../../config/base/configmap-network-fulfillment-ig-example.yaml)
and [`config/base/secret-network-fulfillment-ig-example.yaml`](../../../../config/base/secret-network-fulfillment-ig-example.yaml).

### Compute instance operations environment variables

Compute instance (VMaaS) job templates run in the
`compute-instance-operations-ig` instance group. The default KubeVirt path
(`ocp_virt_vm`) uses the configured AAP service account
(`AAP_OSAC_SERVICE_ACCOUNT`, default `osac-sa`) and does not require credentials
in a dedicated secret.

The pod spec optionally mounts a secret named
`compute-instance-operations-ig`. Create it only when a deployment-specific
compute template needs extra environment variables. OpenStack credentials are
not required for VMaaS; Neutron networking uses `network-fulfillment-ig`, and
cluster/ESI floating-IP workflows use `cluster-fulfillment-ig`. Jobs use the
configured AAP service account (`AAP_OSAC_SERVICE_ACCOUNT`, default `osac-sa`).

The compute instance instance group also optionally mounts `storage-operations-ig`
for JIT tenant storage during VM provisioning, and may mount a remote cluster
kubeconfig when `REMOTE_CLUSTER_KUBECONFIG_SECRET_NAME` is configured.

### Storage operations environment variables

Storage jobs use the isolated `storage-operations-ig` secret and config map. The
worker optionally mounts the same remote-cluster kubeconfig secret configured by
`REMOTE_CLUSTER_KUBECONFIG_SECRET_NAME` and exports its path as
`OSAC_REMOTE_CLUSTER_KUBECONFIG`. Tenant StorageClass provisioning and teardown
use this kubeconfig when it is configured; without it, they use the worker's
default cluster context. ClusterOrder storage continues to use the per-job
`admin_kubeconfig`.

## Deploy a local AAP installation using CRC

### Download and deploy CRC

CRC is basically OpenShift in a VM, you can download it from Red Hat Console:
https://console.redhat.com/openshift/downloads. You will need `oc` which is
downloadable from the same place.

Extract the package, put the binary in your path, start the cluster, and log as
`kubeadmin`:

    crc start
    oc login -u kubeadmin  https://api.crc.testing:6443

## Install AAP

Install the AAP operator (more information
[here](https://docs.redhat.com/en/documentation/red_hat_ansible_automation_platform/2.5/html/installing_on_openshift_container_platform/installing-aap-operator-cli_operator-platform-doc#install-cli-aap-operator_installing-aap-operator-cli)):

    cat << EOF > aap_install.yml
    ---
    apiVersion: v1
    kind: Namespace
    metadata:
      labels:
        openshift.io/cluster-monitoring: "true"
      name: aap
    ---
    apiVersion: operators.coreos.com/v1
    kind: OperatorGroup
    metadata:
      name: ansible-automation-platform-operator
      namespace: aap
    spec:
      targetNamespaces:
        - aap
    ---
    apiVersion: operators.coreos.com/v1alpha1
    kind: Subscription
    metadata:
      name: ansible-automation-platform
      namespace: aap
    spec:
      channel: 'stable-2.5-cluster-scoped'
      installPlanApproval: Automatic
      name: ansible-automation-platform-operator
      source: redhat-operators
      sourceNamespace: openshift-marketplace
    EOF

    oc apply -f aap_install.yml

### Deploy AAP

Create a new namespace and deploy an AAP instance using these manifests:

    cat << EOF > aap.yml
    ---
    apiVersion: v1
    kind: Namespace
    metadata:
      labels:
        openshift.io/cluster-monitoring: "true"
      name: fulfillment-aap
    ---
    apiVersion: aap.ansible.com/v1alpha1
    kind: AnsibleAutomationPlatform
    metadata:
      name: fulfillment
      namespace: fulfillment-aap
    spec:
      image_pull_policy: IfNotPresent
      controller:
        disabled: false
      eda:
        disabled: false
      hub:
        disabled: true
      lightspeed:
        disabled: true
    EOF

    oc apply -f aap.yml

### Apply OSAC configuration on AAP instance

#### Config-as-code configuration

Create the secrets required for the configuration of AAP:

    cat << EOF > config-as-code
    AAP_HOSTNAME=<your AAP hostname>
    AAP_VALIDATE_CERTS=true
    AAP_ORGANIZATION_NAME=<the organization name to be created in AAP>
    AAP_PROJECT_NAME=<the project name to be create in AAP>
    AAP_PREFIX=aap-prefix
    AAP_PROJECT_GIT_URI=<the git repository where your playbooks and rulebooks live>
    AAP_PROJECT_GIT_BRANCH=<the git branch to be tracked>
    AAP_EE_IMAGE=<the execution environment image>
    OSAC_FULFILLMENT_SERVICE_URI=<URI of the OSAC fulfillment service>
    OSAC_TEMPLATE_COLLECTIONS=<collections containing OSAC templates>
    EOF

    oc apply -f config-as-code -n fulfillment-aap
    oc create secret generic config-as-code-ig --from-env-file=config-as-code -n fulfillment-aap
    oc create secret generic config-as-code-manifest-ig --from-file=license.zip=/path/to/license.zip` -n fulfillment-aap

#### Fulfillment operations configuration

Create service account and secret required for the fulfillment operations, such
as AWS and OpenStack credentials:

    cat << EOF > osac_sa.yml
    ---
    apiVersion: v1
    kind: ServiceAccount
    metadata:
      name: osac-sa
    ---
    apiVersion: rbac.authorization.k8s.io/v1
    kind: ClusterRoleBinding
    metadata:
      name: osac-sa
    roleRef:
      apiGroup: rbac.authorization.k8s.io
      kind: ClusterRole
      name: cluster-admin
    subjects:
      - kind: ServiceAccount
        name: osac-sa
        namespace: fulfillment-aap
    EOF

    cat << EOF > fulfillment_creds
    AWS_ACCESS_KEY_ID=...
    AWS_SECRET_ACCESS_KEY=...
    AWS_REGION=...
    OS_AUTH_URL=...
    OS_PROJECT_NAME=...
    ...
    EOF

    oc create secret generic cluster-fulfillment-ig --from-env-file=fufillment_creds -n fulfillment-aap

#### Template publisher authentication

The `publish-templates` execution group uses the Keycloak client-credentials
flow to authenticate its Fulfillment REST calls. In the AAP namespace, provide
the `fulfillment-controller-credentials` Secret with `client-id` and
`client-secret` keys, and the `aap-fulfillment-auth-config` ConfigMap with the
`OSAC_FULFILLMENT_ISSUER_URL` key. The installer provisions the Secret from
Keycloak's managed client credentials and renders the ConfigMap from
`service.auth.issuerUrl` when template publishing is enabled.

For a separately managed AAP deployment, provision those resources through the
deployment's secret-management process and configure the `publish-templates`
instance group to expose them to its execution pods. Do not place the client
secret in a ConfigMap, playbook variable, or checked-in values file.

The `template-publisher` ServiceAccount remains the execution pod's Kubernetes
API identity. Its projected Kubernetes token is separate from the Keycloak
client-credentials token used for Fulfillment requests; it no longer needs
permission to create service-account tokens.

#### Fulfillment Secret reader

The platform configures the bundled Keycloak client `osac-aap-secret-reader`.
When Fulfillment is enabled, AAP bootstrap registers the custom credential
`<prefix>-fulfillment-secret-reader`. Fulfillment limits this identity to
private `Secrets/Get` in all customer tenants and in the `shared` and
`system` scopes. Fulfillment denies reads of Secrets with names containing
`break-glass-credentials` and Secrets of type `SERVICE_ACCOUNT_CREDENTIAL`.
Restrict access to the credential and any associated job
template, project, and runner to trusted automation.

To enable a playbook to read private Fulfillment Secrets, explicitly attach
`<prefix>-fulfillment-secret-reader` to the trusted AAP job template that runs it.
For a job template managed by config as code, add the credential name to that
template's `credentials` list.

Fulfillment binds the reader grant to the sole trusted OIDC issuer, which
Helm configures from `service.auth.issuerUrl`. For a server configured with
multiple trusted issuers, set `--aap-secret-reader-issuer` to the reader
client's issuer from `--grpc-authn-trusted-token-issuers`. The reader grant
is disabled when no issuer is selected.

The bootstrap Job reads `client-secret` from the
`aap-fulfillment-secret-reader` Secret in its namespace. For an external
Keycloak deployment, create a confidential service-account-only client with
the ID `osac-aap-secret-reader`, the `osac-api` audience, a `client_id` claim,
the service-account username `service-account-osac-aap-secret-reader`, and
no administrative roles. Provision the Kubernetes Secret through your
secret-management system before running bootstrap.

For standalone bootstrap with the reader enabled, provision the Secret and
create this ConfigMap in `fulfillment-aap`, the Job's namespace. Replace the
example URLs with your reader client's issuer and a private API HTTPS listener
the runner can reach. If you do not use the reader, omit both resources.

    apiVersion: v1
    kind: ConfigMap
    metadata:
      name: aap-fulfillment-secret-reader
      namespace: fulfillment-aap
    data:
      OSAC_AAP_SECRET_READER_ISSUER_URL: https://keycloak.example.com/realms/osac
      OSAC_AAP_SECRET_READER_API_URL: https://fulfillment-api.example.com

The credential injects a client secret file, client ID, issuer URL, private
API URL, and CA bundle path into the runner. Configure the job's instance
group to mount the `ca-bundle` ConfigMap at `/etc/ca-bundle`. The default
private API URL is `https://fulfillment-internal-api:8001`. If the runner
cannot reach the Service, point `aap.configAsCode.fulfillmentInternalApiUrl`
at the HTTPS listener root of the internal API Route. Use the host with an
optional port and trailing slash. Omit path prefixes, credentials, query
strings, and fragments. Ensure the bundle trusts both the Route and the issuer.

Pass the canonical Secret ID to the playbook. Use
`query('osac.service.fulfillment_secret_data', secret_id, data_key='key') | first`
with the desired data key in a task with `no_log: true`. Check for the sanitized
`error` before consuming the base64-encoded `value`. The lookup uses Fulfillment's
private API and retries once on HTTP 401 with a fresh Keycloak token. Use
`no_log: true` on tasks that consume the value and keep it out of persistent
facts, job extra vars, and job artifacts. Jobs that call other Fulfillment
methods can reuse `osac.service.fulfillment_token` with their own identity and
grant. The template publisher can supply its secret through
`OSAC_FULFILLMENT_CLIENT_SECRET`.

For bundled Keycloak, rotate the credential by updating the
`osac-aap-secret-reader` key in the `keycloak-client-secrets` Secret and
rerunning the infrastructure upgrade. The upgrade applies the new secret
to the Keycloak client before publishing it to the bootstrap Secret.
For external Keycloak, rotate the client secret there and update the
bootstrap Secret. In either case, rerun platform bootstrap to update the
AAP credential and launch a fresh job to use the new credential file.

#### Bootstrap AAP configuration

Use the execution environment built in the scope of `osac-aap` to run the
playbook that will perform the initial configuration of AAP:

    cat << EOF > job.yml
    apiVersion: batch/v1
    kind: Job
    metadata:
      name: aap-bootstrap
    spec:
      template:
        spec:
          containers:
            - image: ghcr.io/osac/osac-aap:latest
              name: bootstrap
              args:
                - ansible-playbook
                - -e
                - aap_bootstrap=true
                - "osac.config_as_code.subscription"
                - "osac.config_as_code.configure"
              envFrom:
                - secretRef:
                    name: config-as-code-ig
                - configMapRef:
                    name: aap-fulfillment-secret-reader
                    optional: true
              env:
                - name: OSAC_AAP_SECRET_READER_CLIENT_SECRET
                  valueFrom:
                    secretKeyRef:
                      name: aap-fulfillment-secret-reader
                      key: client-secret
                      optional: true
                - name: AAP_USERNAME
                  value: admin
                - name: AAP_PASSWORD
                  valueFrom:
                    secretKeyRef:
                      name: fulfillment-admin-password
                      key: password
                - name: LICENSE_MANIFEST_PATH
                  value: /var/secrets/config-as-code-manifest/license.zip
              volumeMounts:
                - name: config-as-code-manifest-volume
                  mountPath: /var/secrets/config-as-code-manifest
                  readOnly: true
          volumes:
            - name: config-as-code-manifest-volume
              secret:
                secretName: config-as-code-manifest-ig
          restartPolicy: Never
      backoffLimit: 4
    EOF

    oc apply -f job.yml -n fulfillment-aap
