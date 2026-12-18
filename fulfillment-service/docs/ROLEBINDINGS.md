# Role bindings

A RoleBinding applies the API permissions in a [Role](ROLES.md) to one or
more recipients, called subjects. The Role defines which operations the
subjects can perform. The RoleBinding identifies who receives those
permissions and the tenant where they apply.

In a RoleBinding manifest, `metadata.tenant` is the tenant where the
assignment applies. For a user assignment, each entry under `spec.users`
can reference an existing OSAC User by its `metadata.name` in that tenant.
The `spec.role` field can reference a Role by name in the binding's tenant
or in `shared`. Shared Roles provide reusable permission
definitions. Tenant, project, and object-level checks still apply to
individual requests.

## How assignments take effect

On deployments that authorize users from Keycloak claims, Fulfillment
reconciles user bindings to Keycloak realm roles. Use a supported built-in
role such as `tenant-admin`, wait for the binding to become ready, and have
the user refresh their access token. After removing a binding, the user must
obtain a new token to pick up the updated claims. See
[Role assignments](AUTH.md#role-assignments).

On deployments with live RoleBinding authorization for users (OSAC-8870),
Fulfillment reads committed bindings on the next API request with the
recipient's current access token. Permissions from multiple bindings combine
within each tenant. A binding to the built-in `cloud-provider-admin` Role in
`system` grants deployment-wide administration.

## Default access

Users with no elevated or reader assignment receive the `tenant-user`
baseline. On deployments with live RoleBinding authorization for users,
the baseline applies within a tenant until the user has an explicit binding
there. The user's explicit bindings then supply their tenant permissions.

## Assign a Role to a User

The custom Role example requires live RoleBinding authorization for users
(OSAC-8870). On Keycloak-based deployments, use a supported built-in role in
`shared` and follow the token refresh steps above.

Run the commands from any directory in Bash with `osac` signed in to the
public API as a tenant administrator or user with sufficient permissions.

To create a binding, you need `osac.public.rolebindings.create` and every
permission the Role grants in the binding tenant. For example, assigning
`get` for a computeinstance requires `osac.public.computeinstances.get` in that
tenant.

1. Set the recipient's tenant and look up the User's `metadata.name` for
   `spec.users[].name`. The lookup requires `osac.public.users.list`.

   ```bash
   TENANT='<tenant-name>'
   osac get users --tenant "$TENANT" -o yaml
   ```

2. Choose the Role. This example uses `compute-instance-getter` from
   [Create a custom Role](ROLES.md#create-a-custom-role).

3. Set `USER_NAME` to the User's `metadata.name`. Set `ROLE_NAME` to the
   custom Role's `metadata.name` if you chose a different name when you
   created it. Create the binding in the recipient's tenant.

   ```bash
   ROLE_NAME='compute-instance-getter'
   USER_NAME='<osac-user-metadata-name>'

   osac create --tenant "$TENANT" -f - <<EOF_BINDING
   "@type": type.googleapis.com/osac.public.v1.RoleBinding
   metadata:
     name: compute-instance-getter-assignment
     tenant: "$TENANT"
   spec:
     role:
       name: "$ROLE_NAME"
       tenant: "$TENANT"
     users:
       - name: "$USER_NAME"
   EOF_BINDING
   ```

   To assign a shared Role, set `spec.role.tenant` to `shared` and keep
   `metadata.tenant` set to the recipient's tenant. This example uses
   `compute-instance-viewer`, which requires the shared workload role catalog
   (OSAC-7589).

   ```yaml
   role:
     name: compute-instance-viewer
     tenant: shared
   ```

   Save the RoleBinding ID printed by the command so you can revoke the
   assignment later.

## Revoke the assignment

Delete the RoleBinding to revoke the permissions it grants.

```bash
TENANT='<tenant-name>'
BINDING_ID='<osac-role-binding-id>'
osac delete rolebindings "$BINDING_ID" --tenant "$TENANT"
```
