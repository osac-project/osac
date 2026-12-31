/**
 * Hermetic regression tests for the registration-hold teardown's Volume
 * oracle (src/vmaas/storage/storage_hold_lifecycle.ts), against a local
 * HTTP server standing in for the deployed proxy (no cluster). They pin the
 * rule that empties the run-owned tenant's whole Volume inventory and
 * confirms every observed ID before the hold fixture may be removed: an
 * orphan Volume, an unreadable, truncated or inconsistent payload, or a
 * missing tenant session must all fail closed and journal what was
 * discovered — never silently pass the cleanup gate.
 *
 * A real local server — not page.route interception — because the per-ID
 * confirmation posts through Playwright's page.request, which page.route
 * does not intercept; the inventory read goes through the browser session's
 * fetch and reaches the same server.
 *
 * The last test guards the journal file's name against the prerequisite
 * teardown's workload scanner (storage_prerequisites.ts): the scanner is
 * run for real against a directory holding the journal this code writes.
 *
 * Env-var contract: test.beforeEach points OSAC_STORAGE_E2E_RUN_DIR at a
 * fresh private directory so the Volume journal lands inside it, and
 * test.afterEach restores the inherited value (deleting the key when it was
 * originally unset). No other variable is read or written here.
 */

import { type Browser, type BrowserContext, type Page, expect, test } from '@playwright/test';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { type ServerResponse, createServer } from 'node:http';
import { type AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import {
  type RegistrationHoldRun,
  confirmTenantVolumesAbsent,
  createRegistrationHoldRun,
  readTenantVolumeInventory,
  recordObservedVolumeIds,
} from '../src/vmaas/storage/storage_hold_lifecycle';
import { verifyNoOwnedWorkloads } from '../src/vmaas/storage/storage_prerequisites';
import {
  type StorageVmConfig,
  waitForRegisteredVolumes,
} from '../src/vmaas/storage/storage_vm_flow';
import { computeApi } from '../src/vmaas/storage/storage_vm_ownership';

const volumeApi = '/api/fulfillment/osac.public.v1.Volumes';
const vmName = 'vm-a';

const scope = { tenant: 'tenant-a', project: '', journalVmName: vmName };

/** A List response body for the given volumes. */
const listBody = (volumes: { id: string }[]): string =>
  JSON.stringify({ size: volumes.length, total: volumes.length, items: volumes });

/** A verified not_found body for the given id. */
const notFoundBody = (id: string): string =>
  JSON.stringify({ code: 'not_found', message: `object with identifier '${id}' not found` });

/** One scripted HTTP response. */
interface ScriptedResponse {
  status?: number;
  body: string;
}

/** Write one response and finish it. */
const respond = (response: ServerResponse, status: number, body: string): void => {
  response.writeHead(status, { 'Content-Type': 'application/json' });
  response.end(body);
};

/**
 * Serve the tenant Volume List and Get calls from a real local server: the
 * List responses come from a script (the last one repeats) and every List
 * request body is captured, so the tests can assert the tenant/project
 * filter and the page size. Get responses come from the given handler
 * (default: verified not_found) and every requested id is captured.
 */
const startVolumeApiServer = async (
  listScript: string[],
  getResponse: (id: string) => ScriptedResponse = (id) => ({
    status: 404,
    body: notFoundBody(id),
  }),
  vmGetScript?: ScriptedResponse[],
): Promise<{
  url: string;
  close: () => Promise<void>;
  listRequests: () => Record<string, unknown>[];
  getIds: () => string[];
  vmGetIds: () => string[];
}> => {
  const listRequests: Record<string, unknown>[] = [];
  const getIds: string[] = [];
  const vmGetIds: string[] = [];
  let listCalls = 0;
  let vmGetCalls = 0;
  const server = createServer((request, response) => {
    const chunks: Buffer[] = [];
    request.on('data', (chunk: Buffer) => chunks.push(chunk));
    request.on('end', () => {
      const body = Buffer.concat(chunks).toString('utf8');
      const { pathname } = new URL(request.url ?? '/', 'http://127.0.0.1');
      if (pathname === `${volumeApi}/List`) {
        listRequests.push(JSON.parse(body) as Record<string, unknown>);
        const scripted = listScript[Math.min(listCalls, listScript.length - 1)];
        listCalls += 1;
        respond(response, 200, scripted);
      } else if (pathname === `${volumeApi}/Get`) {
        const { id } = JSON.parse(body) as { id: string };
        getIds.push(id);
        const scripted = getResponse(id);
        respond(response, scripted.status ?? 200, scripted.body);
      } else if (vmGetScript && pathname === `${computeApi}/Get`) {
        vmGetIds.push((JSON.parse(body) as { id?: string }).id ?? '');
        // The last scripted response repeats, so a single stable response is
        // just a one-entry script.
        const scripted = vmGetScript[Math.min(vmGetCalls, vmGetScript.length - 1)];
        vmGetCalls += 1;
        respond(response, scripted.status ?? 200, scripted.body);
      } else {
        response.writeHead(200, { 'Content-Type': 'text/html' });
        response.end('<html></html>');
      }
    });
  });
  await new Promise<void>((resolveStarted) => server.listen(0, '127.0.0.1', resolveStarted));
  const { port } = server.address() as AddressInfo;
  return {
    url: `http://127.0.0.1:${port}`,
    close: () => new Promise<void>((resolveClosed) => server.close(() => resolveClosed())),
    listRequests: () => [...listRequests],
    getIds: () => [...getIds],
    vmGetIds: () => [...vmGetIds],
  };
};

/** One open tenant session against the scripted server. */
interface ServerSession {
  page: Page;
  run: RegistrationHoldRun;
  context: BrowserContext;
}

/** Open a tenant session page on the given server and return its run state. */
const runOnServer = async (browser: Browser, url: string): Promise<ServerSession> => {
  const context = await browser.newContext({ baseURL: url });
  const page = await context.newPage();
  await page.goto('/');
  return { page, run: createRegistrationHoldRun(page), context };
};

let journalDirectory = '';
let inheritedRunDir: string | undefined;

test.beforeEach(async () => {
  inheritedRunDir = process.env.OSAC_STORAGE_E2E_RUN_DIR;
  journalDirectory = await mkdtemp(join(tmpdir(), 'osac-storage-hold-volumes-'));
  process.env.OSAC_STORAGE_E2E_RUN_DIR = journalDirectory;
});

test.afterEach(async () => {
  if (inheritedRunDir === undefined) {
    delete process.env.OSAC_STORAGE_E2E_RUN_DIR;
  } else {
    process.env.OSAC_STORAGE_E2E_RUN_DIR = inheritedRunDir;
  }
  await rm(journalDirectory, { recursive: true, force: true });
});

test('resolves when the tenant inventory is empty and observed IDs are confirmed absent', async ({
  browser,
}) => {
  const server = await startVolumeApiServer([listBody([])]);
  const session = await runOnServer(browser, server.url);
  try {
    await recordObservedVolumeIds(session.run, vmName, ['vol-1']);
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, {
        pollTimeoutMs: 500,
        absenceTimeoutMs: 500,
      }),
    ).resolves.toBeUndefined();
    // The inventory read is scoped to the run-owned tenant/project and asks
    // for one full page, so a larger tenant cannot hide behind a page; the
    // observed ID went through the confirmed not_found path.
    expect(server.listRequests()).toEqual([
      {
        filter: 'this.metadata.tenant == "tenant-a" && this.metadata.project == ""',
        limit: 100,
      },
    ]);
    expect(server.getIds()).toEqual(['vol-1']);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('journals a discovered orphan Volume and fails closed while it remains', async ({
  browser,
}) => {
  const server = await startVolumeApiServer([listBody([{ id: 'vol-orphan' }])]);
  const session = await runOnServer(browser, server.url);
  try {
    // A tiny poll budget keeps the failure fast; the inventory stays
    // nonempty, so the oracle must throw and keep the hold-cleanup gate
    // shut.
    const failure = await confirmTenantVolumesAbsent(session.run, scope, {
      pollTimeoutMs: 60,
      intervalMs: 10,
      absenceTimeoutMs: 100,
    }).then(
      () => {
        throw new Error('the oracle unexpectedly resolved with an orphan present');
      },
      (error: Error) => error,
    );
    expect(failure.message).toContain('still holds 1 Volume(s)');
    // The discovered orphan is journaled as soon as it is seen, so recovery
    // names exactly what may exist even when the wait never completes. At
    // least one read happened; the retry count is deliberately not pinned
    // here — a 60 ms budget can fit a single read on a loaded runner,
    // which is still correct fail-closed behavior. The transient-orphan
    // test proves retry progress with a real budget.
    const journal = JSON.parse(
      await readFile(join(journalDirectory, `${vmName}-volumes.json`), 'utf8'),
    ) as { vmName: string; volumeIds: string[] };
    expect(journal).toEqual({ vmName, volumeIds: ['vol-orphan'] });
    expect(server.listRequests().length).toBeGreaterThanOrEqual(1);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('resolves once a transient orphan disappears', async ({ browser }) => {
  const server = await startVolumeApiServer([listBody([{ id: 'vol-orphan' }]), listBody([])]);
  const session = await runOnServer(browser, server.url);
  try {
    await recordObservedVolumeIds(session.run, vmName, ['vol-boot']);
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, {
        pollTimeoutMs: 2_000,
        absenceTimeoutMs: 2_000,
      }),
    ).resolves.toBeUndefined();
    // The transient orphan joined the observed IDs, so the final per-ID
    // confirmation covered it too.
    const journal = JSON.parse(
      await readFile(join(journalDirectory, `${vmName}-volumes.json`), 'utf8'),
    ) as { volumeIds: string[] };
    expect(journal.volumeIds).toEqual(['vol-boot', 'vol-orphan']);
    expect(server.getIds().sort()).toEqual(['vol-boot', 'vol-orphan']);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('fails closed on a truncated inventory payload', async ({ browser }) => {
  const server = await startVolumeApiServer([
    JSON.stringify({ size: 1, total: 5, items: [{ id: 'vol-1' }] }),
  ]);
  const session = await runOnServer(browser, server.url);
  try {
    // A total larger than the returned page means the collection is not
    // fully read; that is an error, never an empty tenant.
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, { pollTimeoutMs: 60, intervalMs: 10 }),
    ).rejects.toThrow('truncated');
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('fails closed on inconsistent inventory payloads', async ({ browser }) => {
  // size disagrees with items, fields are missing, wrongly typed,
  // non-integer or negative, total is below the returned page, or the body
  // is not a response object at all: none of these can ever establish
  // absence. Each payload gets its own server so every case is really
  // served and really rejected.
  const payloads = [
    JSON.stringify({ size: 2, total: 0, items: [] }),
    JSON.stringify({ size: 0, total: 0, items: 'not-an-array' }),
    JSON.stringify({ size: 0, items: [] }),
    JSON.stringify({ items: [] }),
    JSON.stringify({ size: 1.5, total: 1, items: [{ id: 'vol-1' }] }),
    JSON.stringify({ size: 1, total: 1.5, items: [{ id: 'vol-1' }] }),
    JSON.stringify({ size: 1, total: -1, items: [{ id: 'vol-1' }] }),
    JSON.stringify({ size: 1, total: 0, items: [{ id: 'vol-1' }] }),
    JSON.stringify({ size: 1, total: 1, items: [null] }),
    JSON.stringify({ size: 1, total: 1, items: [{ name: 'no-id' }] }),
    JSON.stringify({ size: 1, total: 1, items: [{ id: '' }] }),
    JSON.stringify({ code: 'not_found', message: 'not a list response' }),
    '[]',
  ];
  for (const body of payloads) {
    const server = await startVolumeApiServer([body]);
    const session = await runOnServer(browser, server.url);
    try {
      await expect(
        confirmTenantVolumesAbsent(session.run, scope, { pollTimeoutMs: 60, intervalMs: 10 }),
        `payload: ${body}`,
      ).rejects.toThrow();
    } finally {
      await session.context.close();
      await server.close();
    }
  }
});

test('fails closed while a recorded Volume is still present', async ({ browser }) => {
  const server = await startVolumeApiServer([listBody([])], () => ({
    status: 200,
    body: JSON.stringify({ object: { id: 'vol-boot' } }),
  }));
  const session = await runOnServer(browser, server.url);
  try {
    await recordObservedVolumeIds(session.run, vmName, ['vol-boot']);
    // An empty inventory is not enough: the observed ID must also be
    // confirmed not_found, so a broken List cannot hide a Volume.
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, {
        pollTimeoutMs: 200,
        absenceTimeoutMs: 100,
      }),
    ).rejects.toThrow(/Timed out|Volume/);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('journals the observed Volume IDs before a size-validation failure', async ({ browser }) => {
  // The Volume reports 19 GiB instead of the 20 GiB boot disk the wizard
  // requested: the registered-storage oracle must fail on the size check,
  // and because the recorder runs the moment the poll observes the IDs —
  // before any validation — the failure still leaves a journaled cleanup
  // trail.
  const server = await startVolumeApiServer(
    [],
    (id) => ({
      status: 200,
      body: JSON.stringify({
        object: { id, spec: { sizeGib: '19', storageTier: 'tier-a' } },
      }),
    }),
    [
      {
        status: 200,
        body: JSON.stringify({
          object: {
            id: 'vm-1',
            status: { volumes: [{ diskKey: 'boot', volumeId: 'vol-boot' }] },
          },
        }),
      },
    ],
  );
  const session = await runOnServer(browser, server.url);
  try {
    const config = { tier: 'tier-a' } as StorageVmConfig;
    const failure = await waitForRegisteredVolumes(session.page, 'vm-1', 0, config, 5_000, (ids) =>
      recordObservedVolumeIds(session.run, vmName, ids),
    ).then(
      () => {
        throw new Error('the oracle unexpectedly accepted a wrong-sized Volume');
      },
      (error: Error) => error,
    );
    // The oracle failed on the size check, not on something else.
    expect(failure.message).toContain('19');
    // The observed ID was journaled despite the failure, both durably and
    // in the run state the per-ID absence check reads.
    const journal = JSON.parse(
      await readFile(join(journalDirectory, `${vmName}-volumes.json`), 'utf8'),
    ) as { vmName: string; volumeIds: string[] };
    expect(journal).toEqual({ vmName, volumeIds: ['vol-boot'] });
    expect(session.run.observedVolumeIds).toEqual(['vol-boot']);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('a journal-write failure is not retried away by a later empty inventory', async ({
  browser,
}) => {
  // The first List discovers a Volume, but the durable journal write fails
  // (the journal file already exists, so the first write refuses it), and
  // the next List is empty. The oracle must reject: swallowing the write
  // failure would let an empty later List resolve cleanup without a record
  // or the per-ID absence check.
  await writeFile(join(journalDirectory, `${vmName}-volumes.json`), 'stale journal', {
    encoding: 'utf8',
    mode: 0o600,
  });
  const server = await startVolumeApiServer([listBody([{ id: 'vol-1' }]), listBody([])]);
  const session = await runOnServer(browser, server.url);
  try {
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, {
        pollTimeoutMs: 2_000,
        intervalMs: 10,
        absenceTimeoutMs: 100,
      }),
    ).rejects.toThrow('EEXIST');
    // Cleanup never resolved, so the per-ID confirmation never ran.
    expect(server.getIds()).toEqual([]);
    // The failed durable write still preserved the observation in memory
    // and marked the failure, so teardown retains the fixture and tenant.
    expect(session.run.observedVolumeIds).toEqual(['vol-1']);
    expect(session.run.journalWriteFailed).toBe(true);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('journals the poll-observed Volume IDs when the validating re-read fails', async ({
  browser,
}) => {
  // The count poll succeeds on its first read, but the validating re-read
  // that follows fails: the IDs the poll observed must still be journaled,
  // so an interruption at this exact point leaves an observation-time
  // recovery record.
  const server = await startVolumeApiServer([], undefined, [
    {
      status: 200,
      body: JSON.stringify({
        object: {
          id: 'vm-1',
          status: { volumes: [{ diskKey: 'boot', volumeId: 'vol-boot' }] },
        },
      }),
    },
    { status: 500, body: '{}' },
  ]);
  const session = await runOnServer(browser, server.url);
  try {
    const config = { tier: 'tier-a' } as StorageVmConfig;
    const failure = await waitForRegisteredVolumes(session.page, 'vm-1', 0, config, 5_000, (ids) =>
      recordObservedVolumeIds(session.run, vmName, ids),
    ).then(
      () => {
        throw new Error('the oracle unexpectedly resolved');
      },
      (error: Error) => error,
    );
    expect(failure.message).toContain('500');
    // The poll's observation was journaled despite the failed re-read,
    // both durably and in the run state the per-ID absence check reads.
    const journal = JSON.parse(
      await readFile(join(journalDirectory, `${vmName}-volumes.json`), 'utf8'),
    ) as { vmName: string; volumeIds: string[] };
    expect(journal).toEqual({ vmName, volumeIds: ['vol-boot'] });
    expect(session.run.observedVolumeIds).toEqual(['vol-boot']);
    // The recorder ran between the two VM reads, proving the IDs came
    // from the polling read and not a later one.
    expect(server.vmGetIds()).toEqual(['vm-1', 'vm-1']);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('fails closed without a tenant session page', async ({ browser }) => {
  const server = await startVolumeApiServer([listBody([])]);
  const session = await runOnServer(browser, server.url);
  try {
    session.run.sessionPage = undefined;
    await recordObservedVolumeIds(session.run, vmName, ['vol-boot']);
    // Without the tenant session the inventory cannot be read at all;
    // absence must never be assumed, so the oracle refuses.
    await expect(
      confirmTenantVolumesAbsent(session.run, scope, { pollTimeoutMs: 100 }),
    ).rejects.toThrow('tenant session page is unavailable');
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('the inventory read returns the IDs it found', async ({ browser }) => {
  const server = await startVolumeApiServer([listBody([{ id: 'vol-1' }, { id: 'vol-2' }])]);
  const session = await runOnServer(browser, server.url);
  try {
    await expect(readTenantVolumeInventory(session.page, scope)).resolves.toEqual([
      'vol-1',
      'vol-2',
    ]);
  } finally {
    await session.context.close();
    await server.close();
  }
});

test('recordObservedVolumeIds refuses a stale journal and merges IDs durably', async ({ page }) => {
  const run = createRegistrationHoldRun(page);
  await recordObservedVolumeIds(run, vmName, ['vol-1']);
  // Later observations merge into the same journal without duplicating.
  await recordObservedVolumeIds(run, vmName, ['vol-1', 'vol-2']);
  const journal = JSON.parse(
    await readFile(join(journalDirectory, `${vmName}-volumes.json`), 'utf8'),
  ) as { vmName: string; volumeIds: string[] };
  expect(journal).toEqual({ vmName, volumeIds: ['vol-1', 'vol-2'] });
  // A pre-existing journal from an earlier attempt must be surfaced, not
  // silently overwritten: the first write refuses an existing file.
  await rm(journalDirectory, { recursive: true, force: true });
  await mkdir(journalDirectory, { mode: 0o700 });
  await writeFile(
    join(journalDirectory, `${vmName}-volumes.json`),
    '{"vmName":"stale","volumeIds":[]}',
    {
      encoding: 'utf8',
      mode: 0o600,
    },
  );
  const fresh = createRegistrationHoldRun(page);
  await expect(recordObservedVolumeIds(fresh, vmName, ['vol-1'])).rejects.toThrow();
});

test('the Volume journal never trips the prerequisite workload scanner', async ({ page }) => {
  // A realistic run directory: a verified-deleted VM journal, a clean tenant
  // journal, and the exact journal recordObservedVolumeIds writes. The
  // scanner that guards prerequisite teardown runs for real against it.
  await writeFile(
    join(journalDirectory, 'vm-a-ownership.json'),
    JSON.stringify({ state: 'deleted' }),
    'utf8',
  );
  await writeFile(
    join(journalDirectory, 'tenant-x-tenant-ownership.json'),
    JSON.stringify({
      tenant: null,
      tenantPending: false,
      tenantDeleted: true,
      secretPending: false,
      user: null,
    }),
    'utf8',
  );
  const run = createRegistrationHoldRun(page);
  await recordObservedVolumeIds(run, vmName, ['vol-1']);
  // The scanner ignores the volumes journal: it is not a VM journal, and a
  // colliding -ownership.json suffix would break prerequisite teardown.
  await expect(verifyNoOwnedWorkloads(journalDirectory)).resolves.toBeUndefined();
  // The negative control proves the check bites: an unfinished VM journal
  // with the swept suffix is exactly what the scanner refuses.
  await writeFile(
    join(journalDirectory, 'vm-b-ownership.json'),
    JSON.stringify({ state: 'created' }),
    'utf8',
  );
  await expect(verifyNoOwnedWorkloads(journalDirectory)).rejects.toThrow(
    'VM cleanup is incomplete',
  );
});
