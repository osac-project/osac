# OSAC UI architecture

## From route to page

The React app creates the router, Connect transport and TanStack Query client in
`main.tsx`. After sign-in, `App` supplies the session and mounts `AppShell`.
The shell owns the masthead, sidebar and top-level feature routes. See the
[app entry point](apps/app-frontend/src/main.tsx), [App](apps/app-frontend/src/App.tsx)
and [AppShell](apps/app-frontend/src/shell/AppShell.tsx).

Follow one feature from URL to component when adding a page. For example, the
shell registers `/admin/infrastructure/disk-images/*`. Its child routes map the
index, `create` and `:id` to the list, create and detail pages in
`@osac/ui-components`. See the [disk image routes](apps/app-frontend/src/shell/DiskImageRoutes.tsx)
and their [route tests](apps/app-frontend/src/shell/DiskImageRoutes.test.tsx).

Use React Router's `Link` for a destination and `useNavigate` for navigation
after a submit or tab selection. Reuse the feature's path builders for routes
with an ID. For example, `tenantDetailsPath(id)` encodes the ID and
`tenantEditPath(id)` builds on it. See the [tenant routes](libs/ui-components/src/components/Tenant/routes.ts)
and [tenant wizard](libs/ui-components/src/components/Tenant/CreateWizard/TenantWizard.tsx).

## Component architecture

### Page types

| Page | How to compose it | Reference implementation |
| --- | --- | --- |
| Resource list | Put the title, description and create action in `ListPage`. Use `ListPageToolbar` for filtering and `ListPageBody` for loading, errors and results. The page chooses between a table, cards and an empty state. Offer a filter reset when a search has no matches. | [Storage backends](libs/ui-components/src/pages/admin/StorageBackendsListPage.tsx) |
| Resource details | Read the route ID and pass the query state, presence of the object, parent link and retry callback to `ResourceDetailsPage`. It renders the loading, failed and missing-object states. Build the successful view with `ResourceDetailHeader` for breadcrumbs and title, then the feature's cards and actions. | [Project details](libs/ui-components/src/components/Project/Details/ProjectDetailsPage.tsx) |
| Single-page create | The route component supplies the heading and breadcrumb and mounts a feature form. The form owns validation, the create mutation and navigation after success. | [Disk image create page](libs/ui-components/src/components/DiskImage/DiskImageCreatePage.tsx) and [form](libs/ui-components/src/components/DiskImage/DiskImageForm.tsx) |
| Single-page edit | Load the object before mounting Formik and map it to editable values. The security group rules editor takes a fresh snapshot on entry, preserves the draft on a failed save and returns to details after a successful update. | [Security group rules editor](libs/ui-components/src/pages/networking/SecurityGroupEditRulesPage.tsx) |
| Multi-step create or edit | Keep one Formik state across steps. The tenant wizard uses the same steps for registration and editing, initializes from the existing tenant in edit mode, and builds the appropriate request at submit. | [Tenant wizard](libs/ui-components/src/components/Tenant/CreateWizard/TenantWizard.tsx) |

For example, the project details page delegates loading, retry and missing-object
handling to the shared wrapper. Its content component receives a fully loaded
project. See [ResourceDetailsPage](libs/ui-components/src/components/Resource/ResourceDetailsPage.tsx).

```tsx
<ResourceDetailsPage
  error={error}
  found={!!data?.object}
  isLoading={isLoading}
  parentLabel={t('Projects')}
  parentTo="/projects"
  refetch={refetch}
>
  {data?.object && <ProjectDetailsPageContent project={data.object} />}
</ResourceDetailsPage>
```

For a tabbed collection, the catalog derives the selected resource kind from
the route, falling back to an enabled service when opened at `/catalog`.
Selecting a tab navigates to that kind's URL, so a direct link opens the same
view. See the [catalog page](libs/ui-components/src/pages/tenant/CatalogPage.tsx).

### Feature files

Keep route wiring in the app shell and put page-specific composition beside
the existing feature. Disk images separate the list page, table, card, actions
menu and lifecycle hook. Their component tests sit alongside the implementation.
Shared layouts and field controls live under `components/Page`, `components/Resource`
and `components/Form` in `libs/ui-components/src`. See the
[disk image feature](libs/ui-components/src/components/DiskImage) and the
[shared component ownership guide](libs/ui-components/README.md).

