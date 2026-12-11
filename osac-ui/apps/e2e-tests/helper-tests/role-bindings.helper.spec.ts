import { expect, test } from '@playwright/test';

import { createTenantAdminRoleBinding } from '../../../libs/test-utils/src/role_bindings.page';

test('grants the selected tenant user and waits for the binding to be ready', async ({ page }) => {
  await page.route('**/tenant/role-binding**', async (route) => {
    const isCreate = new URL(route.request().url()).pathname.endsWith('/create');
    await route.fulfill({
      contentType: 'text/html',
      body: isCreate
        ? `
          <h1>Create role binding</h1>
          <label>Name <input aria-label="Name"></label>
          <button id="metadata.tenant" onclick="document.querySelector('#tenants').hidden = false">Tenant</button>
          <div id="tenants" hidden><button role="option" onclick="select('tenant', 'tenant-a', 'tenants')">tenant-a</button></div>
          <button id="users" onclick="document.querySelector('#user-options').hidden = false">Users</button>
          <div id="user-options" hidden>
            <button role="option" onclick="select('user', 'other-user', 'user-options')">other-user</button>
            <button role="option" onclick="select('user', 'break-glass-user', 'user-options')">break-glass-user</button>
          </div>
          <button id="role" onclick="document.querySelector('#roles').hidden = false">Role</button>
          <div id="roles" hidden><button role="option" onclick="select('role', 'Tenant administrator', 'roles')">Tenant administrator</button></div>
          <button onclick="submitBinding()">Create</button>
          <script>
            const values = {};
            function select(field, value, menu) {
              values[field] = value;
              document.getElementById(menu).hidden = true;
            }
            function submitBinding() {
              values.name = document.querySelector('input').value;
              sessionStorage.setItem('binding', JSON.stringify(values));
              location.href = '/tenant/role-binding';
            }
          </script>`
        : `
          <h1>Role Bindings</h1>
          <a href="/tenant/role-binding/create">Create role binding</a>
          <script>
            const binding = JSON.parse(sessionStorage.getItem('binding') || 'null');
            if (binding) {
              const card = document.createElement('div');
              card.className = 'pf-v6-c-card';
              const name = document.createElement('span');
              name.textContent = binding.name;
              const status = document.createElement('span');
              status.textContent = 'Pending';
              card.append(name, status);
              document.body.append(card);
              setTimeout(() => { status.textContent = 'Ready'; }, 200);
            }
          </script>`,
    });
  });

  await createTenantAdminRoleBinding(page, 'tenant-a', 'break-glass-user');
  const storedBinding = await page.evaluate(() => sessionStorage.getItem('binding') ?? '{}');
  const binding: unknown = JSON.parse(storedBinding);
  expect(binding).toEqual({
    name: 'tenant-a-tenant-admin',
    tenant: 'tenant-a',
    user: 'break-glass-user',
    role: 'Tenant administrator',
  });
});
