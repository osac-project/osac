import { type Page, expect, test } from '@playwright/test';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';

import {
  type SshKeyIdentity,
  createSshKey,
  deleteSshKey,
  expectTenantVmsDeleted,
  getOwnedSshKey,
} from '../../../libs/test-utils/src/secrets.page';

const owned: SshKeyIdentity = {
  id: 'secret-owned',
  name: 'run-ssh-key',
  tenant: 'tenant-owned',
  project: '',
  projectName: 'Root',
  creationTimestamp: '2026-01-01T00:00:00Z',
};
const object = {
  id: owned.id,
  type: 'SECRET_TYPE_SSH_PUBLIC_KEY',
  metadata: {
    name: owned.name,
    tenant: owned.tenant,
    project: owned.project,
    creationTimestamp: owned.creationTimestamp,
  },
};
const apiResponse = (status: number, body: unknown) => ({
  ok: () => status >= 200 && status < 300,
  status: () => status,
  json: () => Promise.resolve(body),
  dispose: async () => {},
});
const lookupPage = (status: number, body: unknown): Page =>
  ({
    url: () => 'http://example.test/secrets',
    request: { post: () => Promise.resolve(apiResponse(status, body)) },
  }) as unknown as Page;

for (const change of [
  { id: 'replacement' },
  { type: 'SECRET_TYPE_OPAQUE' },
  ...['name', 'tenant', 'project', 'creationTimestamp'].map((field) => ({
    metadata: {
      ...object.metadata,
      [field]: field === 'creationTimestamp' ? '2026-02-01T00:00:00Z' : 'replacement',
    },
  })),
]) {
  test(`refuses changed SSH-key identity: ${JSON.stringify(change)}`, async () => {
    await expect(
      getOwnedSshKey(lookupPage(200, { object: { ...object, ...change } }), owned),
    ).rejects.toThrow();
  });
}

test('only a typed NotFound means the key is absent', async () => {
  await expect(
    getOwnedSshKey(lookupPage(404, { code: 'not_found' }), owned),
  ).resolves.toBeUndefined();
  for (const [status, body] of [
    [404, {}],
    [403, {}],
    [500, {}],
    [200, {}],
  ] as const) {
    await expect(getOwnedSshKey(lookupPage(status, body), owned)).rejects.toThrow();
  }
});

test('retains the cause of an SSH-key network lookup failure', async () => {
  const cause = new Error('connection failed');
  const page = {
    url: () => 'http://example.test/secrets',
    request: { post: () => Promise.reject(cause) },
  } as unknown as Page;
  await expect(getOwnedSshKey(page, owned)).rejects.toMatchObject({ cause });
});

test('VM-removal gate includes all consumers, deleting VMs, and hidden later pages', async () => {
  for (const body of [
    [],
    'invalid',
    { items: [{}] },
    { total: 2, items: [] },
    { size: 1 },
    { items: 'invalid' },
    null,
  ]) {
    await expect(expectTenantVmsDeleted(lookupPage(200, body), owned.tenant)).rejects.toThrow();
  }
  await expect(expectTenantVmsDeleted(lookupPage(503, {}), owned.tenant)).rejects.toThrow();
  await expect(expectTenantVmsDeleted(lookupPage(200, {}), owned.tenant)).resolves.toBeUndefined();
  await expect(
    expectTenantVmsDeleted(lookupPage(200, { total: 0, size: 0, items: [] }), owned.tenant),
  ).resolves.toBeUndefined();
});

test('cleanup is a safe no-op for an already deleted key', async () => {
  const calls: string[] = [];
  const page = {
    url: () => 'http://example.test/secrets',
    request: {
      post: (url: string) => {
        calls.push(url);
        return Promise.resolve(
          apiResponse(
            url.includes('ComputeInstances') ? 200 : 404,
            url.includes('ComputeInstances') ? {} : { code: 'not_found' },
          ),
        );
      },
    },
  } as unknown as Page;
  await deleteSshKey(page, owned);
  expect(calls.map((url) => new URL(url).pathname)).toEqual([
    '/api/fulfillment/osac.public.v1.ComputeInstances/List',
    '/api/fulfillment/osac.public.v1.Secrets/Get',
  ]);
});

