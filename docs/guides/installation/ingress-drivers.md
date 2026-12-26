# Ingress drivers

The `osac` chart serves its APIs through one of two ingress drivers,
selected with the `service.ingress.driver` value:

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
make install-infra PLATFORM=openshift PROFILE=<profile> NS=<namespace> \
  INFRA_HELM_ARGS='--set gatewayapi.enabled=true'
make install-osac PLATFORM=openshift PROFILE=<profile> NS=<namespace> \
  INGRESS_DRIVER=gatewayapi
```

The value must be quoted: as a make command-line argument it is a
single word, and an unquoted `--set gatewayapi.enabled=true` splits
into two shell words that never reach Helm.

With an external Keycloak (see the
[external services guide](external-services-support-guide.md)) also
set the issuer for the UI and the API services — the recipe above
points them at the bundled Keycloak's route, and UI login would
attempt the wrong issuer.

### Prerequisites

* **OpenShift 4.22 or later with the CIO-managed Gateway API.** The
  `gatewayapi` driver is OpenShift-only and renders
  `BackendTLSPolicy/v1`, which the cluster bundle provides from 4.22.
  Its GatewayClass is served by the OpenShift
  Cluster Ingress Operator (`openshift.io/gateway-controller/v1`), a
  platform operator that ships with the cluster; Kind has no such
  controller, and creating the GatewayClass there would leave it
  unaccepted forever — the installer's `wait-cio-gatewayclass` hook
  times out after 900 s and the install fails closed, before anything
  else runs. The infra chart installs the cluster-scoped GatewayClass
  when `gatewayapi.enabled` is set (as in the install above); on
  OpenShift that creation is what triggers the operator to install
  istiod and the gateway data plane. Those images are platform-managed
  but not release payload: they are runtime pulls from
  registry.redhat.io, and a disconnected install must mirror them —
  see the
  [disconnected mirroring guide](disconnected/mirroring-core-components.md).
* **GNU Make 4.4 or newer** on the installing machine. The installer
  passes its values lists to a pre-install check through Make's
  exported environment; older makes do not export variables to
  `$(shell)` calls, so the check would see no files and wrongly pass.
  The install fails closed with the found version named if the make is
  older.
* **uv** on the installing machine, for the same pre-install check (see
  below).

### What the chart renders

This is the shared-mode topology (the single-Gateway shape, selected
with `INTERNAL_SHARED_INGRESS=true` on the installer; a gatewayapi
install without a private class and without that flag fails closed
rather than rendering it).
[Split mode](#the-private-gateway-for-the-internal-hostname-osac-8612) moves the internal hostname
and the private-API listeners to a dedicated private Gateway instead.

* A `Gateway` with six HTTPS listeners on port 443: the external and
  internal hostnames, and the Service names in both spellings —
  `fulfillment-api`, `fulfillment-internal-api`,
  `fulfillment-api.<ns>.svc.cluster.local` and the internal equivalent.
  TLS terminates at the gateway with the frontend certificate, which
  carries all of those SANs.
* Two `HTTPRoutes` (external and internal), routing by hostname to the
  API services. See the route precedence and timeout rules below.
* Three `BackendTLSPolicies` telling the gateway to trust the backends'
  own CA, backed by a trust-manager `Bundle` sourced from the
  ClusterIssuer CA Secret.
* The `fulfillment-api` and `fulfillment-internal-api` Services become
  **selectorless**: nothing the chart owns selects their pods. The
  bridge below wires them to the gateway's endpoints instead.

### Route precedence and timeouts

Gateway API route matching is implementation-defined where rules
overlap, so the HTTPRoutes pin the order by specificity:

* **Exact matches win.** `ConsoleProxy/Connect` and `Events/Watch`
  (public and private) are Exact paths with **no request timeout** —
  long-lived streams and console sessions must not inherit a bound.
* The gRPC unary catch-all (public services, reflection, health) is
  bounded at **300 seconds**, matching the Envoy listener it replaces.
* The internal route's catch-all is a PathPrefix `/` (it serves the
  private API); the external route's catch-all only matches
  `osac.public.*` and reflection — the private surface has no route
  on the external hostname.
* The console WebSocket (`/api/fulfillment/v1/console_sessions/connect`)
  is an Exact path on **HTTP/1.1 only** — a WebSocket upgrade does not
  exist on HTTP/2, and an h2 request to that path is answered with
  `426 Upgrade Required`. Browsers and every `wss://` client use 1.1
  automatically; manual curl probes need `--http1.1`.

