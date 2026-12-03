# Legacy ClusterOrder admission webhook

This Kustomize bundle is for existing non-Helm operator deployments. New
deployments should use the operator Helm chart or the generated
`dist/install.yaml` bundle, which install the webhook and its RBAC together.

The standalone path defaults to the legacy development deployment name
`osac-operator-controller-manager` in namespace `osac-devel`, using the
`osac-operator-controller-manager` ServiceAccount and watching ClusterOrders
in `osac-orders`. The manager patch leaves `OSAC_CLUSTER_ORDER_NAMESPACE`
untouched, preserving a custom value on an existing deployment; if it is unset,
the manager uses the `osac-orders` default. If the deployment uses a different
namespace, Deployment name, ServiceAccount, webhook namespace, or cert-manager
issuer, update `kustomization.yaml`, `validatingwebhookconfiguration.yaml`,
`manager-patch.yaml`, and the Certificate issuer reference accordingly. The
manager's runtime identity is read from the Downward API; the webhook matches
that ServiceAccount identity exactly.

Install in this order so the fail-closed webhook is not activated until the
manager can serve it, and the `bind` permission is not granted until the
webhook is ready. Do not apply the complete Kustomize bundle at the start: it
includes the `ValidatingWebhookConfiguration`.

1. Confirm cert-manager and the configured ClusterIssuer are ready.
2. Install the webhook Service and Certificate:

   ```bash
   oc apply -n osac-devel \
     -f osac-operator/config/webhook/service.yaml \
     -f osac-operator/config/webhook/certificate.yaml
   ```

3. Wait for the Certificate, then patch the legacy manager Deployment with its
   webhook port, certificate mount, and runtime identity:

   ```bash
   oc wait --for=condition=Ready certificate/osac-operator-clusterorder-rbac \
     -n osac-devel --timeout=5m
   oc patch deployment osac-operator-controller-manager -n osac-devel \
     --type=strategic \
     --patch-file osac-operator/config/webhook/manager-patch.yaml
   oc rollout status deployment/osac-operator-controller-manager -n osac-devel
   ```

4. Build and push an operator image from this source revision so the manager
   binary includes the admission handler before granting it `bind admin`:

   ```bash
   MANAGER_IMAGE=<registry>/osac-operator:<tag>
   make -C osac-operator image-build image-push IMG="${MANAGER_IMAGE}"
   oc set image deployment/osac-operator-controller-manager -n osac-devel \
     manager="${MANAGER_IMAGE}"
   oc rollout status deployment/osac-operator-controller-manager -n osac-devel
   test "$(oc get deployment osac-operator-controller-manager -n osac-devel \
     -o jsonpath='{.spec.template.spec.containers[?(@.name=="manager")].image}')" \
     = "${MANAGER_IMAGE}"
   ```

   Use a registry and tag available to the cluster; build the image from the
   checkout containing this webhook handler.

5. Now that the manager serves the webhook, activate the
   ValidatingWebhookConfiguration and wait for cert-manager to inject its CA
   bundle:

   ```bash
   oc apply -k osac-operator/config/webhook
   until [ -n "$(oc get validatingwebhookconfiguration \
     osac-operator-clusterorder-rbac-webhook \
     -o jsonpath='{.webhooks[0].clientConfig.caBundle}')" ]; do
     sleep 2
   done
   ```

6. Apply the manager RBAC only after the webhook is active:

   ```bash
   oc apply -f osac-operator/config/rbac/role.yaml
   ```

Do not apply `config/rbac/role.yaml` by itself: it grants the manager `bind` on
the built-in `admin` ClusterRole, and that permission must be paired with this
webhook. The webhook fails closed and validates admin bindings only in generated
ClusterOrder namespaces; the handler additionally checks the exact manager
identity, existing ClusterOrder, generated namespace, and fixed `osac` subject.
