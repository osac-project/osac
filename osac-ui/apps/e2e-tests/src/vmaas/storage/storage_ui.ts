import { type Page, expect } from '@playwright/test';

import type { VolumeRecord } from './storage_vm_ownership';
import { VmCreatePage, VmDetailsPage, VmStorageSection } from '../../../../../libs/locators/vms';

/**
 * Page helpers for the read-only Storage section of the VM details page,
 * for the wizard's guest-OS card, and for the delete dialog's attached-disk
 * warning. One helper per user-visible behavior, each asserting its own
 * outcome, so the spec reads like the manual test case.
 */

/**
 * The Storage section heading counts the registered disks (`Storage (N)`),
 * so it cannot be a static locator tuple. The section that owns the volumes
 * table is the heading's grandparent, which is how the pager and the absent
 * add/edit controls are scoped to this section and no other.
 */
const storageSection = (page: Page, diskCount: number) => {
  const heading = page.getByRole('heading', { name: `Storage (${diskCount})` });
  return { heading, section: heading.locator('..').locator('..') };
};

/** The card text that identifies the Linux family among the guest-OS cards. */
const linuxGuestOsText = 'Linux-based guest operating systems';

/** Select the Linux guest-OS card on the wizard's disk-image step. */
export const selectLinuxGuestOs = async (page: Page): Promise<void> => {
  // PatternFly renders each guest-OS family as a radio card inside the
  // radiogroup; the card, not the radio input, is the accessible click target.
  const linuxCard = page
    .getByRole(...VmCreatePage.guestOsRadiogroup)
    .locator(...VmCreatePage.guestOsCard)
    .filter({ hasText: linuxGuestOsText });
  await linuxCard.locator(...VmCreatePage.guestOsCardLabel).click();
  await expect(linuxCard.getByText(...VmCreatePage.guestOsSelectedBadge)).toBeVisible();
};

/** A registered volume as the UI must show it: name, size, tier, boot flag. */
export interface RegisteredVolumeRow {
  entry: { diskKey?: string; volumeId?: string };
  volume: VolumeRecord;
  sizeGib: string;
  storageTier: string;
}

/**
 * Assert one page of the volumes table against the API records: exactly the
 * given rows, each showing its volume name, `sizeGib` GiB, its storage tier,
 * and a Boot disk label only on the boot row.
 */
const expectVolumeRows = async (page: Page, volumes: RegisteredVolumeRow[]): Promise<void> => {
  const table = page.getByRole(...VmStorageSection.volumesGrid);
  // One header row plus exactly one row per registered volume, no more.
  await expect(table.getByRole('row')).toHaveCount(volumes.length + 1);
  // Each row must show its volume's name, size and tier; the Boot label is
  // reserved for the boot disk's row.
  for (const { entry, volume, sizeGib, storageTier } of volumes) {
    const row = table.getByRole('row').filter({
      has: page.getByText(volume.metadata?.name || entry.volumeId || '', { exact: true }),
    });
    await expect(row).toHaveCount(1);
    await expect(row.getByText(`${sizeGib} GiB`, { exact: true })).toBeVisible();
    await expect(row.getByText(storageTier, { exact: true })).toBeVisible();
    await expect(row.getByText(...VmStorageSection.bootDiskLabel)).toHaveCount(
      entry.diskKey === 'boot' ? 1 : 0,
    );
  }
};

/**
 * Assert the whole Storage section for the registered volumes:
 *
 * - the heading counts every disk,
 * - the table matches the API records page by page (five rows per page, so
 *   six disks paginate and five do not — TC-UI-04),
 * - no Actions column and no add/edit/copy controls (TC-UI-02 read-only),
 * - the pager steps through every disk exactly once when present.
 */
export const expectStorageSection = async (
  page: Page,
  volumes: RegisteredVolumeRow[],
): Promise<void> => {
  const { heading, section } = storageSection(page, volumes.length);
  await expect(heading).toBeVisible();
  await expectVolumeRows(page, volumes.slice(0, 5));
  await expect(page.getByRole(...VmStorageSection.actionsColumn)).toHaveCount(0);
  await expect(section.getByRole(...VmStorageSection.editControls)).toHaveCount(0);
  const pagination = section.locator(...VmStorageSection.pagination);
  if (volumes.length > 5) {
    await expect(pagination).toBeVisible();
    await pagination.getByRole(...VmStorageSection.nextPage).click();
    await expectVolumeRows(page, volumes.slice(5));
    await pagination.getByRole(...VmStorageSection.previousPage).click();
    await expectVolumeRows(page, volumes.slice(0, 5));
  } else {
    await expect(pagination).toHaveCount(0);
  }
  // The conditions table below the disks proves the details page itself is
  // intact; a broken section must fail here, not in a later test.
  await expect(page.getByRole(...VmStorageSection.conditionsGrid)).toBeVisible();
};