### CORS

The gateway has no CORS filter: application-side CORS is the only
enforcement. The REST gateway and console proxy take their allowed
origins from the API's own external hostname plus the
`httpCorsAllowedOrigins` value; every other origin gets no
`Access-Control-*` headers and the browser blocks the read. This is
narrower than the Envoy driver, whose edge filter echoed any origin —
with credentials. Verified live in both directions on OSAC-7867.

### The installer bridge

In shared mode, in-cluster callers (the UI, the operator, CLI pods)
reach the APIs through the well-known Service DNS names, so the
selectorless Services must still resolve to something. In split mode
the callers dial the private Gateway's own Service instead and the
bridge serves only the public names. The installer's
`scripts/gateway-bridge.sh` runs alongside `helm install --wait`, as the
installing admin, and maintains `EndpointSlice`s that point those
Services at the ready gateway Pod IPs.

The bridge runs outside the cluster because OpenShift's
`RestrictedEndpointsAdmission` rejects EndpointSlice addresses inside
the pod or service network for identities that lack the
`endpointslices/restricted` permission (see OSAC-8179 below). The
installer happens to use the installing admin's credentials, which
carry that permission; a least-privilege identity works as well. The
bridge removes Envoy-era leftovers at their source when switching
drivers, and the install re-runs it once after Helm succeeds so a
release change cannot leave the bridge slices missing.

An automatic in-cluster reconciliation of the bridge (a controller with
a least-privilege Role) is planned; see OSAC-8179. The blocker for that
is already resolved: OpenShift's RestrictedEndpointsAdmission authorizes
the restricted-address writes as `create` on `endpointslices/restricted`
in `discovery.k8s.io`. Ordinary identities need that permission — the
installer bridge runs with the installing admin's credentials today,
and 8179's in-cluster controller would use a namespace-scoped Role
granting exactly that verb.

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
are Kubernetes label values and cap at 63 characters; the install
fails early with a clear message if the full Service name —
`GATEWAY_NAME`-`GATEWAY_CLASS_NAME` — exceeds that. With the
defaults the checked name is
`osac-gateway-<namespace>-openshift-default`, so the namespace can
be at most 32 characters.

### The private Gateway for the internal hostname (OSAC-8612)

A `gatewayapi` install serves every private-API path exclusively from a
dedicated private Gateway, so the private API is unreachable from
outside the provider network. The GatewayClass is the boundary:
`INTERNAL_GATEWAY_CLASS_NAME` must name a class whose load balancer is
reachable only from the provider network (a provider-side
prerequisite, e.g. MetalLB announcing on an internal interface or a
cloud load balancer on a private subnet). It must differ from the
public `GATEWAY_CLASS_NAME`. The install fails closed — at make level,
before Helm — when the class is missing, so the internal hostname is
never silently served from the public Gateway:

```bash
make install-osac PLATFORM=openshift PROFILE=<profile> NS=<namespace> \
  INGRESS_DRIVER=gatewayapi INTERNAL_GATEWAY_CLASS_NAME=<private-class>
```

In split mode the private Gateway carries all private-API traffic: the
internal hostname listener, the Gateway-Service route that in-cluster
callers (controller, REST gateway, MCP server, UI proxy) use for both
public and private RPCs, and the legacy internal Route is removed. Helm
applies the Gateway update and the Route deletion as separate steps, so
the cutover is fail-closed by ordering rather than atomic: while the
legacy Route still exists after the Gateway update has landed, it
passthrough-forwards to the public Gateway, which no longer has an
internal-hostname listener and rejects the SNI; once the Route deletion
lands the path is gone entirely. The pre-upgrade state (Route and
internal listener both present) is unchanged until the upgrade starts.
The callers' dial target derives as
`<name>-<class>.<namespace>.svc:443` from the private Gateway identity;
`INTERNAL_GATEWAY_SERVICE_DNS` overrides it when the private class's
controller names its Service differently (for example Envoy Gateway).
`INTERNAL_GATEWAY_NAME` and `INTERNAL_GATEWAY_NAMESPACE` are optional
and default to `osac-gateway-internal-<namespace>` and the shared
gateway namespace in the chart; a different namespace gets its own copy
of the frontend certificate and requires a `ClusterIssuer`.

