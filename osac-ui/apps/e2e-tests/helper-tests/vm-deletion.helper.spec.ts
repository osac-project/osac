import { expect, test } from '@playwright/test';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  confirmVmDeletion,
  deleteVmById,
  deleteVmIfPresent,
  openVmDeleteDialog,
  waitForVmToBeDeleted,
} from '../../../libs/test-utils/src/vms.page';

const inheritedCliConfig = process.env.OSAC_CLI_CONFIG;

const listPage = (body: string): string => `
  <h1>Virtual machines</h1>
  <button id="list-view" aria-pressed="true">List</button>
  ${body}
`;

const vmTable = (withVm: boolean): string => `
  <table role="grid" aria-label="Virtual machines"><tbody>
    <tr><td data-label="Name"><a>other-vm</a></td></tr>
    ${withVm ? '<tr><td data-label="Name"><a href="/vms/vm-1">test-vm</a></td></tr>' : ''}
  </tbody></table>
`;

const vmDetailsPage = (name: string, deletePath: string): string => `
  <h1 class="pf-v6-c-title">${name}</h1>
  <div><span role="term">Status</span><span class="pf-v6-c-label">Running</span></div>
  <button onclick="document.getElementById('confirm').hidden = false">Delete</button>
  <div id="confirm" role="dialog" aria-labelledby="delete-confirm-title" hidden>
    <h2 id="delete-confirm-title">Delete ${name}?</h2>
    <p>This permanently deletes the compute instance. This action cannot be undone.</p>
    <button onclick="fetch('${deletePath}', { method: 'POST' }).then(() => location.assign('/vms?project='))">Delete</button>
  </div>
`;

test('waits for the VM to disappear from a loaded list', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms?*', async (route) => {
    requests += 1;
    await route.fulfill({ body: listPage(vmTable(requests === 1)), contentType: 'text/html' });
  });
  await waitForVmToBeDeleted(page, 'test-vm', 5_000);
  expect(requests).toBeGreaterThan(1);
});

test('retries when the table disappears before the VM row is counted', async ({ page }) => {
  let requests = 0;
  let removed = false;
  const getByRole = page.getByRole.bind(page);
  page.getByRole = ((...args: Parameters<typeof page.getByRole>) => {
    const locator = getByRole(...args);
    if (args[0] === 'grid') {
      const isVisible = locator.isVisible.bind(locator);
      locator.isVisible = async (...options) => {
        const visible = await isVisible(...options);
        if (visible && requests === 1 && !removed) {
          removed = true;
          await page.evaluate(() => document.querySelector('[role="grid"]')?.remove());
        }
        return visible;
      };
    }
    return locator;
  }) as typeof page.getByRole;
  await page.route('**/vms?*', (route) => {
    requests += 1;
    return route.fulfill({ body: listPage(vmTable(requests < 3)), contentType: 'text/html' });
  });
  await waitForVmToBeDeleted(page, 'test-vm', 7_000);
  expect(removed).toBe(true);
  expect(requests).toBe(3);
});

test('does not report deletion when the VM list never finishes loading', async ({ page }) => {
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage('Loading'), contentType: 'text/html' }),
  );
  await expect(waitForVmToBeDeleted(page, 'test-vm', 2_000)).rejects.toThrow();
});

test('lets the current VM list finish loading without another navigation', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms?*', async (route) => {
    requests += 1;
    await route.fulfill({
      body: listPage(`<div id="list">Loading</div><script>
        setTimeout(() => { document.getElementById('list').innerHTML = ${JSON.stringify(vmTable(false))}; }, 1500);
      </script>`),
      contentType: 'text/html',
    });
  });
  await waitForVmToBeDeleted(page, 'test-vm', 5_000);
  expect(requests).toBe(1);
});

test('verifies absence without filters when the initial list hides the VM', async ({ page }) => {
  const navigation = `<nav aria-label="Primary navigation"><button aria-expanded="true">Services</button>
    <a href="/vms?search=hidden">Virtual Machines</a></nav>`;
  await page.route('**/catalog', (route) =>
    route.fulfill({ body: navigation, contentType: 'text/html' }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage(
        route.request().url().includes('search=hidden')
          ? '<p>No virtual machines match your filters</p>'
          : '<h2>No virtual machines found</h2>',
      ),
      contentType: 'text/html',
    }),
  );
  await page.goto('/catalog');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(false);
  expect(new URL(page.url()).searchParams.has('project')).toBe(true);
});

