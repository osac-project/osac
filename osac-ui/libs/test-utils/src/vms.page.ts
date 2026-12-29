import { type Locator, type Page, errors, expect } from '@playwright/test';

import { confirmDetailDeletion, getTableRowByCellText } from './general/row_assertions';
import { openMainPageOption } from './main.page';
import { VmDetailsActionButtons, VmDetailsPage, VmsMainPage } from '../../locators/vms';
import { type CreatedVm, getVmExternalIp } from '../../osac-cli/src/compute_instance';

const vmListUnassignedExternalIp = '—';
const legacyDetailsUnassignedExternalIp = '-';

/** Escape a value before placing it in an exact-match regular expression. */
const escapeRegExp = (value: string): string => value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

/** Build an exact, whitespace-tolerant text matcher. */
const exactText = (value: string): RegExp =>
  new RegExp(`^\\s*${escapeRegExp(value.normalize('NFC'))}\\s*$`);

const getVmDetailsStatus = (page: Page): Locator =>
  page
    .getByRole(...VmDetailsPage.statusTerm)
    .filter({ hasText: exactText('Status') })
    .locator('..')
    .locator(...VmDetailsPage.statusLabel);

export type VmPowerAction = 'start' | 'stop' | 'restart';

type VmPowerActionButton = readonly ['button', { name: string; exact: true }];

const vmPowerActionButton = (action: VmPowerAction): VmPowerActionButton =>
  VmDetailsActionButtons[action] as VmPowerActionButton;

export interface VmResizeTarget {
  name: string;
  vcpus: number;
  memoryGib: number;
}

/** Match the instance-type name and sizing shown in a typeahead option. */
export const instanceTypeOptionName = (target: VmResizeTarget): RegExp =>
  new RegExp(
    `^${escapeRegExp(target.name.normalize('NFC'))}\\s+${target.vcpus} vCPUs\\s+·\\s+${target.memoryGib} GiB(?:\\s+·\\s+.+)?$`,
  );

const getVmRow = (page: Page, name: string): Locator =>
  getTableRowByCellText(
    page.getByRole(...VmsMainPage.vmsTable),
    VmsMainPage.vmRows,
    VmsMainPage.vmNameCell,
    exactText(name),
  );

/** Open the tenant Virtual Machines page and verify its title. */
export const openVmsPage = async (page: Page): Promise<void> => {
  await openMainPageOption(page, 'virtualMachines');
  await expect(page).toHaveURL((url) => url.pathname === '/vms');
  await expect(page.getByRole(...VmsMainPage.pageTitle)).toBeVisible();
};

/** Select the table view so VM rows are available to list and deletion helpers. */
export const selectVmListView = async (page: Page): Promise<void> => {
  const listView = page.locator(...VmsMainPage.listView);
  await expect(listView).toBeVisible();
  if ((await listView.getAttribute('aria-pressed')) !== 'true') {
    await listView.click();
  }
  await expect(listView).toHaveAttribute('aria-pressed', 'true');
};

/** Wait until the tenant VM list reports a loaded table or empty state. */
const waitForVmListReady = async (page: Page): Promise<Locator> => {
  await selectVmListView(page);
  const table = page.getByRole(...VmsMainPage.vmsTable);
  const emptyState = page.getByText(...VmsMainPage.emptyState);
  const filteredEmptyState = page.getByText(...VmsMainPage.filteredEmptyState);
  const noMatchingState = page.getByText(...VmsMainPage.noMatchingState);
  const errorState = page.getByRole(...VmsMainPage.errorState);
  await expect
    .poll(
      async () => {
        if (await errorState.isVisible().catch(() => false)) {
          throw new Error('The tenant VM list reported an API error while loading.');
        }
        if (await table.isVisible().catch(() => false)) {
          return 'table';
        }
        if (await emptyState.isVisible().catch(() => false)) {
          return 'empty';
        }
        if (await filteredEmptyState.isVisible().catch(() => false)) {
          return 'filtered-empty';
        }
        if (await noMatchingState.isVisible().catch(() => false)) {
          return 'no-matching';
        }
        return '';
      },
      { timeout: 15_000, intervals: [250, 500, 1_000] },
    )
    .toBeTruthy();
  return table;
};

