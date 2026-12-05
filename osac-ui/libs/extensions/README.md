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

Adds a section to the OSAC UI sidebar. Use a unique section ID across
configured plugins and avoid IDs that conflict with host sections.

| Property name | Type | Comment |
|---------------|------|---------|
| `id` | `string` | ID that navigation links use to target this section. |
| `label` | `string` | Section label shown in the sidebar. |

## `osac.ui.extension.v1.NavigationLink`

Adds a sidebar link. Links appear in descriptor order. If `section` is omitted
or no matching plugin or host section exists, the link appears at the top level.
The host derives each rendered link's internal ID from the plugin ID and
descriptor position; `properties.id` is not used for that internal ID.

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
