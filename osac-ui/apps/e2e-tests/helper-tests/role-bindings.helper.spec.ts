import { type Page, expect, test } from '@playwright/test';

import { createTenantAdminRoleBinding } from '../../../libs/test-utils/src/role_bindings.page';

const mockRoleBindingsPage = async (page: Page, outcome: 'Ready' | 'Failed'): Promise<void> => {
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
          <div class="pf-v6-c-card"><span>other-binding</span><span>Failed</span></div>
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
              setTimeout(() => { status.textContent = '${outcome}'; }, 200);
            }
          </script>`,
    });
  });
};

test('grants the selected tenant user and waits for the binding to be ready', async ({ page }) => {
  await mockRoleBindingsPage(page, 'Ready');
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

test('reports a failed binding without waiting for the readiness timeout', async ({ page }) => {
  test.setTimeout(10_000);
  await mockRoleBindingsPage(page, 'Failed');
  await expect(createTenantAdminRoleBinding(page, 'tenant-a', 'break-glass-user')).rejects.toThrow(
    'Role binding "tenant-a-tenant-admin" failed to become ready.',
  );
});