test('checks for an absent VM after a launch wizard failure', async ({ page }) => {
  test.setTimeout(10_000);
  await page.route('**/catalog/vms/item-1/launch', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<nav aria-label="Primary navigation"><button aria-expanded="true">Services</button>
        <a href="/vms" onclick="event.preventDefault()">Virtual Machines</a></nav>
        <h1>Create a virtual machine</h1>`,
    }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage('<h2>No virtual machines found</h2>'),
      contentType: 'text/html',
    }),
  );
  await page.goto('/catalog/vms/item-1/launch');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(false);
});

test('reports absence from the catalog item page without treating it as VM details', async ({
  page,
}) => {
  test.setTimeout(20_000);
  // The catalog item details page ends in /vms/<id> but its title is a
  // catalog item, so it must fall through to list discovery instead of
  // being read as the target VM's details page.
  await page.route('**/catalog/vms/item-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: '<h1 class="pf-v6-c-title">catalog-item-e2e-19</h1>',
    }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage('<h2>No virtual machines found</h2>'),
      contentType: 'text/html',
    }),
  );
  await page.goto('/catalog/vms/item-1');
  expect(await deleteVmIfPresent(page, 'vm-tier-19-7380a942')).toBe(false);
});

test('deletes an unexpectedly created VM from the catalog item page', async ({ page }) => {
  test.setTimeout(15_000);
  let deleted = false;
  await page.route('**/catalog/vms/item-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: '<h1 class="pf-v6-c-title">catalog-item-e2e-19</h1>',
    }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage(vmTable(!deleted)),
      contentType: 'text/html',
    }),
  );
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('test-vm', '/delete'),
    }),
  );
  await page.route('**/delete', (route) => {
    deleted = true;
    return route.fulfill({ status: 200 });
  });
  await page.goto('/catalog/vms/item-1');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(true);
  expect(deleted).toBe(true);
});

test('does not delete another VM whose details page is open', async ({ page }) => {
  test.setTimeout(15_000);
  const deletions: string[] = [];
  let testVmDeleted = false;
  await page.route('**/vms/other-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('other-vm', '/deleted/other-vm'),
    }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage(vmTable(!testVmDeleted)),
      contentType: 'text/html',
    }),
  );
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('test-vm', '/deleted/test-vm'),
    }),
  );
  await page.route('**/deleted/*', (route) => {
    testVmDeleted = true;
    deletions.push(new URL(route.request().url()).pathname.split('/').pop() ?? '');
    return route.fulfill({ status: 200 });
  });
  await page.goto('/vms/other-1');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(true);
  expect(deletions).toEqual(['test-vm']);
});

test('deletes from the VM details page without rediscovering the list first', async ({ page }) => {
  test.setTimeout(15_000);
  const order: string[] = [];
  await page.route('**/vms/vm-1', (route) => {
    order.push('details');
    return route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('test-vm', '/deleted/test-vm'),
    });
  });
  await page.route('**/deleted/*', (route) => {
    order.push('delete');
    return route.fulfill({ status: 200 });
  });
  await page.route('**/vms?*', (route) => {
    order.push('list');
    return route.fulfill({
      body: listPage('<h2>No virtual machines found</h2>'),
      contentType: 'text/html',
    });
  });
  await page.goto('/vms/vm-1');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(true);
  // A missing deletion must fail loudly: with only the ordering check
  // below, a run that never sent the delete request would compare
  // indexOf('delete') === -1 against the list position and still pass.
  expect(order).toContain('delete');
  // The details-page shortcut must survive: the deletion request leaves
  // before any list discovery navigation.
  expect(order.indexOf('delete')).toBeLessThan(order.indexOf('list'));
});

test('deletes a VM the rendered list does not show through its API-found details page', async ({
  page,
}) => {
  test.setTimeout(15_000);
  const order: string[] = [];
  let deleted = false;
  // The tenant list renders only other-vm — an owned VM beyond the first
  // rendered page is invisible to list discovery, so deletion must go
  // through the API-found id instead.
  await page.route('**/vms?*', (route) => {
    order.push('list');
    return route.fulfill({ body: listPage(vmTable(false)), contentType: 'text/html' });
  });
  await page.route('**/vms/vm-1', (route) => {
    order.push('details');
    return route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('test-vm', '/deleted/test-vm'),
    });
  });
  await page.route('**/deleted/*', (route) => {
    order.push('delete');
    deleted = true;
    return route.fulfill({ status: 200 });
  });
  expect(await deleteVmById(page, 'vm-1', 'test-vm')).toBe(true);
  expect(deleted).toBe(true);
  // The deletion request leaves before any list navigation: the list only
  // loads to confirm the deletion, never to discover the VM.
  expect(order.indexOf('delete')).toBeLessThan(order.indexOf('list'));
});

test('does not delete when the API-found id opens another VM details page', async ({ page }) => {
  test.setTimeout(15_000);
  const deletions: string[] = [];
  // The id resolves to another VM's details page: the title names
  // other-vm, so the identity guard must refuse and leave the deletion
  // decision to the caller instead of deleting whatever opened.
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: vmDetailsPage('other-vm', '/deleted/other-vm'),
    }),
  );
  await page.route('**/deleted/*', (route) => {
    deletions.push(new URL(route.request().url()).pathname.split('/').pop() ?? '');
    return route.fulfill({ status: 200 });
  });
  expect(await deleteVmById(page, 'vm-1', 'test-vm')).toBe(false);
  expect(deletions).toEqual([]);
});

test('falls back to list discovery when the details URL renders an error page', async ({
  page,
}) => {
  test.setTimeout(25_000);
  // An error or not-found page never renders the details title: the probe
  // must give up after its finite timeout and let the list settle the
  // VM's absence instead of hanging for an unbounded action timeout.
  await page.route('**/vms/gone-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: '<h1>An error occurred</h1><p>The requested virtual machine does not exist.</p>',
    }),
  );
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage('<h2>No virtual machines found</h2>'),
      contentType: 'text/html',
    }),
  );
  await page.goto('/vms/gone-1');
  const startedAt = Date.now();
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(false);
  // The bounded title probe (~15s) plus list discovery — far below the
  // unbounded action-timeout hang the previous behavior could reach.
  expect(Date.now() - startedAt).toBeLessThan(20_000);
});

test('opens the delete dialog once when it is already open', async ({ page }) => {
  test.setTimeout(10_000);
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1 class="pf-v6-c-title">test-vm</h1>
        <div id="page-content"><button onclick="openDialog()">Delete</button></div>
        <div id="confirm" role="dialog" aria-labelledby="delete-confirm-title" hidden>
          <h2 id="delete-confirm-title">Delete test-vm?</h2>
          <p>This permanently deletes the compute instance. This action cannot be undone.</p>
          <button onclick="confirmDialog()">Delete</button>
        </div>
        <script>
          window.opened = 0;
          window.confirmed = 0;
          function openDialog() {
            window.opened += 1;
            document.getElementById('confirm').hidden = false;
            // PatternFly hides the page behind the modal from the accessibility
            // tree, so a repeated details-page click would resolve to the confirm.
            document.getElementById('page-content').setAttribute('aria-hidden', 'true');
          }
          function confirmDialog() {
            window.confirmed += 1;
          }
        </script>`,
    }),
  );
  const counter = (key: 'opened' | 'confirmed') =>
    page.evaluate((name) => (window as unknown as Record<string, number>)[name], key);

  await page.goto('/vms/vm-1');
  await openVmDeleteDialog(page, 'test-vm');
  await openVmDeleteDialog(page, 'test-vm');

  expect(await counter('opened')).toBe(1);
  expect(await counter('confirmed')).toBe(0);
});

