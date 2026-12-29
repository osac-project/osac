# OSAC-UI Agent Pattern Library

Executable recipes, decision tables, and file-structure templates for implementing
features in the `osac-ui` monorepo. Read this before starting any implementation task.

For conceptual background and prose rationale, see
[`UI-ARCHITECTURE.md`](../UI-ARCHITECTURE.md) and [`AGENTS.md`](../AGENTS.md).

---

## Table of Contents

1. [Recipe: Add a new resource type end-to-end](#recipe-add-a-new-resource-type-end-to-end)
2. [File structure template](#file-structure-template)
3. [Recipe: Register a route and nav entry](#recipe-register-a-route-and-nav-entry)
4. [Decision: Which hook to use?](#decision-which-hook-to-use)
5. [Decision: Which page pattern to use?](#decision-which-page-pattern-to-use)
6. [Decision: Which form field to use?](#decision-which-form-field-to-use)
7. [Pattern: Service-tier gating](#pattern-service-tier-gating)
8. [Pattern: Role-based route protection](#pattern-role-based-route-protection)
9. [Pattern: Shareable list filters](#pattern-shareable-list-filters)
10. [Pattern: CEL filter expressions](#pattern-cel-filter-expressions)
11. [Pattern: Permission-aware actions](#pattern-permission-aware-actions)
12. [Pattern: Domain data joins](#pattern-domain-data-joins)
13. [Pattern: Delete confirmation modal](#pattern-delete-confirmation-modal)
14. [Pattern: Path builders](#pattern-path-builders)
15. [Pattern: Translations](#pattern-translations)
16. [Checklist: Before opening a PR](#checklist-before-opening-a-pr)

---

## Recipe: Add a new resource type end-to-end

Follow these steps in order. The DiskImage feature is the golden-path reference for each step.

### Step 1 — Confirm the protobuf type is exported

Public resources are in `libs/types/src/index.ts`.
Admin-only resources are in `libs/types/src/index-private.ts`.

```ts
// libs/types/src/index.ts — example entry (do not hand-edit *_pb.ts files)
export { DiskImage, DiskImageSchema } from './osac/public/v1/disk_image_type_pb.js';
export { DiskImages } from './osac/public/v1/disk_images_service_pb.js';
```

If the type is missing, the API version needs bumping — follow the
[generated API bindings rules](../AGENTS.md#generated-api-bindings) before proceeding.

### Step 2 — Create the route file

Add `apps/app-frontend/src/shell/<Feature>Routes.tsx`.
Copy the DiskImage pattern exactly:

```tsx
// apps/app-frontend/src/shell/FeatureRoutes.tsx
import { Route, Routes } from 'react-router-dom';

import FeatureCreatePage from '@osac/ui-components/components/Feature/FeatureCreatePage';
import FeatureDetailPage from '@osac/ui-components/components/Feature/FeatureDetailPage';
import FeatureListPage from '@osac/ui-components/components/Feature/FeatureListPage';

export const FeatureRoutes = () => (
  <Routes>
    <Route index element={<FeatureListPage />} />
    <Route path="create" element={<FeatureCreatePage />} />
    <Route path=":id" element={<FeatureDetailPage />} />
  </Routes>
);
```

Reference: [`apps/app-frontend/src/shell/DiskImageRoutes.tsx`](../apps/app-frontend/src/shell/DiskImageRoutes.tsx)
Tests: [`apps/app-frontend/src/shell/DiskImageRoutes.test.tsx`](../apps/app-frontend/src/shell/DiskImageRoutes.test.tsx)

### Step 3 — Register the route in AppShell

Edit `apps/app-frontend/src/shell/AppShell.tsx`. Insert into the correct role block.
Every route element is wrapped in `<ShellRoute>`. Service-gated routes also wrap `<ServiceRoute>`.

```tsx
// Admin-only route (no service gate):
<Route
  path="/admin/infrastructure/features/*"
  element={
    <ShellRoute>
      <FeatureRoutes />
    </ShellRoute>
  }
/>

// Admin-only route gated on VMaaS:
<Route
  path="/admin/infrastructure/features/*"
  element={
    <ShellRoute>
      <ServiceRoute service={ServiceTier.VMAAS}>
        <FeatureRoutes />
      </ServiceRoute>
    </ShellRoute>
  }
/>

// Tenant route (inside the `role !== 'admin'` block), gated on VMaaS:
<Route
  path="/features/*"
  element={
    <ShellRoute>
      <ServiceRoute service={ServiceTier.VMAAS}>
        <FeatureRoutes />
      </ServiceRoute>
    </ShellRoute>
  }
/>
```

`ServiceTier` is imported from `@osac/types`:
`import { ServiceTier } from '@osac/types';`

### Step 4 — Add nav entry in shellNav.ts

Edit `apps/app-frontend/src/shell/shellNav.ts`. Insert into the correct role section and
(for grouped sections) the correct `children` array.

```ts
// Standalone link in the admin Infrastructure section:
{
  kind: 'link',
  id: 'features',
  label: t('Features'),
  path: '/admin/infrastructure/features',
  service: ServiceTier.VMAAS,   // omit if not service-gated
},

// Standalone link in the tenant Services section:
{
  kind: 'link',
  id: 'features',
  label: t('Features'),
  path: '/features',
  service: ServiceTier.VMAAS,
},
```

A `service` field on a nav item hides the entry when that service tier is not enabled.
The `id` must be unique across the nav structure.

### Step 5 — Create the feature directory

Create `libs/ui-components/src/components/<Feature>/` with the files described in
[File structure template](#file-structure-template) below.

If the feature is admin-only, it goes in `libs/ui-components/src/pages/admin/`.
If it is a tenant-facing service page, it goes in `libs/ui-components/src/pages/tenant/`.
Shared feature components (list, detail, create, actions) live in `components/`.

### Step 6 — Implement the pages

Use the shared page primitives. See [Decision: Which page pattern to use?](#decision-which-page-pattern-to-use).

### Step 7 — Export from the barrel

Add exports to `libs/ui-components/src/components/<Feature>/index.ts` (and any
relevant re-export in the package's top-level barrel if needed by the route file).

### Step 8 — Run i18n extraction

```bash
# From osac-ui/
pnpm i18n
```

Review the diff to `libs/i18n/locales/en/translation.json`. Commit it with the feature code.
Never hand-edit the generated file.

### Step 9 — Add route tests

Create `apps/app-frontend/src/shell/<Feature>Routes.test.tsx`. Render at list, create, and
detail URLs and assert the expected page component mounts. See:
[`DiskImageRoutes.test.tsx`](../apps/app-frontend/src/shell/DiskImageRoutes.test.tsx)

### Step 10 — Validate

```bash
pnpm typecheck
pnpm lint
pnpm test
pnpm build   # required for cross-package import changes
```

---

## File structure template

```
libs/ui-components/src/components/<Feature>/
  index.ts                         # barrel: re-export pages consumed by route files
  routes.ts                        # path builder constants and functions
  <Feature>ListPage.tsx            # useListResource + ListPage + Toolbar + Body
  <Feature>Table.tsx               # PatternFly Table rendered inside ListPage
  <Feature>DetailsPage.tsx         # useGetResource + ResourceDetailsPage wrapper
  <Feature>CreatePage.tsx          # entry point: single-page form or wizard
  <Feature>Form.tsx                # Formik form for single-page create/edit
  <Feature>DeleteConfirmModal.tsx  # DeleteResourceModal wrapper
  <Feature>ActionsMenu.tsx         # PatternFly dropdown with actions
  validation.ts                    # Yup schema; reuse resourceNameSchema(t)
  # optional:
  CreateWizard/
    <Feature>Wizard.tsx            # ResourceWizardShell entry
    <Step>Step.tsx                 # one file per wizard step
  <Feature>EditPage.tsx            # edit entry point (if separate from create)
```

---

## Recipe: Register a route and nav entry

### Route registration rules

| Role scope | Location in AppShell.tsx |
|---|---|
| All roles (catalog, common) | Unconditional `<Route>` near top |
| `admin` only | Inside `{role === 'admin' && ( … )}` block |
| `admin` or `tenant-admin` | Inside `{(role === 'admin' \|\| role === 'tenant-admin') && ( … )}` |
| `tenant-admin` or `tenant-user` | Inside `{(role === 'tenant-admin' \|\| role === 'tenant-user') && ( … )}` |
| `tenant-admin` only | Inside `{role === 'tenant-admin' && ( … )}` |
| `tenant-idp-manager` | Inside `{(role === 'tenant-idp-manager' \|\| …) && ( … )}` |
| Not admin | Inside `{role !== 'admin' && ( … )}` |

### Nav section structure by role

The nav for each role is defined by which block of `navItems` is returned from `shellNav.ts`.
Sections are objects with `kind: 'section'`, `label`, and `children: NavLink[]`.
Standalone links have `kind: 'link'`.

Admin nav sections (in order): Catalog · Administration · Storage · Infrastructure · Networking · Secrets

Tenant-admin nav sections (in order): Catalog · Services · Projects · Administration · Storage · Identity providers · Role Bindings · Networking · Secrets

---

## Decision: Which hook to use?

| Scenario | Hook | Key option |
|---|---|---|
| Render a paginated list | `useListResource(Service, { filter })` | Shows first page; `keepPreviousData` on filter change |
| Need all items (tree/hierarchy) | `useListAllResources(Service, filter)` | Only when paginated view is impossible |
| Load a single item by ID | `useGetResource(Service, { id })` | `id` from `useParams()` |
| Create a new resource | `useCreateResource(Service)` | Returns `{ mutate, isPending, error }` |
| Update an existing resource | `useUpdateResource(Service)` | Auto-builds `FieldMask` from diff |
| Delete a resource | `useDeleteResource(Service)` | Pass inside `DeleteResourceModal` |
| Check RPC permission | `usePermissions(Service, 'update')` | `staleTime: Infinity`; returns `{ allowed, isLoading }` |
| Invalidate cache manually | `useInvalidateServiceQueries()` | Rarely needed; mutations auto-invalidate |

All hooks live in [`libs/ui-components/src/api/use-resource.ts`](../libs/ui-components/src/api/use-resource.ts).

---

## Decision: Which page pattern to use?

| Scenario | Primitives to compose | Canonical reference |
|---|---|---|
| Table/card list of resources | `ListPage` + `ListPageToolbar` + `ListPageBody` | [`StorageBackendsListPage.tsx`](../libs/ui-components/src/pages/admin/StorageBackendsListPage.tsx) |
| Resource detail view | `ResourceDetailsPage` → `ResourceDetailHeader` + feature cards | [`ProjectDetailsPage.tsx`](../libs/ui-components/src/components/Project/Details/ProjectDetailsPage.tsx) |
| Single-page create | `OsacForm` inside a Formik + `useCreateResource` | [`DiskImageCreatePage.tsx`](../libs/ui-components/src/components/DiskImage/DiskImageCreatePage.tsx) + [`DiskImageForm.tsx`](../libs/ui-components/src/components/DiskImage/DiskImageForm.tsx) |
| Single-page edit | Load object → Formik `initialValues` → `useUpdateResource` | [`SecurityGroupEditRulesPage.tsx`](../libs/ui-components/src/pages/networking/SecurityGroupEditRulesPage.tsx) |
| Multi-step create or create+edit | `ResourceWizardShell` + `OSACWizardFooter` + `stepHasErrors` | [`TenantWizard.tsx`](../libs/ui-components/src/components/Tenant/CreateWizard/TenantWizard.tsx) |

### ResourceDetailsPage usage

```tsx
<ResourceDetailsPage
  error={error}
  found={!!data?.object}
  isLoading={isLoading}
  parentLabel={t('Features')}
  parentTo={featureListPath()}
  refetch={refetch}
>
  {data?.object && <FeatureDetailsContent feature={data.object} />}
</ResourceDetailsPage>
```

### ListPage usage

```tsx
<ListPage title={t('Features')} description={t('Manage features.')}>
  <ListPageToolbar>
    {/* filter controls */}
  </ListPageToolbar>
  <ListPageBody isLoading={isLoading} error={error} isEmpty={items.length === 0}>
    <FeatureTable items={items} />
  </ListPageBody>
</ListPage>
```

---

## Decision: Which form field to use?

All field components live in [`libs/ui-components/src/components/Form/`](../libs/ui-components/src/components/Form/).
Use `OsacForm` as the outer wrapper (not `<form>`).

| Input type | Field component | Location |
|---|---|---|
| Short text | `TextField` | `Form/base/` |
| Long text | `TextAreaField` | `Form/base/` |
| Integer | `IntegerField` | `Form/base/` |
| Large integer (bigint) | `BigIntField` | `Form/base/` |
| Boolean | `CheckboxField` | `Form/base/` |
| Exclusive option set (radio) | `RadioButtonField` | `Form/base/` |
| Single select from list | `SelectField` | `Form/` |
| Multi select from list | `MultiSelectField` | `Form/` |
| Resource from API | `ResourceSelectField` | `Form/ResourceSelectField.tsx` |
| Resource name (`metadata.name`) | `NameField` | `Form/NameField.tsx` |
| Description field | `DescriptionField` | `Form/DescriptionField.tsx` |
| Project assignment | `ProjectField` | `Form/ProjectField.tsx` |
| Tenant assignment | `TenantSelectField` | `Form/TenantSelectField.tsx` |

Each field's `name` prop addresses the Formik value path; `fieldId` connects the label to
the input for accessibility. Example:

```tsx
<TextField
  name="spec.sourceRef"
  label={t('Source reference')}
  fieldId={featureFieldIds.sourceRef}
  isRequired
/>
```

Do **not** call `.trim()` on values in callers, schemas, or submit handlers.
Trimming is handled inside the shared field via `useTrimmedInput`.

---

## Pattern: Service-tier gating

`ServiceTier` is a generated enum from `@osac/types`:

```ts
import { ServiceTier } from '@osac/types';
// ServiceTier.VMAAS | ServiceTier.CAAS | ServiceTier.BMAAS
```

`enabledServices: ServiceTier[]` is available from `useSession()`.
Routes are gated by wrapping with `ServiceRoute`:

```tsx
// In AppShell.tsx:
import { ServiceRoute } from './ServiceRoute';

<Route
  path="/features/*"
  element={
    <ShellRoute>
      <ServiceRoute service={ServiceTier.VMAAS}>
        <FeatureRoutes />
      </ServiceRoute>
    </ShellRoute>
  }
/>
```

Nav entries are gated by setting `service` on the nav item:

```ts
// In shellNav.ts:
{ kind: 'link', id: 'features', label: t('Features'), path: '/features', service: ServiceTier.VMAAS }
```

`ServiceRoute` renders an empty/unavailable state when the service is not in `enabledServices`.
Nav items with `service` are filtered out of the sidebar when that tier is disabled.

---

## Pattern: Role-based route protection

The `role` value comes from `useSession()` and is one of:

| Value | Keycloak source |
|---|---|
| `'admin'` | `groups.includes('admins')` or `roles.includes('cloud-provider-admin')` |
| `'tenant-admin'` | `roles.includes('tenant-admin')` |
| `'tenant-idp-manager'` | `roles.includes('tenant-idp-manager')` |
| `'tenant-user'` | default (no matching role) |

In `AppShell.tsx`, role blocks follow this pattern:

```tsx
const { role } = useSession();

{role === 'admin' && (
  <>
    {/* admin-only routes */}
  </>
)}

{(role === 'admin' || role === 'tenant-admin') && (
  <>
    {/* admin and tenant-admin routes */}
  </>
)}

{(role === 'tenant-admin' || role === 'tenant-user') && (
  <>
    {/* tenant service routes */}
  </>
)}

{role === 'tenant-admin' && (
  <>
    {/* tenant-admin-only routes (storage volumes, project membership, etc.) */}
  </>
)}

{role !== 'admin' && (
  <>
    {/* all non-admin routes (networking, catalog launch, etc.) */}
  </>
)}
```

Default landing route per role (from `defaultRouteForRole` in `App.tsx`):

| Role | Default route |
|---|---|
| `admin` | `/admin/tenants` |
| `tenant-idp-manager` | `/tenant/identity-provider` |
| `tenant-admin` | `/catalog` |
| `tenant-user` | `/catalog` |

---

## Pattern: Shareable list filters

Filters are stored in URL search params so a list URL restores the same criteria.

```ts
import { usePageFilter, useArrayPageFilter } from '@osac/ui-components/hooks/use-page-filter';

// Single-value filter (string, URL key 'search'):
const [search, setSearch] = usePageFilter('search', '');

// Multi-value filter (typed union) — supply a type guard:
const isFeatureStatus = (v: unknown): v is FeatureStatus =>
  v === 'ACTIVE' || v === 'PENDING' || v === 'FAILED';
const [statusFilters, setStatusFilters] = useArrayPageFilter<FeatureStatus>('status', isFeatureStatus);
```

For **project-scoped resources** (anything with `metadata.project`), also pull in the
session project filter:

```tsx
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';

const projectFilter = useProjectFilterQuery<Feature>();
```

Build the typed CEL expression in a dedicated co-located file (see next section for the
full CEL builder API):

```ts
// feature-list-filter.ts
import { type Feature } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

export type FeatureListFilterCriteria = {
  search?: string;
  statuses?: FeatureStatus[];
};

export const buildFeatureListFilter = (
  projectFilter: CelFilter<Feature> | undefined,
  criteria: FeatureListFilterCriteria,
): CelFilter<Feature> | undefined => {
  const search = criteria.search?.trim();
  const hasCriteria = Boolean(search || criteria.statuses?.length);

  if (!hasCriteria) return projectFilter;

  return cel<Feature>((filter) => {
    const clauses: Array<CelFilter<Feature>> = [];

    if (search) {
      clauses.push(filter.field('metadata.name').contains(search));
    }

    if (criteria.statuses?.length) {
      clauses.push(filter.field('status.state').isIn(criteria.statuses));
    }

    return filter.and(projectFilter, ...clauses);
  });
};
```

Wire URL state, filter builder, and resource hook together in the list page:

```tsx
const projectFilter = useProjectFilterQuery<Feature>();
const [search, setSearch] = usePageFilter('search', '');
const [statusFilters, setStatusFilters] = useArrayPageFilter<FeatureStatus>('status', isFeatureStatus);

const listFilter = useMemo(
  () => buildFeatureListFilter(projectFilter, { search, statuses: statusFilters }),
  [projectFilter, search, statusFilters],
);

const { data, isLoading, error } = useListResource(Features, { filter: listFilter });
const items = data?.items ?? [];
```

The filter is `CelFilter<Feature> | undefined` — pass it directly; `useListResource` accepts
`undefined` and omits the filter field from the request.

Reference: [`cluster-list-filter.ts`](../libs/ui-components/src/components/Cluster/ListPage/cluster-list-filter.ts),
[`ClustersPage.tsx`](../libs/ui-components/src/components/Cluster/ClustersPage.tsx),
[`use-page-filter.ts`](../libs/ui-components/src/hooks/use-page-filter.ts),
[`use-project-filter-query.ts`](../libs/ui-components/src/hooks/use-project-filter-query.ts).

---

## Pattern: CEL filter expressions

**Never hand-craft CEL strings.** Use the typed `cel<T>()` builder from
`@osac/ui-components/api/cel`. It escapes string literals, converts camelCase field paths
to snake_case automatically, and enforces that field names and literal types match the
protobuf-generated TypeScript type `T`.

### Builder API

```ts
import { type CelFilter, cel } from '@osac/ui-components/api/cel';
import { type Feature } from '@osac/types';

const filter: CelFilter<Feature> | undefined = cel<Feature>((f) => {
  // f.field('camelCase.path') → accesses this.snake_case.path in CEL
  // f.and(...) / f.or(...) / f.group(...) for composition
  // Return undefined or '' to emit no filter
});
```

### Available field methods

| Method | CEL emitted | Use for |
|---|---|---|
| `.equals(value)` | `field == value` | Exact match on scalar |
| `.notEquals(value)` | `field != value` | Exclude a scalar value |
| `.isIn(values[])` | `field in [v1, v2]` | Match any of a list of scalars |
| `.contains(str)` | `field.contains("str")` | Substring match on string field |
| `.notStartsWith(str)` | `!field.startsWith("str")` | Exclude by prefix |
| `.someEquals(value)` | `field.exists(item, item == value)` | Repeated **message** field contains value |
| `.someEqualsAny(values[])` | `field.exists(item, item == v1 \|\| …)` | Repeated **message** field contains any |
| `.valueIn(value)` | `value in field` | Repeated **scalar/enum** field contains value |
| `.someIn(values[])` | `(v1 in field \|\| v2 in field)` | Repeated **scalar/enum** field contains any |

> **Scalar vs message repeated fields:** Use `someEquals` / `someEqualsAny` for repeated
> message fields (e.g. `tags[]` where tag is a message). Use `valueIn` / `someIn` for
> repeated scalar or enum fields (e.g. `architecture[]`). The backend translates these
> differently.

### Builder combinators

```ts
cel<Feature>((f) =>
  f.and(
    projectFilter,                                      // CelFilter<Feature> | undefined — skipped if undefined
    f.field('metadata.name').contains(search),
    f.or(
      f.field('status.state').equals('ACTIVE'),
      f.field('status.state').equals('PENDING'),
    ),
    f.has('spec.description'),                          // field is present
    f.notHas('spec.tags'),                              // field is absent
  )
)
```

- `f.and(...predicates)` — joins with `&&`; skips `undefined` and `''` inputs; returns `''`
  when all inputs are empty (treated as no filter by the caller)
- `f.or(...predicates)` — joins with `||`; parenthesized; returns `'false'` when empty
- `f.group(expr)` — wraps in `()` to preserve precedence when composing `or` inside `and`
- `f.has(path)` / `f.notHas(path)` — `has(this.field)` / `!has(this.field)`

### Full example

```ts
// vm-list-filter.ts
import { type ComputeInstance } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

export const buildVmListFilter = (
  projectFilter: CelFilter<ComputeInstance> | undefined,
  criteria: { search?: string; statuses?: string[] },
): CelFilter<ComputeInstance> | undefined => {
  const search = criteria.search?.trim();
  if (!search && !criteria.statuses?.length) return projectFilter;

  return cel<ComputeInstance>((f) =>
    f.and(
      projectFilter,
      search
        ? f.or(
            f.field('metadata.name').contains(search),
            f.field('id').contains(search),
          )
        : undefined,
      criteria.statuses?.length
        ? f.field('status.state').isIn(criteria.statuses)
        : undefined,
    ),
  );
};
```

---

## Pattern: Permission-aware actions

For action buttons or menu items:

```tsx
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';

const { allowed: canUpdate, isLoading: checkingUpdate } = usePermissions(Features, 'update');
const { allowed: canDelete, isLoading: checkingDelete } = usePermissions(Features, 'delete');

// Disable while checking, hide or show error when denied:
<Button isDisabled={!canUpdate || checkingUpdate} onClick={handleEdit}>
  {t('Edit')}
</Button>
```

For a create button, pass the service descriptor to `CreateButton` — it handles permission
loading and denial display automatically:

```tsx
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton';

<CreateButton service={Features} to={featureCreatePath()}>
  {t('Create feature')}
</CreateButton>
```

For page-level access denial (list page unreachable), pass `enabled: allowed` to the query
and render `UnauthorizedErrorState` when `!allowed`:

```tsx
const { allowed, isLoading: checkingAccess } = usePermissions(Features, 'list');
const { data, isLoading, error } = useListResource(Features, {}, { enabled: allowed });

if (!checkingAccess && !allowed) return <UnauthorizedErrorState />;
```

Reference: [`ClusterCatalogItemDetailPage.tsx`](../libs/ui-components/src/components/ClusterCatalogItem/Details/ClusterCatalogItemDetailPage.tsx)
and [`AddOnOperatorsPage.tsx`](../libs/ui-components/src/components/AddOnOperator/AddOnOperatorsPage.tsx).

---

## Pattern: Domain data joins

When a list page needs data from a related resource (e.g. each ExternalIp needs its Pool),
create a `use<Feature>Joins` hook rather than fetching inside the table row.

```ts
// libs/ui-components/src/api/v1/feature-data.ts
export const useFeatureJoins = (items: Feature[]) => {
  const relatedIds = [...new Set(items.map((i) => i.relatedId).filter(Boolean))];
  const { data: relatedData, isLoading, error } = useListAllResources(
    RelatedService,
    relatedIds.length ? `id in [${relatedIds.map((id) => `"${id}"`).join(', ')}]` : undefined,
    { enabled: relatedIds.length > 0 },
  );

  const relatedById = useMemo(
    () => Object.fromEntries((relatedData ?? []).map((r) => [r.id, r])),
    [relatedData],
  );

  return { relatedById, isLoading, error };
};
```

Usage in the list page:

```tsx
const { relatedById, isLoading: joinsLoading, error: joinsError } = useFeatureJoins(items);
```

Reference: [`external-ip-data.ts`](../libs/ui-components/src/api/v1/external-ip-data.ts)
and [`ExternalIpListPage.tsx`](../libs/ui-components/src/components/ExternalIp/ExternalIpListPage.tsx).

---

## Pattern: Delete confirmation modal

Create a thin wrapper around `DeleteResourceModal`:

```tsx
// FeatureDeleteConfirmModal.tsx
import { useDeleteResource } from '@osac/ui-components/api/use-resource';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { Features } from '@osac/types';

interface Props {
  feature: Feature;
  onClose: () => void;
}

const FeatureDeleteConfirmModal = ({ feature, onClose }: Props) => {
  const { mutate: deleteFeature, isPending, error } = useDeleteResource(Features);

  return (
    <DeleteResourceModal
      resourceName={feature.metadata?.name ?? feature.id}
      onClose={onClose}
      onDelete={() => deleteFeature({ id: feature.id })}
      isPending={isPending}
      error={error}
    />
  );
};

export default FeatureDeleteConfirmModal;
```

The actions menu owns the open/close state:

```tsx
// FeatureActionsMenu.tsx
const [deleteOpen, setDeleteOpen] = useState(false);

<>
  <KebabMenu>
    <DropdownItem onClick={() => { closeMenu(); setDeleteOpen(true); }}>
      {t('Delete')}
    </DropdownItem>
  </KebabMenu>
  {deleteOpen && (
    <FeatureDeleteConfirmModal feature={feature} onClose={() => setDeleteOpen(false)} />
  )}
</>
```

Reference: [`DiskImageActionsMenu.tsx`](../libs/ui-components/src/components/DiskImage/DiskImageActionsMenu.tsx)
and [`DeleteResourceModal.tsx`](../libs/ui-components/src/components/Resource/DeleteResourceModal.tsx).

---

## Pattern: Path builders

Define path constants and builder functions in `routes.ts`. Use `encodeURIComponent` for IDs.

```ts
// libs/ui-components/src/components/Feature/routes.ts
export const FEATURES_LIST_PATH = '/features';

export const featureListPath = (): string => FEATURES_LIST_PATH;

export const featureDetailPath = (id: string): string =>
  `${FEATURES_LIST_PATH}/${encodeURIComponent(id)}`;

export const featureCreatePath = (): string => `${FEATURES_LIST_PATH}/create`;

export const featureEditPath = (id: string): string => `${featureDetailPath(id)}/edit`;
```

Use `Link` for navigation destinations and `useNavigate` after mutations:

```tsx
import { Link, useNavigate } from 'react-router-dom';
import { featureDetailPath, featureListPath } from './routes';

// In a list table row:
<Link to={featureDetailPath(item.id)}>{item.metadata?.name}</Link>

// After successful create:
const navigate = useNavigate();
navigate(featureDetailPath(created.id));
```

Reference: [`Tenant/routes.ts`](../libs/ui-components/src/components/Tenant/routes.ts).

---

## Pattern: Translations

Use `useTranslation` from `@osac/ui-components/hooks/useTranslation`, not `react-i18next` directly.
Use literal English keys only — the extractor cannot process dynamic keys.

```tsx
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const { t } = useTranslation();

// Literal key:
t('Create feature')

// Interpolated key:
t('Delete {{name}}?', { name: feature.metadata?.name })
```

Pass `t` to Yup schemas so validation messages are translated:

```ts
// validation.ts
import { resourceNameSchema } from '@osac/ui-components/validation';

export const featureSchema = (t: TFunction) =>
  object({
    metadata: object({ name: resourceNameSchema(t) }),
    spec: object({ description: string() }),
  });
```

After editing any string, run `pnpm i18n` and commit the diff to
`libs/i18n/locales/en/translation.json`.

---

## Checklist: Before opening a PR

- [ ] `pnpm i18n` run; `libs/i18n/locales/en/translation.json` committed
- [ ] Route tests added in `apps/app-frontend/src/shell/<Feature>Routes.test.tsx`
- [ ] Form tests added (happy-path submit + validation error at minimum)
- [ ] `pnpm typecheck` passes
- [ ] `pnpm lint` passes (includes ESLint + Prettier + i18n sync check)
- [ ] `pnpm test` passes
- [ ] `pnpm build` passes (required for new cross-package imports)
- [ ] Nav entry is hidden for the wrong roles and disabled service tiers
- [ ] List filters are URL-persisted (`usePageFilter` / `useArrayPageFilter`)
- [ ] Submit errors rendered as inline alert above form/footer — not parsed, not assigned to fields
- [ ] No `console.*` calls (ESLint blocks this)
- [ ] No hand-edited `*_pb.ts` files in `libs/types/src/`
- [ ] `useListResource` used for lists (not `useListAllResources` unless hierarchy requires all pages)
- [ ] `DCO` signoff on commits (`git commit -s`)
- [ ] Commit message follows `OSAC-XXXX: description` or `NO-ISSUE: description`; lines ≤ 80 chars
