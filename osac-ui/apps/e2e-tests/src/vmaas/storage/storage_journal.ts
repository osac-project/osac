/**
 * Run-scoped journals for the storage suite.
 *
 * Every journal lives under OSAC_STORAGE_E2E_RUN_DIR (created per run by the
 * Playwright configuration) so runs cannot see each other's records. Writes
 * go to a unique pending file and are renamed into place, so an interrupted
 * write can never truncate a journal; the `wx` flag keeps two writers from
 * ever sharing a file. This deliberately does not reuse the shared
 * `createJsonRunStateStore`: journals must honor the run-dir override so
 * they survive container removal (the base defaults to the mounted
 * credentials directory), the first write must refuse an existing file so a
 * reused run dir surfaces instead of being silently overwritten, and writes
 * stay asynchronous so they never block Playwright's event loop mid-action.
 *
 * Consumed by storage_vm_ownership, storage_tenant_fixture and
 * storage_prerequisites; the write guarantees are exercised by
 * helper-tests/storage-vm-cleanup.helper.spec.ts and
 * helper-tests/storage-prerequisites.helper.spec.ts.
 */

import { randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

export const journalPath = (fileName: string): string =>
  path.join(process.env.OSAC_STORAGE_E2E_RUN_DIR ?? tmpdir(), fileName);

/**
 * Atomically replace a journal. Call with `initial` for a journal's first
 * write: it must be created fresh (`wx` refuses an existing file), so a
 * journal left behind by an earlier attempt is surfaced instead of silently
 * overwritten. Non-initial writes must never fail with ENOENT on the target:
 * they replace a journal the caller has already written once.
 */
export const writeJournal = async (
  target: string,
  contents: string,
  initial = false,
): Promise<void> => {
  if (initial) {
    await writeFile(target, contents, { encoding: 'utf8', mode: 0o600, flag: 'wx' });
    return;
  }
  const pending = `${target}.${randomUUID()}.pending`;
  await writeFile(pending, contents, { encoding: 'utf8', mode: 0o600, flag: 'wx' });
  await rename(pending, target);
};