### Actions and confirmation dialogs

Keep modal visibility in the parent. Render the modal component only while it
is open and unmount it on close. Follow `DeleteResourceModal` by omitting
`isOpen` from the component's props and always setting it to `true` on the
underlying PatternFly `Modal` (`<Modal isOpen>`).

The disk image actions menu owns the dropdown and confirmation-dialog state.
Choosing Delete closes the menu and opens a feature dialog. The dialog supplies
the resource name, translated copy, `useDeleteResource` mutation and
`{ id: diskImage.id }` to `DeleteResourceModal`. The shared modal runs the
mutation on confirmation, disables the controls while it is pending and
keeps the error visible if it fails. See the [actions menu](libs/ui-components/src/components/DiskImage/DiskImageActionsMenu.tsx),
[disk image dialog](libs/ui-components/src/components/DiskImage/DiskImageDeleteConfirmModal.tsx)
and [shared modal](libs/ui-components/src/components/Resource/DeleteResourceModal.tsx).

## Shareable list filters

Keep search text and selected filters in React Router search parameters so that
opening a list URL restores the same criteria. Use `usePageFilter` for a single
value and `useArrayPageFilter` with a type guard for multiple selections.
The cluster list combines the URL criteria with the session's project selection,
builds a typed CEL filter and passes it to `useListResource(Clusters, { filter: listFilter })`.
See the [filter hooks](libs/ui-components/src/hooks/use-page-filter.ts),
[cluster list](libs/ui-components/src/components/Cluster/ClustersPage.tsx)
and [cluster filter builder](libs/ui-components/src/components/Cluster/ListPage/cluster-list-filter.ts).

## Generated API types

Set `libs/types/.buf-api-version` to one line in either format.

- `release: v0.5.0-rc.1` selects a label shared by the public and private
  modules on the Buf Schema Registry.
- `commit: b074ee625a6c188b1d98741157721be9b35b2f92` selects the public and
  private schemas at that full 40-character Git SHA in `osac-project/osac`.

The nightly updater advances stable `release: vX.Y.Z` pins.