test('creates through Enter value, persists identity, and deletes through the UI after VM removal', async ({
  browser,
}) => {
  let present = false;
  let vmPresent = true;
  let deleteCalls = 0;
  let project = '';
  let transientLookups = 0;
  let retriedLookups = 0;
  const order: string[] = [];
  const server = createServer((request, response) => {
    const url = request.url ?? '';
    response.setHeader('Content-Type', 'application/json');
    if (url.endsWith('ComputeInstances/List')) {
      order.push('check-vms');
      response.end(JSON.stringify(vmPresent ? { total: 1, items: [{ id: 'resize-vm' }] } : {}));
    } else if (url.endsWith('Secrets/Get')) {
      if (transientLookups > 0) {
        transientLookups -= 1;
        retriedLookups += 1;
        response.statusCode = 503;
        response.end('{}');
        return;
      }
      if (!present) {
        response.statusCode = 404;
      }
      response.end(
        JSON.stringify(
          present
            ? { object: { ...object, metadata: { ...object.metadata, project } } }
            : { code: 'not_found' },
        ),
      );
    } else if (url.endsWith('Secrets/Create')) {
      present = true;
      order.push('create-key');
      response.end(
        JSON.stringify({ object: { ...object, metadata: { ...object.metadata, project } } }),
      );
    } else if (url.endsWith('Secrets/Delete')) {
      deleteCalls += 1;
      order.push('delete-key');
      present = false;
      transientLookups = 1;
      response.end('{}');
    } else {
      response.statusCode = 404;
      response.end('{}');
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const port = (server.address() as AddressInfo).port;
  const context = await browser.newContext({ baseURL: `http://127.0.0.1:${port}` });
  const page = await context.newPage();
  const publicKey = 'public-key-value-from-generator';
  await page.route('**/secrets', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<nav aria-label="Primary navigation"><a href="/secrets">Secrets</a></nav>
      <h1>Secrets</h1><a href="/secrets/create">Create secret</a>`,
    }),
  );
  await page.route('**/secrets/create', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `
      <button id="metadata.project" onclick="document.getElementById('projects').hidden=false">Project</button>
      <div id="projects" hidden><button role="option" onclick="this.parentElement.hidden=true">Other project</button><button role="option" onclick="this.parentElement.hidden=true">Root</button></div>
      <label>Name<input id="name"></label><button id="next">Next</button>
      <section id="type" hidden><button aria-label="Secret type" onclick="document.getElementById('types').hidden=false">Select a secret type</button>
      <div id="types" hidden><button role="option" onclick="this.parentElement.hidden=true;document.getElementById('value').hidden=false"><span>SSH public key</span><span>OpenSSH public key for VM access</span></button></div></section>
      <section id="value" hidden><label><input type="radio">Enter value</label><textarea aria-label="SSH public key"></textarea></section>
      <section id="review" hidden><dl aria-label="Review"><dd>${owned.name}</dd><dd id="review-type"></dd></dl>
      <button id="create">Create</button></section><script>
        let step = 0;
        document.getElementById('next').onclick = () => {
          step++;
          document.getElementById('type').hidden = step !== 1;
          if (step === 2) {
            document.getElementById('value').hidden = true;
            document.getElementById('review').hidden = false;
            document.getElementById('review-type').textContent = 'SSH public key';
          }
        };
        document.getElementById('create').onclick = async () => {
          await fetch('/api/fulfillment/osac.public.v1.Secrets/Create', { method: 'POST',
            body: JSON.stringify({ public_key: document.querySelector('textarea').value }) }).then(response => response.json());
          history.pushState({}, '', '/secrets/secret-owned');
        };
      </script>`,
    }),
  );
  await page.route('**/secrets/secret-owned', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1>${owned.name}</h1>
      <button onclick="document.getElementById('dialog').hidden=false">Delete</button>
      <div id="dialog" role="dialog" aria-label="Warning alert: Delete ${owned.name}?" hidden><button id="confirm">Delete</button></div>
      <script>document.getElementById('confirm').onclick = async () => {
        await fetch('/api/fulfillment/osac.public.v1.Secrets/Delete', { method: 'POST', body: JSON.stringify({ id: 'secret-owned' }) }).then(response => response.json());
        history.pushState({}, '', '/secrets');
      };</script>`,
    }),
  );
  try {
    await page.goto('/secrets');
    let recorded: SshKeyIdentity | undefined;
    const [createRequest] = await Promise.all([
      page.waitForRequest('**/osac.public.v1.Secrets/Create'),
      createSshKey(page, owned.tenant, owned.name, publicKey, (key) => {
        recorded = key;
        return Promise.resolve();
      }),
    ]);
    expect(createRequest.postDataJSON()).toEqual({ public_key: publicKey });
    expect(recorded).toEqual(owned);
    await expect(deleteSshKey(page, owned)).rejects.toThrow('VM cleanup is incomplete');
    expect(deleteCalls).toBe(0);
    vmPresent = false;
    await deleteSshKey(page, owned);
    expect(deleteCalls).toBe(1);
    expect(retriedLookups).toBe(1);
    expect(order.slice(-3)).toEqual(['check-vms', 'check-vms', 'delete-key']);
    await deleteSshKey(page, owned);
    expect(deleteCalls).toBe(1);

    project = 'unexpected';
    let wrongProject: SshKeyIdentity | undefined;
    await expect(
      createSshKey(page, owned.tenant, owned.name, publicKey, (key) => {
        wrongProject = key;
        return Promise.resolve();
      }),
    ).rejects.toThrow('default project');
    expect(wrongProject?.project).toBe('unexpected');
  } finally {
    await context.close();
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
  }
});