/** Return the VM names currently visible in the tenant VM list. */
export const listVmNames = async (page: Page): Promise<string[]> => {
  await selectVmListView(page);
  const table = await waitForVmListReady(page);
  if ((await table.count()) === 0) {
    return [];
  }

  return table
    .locator(...VmsMainPage.vmNameCell)
    .getByRole('link')
    .allTextContents()
    .then((names) => names.map((name) => name.trim()).filter(Boolean));
};

/** Verify that a VM row appears in the tenant VM list. */
export const expectVmToExist = async (
  page: Page,
  name: string,
  timeout = 15_000,
): Promise<Locator> => {
  const row = getVmRow(page, name);
  await expect(row).toHaveCount(1, { timeout });
  return row;
};

/** Verify that a VM row has reached the Running state. */
export const expectVmToBeRunning = async (
  page: Page,
  name: string,
  timeout = 15_000,
): Promise<Locator> => {
  await selectVmListView(page);
  const row = await expectVmToExist(page, name, timeout);
  await expect(row.locator(...VmsMainPage.vmStatusCell)).toHaveText('Running', { timeout });
  return row;
};

/** Wait for the displayed external IP to agree with the CLI or the unassigned placeholder. */
const expectExternalIp = async (
  readDisplayed: () => Promise<string>,
  tenantName: string,
  vm: CreatedVm,
  placeholder: string,
  timeout: number,
): Promise<string | undefined> => {
  let expected = vm.externalIp;
  await expect
    .poll(
      async () => {
        // Either side can show the assignment first. Keep the first verified CLI address.
        expected ??= await getVmExternalIp(tenantName, vm);
        const displayed = await readDisplayed();
        const target = expected ?? placeholder;
        return displayed === target ? null : { displayed, expected: target };
      },
      { timeout, message: `External IP for '${vm.name}' should match the CLI` },
    )
    .toBeNull();
  return expected;
};

/** Compare the VM row with the CLI and return the verified external IP, if assigned. */
export const expectCreatedVmInList = async (
  row: Locator,
  tenantName: string,
  vm: CreatedVm,
  timeout = 60_000,
): Promise<string | undefined> => {
  await expect(row.locator(...VmsMainPage.instanceTypeCell)).toHaveText(vm.instanceType, {
    timeout,
  });
  await expect(row.locator(...VmsMainPage.diskImageCell)).toHaveText(vm.diskImage, { timeout });
  const external = row.locator(...VmsMainPage.externalIpCell);
  await expect(external).toBeVisible({ timeout });
  const readDisplayed = async () => (await external.innerText({ timeout })).trim();
  return expectExternalIp(readDisplayed, tenantName, vm, vmListUnassignedExternalIp, timeout);
};

/** Verify the VM details route and title. */
export const expectVmDetailsPage = async (
  page: Page,
  name: string,
  timeout = 15_000,
): Promise<void> => {
  await expect(page).toHaveURL(/\/vms\/[^/]+$/, { timeout });
  await expect(page.locator(...VmDetailsPage.pageTitle)).toHaveText(exactText(name), { timeout });
};

/** Return the compute instance ID carried by the current VM details URL. */
export const getVmDetailsId = (page: Page): string => {
  const match = /^\/vms\/([^/]+)$/.exec(new URL(page.url()).pathname);
  if (!match?.[1]) {
    throw new Error('The VM details page URL does not carry a compute instance ID.');
  }
  return decodeURIComponent(match[1]);
};

/** Verify that the VM details page reports Running. */
export const expectVmDetailsToBeRunning = async (page: Page, timeout = 15_000): Promise<void> => {
  await expect(getVmDetailsStatus(page).filter({ hasText: exactText('Running') })).toHaveCount(1, {
    timeout,
  });
};

/** Wait for the VM details page to report Running, refreshing the UI between polls. */
export const waitForVmToBeRunning = async (
  page: Page,
  name: string,
  timeout = 180_000,
): Promise<void> => {
  await waitForVmDetailsStatus(page, name, 'Running', timeout);
};