Run `pnpm gen-types` from `osac-ui/` to regenerate the bindings. Submit the
updated pin and regenerated bindings in `libs/types/src/` together in a dedicated
types-update PR. Put the UI changes that use the new API in a separate feature PR.
See the [version pin](libs/types/.buf-api-version) and [binding update rules](AGENTS.md#generated-api-bindings).

## Resource data and pagination

**Use `useListResource` whenever the view can render a paginated response.**
Until shared UI pagination controls are available, fetch and display only the
first page. Leave later pages unfetched even when the API reports more matches.

Use `useListAllResources` only when the view cannot use a paginated response.
For example, the Projects page builds a single tree from project paths. A parent
and its child can land on different API pages. Building the tree from one page
would put a child at the root if its parent were on another page. See the
[Projects page](libs/ui-components/src/components/Project/ProjectListPage.tsx)
and [tree builder](libs/ui-components/src/components/Project/utils.ts).

Reuse domain hooks when a view needs related resources. The external IP list
passes the displayed items to `useExternalIpJoins`, which fetches their pools
and attachments and returns lookup maps. See the [list page](libs/ui-components/src/components/ExternalIp/ExternalIpListPage.tsx)
and [join implementation](libs/ui-components/src/api/v1/external-ip-data.ts).

```tsx
const {
  poolsById,
  attachedTargetsByExternalIpId,
  isLoading: joinsLoading,
  error: joinsError,
} = useExternalIpJoins(items);
```

## Forms and wizards

### Field selection and validation

Give Formik the feature's initial values, Yup schema and submit handler. Render
shared fields inside `OsacForm`. A field's `name` addresses the Formik value and
its `fieldId` connects the label and helper text to the input. For example, the
disk image form binds its source reference this way. See the
[disk image form](libs/ui-components/src/components/DiskImage/DiskImageForm.tsx).

```tsx
<TextField
  name="spec.sourceRef"
  label={t('Source reference')}
  fieldId={diskImageFieldIds.sourceReference}
  isRequired
/>
```

| Value being edited | Fields to reuse |
| --- | --- |
| Text, multiline text or an integer | `TextField`, `TextAreaField`, `IntegerField` and `BigIntField` bind Formik to the input. Choose the numeric field that matches the value type. [Base fields](libs/ui-components/src/components/Form/base) |
| Boolean or fixed choices | `CheckboxField` and `RadioButtonField` bind individual choices. `SelectField` takes one option value and `MultiSelectField` takes an array. [Form fields](libs/ui-components/src/components/Form) |
| A resource from the API | `ResourceSelectField` loads options through a service descriptor and stores the selected `{ id, name }`. Reuse a specialized field when available. [Resource selector](libs/ui-components/src/components/Form/ResourceSelectField.tsx) and [tenant selector](libs/ui-components/src/components/Form/TenantSelectField.tsx) |
| Resource metadata | `NameField` defaults to `metadata.name`, `DescriptionField` takes the target field path, and `ProjectField` binds `metadata.project`. [Name](libs/ui-components/src/components/Form/NameField.tsx), [description](libs/ui-components/src/components/Form/DescriptionField.tsx) and [project](libs/ui-components/src/components/Form/ProjectField.tsx) |

Trim only text entered by the user, using `useTrimmedInput` in the shared field.
The hook keeps the draft visible while typing and sends the trimmed value to
Formik. Preserve API strings, IDs, option values and prefilled values exactly
as supplied. Callers, validation schemas and submit handlers must use those
values without calling `.trim()`. See the [input hook](libs/ui-components/src/components/Form/useTrimmedInput.ts).

Build validation schemas beside the form and reuse shared validators such as
`resourceNameSchema(t)`. See the [disk image schema](libs/ui-components/src/components/DiskImage/validation.ts)
and [shared validators](libs/ui-components/src/validation).

### Updating an existing resource

For ordinary edit forms, omit `lock` and `object.metadata.version`. Pass the
resource ID and only the fields the user intends to change to `useUpdateResource`.
By default the hook builds the update mask from those fields. For example, a
tenant billing edit preserves a concurrent domain change.

Concurrent edits to the same field use last-save-wins. The default mask treats
a list or map as one field, so send its complete edited value. If two users
change different entries in the same list or map, the last successful save
replaces the entire collection. See the
[tenant update payload](libs/ui-components/src/components/Tenant/CreateWizard/payload.ts).

### Submit errors

When using `useCreateResource`, `useUpdateResource` or `useDeleteResource`, make
Formik's `onSubmit` async and await `mutateAsync` inside a `try` block. Leave
the `catch` block empty and read the error directly from the hook's `error`
property. Formik keeps `isSubmitting` true until the handler's promise settles,
so omit manual `setSubmitting` calls. See the
[tenant wizard submit handler](libs/ui-components/src/components/Tenant/CreateWizard/TenantWizard.tsx).

Render every submit error in an inline alert between the form and its footer.
Display the backend message verbatim, without parsing, translating or
assigning it to a field, even when it names one. Keep the user's entered values
after a failed submission. Reserve field-level messages for client-side validation.

For example, the [project create form](libs/ui-components/src/components/Project/CreatePage/ProjectCreatePage.tsx)
uses the mutation error directly in its alert.

```tsx
const { mutateAsync, error } = useCreateResource(Projects);

return (
  <Formik
    initialValues={initialValues}
    validationSchema={getProjectValidationSchema(t)}
    onSubmit={async (values) => {
      try {
        const { object } = await mutateAsync({ object: getCreateProjectPayload(values) });
        navigate(object?.id ? `/projects/${object.id}` : '/projects');
      } catch {
        // The inline alert displays the mutation error.
      }
    }}
  >
    {({ submitForm, isSubmitting }) => (
      <Stack hasGutter>
        <OsacForm>
          <NameField />
        </OsacForm>
        {error && (
          <Alert isInline variant="danger" title={t('Failed to create project')}>
            {getErrorMessage(error)}
          </Alert>
        )}
        <footer>
          <Button type="button" onClick={submitForm} isDisabled={isSubmitting}>
            {t('Create')}
          </Button>
        </footer>
      </Stack>
    )}
  </Formik>
);
```

### Wizard steps and submission

`ResourceWizardShell` provides the Formik context, PatternFly wizard, field
error visibility and leave-page confirmation. Define the steps, validation
schema and footer in the feature. Keep the steps registered and render the
active step's content against the shared form values. See the
[wizard shell](libs/ui-components/src/components/Resource/ResourceWizardShell.tsx)
and [example wizard](libs/ui-components/src/components/Tenant/CreateWizard/TenantWizard.tsx).

On **Next**, `OSACWizardFooter` runs Formik validation. Implement
`stepHasErrors(stepId, errors)` to return `true` when an error belongs to the
current step. The footer then displays the errors and keeps that step open.
On the final step, the footer submits only when the whole form passes validation.
Convert the validated values to the RPC payload in the feature's submit handler.
See the [wizard footer](libs/ui-components/src/components/Wizard/OSACWizardFooter.tsx).

For catalog-backed provisioning, `ProvisioningField` exposes the nested value
path and the catalog's locked flag to its child control. Reuse it when the
catalog can preconfigure a field. See the [field wrapper](libs/ui-components/src/components/ProvisioningWizard/fields/ProvisioningField.tsx)
and [VM configuration step](libs/ui-components/src/components/vm/CreateWizard/VmConfigurationStep.tsx).

## Permission-aware actions

Use `usePermissions(service, method)` when an action depends on permission for
a specific RPC. The cluster catalog detail page reads the item and checks the
update permission separately. See the [catalog detail page](libs/ui-components/src/components/ClusterCatalogItem/Details/ClusterCatalogItemDetailPage.tsx).

```tsx
const { data, isLoading, isError, error, refetch } = useGetResource(ClusterCatalogItems, { id });
const item = data?.object;
const { allowed: canUpdate, isLoading: checkingUpdate } = usePermissions(
  ClusterCatalogItems,
  'update',
);
```

For a create action, pass the service descriptor to `CreateButton`. It handles
pending and denied checks and displays permission errors. See the
[shared button](libs/ui-components/src/components/Primitives/CreateButton.tsx).

For page-level access, the add-on operator list passes `enabled: allowed` to its
query and renders `UnauthorizedErrorState` when access is denied. See the
[add-on operator list](libs/ui-components/src/components/AddOnOperator/AddOnOperatorsPage.tsx).

## Internationalization

Translate labels at the call site and pass the result to shared controls.
Use a literal English key with named interpolation for variable content, as in
`t('Actions for {{name}}', { name })`. Give schema factories the same `t` so
client-side validation messages are translated too. The extractor uses flat keys. Run `pnpm i18n`
from `osac-ui/` after editing strings and commit the resulting English catalog.
See the [actions menu](libs/ui-components/src/components/DiskImage/DiskImageActionsMenu.tsx),
[validation schema](libs/ui-components/src/components/DiskImage/validation.ts)
and [extractor configuration](libs/i18n/i18next.config.ts).

## Testing UI behavior

| What the test should prove | Where and how to test it |
| --- | --- |
| A route opens the intended page | Render the feature routes at the list, create or detail URL. [Disk image route tests](apps/app-frontend/src/shell/DiskImageRoutes.test.tsx) |
| A user can complete a form and submit the expected RPC | In a colocated Vitest/React Testing Library test, use `renderWithProviders` for the router, session and query client. Supply `apiFixtures` or `transportOverrides`, interact by accessible role and name, and assert the validation error or submitted request. [Test providers](libs/ui-components/src/test-utils/TestProviders.tsx) and [disk image form tests](libs/ui-components/src/components/DiskImage/DiskImageForm.test.tsx) |
| A journey works through the deployed UI and backend | Add a Playwright spec under `apps/e2e-tests/src/`. Put reusable page actions in `libs/test-utils` and selectors in `libs/locators`. The security group edit test uses all three. [Journey](apps/e2e-tests/src/networking/edit.security_group.spec.ts), [page helpers](libs/test-utils/src/security_groups.page.ts) and [locators](libs/locators/security_groups.ts) |