The installer passes the split selection as `--set` values, which take
precedence over any values file, so a values file cannot silently
enable `internalSharedIngress` or override the private class behind the
make-level gate.

Rolling back a split-mode install with `helm rollback` restores the
pre-split topology, including the legacy internal Route and the public
Gateway's internal listeners -- and with them external network
reachability to the private API: an external client can connect to the
public address using the internal hostname as SNI, so keeping that
hostname unresolvable in public DNS does not close the path (for
example, `curl --resolve` supplies the address without changing the
SNI), and the same applies to the restored `int-svc` and `int-svc-fqdn`
Service hostnames. Before rolling back, block external access to the
public Gateway (or apply controls that cover every restored
private-API listener and route), and keep the block in place until
split mode is restored. Private DNS is an additional precaution, never
a substitute for that control. API authentication alone does not
preserve the provider-network boundary.

Single-network environments (labs, CI, offline harnesses) may set
`INTERNAL_SHARED_INGRESS=true` instead, which keeps the pre-OSAC-8612
single-Gateway behavior. Never enable this in production: it defeats
the provider-network boundary. Setting both variables is rejected.

### Verification status

The driver is **experimental**. Live verification on an OpenShift 4.22
single-node cluster covers: greenfield installs, driver transitions in
both directions, the full external battery (JWKS, invalid-token
rejection, UI login against Keycloak), the vmaas E2E suite through the
gateway, and a TLS/ALPN round (h2 and http/1.1 negotiation, TLS 1.2
accepted with AEAD ciphers like the Envoy listener, wrong SNI rejected,
wrong CA and hostname-mismatch verification failures). A December 2025
run of the full OSAC-7867 checklist on a fresh install added: all six
listener hostnames serving with validated TLS through both the bridge
and the gateway LoadBalancer; the public/private isolation pair (the
private API path routed on the internal hostname, 404 on the external);
the CORS allowlist in both directions; reflection requiring
authentication (no anonymous metadata surface); a Watch stream held
past t+350 s against the 300 s unary bound (the Exact-match precedence
above); the console signatures (403 before upgrade without auth,
101 + WebSocket close 3000 for a non-ticket JWT, gRPC
`Unauthenticated` with the JWE-parse error); a spoofed Host header
answered 404; and TLS 1.1 refused. Automated CI coverage — the
ingress-facing sanity selection with the driver installed — is planned
under OSAC-8548.

### Limitations

* OpenShift only — no Kind support.
* The bridge publishes IPv4 endpoints only, so a dual-stack gateway
  Service is not fully bridged. The static `gatewayAddress` path is
  chart-direct, not a make target — the values gate refuses a static
  address on the make path so the two slice mechanisms cannot mix —
  and it bridges a single address family: the value takes one address,
  and the chart-managed slices derive one address type from it. A
  dual-stack Service therefore stays single-family until the
  in-cluster bridge (OSAC-8179) grows dual-stack support.

  The bootstrap sequence for the static path, which needs a gateway
  Pod IP that does not exist before the first install:

  1. Install once the default way; the installer bridge wires the
     Services.
  2. Read the address: `oc -n <gateway-namespace> get pod -l
     gateway.networking.k8s.io/gateway-name=<gateway-name> -o
     jsonpath='{.items[0].status.podIP}'`.
  3. Delete the bridge's two EndpointSlices — `oc -n <namespace>
     delete endpointslice fulfillment-api-gateway
     fulfillment-internal-api-gateway`. They were applied with
     kubectl and carry no Helm ownership metadata, so a chart-direct
     upgrade that renders the same names would fail Helm's ownership
     check. The Services have no endpoints between the delete and the
     upgrade — the same unrouted window a driver switch passes
     through (OSAC-8553).
  4. Run `helm upgrade --install` against the chart with the release's
     existing values (the same `-f` files as the original install, or
     `--reuse-values`) plus
     `--set service.ingress.gatewayapi.gatewayAddress=<address>`. The
     chart now renders the same-named slices as Helm-owned objects.

  A gateway Pod replacement is not followed until the next `helm
  upgrade` with the re-read address — the same limitation as the
  installer bridge, which OSAC-8179 tracks. Once the chart owns the
  slices, replacements need only the upgrade; the step-3 delete never
  repeats.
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
