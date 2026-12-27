import { expect, test } from './fixture.js';

test('opens all five navigation destinations while keeping requests on their own origins', async ({
  page,
  grid,
}) => {
  await page.goto(grid.shell ? grid.mount : '/');
  const overview = grid.shell ? 'Overview' : 'AI grid';
  const clusters = grid.shell ? 'Grid clusters' : 'Clusters';
  await expect(page.getByRole('heading', { name: overview, level: 1 })).toBeVisible();
  await expect(page).toHaveURL(grid.shell ? `${grid.mount}/overview` : '/ai-grid');

  for (const [label, path, title] of [
    ['Monitoring', '/monitoring', 'Monitoring'],
    [clusters, '/clusters', clusters],
    ['Models', '/models', 'Models'],
    ['Subscriptions', '/subscriptions', 'Subscriptions'],
    [overview, grid.shell ? '/overview' : '/ai-grid', overview],
  ]) {
    await page.getByRole('navigation').getByRole('link', { name: label, exact: true }).click();
    await expect(page).toHaveURL(grid.mount + path);
    await expect(page.getByRole('heading', { name: title, level: 1 })).toBeVisible();
  }

  expect(
    grid.requests.some((url) => url.pathname === `${grid.provider}/ai_grid.v1.Models/List`),
  ).toBe(true);
  expect(
    grid.requests.some(
      (url) => url.pathname === `${grid.provider}/perses/api/api/v1/projects/ai-grid/dashboards`,
    ),
  ).toBe(true);
  if (grid.shell) {
    expect(
      grid.requests.some(
        (url) =>
          url.origin === 'https://ai-grid-assets.test' &&
          /\/remoteEntry-[^/]+\.js$/.test(url.pathname),
      ),
    ).toBe(true);
    await page.goto('/admin/tenants');
    await expect(page.getByRole('heading', { name: 'Tenants', level: 1 })).toBeVisible();
  }
});

test('opens a deployed model through Overview and preserves it on reload and browser history', async ({
  page,
  grid,
}) => {
  const details = grid.shell ? `${grid.mount}/models/view/alpha` : '/models/alpha';
  const overview = grid.shell ? `${grid.mount}/overview` : '/ai-grid';
  await page.goto(details);
  await expect(page.getByRole('heading', { name: 'Model alpha', level: 1 })).toBeVisible();
  await page.getByRole('link', { name: 'View on the AI grid map' }).click();
  await expect(page).toHaveURL(`${overview}?model=alpha`);
  await expect(page.getByRole('heading', { name: 'Model alpha', level: 2 })).toBeVisible();
  await page.reload();
  await expect(page.getByRole('button', { name: 'site-a', exact: true })).toBeVisible();
  await page.getByRole('link', { name: 'View model details' }).click();
  await expect(page).toHaveURL(details);
  await page.goBack();
  await expect(page.getByRole('heading', { name: 'Model alpha', level: 2 })).toBeVisible();
  await page.goForward();
  await expect(page.getByRole('heading', { name: 'Model alpha', level: 1 })).toBeVisible();
  await page.getByRole('link', { name: 'site-a', exact: true }).click();
  await expect(page).toHaveURL(`${grid.mount}/clusters/site-a`);
  await expect(page.getByRole('heading', { name: 'site-a', level: 1 })).toBeVisible();
});

test('keeps the OSAC Clusters route on the host service', async ({ page, grid }) => {
  test.skip(!grid.shell, 'Exercises the host route for a tenant session');
  grid.useTenantSession();
  await page.goto('/clusters');
  await expect(page).toHaveURL('/clusters');
  await expect(page.getByRole('heading', { name: 'Clusters', level: 1 })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'No clusters found' })).toBeVisible();
  expect(
    grid.requests.some((url) => url.pathname === '/api/fulfillment/osac.public.v1.Clusters/List'),
  ).toBe(true);
  expect(grid.requests.some((url) => url.pathname.startsWith(`${grid.provider}/`))).toBe(false);
});

test('keeps standalone Organizations list and details on the provider service', async ({
  page,
  grid,
}) => {
  test.skip(grid.shell, 'Organizations belongs to the standalone console');
  await page.goto('/');
  await page
    .getByRole('navigation')
    .getByRole('link', { name: 'Organizations', exact: true })
    .click();
  await expect(page).toHaveURL('/organizations');
  await expect(page.getByRole('heading', { name: 'Organizations', level: 1 })).toBeVisible();
  await page.getByRole('link', { name: 'org-research' }).click();
  await expect(page).toHaveURL('/organizations/org-research');
  await expect(page.getByRole('heading', { name: 'org-research', level: 1 })).toBeVisible();
  expect(grid.requests.some((url) => url.pathname === '/ai_grid.v1.Tenants/Get')).toBe(true);
  expect(grid.requests.some((url) => url.pathname.startsWith('/api/fulfillment/'))).toBe(false);
});

