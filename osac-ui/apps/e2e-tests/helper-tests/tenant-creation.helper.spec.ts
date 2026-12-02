import { expect, test } from '@playwright/test';
import { randomBytes } from 'node:crypto';

import { createTenant } from '../../../libs/test-utils/src/tenants.page';
import {
  readTenantRunState,
  removeTenantRunState,
  writeTenantRunState,
} from '../src/shared/run_state';

test('records the created tenant before a credentials dialog failure', async ({ page }) => {
  const tenantName = 'tenant-owned';
  const creationTimestamp = '2026-01-01T12:00:00Z';
  const runId = randomBytes(8).toString('hex');
  await page.route('**/tenant-create', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<label>Tenant name<input></label>
        <label>External billing ID<input></label>
        <button>Next</button><button id="register">Register tenant</button>
        <script>
          document.getElementById('register').onclick = async () => {
            await fetch('/api/fulfillment/osac.private.v1.Tenants/Create', { method: 'POST' });
            document.body.insertAdjacentHTML('beforeend',
              '<div role="dialog" aria-label="Break-glass credentials"><h4><span>Danger alert: </span>Failed to retrieve break-glass credentials.</h4></div>');
          };
        </script>`,
    }),
  );
  await page.route('**/api/fulfillment/osac.private.v1.Tenants/Create', (route) =>
    route.fulfill({ json: { object: { id: tenantName, metadata: { creationTimestamp } } } }),
  );
  try {
    await page.goto('/tenant-create');
    await expect(
      createTenant(page, tenantName, (tenant) => writeTenantRunState(runId, tenant)),
    ).rejects.toThrow(
      'The tenant was created, but the UI failed to retrieve break-glass credentials.',
    );
    await expect(readTenantRunState(runId)).resolves.toEqual({ id: tenantName, creationTimestamp });
  } finally {
    await removeTenantRunState(runId);
  }
});
