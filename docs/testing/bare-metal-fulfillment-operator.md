# bare-metal-fulfillment-operator

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers and evidence;
inspect test source for individual cases. Paths are relative to
`bare-metal-fulfillment-operator/`; touched-area requirements are in the
[guide](../../bare-metal-fulfillment-operator/AGENTS.md#integration-testing).

Discover targets with `make help`; `make test` and `make integration-tests` are
the public entry points. The CI job runs the installer's Kind target with the BMF
suite (repository-root `make -C osac-installer help`, `.github/workflows/`).

## Test tiers

| Tier | Suite | Real | Faked or omitted |
|---|---|---|---|
| Unit | Co-located Go unit tests | Allocation, lifecycle, client and provider logic in isolation | Kubernetes and provider APIs mocked. |
| Envtest | `internal/controller/` | Kubernetes API, etcd, OSAC and static Metal3 CRDs | Metal3 controller, Ironic/BMC, hardware and some provider clients faked. |
| Component integration | Deployed `test/integration/` | Deployed operator, CRDs, API, pool/instance flows, status | Static `BareMetalHost` state and simulated transitions; no real Metal3 operator, Ironic, BMC or hardware. |
| Component integration (CI) | Installer Kind target, `SUITE=bmf` | BMF-only suite, then deployed BMF and OSAC controllers against a capture-only AAP service | Static Metal3 state and Fabric outcomes; no real Metal3, Fabric, Ironic, BMC or hardware. Deployed automatic ExternalIP feedback remains a gap under [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619). |
| Contract | Real NetBox Community version matrix tracked in [OSAC-7518](https://redhat.atlassian.net/browse/OSAC-7518) | Real NetBox REST semantics | The HTTP fixture shared by Envtest and Kind exercises OSAC behavior. |
| Component integration (Kind) | Installer BMF NetBox test target | Deployed BMF controller, Kubernetes API, Metal3 CRDs | NetBox, the Secret API and OAuth token issuance are mocked in-cluster; Metal3/Ironic/BMC hardware remains absent. See [OSAC-7519](https://redhat.atlassian.net/browse/OSAC-7519). |
| E2E | Cross-component suites | Fulfillment-to-operator journeys where available | Real hardware and providers remain environment-dependent. |

Run the NetBox component suite from the repository root on a dedicated
Docker-backed Kind cluster:

```bash
make -C osac-installer install-infra PLATFORM=kind PROFILE=dev NS=osac KIND_CLUSTER_NAME=bmf-netbox \
  CONTAINER_TOOL=docker \
  INFRA_VALUES_EXTRA='-f ../bare-metal-fulfillment-operator/test/integration/testdata/netbox-infra-values.yaml'
make -C osac-installer test PLATFORM=kind PROFILE=dev NS=osac KIND_CLUSTER_NAME=bmf-netbox \
  SUITE=bmf-netbox CONTAINER_TOOL=docker
```

The infrastructure overlay disables Keycloak and its OpenBao integration.
The fixture setup supplies test OAuth credentials for the mock token endpoint.
The happy path checks host claim and release with credentials from a mock
TLS gRPC Secret API. The WireMock image includes the pinned gRPC extension.
The suite derives descriptors from the generated OSAC APIs and mounts them
through a ConfigMap.
The recovery cases exercise empty NetBox lists, connections closed without a
response, HTTP 500 responses, and timeouts. A missing BMC Secret makes BMF
mark the device failed. Secret API timeouts and server errors preserve the
BMI's host selection so it can allocate after the fixture recovers.
The NetBox full-install E2E exercises the real Fulfillment path.
Pull request and merge-queue CI build the test images once and run Metal3 and
NetBox in parallel on separate Kind clusters. The NetBox envtest specs cover
selection, allocation, release, claim recovery, and reading the requested
interface MAC from a second page with an in-process reconciler. The Kind
cases reuse the NetBox WireMock mappings and exercise the production Secret
API client against the fixture.

## WireMock image for local tests

The Envtest and Kind Make targets resolve the Linux AMD64 image from Quay.
Testcontainers starts a fresh container for each NetBox Envtest spec. Run from
the repository root with Python 3 and a running container runtime:

```bash
make -C bare-metal-fulfillment-operator test
```

To test an unpublished recipe, build with Docker Buildx and reuse the printed
tag for both suites. Run the Kind example after installing infrastructure as
shown above:

```bash
wiremock_image=$(python3 bare-metal-fulfillment-operator/test/wiremock/image.py build)
WIREMOCK_IMAGE="$wiremock_image" make -C bare-metal-fulfillment-operator test CONTAINER_TOOL=docker
kind load docker-image "$wiremock_image" --name bmf-netbox
WIREMOCK_IMAGE="$wiremock_image" make -C osac-installer test \
  PLATFORM=kind PROFILE=dev NS=osac KIND_CLUSTER_NAME=bmf-netbox SUITE=bmf-netbox CONTAINER_TOOL=docker
```

For Podman, configure its API socket and load the locally built image with
`docker save "$wiremock_image" | podman load` before running Envtest.
To use that image with a Podman-backed Kind cluster, export it with
`podman save -o wiremock.tar "$wiremock_image"` and use
`KIND_EXPERIMENTAL_PROVIDER=podman kind load image-archive wiremock.tar --name bmf-netbox`.
Use `CONTAINER_TOOL=podman` with the Make targets. Direct Envtest invocations
such as `go test ./internal/controller` also accept `WIREMOCK_IMAGE`.
[Testcontainers Podman setup](https://golang.testcontainers.org/system_requirements/using_podman/#podman-socket-activation).

See the [CI guide](../../.github/CI.md#bmf-wiremock-test-image) for inputs and
publication.

## Coverage notes

Cover success, no-match and provider-error paths for inventory, selection,
validation and client logic; drive reconciliation, finalizers, allocation and
status through public reconciler behavior and CRD fixtures. Envtest alone does
not prove the deployed path, and static CRDs or HTTP doubles do not satisfy
Metal3/Ironic/BMC/power/hardware boundaries. Keep generated and Helm CRDs
synchronized.

## Selected-port MAC and DHCP discovery

The installer Kind target enables BMF networking for the deployed controller
test. It reads a logical-port MAC from the fake BareMetalHost annotation,
checks that BMF persists the normalized MAC and creates a tenant
NetworkAttachment, and exercises the BareMetalInstance status MAC pattern
through the installed CRD. The test then patches accepted NetworkAttachment
readiness, DHCP lease, and fake Metal3 power state to verify BMF mirrors the
lease and query-job status. This covers the deployed BMF/API wiring; it does not
run the Fabric Manager or AAP DHCP task, and it does not cover reusing a legacy
NetworkAttachment. Unit and Envtest cases cover selection, reuse, diagnostics,
and lease handling in isolation. The same test deletes the instance with a
simulated network-controller finalizer,
checks that BMF powers off the fake host and retains its assignment until cleanup,
then checks that BMF returns the host to inventory. This test covers this
change's BMI deletion path. It does not exercise the real network controller,
Fabric Manager, or provider power behavior, which remains under
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).

## Networking cleanup ownership (NET-CLEAN-08)

The deployed `test/integration/` suite exercises the installed BMF manager and
Kubernetes persistence. Metal3 status and OSAC cleanup completion are simulated;
it does not exercise a real provider or the OSAC operator's cleanup. Run it via
the installer's Kind target with the BMF suite on its own cluster and ports
([Multi-branch test isolation](../MULTI-BRANCH-ISOLATION.md)).

## Coverage gaps

The Kind suite stops at static Metal3 resources and simulated provider status.
Changes to the real Metal3/Ironic/BMC/provider boundary must add qualifying
coverage under [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) or its
contract-test follow-up; extending the static-fixture suite alone is insufficient.
Real NetBox compatibility remains tracked in [OSAC-7518](https://redhat.atlassian.net/browse/OSAC-7518).

BMaaS handoff and cleanup coverage is tracked by [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619).