/**
 * Poll the VM details page until it reports the requested lifecycle state, or
 * one of several states, and return the state it reported.
 */
export const waitForVmDetailsStatus = async (
  page: Page,
  name: string,
  status: string | readonly string[],
  timeout = 180_000,
): Promise<string> => {
  const statuses = typeof status === 'string' ? [status] : status;
  return waitForVmDetails(page, name, statuses, timeout, async () => {
    for (const candidate of statuses) {
      const statusLabel = getVmDetailsStatus(page).filter({ hasText: exactText(candidate) });
      if ((await statusLabel.count()) > 0) {
        return candidate;
      }
    }
    return '';
  });
};

/** Trigger a VM power action; the caller verifies the resulting lifecycle state. */
export const runVmPowerAction = async (page: Page, action: VmPowerAction): Promise<void> => {
  await page.getByRole(...vmPowerActionButton(action)).click();
};

const vmPowerActionToastTitles: Record<VmPowerAction, string> = {
  start: 'Start initiated for',
  stop: 'Stop initiated for',
  restart: 'Restart initiated for',
};

/** Verify which power buttons the VM details page enables. */
export const expectVmPowerButtons = async (
  page: Page,
  enabled: Record<VmPowerAction, boolean>,
): Promise<void> => {
  for (const [action, isEnabled] of Object.entries(enabled) as [VmPowerAction, boolean][]) {
    const button = page.getByRole(...vmPowerActionButton(action));
    await (isEnabled ? expect(button).toBeEnabled() : expect(button).toBeDisabled());
  }
};

/** Click a power button on the VM details page and verify the success toast. */
export const runVmPowerActionWithToast = async (
  page: Page,
  name: string,
  action: VmPowerAction,
): Promise<void> => {
  await expectVmDetailsPage(page, name);
  await expect(page.getByRole(...vmPowerActionButton(action))).toBeEnabled();
  await runVmPowerAction(page, action);
  // The alert title carries a screen-reader prefix, so match a substring.
  await expect(page.getByText(`${vmPowerActionToastTitles[action]} ${name}`)).toBeVisible();
};

const detailValue = (page: Page, label: string): Locator =>
  page
    .locator('dt')
    .filter({ hasText: exactText(label) })
    .locator('..')
    .locator('dd');

/** Compare the VM configuration and assigned addresses with the CLI response. */
export const expectCreatedVmDetails = async (
  page: Page,
  tenantName: string,
  vm: CreatedVm,
  timeout = 15_000,
): Promise<void> => {
  const { instanceType, diskImage, internalIp } = vm;
  await expect(detailValue(page, 'Instance type')).toHaveText(instanceType, { timeout });
  await expect(detailValue(page, 'Disk image')).toHaveText(diskImage, { timeout });
  const internal = page.locator(...VmDetailsPage.internalIpCell);
  await expect(internal).toBeVisible({ timeout });
  await expect(internal).toHaveText(internalIp, { timeout });
  const external = detailValue(page, 'External IP');
  await expect(external).toBeVisible({ timeout });
  const value = external.locator(...VmDetailsPage.externalIpValue);
  // Older deployments lack the ID and either omit the value or show a dash when unassigned.
  // Remove the legacy selector and dash handling once all tested deployments ship external-ip-value.
  const legacyUi = (await value.count()) === 0;
  const visibleValue = (
    legacyUi ? external.locator(...VmDetailsPage.legacyExternalIpValue) : value
  ).filter({ visible: true });
  const readDisplayed = async () => {
    const text = (await visibleValue.allInnerTexts()).join(' ').trim();
    return legacyUi && text === legacyDetailsUnassignedExternalIp ? '' : text;
  };
  await expectExternalIp(readDisplayed, tenantName, vm, '', timeout);
};

/** Verify the instance type and the sizing values shown on the VM details page. */
export const getVmConfiguration = async (page: Page): Promise<VmResizeTarget> => ({
  name: (await detailValue(page, 'Instance type').textContent())?.trim() ?? '',
  vcpus: Number((await detailValue(page, 'vCPUs').textContent())?.trim()),
  memoryGib: Number(
    (await detailValue(page, 'Memory').textContent())?.trim().replace(/\s+GiB$/, ''),
  ),
});