test('resolves canonical and legacy model collisions in the shell', async ({ page, grid }) => {
  test.skip(!grid.shell, 'The standalone API retains its legacy URLs');
  await page.goto(`${grid.mount}/models/view/deploy`);
  await expect(page.getByRole('heading', { name: 'Model deploy', level: 1 })).toBeVisible();
  await page.goto(`${grid.mount}/models/deploy`);
  await expect(page.getByRole('heading', { name: 'Deploy model', level: 1 })).toBeVisible();
  await page.goto(`${grid.mount}/models`);
  await page.getByRole('link', { name: 'Model edit', exact: true }).click();
  await expect(page).toHaveURL(`${grid.mount}/models/view/edit/details`);
  await expect(page.getByRole('heading', { name: 'Model edit', level: 1 })).toBeVisible();
  await page.goto(`${grid.mount}/models/view/edit?from=bookmark#edit`);
  await expect(page).toHaveURL(`${grid.mount}/models/edit/view?from=bookmark#edit`);
  await expect(page.getByRole('heading', { name: 'Edit model', level: 1 })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Model view', exact: true })).toHaveAttribute(
    'href',
    `${grid.mount}/models/view/view`,
  );
  await page.goto(`${grid.mount}/models/alpha?from=bookmark#details`);
  await expect(page).toHaveURL(`${grid.mount}/models/view/alpha?from=bookmark#details`);
  await expect(page.getByRole('heading', { name: 'Model alpha', level: 1 })).toBeVisible();
  await page.goto(`${grid.mount}/unknown`);
  await expect(page.getByRole('heading', { name: 'Page not found' })).toBeVisible();
  await page.getByRole('link', { name: 'Go to Overview' }).click();
  await expect(page).toHaveURL(`${grid.mount}/overview`);
});

for (const [access, title] of [
  ['denied', 'No access'],
  ['expired', 'Session expired'],
] as const) {
  test(`keeps host routes usable when the plugin session is ${access}`, async ({ page, grid }) => {
    test.skip(!grid.shell, 'Tests access to the OSAC shell outside the plugin');
    grid.setAccess(access);
    await page.goto(`${grid.mount}/models`);
    await expect(page.getByRole('heading', { name: title })).toBeVisible();
    expect(grid.requests.some((url) => url.pathname.includes('/ai_grid.v1.Models/'))).toBe(false);
    await page.getByRole('navigation').getByRole('link', { name: 'Tenants', exact: true }).click();
    await expect(page).toHaveURL('/admin/tenants');
    await expect(page.getByRole('heading', { name: 'Tenants', level: 1 })).toBeVisible();
  });
}

test('follows a Perses dashboard link with its cluster variable and time range', async ({
  page,
  grid,
}) => {
  await page.goto(`${grid.mount}/monitoring`);
  await expect(page.getByRole('tab', { name: 'Fleet health' })).toHaveAttribute(
    'aria-selected',
    'true',
  );
  const dashboardLink = page.getByRole('link', { name: 'Open cluster usage' });
  await dashboardLink.focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('tab', { name: 'Cluster usage' })).toHaveAttribute(
    'aria-selected',
    'true',
  );
  const url = new URL(page.url());
  expect(url.pathname).toBe(`${grid.mount}/monitoring`);
  expect(Object.fromEntries(url.searchParams)).toMatchObject({
    dashboard: 'dashboard-2-usage-admin',
    'var-cluster': 'site-a',
    start: '1790812800000',
    end: '1790816400000',
  });
  await page.reload();
  await expect(page.getByRole('tab', { name: 'Cluster usage' })).toHaveAttribute(
    'aria-selected',
    'true',
  );
  await expect(page.getByText('Usage for site-a')).toBeVisible();
});

test('returns from subscription cancel and save, follows a saved notification after reload, and deletes from details', async ({
  page,
  grid,
}) => {
  const list = `${grid.mount}/subscriptions`;
  const details = `${list}/view/research`;
  await page.goto(list);
  await page.getByRole('link', { name: 'Research access' }).click();
  await expect(page).toHaveURL(details);
  const openEdit = async () => {
    await page.getByRole('button', { name: 'Actions for Research access' }).click();
    await page.getByRole('menuitem', { name: 'Edit' }).click();
    await expect(page).toHaveURL(`${list}/edit/research`);
    await expect(
      page.getByRole('heading', { name: 'Edit Research access', level: 1 }),
    ).toBeVisible();
  };
  await openEdit();
  await page.getByRole('button', { name: 'Cancel', exact: true }).click();
  await expect(page).toHaveURL(details);
  await openEdit();
  await page.getByRole('spinbutton', { name: 'Priority' }).fill('42');
  await page.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(page).toHaveURL(details);
  await expect(page.getByTestId('subscription-priority')).toHaveText('42');

  await page.goto(list);
  await page
    .getByRole('button', {
      name: grid.shell ? 'AI grid notifications' : 'Notifications',
      exact: true,
    })
    .click();
  await page.getByRole('button', { name: 'View subscription', exact: true }).click();
  await expect(page).toHaveURL(grid.shell ? `${details}?subscription-api=provider` : details);
  await page.getByRole('button', { name: 'Actions for Research access' }).click();
  await page.getByRole('menuitem', { name: 'Delete' }).click();
  await page.getByLabel(/^Type .* to confirm/).fill('Research access');
  await page.getByRole('button', { name: 'Delete', exact: true }).click();
  await expect(page).toHaveURL(list);
  await expect(page.getByRole('link', { name: 'Research access' })).toHaveCount(0);
});
