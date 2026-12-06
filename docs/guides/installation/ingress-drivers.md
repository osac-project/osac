# Ingress drivers

The `osac` chart serves its APIs through one of two ingress drivers,
selected with the `ingress.driver` value:

| Driver | Default | Mechanism | Platforms |
|---|---|---|---|
| `envoy` | yes | The bundled Envoy ingress proxy (`fulfillment-ingress-proxy`) | OpenShift, Kind |
| `gatewayapi` | no | The OpenShift CIO-managed Gateway API | OpenShift only |

Both drivers serve the same hostnames (`fulfillment-api` and
`fulfillment-internal-api`, plus their namespace-qualified forms) on the
same ports, and both sit behind the OpenShift Routes the chart always
creates. Application traffic and credentials are identical across the
drivers; what changes is what terminates and routes the TLS inside the
cluster.

## The envoy driver (default)

The default deploys the `fulfillment-ingress-proxy` Deployment and
Service alongside the API servers. The Routes pass TLS through to it
(passthrough termination), Envoy terminates TLS with the frontend
certificate, routes by SNI across the public and internal listeners
(ports 8000 and 8001), and forwards to the gRPC and REST backends over
TLS 1.3 with its own upstream certificates.

This driver needs no configuration. The `service.images.envoy` values
control its image.

## The gatewayapi driver

The alternative replaces the bundled Envoy with the cluster's own
Gateway API implementation: OpenShift's built-in ingress, the CIO-managed
Gateway (embedded Sail/Istio, controller `openshift.io/gateway-controller/v1`).
Nothing proxy-shaped is deployed by the release; the routing objects are
rendered by the chart and reconciled by the cluster.

```yaml
service:
  ingress:
    driver: gatewayapi
```

The install command is unchanged otherwise — `make install-osac` with
`INGRESS_DRIVER=gatewayapi`:

```bash
make install-infra PLATFORM=openshift PROFILE=<profile> NS=<namespace> INFRA_HELM_ARGS=--set gatewayapi.enabled=true
make install-osac PLATFORM=openshift PROFILE=<profile> NS=<namespace> INGRESS_DRIVER=gatewayapi
```

### Prerequisites

* **OpenShift with the CIO-managed Gateway API.** The `gatewayapi`
  driver is OpenShift-only; the Gateway controller it needs does not
  exist on Kind. The infra chart installs the cluster-scoped
  GatewayClass for it when `gatewayapi.enabled` is set (as in the
  install above).
* **GNU Make 4.4 or newer** on the installing machine. The installer
  passes its values lists to a pre-install check through Make's
  exported environment; older makes do not export variables to
  `$(shell)` calls, so the check would see no files and wrongly pass.
  The install fails closed with the found version named if the make is
  older.
* **uv** on the installing machine, for the same pre-install check (see
  below).

### What the chart renders

* A `Gateway` with four HTTPS listeners on port 443: the external and
  internal hostnames, in both their Route and Service-name spellings.
  TLS terminates at the gateway with the frontend certificate.
* Two `HTTPRoutes` (external and internal), routing by hostname to the
  API services. gRPC calls use an exact-match Connect route with no
  timeout; REST routes allow 300-second request timeouts.
* Three `BackendTLSPolicies` telling the gateway to trust the backends'
  own CA, backed by a trust-manager `Bundle` sourced from the
  ClusterIssuer CA Secret.
* The `fulfillment-api` and `fulfillment-internal-api` Services become
  **selectorless**: nothing the chart owns selects their pods. The
  bridge below wires them to the gateway's endpoints instead.

### The installer bridge

In-cluster callers (the UI, the operator, CLI pods) reach the APIs
through the well-known Service DNS names, so the selectorless Services
must still resolve to something. The installer's
`scripts/gateway-bridge.sh` runs alongside `helm install --wait`, as the
installing admin, and maintains `EndpointSlice`s that point those
Services at the ready gateway Pod IPs.

The bridge runs outside the cluster because OpenShift's
`RestrictedEndpointsAdmission` rejects EndpointSlice addresses inside
the pod or service network for ordinary identities; the installer's
admin credentials are the only ones allowed to publish them. The bridge
removes Envoy-era leftovers at their source when switching drivers, and
the install re-runs it once after Helm succeeds so a release change
cannot leave the bridge slices missing.

An automatic in-cluster reconciliation of the bridge (a controller with
a least-privilege Role) is planned; see OSAC-8179.

### The pre-install values gate

`INGRESS_DRIVER=gatewayapi` enables a parse-time check that refuses
installs whose values would conflict with the bridge. The chart also
supports a static `ingress.gatewayapi.gatewayAddress` (chart-managed
slices) — the two mechanisms use identical EndpointSlice names, so they
cannot coexist. The gate rejects:

* a static `gatewayAddress` set through `EXTRA_HELM_ARGS` or through any
  values file on the effective list (profile-selected files and
  `-f` overlays included; quoted, flow-style, anchored and tagged YAML
  spellings are all read),
* values URLs (`-f https://...`), which cannot be checked without
  racing Helm's own download,
* a `Make` older than 4.4 (see prerequisites).

Each error names the offending file or URL. The gate is fail-closed: a
check that cannot run (missing uv, unreadable file, invalid YAML) fails
the install rather than reading as "no conflict".

### Choosing a gateway identity

The gateway Service, Gateway and certificate names default to
`osac-gateway-<namespace>` / `osac-gateway-openshift-default` and carry
the release namespace so two releases in different namespaces do not
collide. Override with `GATEWAY_NAME`, `GATEWAY_NAMESPACE` and
`GATEWAY_CLASS_NAME` on the make command line. Gateway Service names
are Kubernetes label values and cap at 63 characters; the install fails
early with a clear message if a name exceeds that.

### Verification status

The driver is **experimental**. Live verification on an OpenShift 4.22
single-node cluster covers: greenfield installs, driver transitions in
both directions, the full external battery (JWKS, invalid-token
rejection, UI login against Keycloak), the vmaas E2E suite through the
gateway, and a TLS/ALPN round (h2 and http/1.1 negotiation, TLS 1.2
accepted with AEAD ciphers like the Envoy listener, wrong SNI rejected,
wrong CA and hostname-mismatch verification failures). See OSAC-7867
for the evidence. Automated CI coverage runs the ingress-facing sanity
selection with the driver installed; see OSAC-8548.

### Limitations

* OpenShift only — no Kind support.
* The bridge publishes IPv4 endpoints only. A dual-stack gateway
  Service is not bridged; use the static `gatewayAddress` path (which
  handles both families) for dual-stack clusters.
* The bridge is maintained by the installer, not reconciled in-cluster;
  a gateway Pod replacement between installs is not followed until the
  next install run (OSAC-8179 tracks the fix).
* Switching from `gatewayapi` back to `envoy` on an existing release
  works (tested live) but passes through a window where the internal
  hostname is unrouted while Envoy comes up (OSAC-8553).

## Related documentation

* [Helm deployment guide](helm-deployment-guide.md) — the install
  targets and values the drivers plug into.
* [Customer install guide](customer-install-guide.md) — the guided
  walkthrough.
* [External services support guide](external-services-support-guide.md)
  — running components outside the cluster.
