# Supported plugin extensions

OSAC UI plugins contribute functionality through the extension objects in
`osac-plugin.json`. Each extension has a package-qualified `type` and an
object-valued `properties` field. This document describes the extension types
recognized by the host. For remote setup and descriptor loading, see the
[plugin development guide](../../docs/plugins.md#build-a-remote-and-define-its-descriptor).

## `osac.ui.extension.v1.Route`

Renders a remote page inside the OSAC application shell at the configured
React Router path. Routes are not guarded by navigation link roles: a user who
knows the route URL can open it directly. Plugin backends must enforce their
own data and API authorization.

| Property name | Type | Comment |
|---------------|------|---------|
| `path` | `string` | React Router path for the page. |
| `component` | `{ "$codeRef": string }` | Reference to the remote React component to render. |

## `osac.ui.extension.v1.NavigationSection`

Creates a new expandable group in the sidebar. Choose a `properties.id` that
is unique across the host and its configured plugins. Add each child link as a
separate `NavigationLink` in the `extensions` array and set its
`properties.section` to that ID. The sidebar shows the group only when at least
one of its links is visible to the current user. See the
[complete descriptor for the Inventory tools section](../../docs/plugins.md#build-a-remote-and-define-its-descriptor).

| Property name | Type | Comment |
|---------------|------|---------|
| `id` | `string` | ID that navigation links use to target this section. |
| `label` | `string` | Section label shown in the sidebar. |

## `osac.ui.extension.v1.NavigationLink`

To add a link to an existing section, declare only a `NavigationLink` and set
`properties.section` to the ID of a built-in section or a section declared by
any loaded plugin. The sidebar appends links to their section in descriptor
order. Omit `section` for a top-level link. A visible link also appears at the
top level if its section ID is unknown or the built-in section is unavailable
for the current role or enabled services.

For example, this entry in `extensions` adds **Inventory** to the built-in
**Infrastructure** section for admins. For the built-in section IDs available
to each role, see the [host sidebar definition](../../apps/app-frontend/src/shell/shellNav.ts).

```json
{
  "type": "osac.ui.extension.v1.NavigationLink",
  "properties": {
    "id": "inventory",
    "label": "Inventory",
    "path": "/extensions/inventory",
    "section": "nav-infrastructure",
    "allowedRoles": ["admin"]
  }
}
```

| Property name | Type | Comment |
|---------------|------|---------|
| `id` | `string` | Identifier declared in the plugin descriptor. |
| `label` | `string` | Link label shown in the sidebar. |
| `path` | `string` | Route path opened when the link is selected. |
| `section` (optional) | `string` | `id` of a plugin `NavigationSection` or matching host section. |
| `allowedRoles` (optional) | `string[]` | Allowed roles: `admin`, `tenant-idp-manager`, `tenant-admin`, `tenant-user`. Omitted shows the link to all roles; an empty list or any unknown role hides it. This only controls link visibility. |

## `osac.ui.extension.v1.ContextProvider`

Wraps the authenticated UI tree in a React provider, inside the OSAC session
provider. Multiple providers are nested in descriptor order, with the first
provider outermost. The provider must render its `children` so the rest of the
application remains available.

| Property name | Type | Comment |
|---------------|------|---------|
| `component` | `{ "$codeRef": string }` | Reference to a React component that accepts and renders `children`. |

## Code references and extension handling

`$codeRef` names a module exposed by the remote. A module name selects its
default export; use `ModuleName.exportName` to select a named export. For
example, `{ "$codeRef": "InventoryPage" }` selects the default export from
`InventoryPage`.

The descriptor parser accepts other type names under
`osac.ui.extension.v1.*` when their `properties` value is an object, but this
host ignores types it does not recognize. Failures loading or resolving an
extension are reported with plugin and extension identity where available;
the host keeps built-in pages and working extensions available. Route module
load or render failures show an inline error in the affected route.
