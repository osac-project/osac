/**
 * Hermetic regression tests for the registration-pending Storage section
 * helper (src/vmaas/storage/storage_ui.ts), against mock pages that mirror
 * the real DOM the deployed UI renders for a held VM: the counted
 * `Storage (0)` heading, the `Volume registration pending` empty state
 * instead of the volumes table, and the conditions grid with its
 * PROVISIONED / False / VolumeRegistrationPending row
 * (ResourceConditionsTable renders the type via humanizeConditionType —
 * 'PROVISIONED' for the decoded enum value — the status via
 * formatConditionStatusForDisplay — 'False' — and the raw reason via
 * displayValue).
 *
 * These tests pin the row-filter mechanics: Playwright's filter({ has })
 * resolves the inner locator relative to each candidate row, so the inner
 * locator must be single-step (page-rooted text), never grid-scoped. The
 * negative cases prove wrong reason, wrong status and duplicate matching
 * rows are all rejected, and that the same text outside the conditions rows
 * does not affect the assertion.
 */

import { expect, test } from '@playwright/test';

import {
  expectRegistrationPendingGone,
  expectRegistrationPendingStorage,
} from '../src/vmaas/storage/storage_ui';

/** One conditions row with the given cells, mirroring ResourceConditionsTable. */
const conditionRow = (cells: Record<string, string>): string => `
  <tr>
    <td data-label="Type">${cells.type}</td>
    <td data-label="Status">${cells.status}</td>
    <td data-label="Reason">${cells.reason}</td>
    <td data-label="Message">${cells.message}</td>
    <td data-label="Last transition">${cells.timestamp}</td>
  </tr>`;

const targetRow = conditionRow({
  type: 'PROVISIONED',
  status: 'False',
  reason: 'VolumeRegistrationPending',
  message: 'Volume registration pending: 0 of 1 disks registered; retrying.',
  timestamp: 'Dec 30, 2026, 01:08',
});

/**
 * The pending Storage section exactly as VmStorageSection renders it: a
 * Stack whose first item is the counted heading (with the help popover
 * button that makes the accessible name longer than the count), then the
 * empty state, then the Conditions heading and the conditions grid. Extra
 * rows and stray text are appended by the callers.
 */
const pendingSection = (rowsHtml: string, strayHtml = ''): string => `
  <main>
    <div>
      <div>
        <h2>Storage (0) <button aria-label="Storage help"></button></h2>
      </div>
      <div>
        <div>
          <h3>Volume registration pending</h3>
          <p>The virtual machine's disks are waiting to register.</p>
        </div>
      </div>
      <hr>
      <div><h3>Conditions</h3></div>
      <div>
        <table role="grid" aria-label="Virtual machine conditions">
          <thead>
            <tr>
              <th>Type</th><th>Status</th><th>Reason</th><th>Message</th><th>Last transition</th>
            </tr>
          </thead>
          <tbody>${rowsHtml}</tbody>
        </table>
      </div>
      ${strayHtml}
    </div>
  </main>`;

test('accepts the realistic registration-pending section', async ({ page }) => {
  await page.setContent(pendingSection(targetRow));
  await expect(expectRegistrationPendingStorage(page)).resolves.toBeUndefined();
});

test('rejects a wrong reason in the PROVISIONED row', async ({ page }) => {
  await page.setContent(
    pendingSection(
      conditionRow({
        type: 'PROVISIONED',
        status: 'False',
        reason: 'VolumeRegistrationFailed',
        message: 'Volume registration failed.',
        timestamp: 'Dec 30, 2026, 01:08',
      }),
    ),
  );
  await expect(expectRegistrationPendingStorage(page)).rejects.toThrow();
});

test('rejects a wrong status in the PROVISIONED row', async ({ page }) => {
  await page.setContent(
    pendingSection(
      conditionRow({
        type: 'PROVISIONED',
        status: 'Unknown',
        reason: 'VolumeRegistrationPending',
        message: 'Volume registration pending.',
        timestamp: 'Dec 30, 2026, 01:08',
      }),
    ),
  );
  await expect(expectRegistrationPendingStorage(page)).rejects.toThrow();
});

test('rejects a second row that also matches the type text', async ({ page }) => {
  // Two PROVISIONED rows must fail the exactly-one expectation; the reason
  // assertions must apply to one known row, not an ambiguous set.
  await page.setContent(pendingSection(targetRow + targetRow));
  await expect(expectRegistrationPendingStorage(page)).rejects.toThrow();
});

test('ignores the same text outside the conditions rows', async ({ page }) => {
  // A stray PROVISIONED text elsewhere in the section must not affect the
  // row filter: only the conditions row counts.
  await page.setContent(pendingSection(targetRow, '<div><span>PROVISIONED</span></div>'));
  await expect(expectRegistrationPendingStorage(page)).resolves.toBeUndefined();
});

test('rejects when the pending empty state is missing', async ({ page }) => {
  await page.setContent(
    pendingSection(targetRow).replace('Volume registration pending', 'Some other state'),
  );
  await expect(expectRegistrationPendingStorage(page)).rejects.toThrow();
});

test('expectRegistrationPendingGone accepts a section without the pending heading', async ({
  page,
}) => {
  await page.setContent(
    pendingSection(targetRow).replace('Volume registration pending', 'No volumes registered.'),
  );
  await expect(expectRegistrationPendingGone(page)).resolves.toBeUndefined();
});

test('expectRegistrationPendingGone rejects while the pending heading remains', async ({
  page,
}) => {
  await page.setContent(pendingSection(targetRow));
  await expect(expectRegistrationPendingGone(page)).rejects.toThrow();
});
