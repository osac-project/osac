/**
 * The TC-UI-05 isolation matrix.
 *
 * One direction of the matrix checks that a tenant's session is denied
 * everything belonging to another tenant while its own storage keeps
 * working. Denials are verified at three layers — the UI list, the details
 * page, and direct API calls — plus a passive layer that scans every
 * VM/Volume response body the session received for foreign identifiers; a
 * body that cannot be read counts as a leak, never a pass. Each layer is a
 * reported step so the report says who was looking and what was denied.
 *
 * Consumed once per direction by storage.vm.spec.ts; the passive leak watch
 * is pinned by helper-tests/storage-isolation.helper.spec.ts.
 */

/**
 * The TC-UI-05 isolation matrix.
 *
 * One direction of the matrix checks that a tenant's session is denied
 * everything belonging to another tenant while its own storage keeps
 * working. Denials are verified at three layers — the UI list, the details
 * page, and direct API calls — plus a passive layer that scans every
 * VM/Volume response body the session received for foreign identifiers; a
 * body that cannot be read counts as a leak, never a pass. Each layer is a
 * reported step so the report says who was looking and what was denied.
 *
 * Consumed once per direction by storage.vm.spec.ts; the passive leak watch
 * is pinned by helper-tests/storage-isolation.helper.spec.ts.
 */

import { type Page, type Response, expect } from '@playwright/test';

import { assertStorageAccessDenied } from './storage_denial';
import { type RegisteredStorage } from './storage_vm_flow';
import { computeApi, readVolume, volumeApi } from './storage_vm_ownership';
import { VmStorageSection, VmsMainPage } from '../../../../../libs/locators/vms';
import { connectRequest } from '../../../../../libs/test-utils/src/general/connect';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import { expectVmDetailsPage, openVmsPage } from '../../../../../libs/test-utils/src/vms.page';

/** Handle over the passive response capture for one isolation direction. */
export interface ForeignIdWatch {
  /**
   * Await every captured body and throw when one mentioned a foreign
   * identifier or could not be read. Call after `stop()` so the verdict is
   * final.
   */
  assertNoLeaks(): Promise<void>;
  /** Remove the response listener; capture must stop before the verdict. */
  stop(): void;
}

// Only the tenant-facing VM/Volume endpoints carry storage data; other
// responses are out of scope for the passive leak scan.
const watchedPaths = [
  `${computeApi}/Get`,
  `${computeApi}/List`,
  `${volumeApi}/Get`,
  `${volumeApi}/List`,
];

/**
 * Watch every successful VM/Volume response the session receives and record
 * whether its body mentions any of `forbidden`. A body that cannot be read
 * counts as a leak rather than a pass: an unreadable response must never be
 * reported as verified-clean.
 */
export const watchForForeignIds = (viewer: Page, forbidden: string[]): ForeignIdWatch => {
  const captured: Promise<boolean>[] = [];
  const captureResponse = (response: Response) => {
    const pathname = new URL(response.url()).pathname;
    if (response.ok() && watchedPaths.includes(pathname)) {
      captured.push(
        response.text().then(
          (body) => forbidden.some((identifier) => body.includes(identifier)),
          () => true,
        ),
      );
    }
  };
  viewer.on('response', captureResponse);
  return {
    // Passive-layer verdict: every captured body is final; one that could
    // not be read counted as a leak, and any foreign identifier fails.
    assertNoLeaks: async () => {
      if ((await Promise.all(captured)).some(Boolean)) {
        throw new Error(
          "A tenant response could not be inspected or exposed another tenant's data.",
        );
      }
    },
    // Every promise in `captured` was created when its response arrived, so
    // removing the listener only stops new captures, never an in-flight read.
    stop: () => viewer.off('response', captureResponse),
  };
};

/**
 * One direction of the isolation matrix: `viewer` is the session of `own`'s
 * tenant and must be denied everything belonging to `foreign`, while its own
 * storage keeps working. `label` names the looking tenant ('Second tenant' /
 * 'First tenant') so each layer's step reads like the manual test case.
 */
export const verifyIsolation = async (
  viewer: Page,
  own: RegisteredStorage,
  foreign: RegisteredStorage,
  flow: string,
  label: string,
): Promise<void> => {
  const forbidden = [foreign.vmId, foreign.vmName, ...foreign.volumeIds];
  const watch = watchForForeignIds(viewer, forbidden);
  try {
    // Layer 1 — UI list: filtering by the foreign VM's name finds nothing.
    await testStep(flow, `${label}: the UI list finds nothing for the foreign name`, async () => {
      await openVmsPage(viewer);
      await viewer.getByRole(...VmsMainPage.nameFilter).fill(foreign.vmName);
      await expect(viewer.getByText(...VmsMainPage.noMatchingState)).toBeVisible();
    });

    // Layer 2 — details page: opening the foreign VM by its ID must be
    // denied by the API with a Connect error whose body carries no foreign
    // data, and the page must render neither the foreign name nor a
    // volumes table. The response is awaited explicitly so its body can be
    // checked, not just the rendered page.
    await testStep(
      flow,
      `${label}: the foreign details page is denied without foreign data`,
      async () => {
        const vmResponse = viewer.waitForResponse(
          (response) => {
            if (
              new URL(response.url()).pathname !== `${computeApi}/Get` ||
              response.request().method() !== 'POST'
            ) {
              return false;
            }
            const requestBody = response.request().postDataJSON() as { id?: string } | null;
            return requestBody?.id === foreign.vmId;
          },
          { timeout: 30_000 },
        );
        await viewer.goto(`/vms/${encodeURIComponent(foreign.vmId)}`);
        const deniedVm = await vmResponse;
        assertStorageAccessDenied(
          deniedVm.status(),
          await deniedVm.text(),
          foreign.vmId,
          forbidden,
        );
        await expect(viewer.getByRole('heading', { name: foreign.vmName })).toHaveCount(0);
        await expect(viewer.getByRole(...VmStorageSection.volumesGrid)).toHaveCount(0);
      },
    );

    // Layer 3 — direct API: Volume Get for the foreign boot volume must be
    // denied the same way, requested through the page's session so cookies
    // and origin match a real client.
    await testStep(flow, `${label}: the foreign Volume Get is denied`, async () => {
      const volumeDenial = await connectRequest(
        viewer,
        `${volumeApi}/Get`,
        {
          id: foreign.volumeIds[0],
        },
        30_000,
      );
      assertStorageAccessDenied(volumeDenial.status, volumeDenial.body, foreign.volumeIds[0], [
        ...forbidden,
        foreign.volumeIds[0],
      ]);
    });

    // Layer 4 — positive control: the same tenant must still read its own
    // Volume and see its own VM details page with its volumes table, proving
    // the denials did not break the tenant's own access.
    await testStep(flow, `${label}: the tenant's own storage still works`, async () => {
      await readVolume(viewer, own.volumeIds[0]);
      await viewer.goto(`/vms/${encodeURIComponent(own.vmId)}`);
      await expectVmDetailsPage(viewer, own.vmName);
      await expect(viewer.getByRole(...VmStorageSection.volumesGrid)).toBeVisible();
    });
  } finally {
    // The listener must go away even when a layer fails, and before the
    // verdict is awaited: every captured body was recorded before this.
    watch.stop();
  }
  // Layer 5 — passive verdict: no response the session received may have
  // mentioned a foreign identifier, and every body had to be readable.
  await testStep(flow, `${label}: no response mentioned a foreign identifier`, () =>
    watch.assertNoLeaks(),
  );
};
