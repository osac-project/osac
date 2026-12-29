# API Query Architecture

## Transport and providers

The app creates the Connect JSON transport at `/api/fulfillment` and supplies it
through `ApiProvider`. It also owns the TanStack `QueryClient`. The Go proxy
translates browser requests to native gRPC. Resource hooks take a generated
service descriptor from `@osac/types` or `@osac/types/private`. For custom RPCs,
`useApiFetch(service)` returns a typed Connect client that uses the same transport.
See [app setup](../apps/app-frontend/src/main.tsx), [API context](../libs/ui-components/src/api/api-context.tsx)
and the [proxy bridge](../proxy/bridge/connectjson.go).

The default queries become stale after 5 seconds, refetch on mount when stale,
poll every 10 seconds and retry once. Individual hooks can override those options.
If a call returns `Unauthenticated`, the Connect interceptor signals the app's
login hook and throws `UnauthorizedError`. See [login handling](../apps/app-frontend/src/hooks/oidc-login.tsx).

## Reads and pagination

| When the caller needs | Hook | Response |
| --- | --- | --- |
| A list that can be rendered one page at a time (default) | `useListResource(service, request)` | `data?.items` from one API response and the service's pagination fields |
| A view that cannot use a paginated response, such as the project hierarchy | `useListAllResources(service, filter)` | `data?.items` combined across all matching pages |
| One object | `useGetResource(service, { id })` | `data?.object` |

For a list request, pass the service's supported `filter`, `limit`, `offset` and
`order` fields. The hooks build their own cache keys from the service name,
operation and request. The all-pages query has a distinct key so it can coexist
with a single-page query for the same filter. See the [resource hooks](../libs/ui-components/src/api/use-resource.ts)
and their [pagination and cache tests](../libs/ui-components/src/api/use-resource.test.tsx).

Until shared UI pagination controls are available, ordinary lists fetch and
display only the first page. See [resource data and pagination](../UI-ARCHITECTURE.md#resource-data-and-pagination)
for the project tree example and [shareable list filters](../UI-ARCHITECTURE.md#shareable-list-filters)
for building requests from URL filters and selected projects.

For a detail view, pass the route ID to the service and read the response object.
The query also exposes loading, error and refetch state. See the
[disk image detail page](../libs/ui-components/src/components/DiskImage/DiskImageDetailPage.tsx).

```tsx
const { id = '' } = useParams<{ id: string }>();
const { data, isLoading, isError, error, refetch } = useGetResource(DiskImages, { id });
const diskImage = data?.object;
```

## Writes and cache invalidation

Pass the service descriptor to `useCreateResource`, `useUpdateResource` or
`useDeleteResource`, then call `mutate` or `mutateAsync` with the typed RPC
request. Each hook invalidates queries for that service before invoking the
caller's `onSuccess`. For updates, a nonempty explicit `updateMask.paths` takes
precedence. Otherwise the hook derives the mask from the supplied object.
See the [disk image lifecycle action](../libs/ui-components/src/components/DiskImage/useDiskImageLifecycleAction.ts).

When a write also changes data shown for another service, use
`useInvalidateServiceQueries` for that service. Creating an attachment, for
example, also changes the external IP shown in the UI. See the
[cluster attachment modal](../libs/ui-components/src/components/Cluster/Details/AttachExternalIpModal.tsx).

```tsx
const invalidateService = useInvalidateServiceQueries();
const createAttachment = useCreateResource(ExternalIPAttachments, {
  onSuccess: async () => invalidateService(ExternalIPs),
});
```

For a custom mutation with its own response handling, pair `useApiFetch` with
`useMutation`. The [console session hook](../libs/ui-components/src/api/v1/console-session.ts)
checks the response before returning the created session.

## Adding a resource

1. Find its generated service descriptor in the [public exports](../libs/types/src/index.ts)
   or [private exports](../libs/types/src/index-private.ts). If the service requires a newer API
   release, follow the [UI baseline policy](../AGENTS.md#generated-api-bindings).
2. Pass the descriptor to the appropriate resource hooks. Reuse an existing
   domain hook when it already combines the data the page needs. For example,
   the [external IP data hook](../libs/ui-components/src/api/v1/external-ip-data.ts)
   joins a list with its related resources.
3. Exercise the page or hook with a Connect transport under `ApiProvider` and
   a TanStack `QueryClientProvider`. The [resource hook tests](../libs/ui-components/src/api/use-resource.test.tsx)
   show how to check the RPC response and the resulting cache state.