for (const { description, warning, accepted } of [
  {
    description: 'the compute instance warning',
    warning: 'This permanently deletes the compute instance. This action cannot be undone.',
    accepted: true,
  },
  {
    description: 'a single attached disk warning',
    warning: 'This also permanently deletes 1 attached disk. This action cannot be undone.',
    accepted: true,
  },
  {
    description: 'multiple attached disks warning',
    warning: 'This also permanently deletes 2 attached disks. This action cannot be undone.',
    accepted: true,
  },
  {
    description: 'an unrelated warning',
    warning: 'This deletes a different resource. This action cannot be undone.',
    accepted: false,
  },
]) {
  test(`handles ${description} before confirming VM deletion`, async ({ page }) => {
    let deleted = false;
    await page.route('**/vms/vm-1', (route) =>
      route.fulfill({
        contentType: 'text/html',
        body: `<div role="dialog" aria-labelledby="delete-confirm-title">
          <h2 id="delete-confirm-title">Delete test-vm?</h2>
          <p>${warning}</p>
          <button onclick="fetch('/delete', { method: 'POST' }).then(() => location.assign('/vms'))">Delete</button>
        </div>`,
      }),
    );
    await page.route('**/delete', (route) => {
      deleted = true;
      return route.fulfill({ status: 200 });
    });
    await page.route('**/vms', (route) =>
      route.fulfill({
        body: listPage('<h2>No virtual machines found</h2>'),
        contentType: 'text/html',
      }),
    );
    await page.goto('/vms/vm-1');

    if (accepted) {
      await confirmVmDeletion(page, 'test-vm');
    } else {
      await expect(confirmVmDeletion(page, 'test-vm')).rejects.toThrow();
    }
    expect(deleted).toBe(accepted);
  });
}