/**
 * Assert the Storage section of a VM whose boot-disk registration is held
 * (TC-UI-03): `Storage (0)`, the `Volume registration pending` empty state
 * instead of the volumes table, and a PROVISIONED condition row whose status
 * is False with the pending reason. The spec checks the same state through
 * the public API first; this helper proves what the details page renders.
 */
export const expectRegistrationPendingStorage = async (page: Page): Promise<void> => {
  const { heading, section } = storageSection(page, 0);
  await expect(heading).toBeVisible();
  await expect(section.getByRole(...VmStorageSection.registrationPendingHeading)).toBeVisible();
  await expect(section.getByRole(...VmStorageSection.volumesGrid)).toHaveCount(0);
  // The conditions grid below the disks stays available and must carry the
  // pending condition the API oracle already verified.
  const conditions = section.getByRole(...VmStorageSection.conditionsGrid);
  await expect(conditions).toBeVisible();
  // filter({ has }) resolves the inner locator relative to each candidate
  // row, so it must stay a single-step, page-rooted text locator — a
  // grid-scoped locator here would look for a grid inside every row and
  // match nothing (expectVolumeRows uses the same page-rooted pattern).
  const provisionedRow = conditions
    .getByRole('row')
    .filter({ has: page.getByText(...VmStorageSection.conditionTypeProvisioned) });
  await expect(provisionedRow).toHaveCount(1);
  await expect(provisionedRow.getByText(...VmStorageSection.conditionStatusFalse)).toBeVisible();
  await expect(provisionedRow.locator(...VmStorageSection.conditionReasonCell)).toHaveText(
    'VolumeRegistrationPending',
  );
};

/**
 * Assert the pending empty state is gone once a disk registers: with the
 * volumes table on the page, the `Volume registration pending` heading must
 * no longer render anywhere.
 */
export const expectRegistrationPendingGone = async (page: Page): Promise<void> => {
  await expect(page.getByRole(...VmStorageSection.registrationPendingHeading)).toHaveCount(0);
};

/**
 * Open the Storage help dialog and assert it explains the read-only disk
 * lifecycle (TC-UI-02). The dialog is left open; the caller closes it.
 */
export const openStorageHelp = async (page: Page): Promise<void> => {
  await page.getByRole(...VmStorageSection.helpButton).click();
  const help = page.getByRole(...VmStorageSection.helpDialog);
  await expect(help).toContainText('Disks come from virtual machine create');
  await expect(help).toContainText('You cannot add disks on this page after create');
  await expect(help).toContainText('Attached disks are deleted with the virtual machine');
};

/**
 * Assert the open delete dialog's warning states exactly `diskCount`
 * attached disks as a count (TC-UI-04, TC-UI-06): the number must follow
 * the VM's registered volumes, never a hardcoded disk list. With zero
 * registered volumes the dialog carries no disk-count sentence at all —
 * only the compute-instance warning (the zero-volume TC-UI-06 variant).
 */
export const expectDeleteWarning = async (page: Page, diskCount: number): Promise<void> => {
  const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
  const warning = deleteDialog.getByText(...VmDetailsPage.deleteWarning);
  // The matcher tuple accepts both sentence variants, so pin the exact text:
  // for zero volumes the disk-count sentence must be absent, not merely
  // uncounted.
  if (diskCount === 0) {
    await expect(warning).toHaveText(
      'This permanently deletes the compute instance. This action cannot be undone.',
    );
    return;
  }
  await expect(warning).toHaveText(
    `This also permanently deletes ${diskCount} attached disks. This action cannot be undone.`,
  );
};

/**
 * Cancel the open delete dialog and wait for it to close, leaving the VM
 * and its storage untouched for the assertions that follow.
 */
export const cancelVmDeletion = async (page: Page): Promise<void> => {
  const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
  await deleteDialog.getByRole(...VmDetailsPage.deleteCancel).click();
  await expect(deleteDialog).toBeHidden();
};

/** Close the Storage help dialog with Escape, if it is open. */
export const closeStorageHelp = async (page: Page): Promise<void> => {
  const help = page.getByRole(...VmStorageSection.helpDialog);
  await page.keyboard.press('Escape');
  await expect(help).toBeHidden();
};