/** Verify the instance type and the sizing values shown on the VM details page. */
export const expectVmConfiguration = async (
  page: Page,
  instanceType: VmResizeTarget,
): Promise<void> => {
  await expect
    .poll(
      async () => {
        return getVmConfiguration(page);
      },
      {
        message: `Wait for VM sizing to show ${instanceType.name} (${instanceType.vcpus} vCPUs, ${instanceType.memoryGib} GiB)`,
        timeout: 60_000,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toMatchObject({
      name: expect.stringContaining(instanceType.name),
      vcpus: instanceType.vcpus,
      memoryGib: instanceType.memoryGib,
    });
};

/** Verify a condition row rendered in the VM details Conditions table. */
export const expectVmConditionStatus = async (
  page: Page,
  conditionType: string,
  status: string,
): Promise<void> => {
  const table = page.getByRole(...VmDetailsPage.conditionsTable);
  const row = table.locator('tbody tr').filter({ hasText: conditionType });
  await expect(row).toHaveCount(1);
  await expect(row.locator('td[data-label="Status"]')).toHaveText(exactText(status));
};

/** Poll the VM details page until a condition reaches the requested status. */
export const waitForVmConditionStatus = async (
  page: Page,
  name: string,
  conditionType: string,
  status: string,
  timeout = 60_000,
): Promise<void> => {
  await waitForVmDetails(page, name, status, timeout, async () => {
    await expectVmConditionStatus(page, conditionType, status);
    return status;
  });
};

const waitForVmDetails = async (
  page: Page,
  name: string,
  status: string | readonly string[],
  timeout: number,
  assertion: () => Promise<string>,
): Promise<string> => {
  const statuses = typeof status === 'string' ? [status] : status;
  let reported = '';
  await expect
    .poll(
      async () => {
        try {
          if (/\/vms\/[^/]+$/.test(new URL(page.url()).pathname)) {
            await page.reload();
          } else {
            await openVmsPage(page);
            await openVmDetailsPage(page, name);
          }
          await expectVmDetailsPage(page, name);
          reported = await assertion();
        } catch {
          reported = '';
        }
        return statuses.includes(reported);
      },
      {
        message: `Wait for VM '${name}' to report ${statuses.join(' or ')}`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toBe(true);
  return reported;
};

const instanceTypeEditButton = (page: Page): Locator =>
  page.getByRole(...VmDetailsPage.instanceTypeEditButton);

/** Verify GPU resize choices without changing the VM. */
export const expectGpuResizeOptions = async (
  page: Page,
  compatible: readonly (VmResizeTarget & { gpu: { count: number; resourceName: string } })[],
  incompatibleNames: readonly string[],
): Promise<void> => {
  const selectorListResponse = page.waitForResponse(
    (response) =>
      response.request().method() === 'POST' &&
      new URL(response.url()).pathname.endsWith('/osac.public.v1.InstanceTypes/List'),
  );
  await instanceTypeEditButton(page).click({ timeout: 15_000 });
  const dialog = page.getByRole('dialog', { name: 'Edit instance type' });
  await expect(dialog).toContainText('GPU configuration cannot change during resize');
  const listResponse = await selectorListResponse;
  expect(
    listResponse.ok(),
    `Instance type selector list request failed (HTTP ${listResponse.status()}).`,
  ).toBeTruthy();
  const listBody = (await listResponse.json()) as {
    items?: { metadata?: { name?: string } }[];
  };
  const fetchedNames = (listBody.items ?? []).map((item) => item.metadata?.name);
  for (const name of [...compatible.map(({ name }) => name), ...incompatibleNames]) {
    expect(
      fetchedNames,
      `Instance type '${name}' was not returned by the selector list request; its absence from the menu would not prove GPU filtering.`,
    ).toContain(name);
  }
  await dialog.getByRole('combobox').click();
  for (const type of compatible) {
    const option = page
      .getByRole('option')
      .filter({ has: page.getByText(type.name, { exact: true }) });
    await expect(option).toBeVisible();
    const gpuLabel = type.gpu.count === 1 ? 'GPU' : 'GPUs';
    const sizing = `${type.vcpus} vCPUs · ${type.memoryGib} GiB · ${type.gpu.count} ${gpuLabel} (${type.gpu.resourceName})`;
    await expect(option).toHaveText(
      new RegExp(`^\\s*${escapeRegExp(type.name)}\\s*${escapeRegExp(sizing)}\\s*$`),
    );
  }
  for (const name of incompatibleNames) {
    await expect(page.getByRole('option').filter({ hasText: name })).toHaveCount(0);
  }
  await dialog.getByRole('combobox').press('Escape');
  if (await dialog.isVisible()) {
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  }
  await expect(dialog).toHaveCount(0);
};

/** Change the VM instance type through the details-page modal. */
export const resizeVmInstanceType = async (page: Page, target: VmResizeTarget): Promise<void> => {
  await instanceTypeEditButton(page).click({ timeout: 15_000 });
  const dialog = page.getByRole('dialog', { name: 'Edit instance type' });
  await expect(dialog).toBeVisible();

  await dialog.getByRole('combobox').click();
  // PatternFly renders the open typeahead menu in a portal outside the dialog.
  // Keep the dialog scope for the form controls, but locate the option globally.
  const option = page.getByRole('option', { name: instanceTypeOptionName(target) });
  await expect(option).toBeVisible();
  await option.click();
  await dialog.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(dialog).toHaveCount(0);
  await page.reload();
  await expect(instanceTypeEditButton(page)).toBeVisible();
};

/** Open a VM details page from its exact row link. */
export const openVmDetailsPage = async (page: Page, name: string): Promise<void> => {
  await selectVmListView(page);
  const row = await expectVmToExist(page, name);
  await row
    .locator(...VmsMainPage.vmNameCell)
    .getByRole('link', { name, exact: true })
    .click();
  await expectVmDetailsPage(page, name);
};

/** Delete a VM from its details page and wait for navigation to the list. */
export const deleteVm = async (page: Page, name: string): Promise<void> => {
  await openVmDeleteDialog(page, name);
  await confirmVmDeletion(page, name);
};

/** Open the VM deletion dialog from the details page and wait for it to render. */
export const openVmDeleteDialog = async (page: Page, name: string): Promise<void> => {
  await expectVmDetailsPage(page, name);
  const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
  // Cleanup can run while the dialog is already open. Clicking the details-page
  // Delete button again would resolve to the dialog's confirm action, because
  // PatternFly hides the page behind the modal from the accessibility tree, so
  // the state is checked first to keep this idempotent.
  if (!(await deleteDialog.isVisible().catch(() => false))) {
    await page.getByRole(...VmDetailsPage.deleteButton).click();
  }
  await expect(deleteDialog).toBeVisible();
};

/** Confirm the open deletion dialog and wait for navigation back to the VM list. */
export const confirmVmDeletion = async (page: Page, name: string): Promise<void> => {
  const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
  await confirmDetailDeletion(
    deleteDialog,
    deleteDialog.locator(...VmDetailsPage.deleteTitle),
    deleteDialog.getByText(...VmDetailsPage.deleteWarning),
    deleteDialog.getByRole(...VmDetailsPage.deleteButton),
    name,
  );
  await expect(page).toHaveURL((url) => url.pathname === '/vms');
  await expect(page.getByRole(...VmsMainPage.pageTitle)).toBeVisible();
};

/** Report whether the VM details page currently shows the Deleting state. */
export const isVmDeleting = async (page: Page): Promise<boolean> =>
  (await getVmDetailsStatus(page)
    .filter({ hasText: exactText('Deleting') })
    .count()) > 0;

/**
 * Delete the VM unless its deletion is already in progress. The details page
 * disables Delete while the VM is Deleting, so clicking it would wait for the
 * button to become enabled until the test times out.
 */
const deleteVmUnlessDeleting = async (page: Page, name: string): Promise<void> => {
  await expectVmDetailsPage(page, name);
  if (!(await isVmDeleting(page))) {
    await deleteVm(page, name);
  }
};

/** Delete a VM when it exists and wait until the tenant list no longer returns it. */
export const deleteVmIfPresent = async (page: Page, name: string): Promise<boolean> => {
  if (/\/vms\/[^/]+$/.test(new URL(page.url()).pathname)) {
    await deleteVmUnlessDeleting(page, name);
  } else {
    // Clear URL filters and override any persisted project selection before discovery.
    await page.goto('/vms?project=', { waitUntil: 'domcontentloaded' });
    await expect(page).toHaveURL((url) => url.pathname === '/vms');
    await expect(page.getByRole(...VmsMainPage.pageTitle)).toBeVisible();
    const names = await listVmNames(page);
    if (!names.includes(name)) {
      await waitForVmToBeDeleted(page, name);
      return false;
    }
    await openVmDetailsPage(page, name);
    await deleteVmUnlessDeleting(page, name);
  }
  await waitForVmToBeDeleted(page, name);
  return true;
};

/** Poll the tenant VM list until a deleted VM is no longer returned. */
export const waitForVmToBeDeleted = async (
  page: Page,
  name: string,
  timeout = 180_000,
): Promise<void> => {
  let reportedRedirect = false;
  await expect
    .poll(
      async () => {
        // Explicitly clear the persisted project filter as well as URL filters.
        try {
          await page.goto('/vms?project=', { waitUntil: 'domcontentloaded' });
        } catch (error) {
          if (
            error instanceof Error &&
            (error.message.includes('net::ERR_ABORTED') ||
              /Navigation to .* is interrupted by another navigation/.test(error.message))
          ) {
            return 'VM list navigation interrupted';
          }
          throw error;
        }
        try {
          await page
            .getByRole(...VmsMainPage.pageTitle)
            .waitFor({ state: 'visible', timeout: 5_000 });
        } catch (error) {
          if (!(error instanceof errors.TimeoutError)) {
            throw error;
          }
          const path = new URL(page.url()).pathname;
          if (path !== '/vms' && !reportedRedirect) {
            process.stderr.write('[vm-delete] VM list navigation was interrupted; retrying.\n');
            reportedRedirect = true;
          }
          return 'VM list not ready';
        }
        if (new URL(page.url()).pathname !== '/vms') {
          return 'VM list navigation interrupted';
        }
        if (await page.getByRole(...VmsMainPage.errorState).isVisible()) {
          throw new Error('The tenant VM list reported an API error while loading.');
        }
        const listView = page.locator(...VmsMainPage.listView);
        if (!(await listView.isVisible())) {
          return 'VM list controls not ready';
        }
        if ((await listView.getAttribute('aria-pressed')) !== 'true') {
          await listView.click();
        }
        if ((await listView.getAttribute('aria-pressed')) !== 'true') {
          return 'VM list not selected';
        }

        const table = page.getByRole(...VmsMainPage.vmsTable);
        const emptyState = page.getByText(...VmsMainPage.emptyState);
        const filteredState = page.getByText(...VmsMainPage.noMatchingState);
        const errorState = page.getByRole(...VmsMainPage.errorState);
        try {
          await table
            .or(emptyState)
            .or(filteredState)
            .or(errorState)
            .filter({ visible: true })
            .first()
            .waitFor({ state: 'visible', timeout: Math.min(timeout, 15_000) });
        } catch (error) {
          if (!(error instanceof errors.TimeoutError)) {
            throw error;
          }
          return 'VM list still loading';
        }
        if (await errorState.isVisible()) {
          throw new Error('The tenant VM list reported an API error while loading.');
        }
        if (await filteredState.isVisible()) {
          return 'VM list shows no matches; retrying';
        }
        if (await table.isVisible()) {
          const rowCount = await getVmRow(page, name).count();
          if (!(await table.isVisible())) {
            return 'VM list still loading';
          }
          return rowCount === 0 ? 'absent' : 'VM still present';
        }
        if (await emptyState.isVisible()) {
          return 'absent';
        }
        return 'VM list still loading';
      },
      {
        message: `Wait for VM '${name}' to disappear from the tenant VM list`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toBe('absent');
};