test('waits for a VM that is already deleting instead of deleting it again', async ({ page }) => {
  test.setTimeout(20_000);
  let listLoads = 0;
  const navigation = `<nav aria-label="Primary navigation"><button aria-expanded="true">Services</button>
    <a href="/vms">Virtual Machines</a></nav>`;
  await page.route('**/catalog', (route) =>
    route.fulfill({ body: navigation, contentType: 'text/html' }),
  );
  await page.route('**/vms?*', (route) => {
    listLoads += 1;
    // The VM is present on discovery, then gone while its accepted deletion runs.
    return route.fulfill({
      body: listPage(listLoads === 1 ? vmTable(true) : '<h2>No virtual machines found</h2>'),
      contentType: 'text/html',
    });
  });
  await page.route('**/vms', (route) =>
    route.fulfill({ body: listPage(vmTable(true)), contentType: 'text/html' }),
  );
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1 class="pf-v6-c-title">test-vm</h1>
        <div><span role="term">Status</span><span class="pf-v6-c-label">Deleting</span></div>
        <button disabled onclick="window.deleted = (window.deleted ?? 0) + 1">Delete</button>`,
    }),
  );
  const deletions = () =>
    page.evaluate(() => (window as unknown as Record<string, number>).deleted ?? 0);

  await page.goto('/catalog');
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(true);
  // The details page disables Delete while the VM is Deleting, so cleanup must
  // wait for the absence instead of attempting another deletion.
  expect(await deletions()).toBe(0);
});

test('deletes a VM hidden by persisted project and URL filters', async ({ page }) => {
  test.setTimeout(10_000);
  let deleted = false;
  let unfilteredRequests = 0;
  const navigation = `<nav aria-label="Primary navigation"><button aria-expanded="true">Services</button>
    <a href="/vms?search=hidden">Virtual Machines</a></nav>`;
  await page.route('**/catalog', (route) =>
    route.fulfill({ body: navigation, contentType: 'text/html' }),
  );
  await page.route('**/vms?*', (route) => {
    if (new URL(route.request().url()).searchParams.has('project')) {
      unfilteredRequests += 1;
    }
    return route.fulfill({
      body: listPage(`<div id="vm-list"></div><script>
        const params = new URLSearchParams(location.search);
        const project = params.get('project') ?? localStorage.getItem('osac/project-filter/test-user');
        document.getElementById('vm-list').innerHTML = project || params.has('search')
          ? '<p>No virtual machines match your filters</p>'
          : ${JSON.stringify(vmTable(!deleted))};
      </script>`),
      contentType: 'text/html',
    });
  });
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      body: `<h1 class="pf-v6-c-title">test-vm</h1>
        <button onclick="document.getElementById('confirm').hidden = false">Delete</button>
        <div id="confirm" role="dialog" aria-labelledby="delete-confirm-title" hidden>
          <h2 id="delete-confirm-title">Delete test-vm?</h2>
          <p>This permanently deletes the compute instance. This action cannot be undone.</p>
          <button onclick="fetch('/delete', { method: 'POST' }).then(() => location.assign('/vms?project='))">Delete</button>
        </div>`,
      contentType: 'text/html',
    }),
  );
  await page.route('**/delete', (route) => {
    deleted = true;
    return route.fulfill({ status: 200 });
  });
  await page.goto('/catalog');
  await page.evaluate(() => localStorage.setItem('osac/project-filter/test-user', 'other-project'));
  expect(await deleteVmIfPresent(page, 'test-vm')).toBe(true);
  expect(deleted).toBe(true);
  expect(unfilteredRequests).toBeGreaterThanOrEqual(2);
});

test('retries an interrupted navigation', async ({ page }) => {
  let attempts = 0;
  const goto = page.goto.bind(page);
  page.goto = (async (...args: Parameters<typeof page.goto>) => {
    attempts += 1;
    if (attempts === 1) {
      throw new Error('page.goto: net::ERR_ABORTED; navigation interrupted');
    }
    return goto(...args);
  }) as typeof page.goto;
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage('<h2>No virtual machines found</h2>') }),
  );
  await waitForVmToBeDeleted(page, 'test-vm', 5_000);
  expect(attempts).toBe(2);
});

test('retries a navigation replaced by another navigation', async ({ page }) => {
  let attempts = 0;
  const goto = page.goto.bind(page);
  page.goto = (async (...args: Parameters<typeof page.goto>) => {
    attempts += 1;
    if (attempts === 1) {
      throw new Error('Navigation to "/vms" is interrupted by another navigation to "/callback"');
    }
    return goto(...args);
  }) as typeof page.goto;
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage('<h2>No virtual machines found</h2>') }),
  );
  await waitForVmToBeDeleted(page, 'test-vm', 5_000);
  expect(attempts).toBe(2);
});

test('does not retry other navigation failures', async ({ page }) => {
  page.goto = (() =>
    Promise.reject(new Error('page.goto: net::ERR_NAME_NOT_RESOLVED'))) as typeof page.goto;
  await expect(waitForVmToBeDeleted(page, 'test-vm', 5_000)).rejects.toThrow(
    'ERR_NAME_NOT_RESOLVED',
  );
});

test('recovers from a transient redirect before verifying the list', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms?*', async (route) => {
    requests += 1;
    if (requests === 1) {
      await route.fulfill({
        body: '<script>location.replace("/catalog")</script>',
        contentType: 'text/html',
      });
    } else {
      await route.fulfill({ body: listPage(vmTable(false)), contentType: 'text/html' });
    }
  });
  await page.route('**/catalog', (route) => route.fulfill({ body: '<h1>Catalog</h1>' }));
  await waitForVmToBeDeleted(page, 'test-vm', 12_000);
  expect(requests).toBeGreaterThan(1);
});

test('fails when a redirect persists', async ({ page }) => {
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: '<script>location.replace("/catalog")</script>',
      contentType: 'text/html',
    }),
  );
  await page.route('**/catalog', (route) => route.fulfill({ body: '<h1>Catalog</h1>' }));
  await expect(waitForVmToBeDeleted(page, 'test-vm', 7_000)).rejects.toThrow();
});

test('fails when the list reports an API error', async ({ page }) => {
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage('<h2>An error occurred</h2>') }),
  );
  await expect(waitForVmToBeDeleted(page, 'test-vm', 2_000)).rejects.toThrow('API error');
});

test('does not treat a filtered empty list as deletion', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms?*', (route) => {
    requests += 1;
    return route.fulfill({ body: listPage('<p>No virtual machines match your filters</p>') });
  });
  await expect(waitForVmToBeDeleted(page, 'test-vm', 2_500)).rejects.toThrow(
    'VM list shows no matches',
  );
  expect(requests).toBeGreaterThan(1);
});

test('retries a filtered empty list until the VM is absent', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms?*', (route) =>
    route.fulfill({
      body: listPage(
        ++requests === 1
          ? '<p>No virtual machines match your filters</p>'
          : vmTable(requests === 2),
      ),
    }),
  );
  await waitForVmToBeDeleted(page, 'test-vm', 7_000);
  expect(requests).toBe(3);
});

test('fails when the VM remains in the list', async ({ page }) => {
  await page.route('**/vms?*', (route) => route.fulfill({ body: listPage(vmTable(true)) }));
  await expect(waitForVmToBeDeleted(page, 'test-vm', 2_000)).rejects.toThrow();
});

test('accepts the unfiltered empty state', async ({ page }) => {
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage('<h2>No virtual machines found</h2>') }),
  );
  await waitForVmToBeDeleted(page, 'test-vm', 2_000);
});

test.describe('independent CLI checks', () => {
  let originalCliConfig: string | undefined;
  test.beforeAll(() => {
    originalCliConfig = process.env.OSAC_CLI_CONFIG;
    delete process.env.OSAC_CLI_CONFIG;
    process.env.OSAC_CLI_PATH = fileURLToPath(new URL('./mock-osac.sh', import.meta.url));
  });

  test.afterAll(() => {
    if (originalCliConfig === undefined) {
      delete process.env.OSAC_CLI_CONFIG;
    } else {
      process.env.OSAC_CLI_CONFIG = originalCliConfig;
    }
  });

  test.afterEach(() => {
    delete process.env.OSAC_CLI_TEST_OUTPUT;
    delete process.env.OSAC_CLI_TEST_FAIL;
    delete process.env.OSAC_CLI_TEST_COUNT_FILE;
  });

  test('accepts a successful empty result', async () => {
    const { expectComputeInstanceDeleted } =
      await import('../../../libs/osac-cli/src/compute_instance');
    await expectComputeInstanceDeleted('test-tenant', 'test-vm', 2_000);
  });

  test('fails if the API still returns the VM', async () => {
    process.env.OSAC_CLI_TEST_OUTPUT = '[{}]';
    const { expectComputeInstanceDeleted } =
      await import('../../../libs/osac-cli/src/compute_instance');
    await expect(expectComputeInstanceDeleted('test-tenant', 'test-vm', 1_500)).rejects.toThrow();
  });

  test('waits while the CLI returns a single matching VM object', async () => {
    process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({
      id: 'vm-1',
      metadata: { name: 'test-vm' },
    });
    const { expectComputeInstanceDeleted } =
      await import('../../../libs/osac-cli/src/compute_instance');
    await expect(expectComputeInstanceDeleted('test-tenant', 'test-vm', 1_500)).rejects.toThrow(
      "Wait for compute instance 'test-vm' to be deleted",
    );
  });

  test('fails on CLI errors and malformed responses', async () => {
    const { expectComputeInstanceDeleted } =
      await import('../../../libs/osac-cli/src/compute_instance');
    process.env.OSAC_CLI_TEST_FAIL = '1';
    await expect(expectComputeInstanceDeleted('test-tenant', 'test-vm', 1_500)).rejects.toThrow();
    delete process.env.OSAC_CLI_TEST_FAIL;
    process.env.OSAC_CLI_TEST_OUTPUT = '{}';
    await expect(expectComputeInstanceDeleted('test-tenant', 'test-vm', 1_500)).rejects.toThrow(
      'unexpected compute instance list',
    );
  });

  test('retries a failed CLI read and a different state until the expected state is reported', async () => {
    const dir = await mkdtemp(path.join(tmpdir(), 'osac-cli-state-'));
    const countFile = path.join(dir, 'count');
    process.env.OSAC_CLI_TEST_COUNT_FILE = countFile;
    try {
      const { expectComputeInstanceState } =
        await import('../../../libs/osac-cli/src/compute_instance');
      await expectComputeInstanceState('test-tenant', 'test-vm', 'RUNNING', 10_000);
      expect(await readFile(countFile, 'utf8')).toBe('3');
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test('does not accept persistent CLI failures or an incorrect state', async () => {
    const { expectComputeInstanceState } =
      await import('../../../libs/osac-cli/src/compute_instance');
    process.env.OSAC_CLI_TEST_FAIL = '1';
    await expect(
      expectComputeInstanceState('test-tenant', 'test-vm', 'RUNNING', 1_500),
    ).rejects.toThrow("Wait for CLI to report compute instance 'test-vm' as RUNNING");
    delete process.env.OSAC_CLI_TEST_FAIL;
    process.env.OSAC_CLI_TEST_OUTPUT = '{"status":{"state":"COMPUTE_INSTANCE_STATE_STOPPED"}}';
    await expect(
      expectComputeInstanceState('test-tenant', 'test-vm', 'RUNNING', 1_500),
    ).rejects.toThrow("Wait for CLI to report compute instance 'test-vm' as RUNNING");
    process.env.OSAC_CLI_TEST_OUTPUT = 'not-json';
    await expect(
      expectComputeInstanceState('test-tenant', 'test-vm', 'RUNNING', 1_500),
    ).rejects.toThrow(SyntaxError);
  });
});

test('restores the inherited CLI configuration after the API tests', () => {
  expect(process.env.OSAC_CLI_CONFIG).toBe(inheritedCliConfig);
});
