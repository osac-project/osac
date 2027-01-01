# Fulfillment service

This project contains the code for the fulfillment service. For instructions on how to install it
in a deployed environment see the [installation guide](docs/INSTALL.md). For a guided walkthrough
of how requests flow through the service — the shared data model, the transaction/event
mechanism, the end-to-end path from a `Create` call to a Kubernetes custom resource, and the
tenant/project cascading delete workflow — see
[docs/CODEWALK.md](docs/CODEWALK.md). For database changes, see
[Adding a migration](internal/database/README.md#adding-a-migration) for file naming, Goose SQL, and local tests.

The API is defined using protocol buffers in the [`proto`](proto) directory. An OpenAPI
specification is generated automatically from those definitions and published as raw YAML at
[openapi/v3/public.yaml](https://osac-project.github.io/osac/openapi/v3/public.yaml).
The same documentation is also available with a more convenient Swagger UI at
[osac-project.github.io/osac/openapi](https://osac-project.github.io/osac/openapi/).

## Required development tools

To work with this project you will need the following tools:

- [Go](https://go.dev) - Used to build the Go code.
- [Buf](https://buf.build) - Used to generate Go code from gRPC specifications.
- [Ginkgo](https://onsi.github.io/ginkgo) - Used to run unit tests.
- [gomock](https://github.com/uber-go/mock) - Used to generate test mocks.
- [Kubectl](https://kubernetes.io/es/docs/reference/kubectl) - Used to deploy to an OpenShift cluster.
- [PostgreSQL](https://www.postgresql.org) - Used to store persistent state.
- [Podman](https://podman.io) - Used to build and run container images.
- [gRPCurl](https://github.com/fullstorydev/grpcurl) - Used to test the gRPC API from the CLI.
- [curl](https://curl.se) - Used to test the REST API from the CLI.
- [jq](https://jqlang.org) - Used by some of the commands in this document.
- [kind](https://kind.sigs.k8s.io) - Used to create Kubernetes clusters for integration tests.
- [helm](https://helm.sh/) - Used by default to deploy the service during integration tests.
- [Python](https://www.python.org) - Used to run the `dev.py` script for development tasks like linting.
- [uv](https://docs.astral.sh/uv) - Used to run the `dev.py` script without manually managing Python dependencies.

See [dev/README.md](dev/README.md) for more information about the `dev.py` script and how to extend
it with new commands.

## Working with Protocol Buffers

The API is defined using protocol buffers in the [`proto`](proto) directory.

### Editing Proto Files

**IMPORTANT**: The proto contract lives in the **top-level `proto/` module**
, not here. Edit service definitions in `proto/private/` and
test-only definitions in `proto/tests/`. `proto/public/` and `proto/gen/` are
generated and must never be edited manually.

For any proto change, regenerate ONCE from `proto/`:

```bash
make -C ../proto generate   # dev.py build protos (public) + buf generate (Go)
make -C ../proto lint       # buf lint
```

### Generated Code

The single generated Go tree at `proto/gen/` is imported by every module as
`github.com/osac-project/osac/proto/gen/...` — there are no more per-component
`internal/api/` copies. Commit, for a proto change:

1. Your edits to `.proto` files in `proto/private/` (or `proto/tests/`)
2. The regenerated `proto/public/` (not needed for test-only changes)
3. The regenerated `proto/gen/`

CI (`Check generated code (proto)`) fails the PR if `proto/gen/` or
`proto/public/` is stale. Run `go generate ./...` here afterward if a proto
change altered a mocked gRPC interface, and `go mod tidy` after module changes.

A CI check (`check-generated-code.yaml`) runs on every PR to verify that the generated code is up to date. If the check fails, it means you forgot to regenerate or commit the generated code.

See [docs/CLEANAPI.md](docs/CLEANAPI.md) for a complete guide on using cleanapi annotations, best practices, and common workflows. See [AGENTS.md](AGENTS.md) for build commands and development workflow.

## Building the binaries

The project contains two binaries: the service and the CLI.

To build the `fulfillment-service` binary:

```bash
$ go build ./cmd/fulfillment-service
```

To build the `osac` binary:

```bash
$ go build ./cmd/osac
```

## Managing volumes with the CLI

After logging in, use the shared CLI verbs to work with block volumes. Replace
`gold` with an available block storage tier and select the tenant and project
you want to use.

Save the following as `volume.yaml`. The type URL selects the public API.

```yaml
'@type': type.googleapis.com/osac.public.v1.Volume
metadata:
  name: data
spec:
  storage_tier: gold
  size_gib: 100
  access_mode: VOLUME_ACCESS_MODE_READ_WRITE_ONCE
```

```bash
osac create -f volume.yaml
osac get volumes
osac get volume data -o yaml
osac delete volume data
```

A volume name or ID can be used for get and delete. The `--tenant` and
`--project` flags override the saved selection for the command. The same
selection scopes lookups and sets metadata on volumes created from the manifest.

The get command reads one page, uses a table by default, accepts `-o json` or
`-o yaml`, and exits successfully when there are no matches. The create confirmation
includes the volume name and ID when returned.

When delete reports a missing or ambiguous reference, it exits successfully
without deleting anything. Use the volume ID to resolve an ambiguous name.

When private API types are enabled, the shared get and delete commands
resolve short names in the private API first. Use `osac.public.v1.Volume`
in place of `volume` or `volumes` to select the public API explicitly.

## CSP-managed storage backends

Cloud Provider Admins register externally managed storage on the private API with the required
string `spec.provider` set to `csp-managed`. Omit `endpoint` and `credentials`, including
Secret references. The provider is immutable after creation.

For grpcurl, pass this protobuf JSON to `osac.private.v1.StorageBackends/Create`.
The request wraps the StorageBackend in `object`.

```json
{
  "object": {
    "metadata": {"name": "netapp-prod"},
    "spec": {"provider": "csp-managed"}
  }
}
```

For the private REST gateway, send the StorageBackend directly in the JSON body of
`POST /api/private/v1/storage_backends`.

```json
{
  "metadata": {"name": "netapp-prod"},
  "spec": {"provider": "csp-managed"}
}
```

After logging in to the private API, run the equivalent CLI command from any directory.

```bash
osac create storagebackend --name netapp-prod --provider csp-managed
```

Use `csp-managed` to register NetApp storage. The API rejects the `netapp` provider key.
The supported CSP-managed profile is shared NetApp block storage on VMaaS. See
[the profile guide](../docs/storage/guides/csp-managed-netapp-shared.md) for StorageClass setup
and readiness, and [StorageBackend](../docs/storage/concepts/storagebackend.md) for OSAC-managed
provider requirements and upgrade guidance. The [private service definition](../proto/private/osac/private/v1/storage_backends_service.proto)
defines the gRPC and REST request mappings.

## Running unit tests

To run the unit tests of the internal packages:

```bash
$ ginkgo run -r internal
```

This avoids running the integration tests (in the `it` package), which can take a long time. To
run all tests, including integration tests:

```bash
$ ginkgo run -r
```

## Running PostgreSQL

To quickly run a local postgresql database in a container, run the following command:

```
podman run -d --name postgresql_database \
  -e POSTGRESQL_USER=user -e POSTGRESQL_PASSWORD=pass -e POSTGRESQL_DATABASE=db \
  -p 127.0.0.1:5432:5432 quay.io/sclorg/postgresql-18-c10s:latest
```

Done!

Or if you prefer to install and run postgresql directly on your development
system, you'll need to create a database for the service. For example, assuming
that you already have administrator access to the database, you can create a
user `user` with password `pass` and a database `db` with the following
commands:

    postgres=# create user user with password 'pass';
    CREATE ROLE
    postgres=# create database db owner user;
    CREATE DATABASE
    postgres=#

## Running the fulfillment-service

To run the the gRPC server use a command like this:

    $ ./fulfillment-service start grpc-server \
    --log-level=debug \
    --log-headers=true \
    --log-bodies=true \
    --grpc-listener-address=localhost:8000 \
    --db-url=postgres://user:pass@localhost:5432/db \
    --kafka-properties-file=/path/to/kafka/properties

To run the the REST gateway use a command like this:

    $ ./fulfillment-service start rest-gateway \
    --log-level=debug \
    --log-headers=true \
    --log-bodies=true \
    --http-listener-address=localhost:8001 \
    --grpc-server-address=localhost:8000 \
    --grpc-server-plaintext

You may need to adjust the commands to use your database and Kafka details. The Kafka properties
file can also be a directory containing `brokers`, `user`, and `password` files.

To verify that the gRPC server is working use `grpcurl`. gRPC reflection requires an authenticated
JWT; pass it with the `-H` flag after logging in.

The local examples below use `-plaintext` because the `start grpc-server` command above listens on
loopback without TLS. **Use `-plaintext` only for loopback local development** (for example
`localhost` or `127.0.0.1`). Do not use `-plaintext` with non-loopback endpoints.

**Local development (loopback, no TLS):**

To list the available gRPC services:

    $ grpcurl -plaintext -H "Authorization: Bearer ${TOKEN}" localhost:8000 list
    osac.public.v1.ClusterOrders
    osac.public.v1.ClusterTemplates
    osac.public.v1.Clusters
    osac.public.v1.Events
    grpc.reflection.v1.ServerReflection
    grpc.reflection.v1alpha.ServerReflection

To list the methods available in a service, for example in the `ClusterTemplates` service:

    $ grpcurl -plaintext -H "Authorization: Bearer ${TOKEN}" localhost:8000 list osac.public.v1.ClusterTemplates
    osac.public.v1.ClusterTemplates.Get
    osac.public.v1.ClusterTemplates.List

To invoke a method, for example the `List` method of the `ClusterTemplates` service:

    $ grpcurl -plaintext -H "Authorization: Bearer ${TOKEN}" localhost:8000 osac.public.v1.ClusterTemplates/List
    {
      "size": 2,
      "total": 2,
      "items": [
        {
          "id": "my-template",
          "title": "My template",
          "description": "My template is *nice*."
        },
        {
          "id": "your-template",
          "title": "Your template",
          "description": "Your template is _ugly_."
        }
      ]
    }

**Remote endpoints (TLS):**

Omit `-plaintext` and pass a trusted CA bundle with `-cacert` (for example `bundle.pem` from the
installation CA ConfigMap; see [INSTALL.md](docs/INSTALL.md)):

    $ grpcurl -cacert bundle.pem -H "Authorization: Bearer ${TOKEN}" fulfillment-api.example.com:443 list

    $ grpcurl -cacert bundle.pem -H "Authorization: Bearer ${TOKEN}" fulfillment-api.example.com:443 list osac.public.v1.ClusterTemplates

    $ grpcurl -cacert bundle.pem -H "Authorization: Bearer ${TOKEN}" fulfillment-api.example.com:443 osac.public.v1.ClusterTemplates/List

To verify that the REST gateway is working use `curl`. For example, to get the list of templates:

    $ curl --silent http://localhost:8001/api/fulfillment/v1/cluster_templates | jq
    {
      "size": 2,
      "total": 2,
      "items": [
        {
          "id": "my-template",
          "title": "My template",
          "description": "My template is *nice*."
        },
        {
          "id": "your-template",
          "title": "Your template",
          "description": "Your template is _ugly_."
        }
      ]
}

## Building the container image

Select your image name, for example `quay.io/myuser/fulfillment-service:latest`, then build and tag the image with a
command like this:

    $ podman build -t quay.io/myuser/fulfillment-service:latest .

To build the debug variant (includes the `dlv` debugger and disables compiler optimisations), use the
`runtime-debug` target:

    $ podman build --build-arg DEBUG=true --target runtime-debug -t quay.io/myuser/fulfillment-service:latest .

If you want to deploy to an OpenShift cluster then you will also need to push the image, so that the cluster can pull
it:

    $ podman push quay.io/myuser/fulfillment-service:latest

## Running integration tests

The project includes integration tests that run against a real Kubernetes cluster created using
[kind](https://kind.sigs.k8s.io). These tests verify the end-to-end functionality of the fulfillment
service by deploying it to that cluster and exercising the APIs.

```bash
# Create Kind cluster + deploy infrastructure
$ make -C ../osac-installer install-infra PLATFORM=kind PROFILE=dev NS=osac

# Build image, deploy fulfillment-service via osac chart, run tests
$ make -C ../osac-installer test PLATFORM=kind PROFILE=dev NS=osac SUITE=fulfillment

# Clean up
$ make -C ../osac-installer uninstall PLATFORM=kind PROFILE=dev NS=osac
```

The integration tests use TLS with SNI (_Server Name Indication_) routing through the Envoy Gateway
on the Kind HTTPS port (default `8443`). With `PROFILE=dev`, Keycloak's TLS route uses
`keycloak.keycloak.svc.cluster.local`; Fulfillment uses its internal service hostnames because those
are the hostnames configured on its TLS routes.

For the tests to work correctly, the following host names must resolve to `127.0.0.1`:

- `keycloak.keycloak.svc.cluster.local` - The Keycloak identity provider used for authentication.
- `fulfillment-api.osac.svc.cluster.local` - The fulfillment service external API.
- `fulfillment-internal-api.osac.svc.cluster.local` - The fulfillment service internal API.

Add the following entries to your `/etc/hosts` file:

```text
127.0.0.1 keycloak.keycloak.svc.cluster.local
127.0.0.1 fulfillment-api.osac.svc.cluster.local
127.0.0.1 fulfillment-internal-api.osac.svc.cluster.local
```

Or, against a cluster where the fulfillment-service image is already deployed, run `ginkgo`
directly -- it only connects and exercises the suite, it does not build, load, or deploy anything:

```bash
$ cd fulfillment-service && ginkgo run it
```

### Secret for passwords and credentials

The integration tests use a single secret in all places where passwords or secrets are needed, such
as service account client secrets and user passwords. By default, a random secret is generated. If
you want to use a known value, for example to log in with the CLI afterwards, you can set the
`IT_SECRET` environment variable:

```bash
$ IT_SECRET=my-secret ginkgo run it
```

The secret used to run the integration tests is saved to the `random` secret inside the `default`
namespace. This can be useful if you didn't use the `IT_SECRET` environment variable, but still
want to use the secret. You can get it like this:

```bash
$ kubectl get secret -n default random -o json | jq -r '.data["secret"] | @base64d'
```

### Login to the integration tests environment

Once the cluster is running, you can log in using the credentials flow:

```bash
osac login \
--ca-file ca.crt \
--flow credentials \
--client-id osac-admin \
--client-secret my-secret \
--private \
https://fulfillment-internal-api.osac.svc.cluster.local:8000
```

The same secret is shared by all service accounts and users.

The `--ca-file` flag should point to a file containing the trusted CA certificates, extracted from
the `ca-bundle` ConfigMap created by _trust-manager_:

```bash
kubectl get configmap ca-bundle -n osac -o json | jq -r '.data["bundle.pem"]' > ca.crt
```
