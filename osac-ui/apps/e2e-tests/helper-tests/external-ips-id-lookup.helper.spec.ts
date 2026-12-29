import { type Page, expect, test } from '@playwright/test';

import { createExternalIp, readExternalIpId } from '../../../libs/test-utils/src/external_ips.page';

interface PageRequest {
  limit: number;
  start: number;
}

interface EvaluateArgument {
  request: { limit: number; offset: number };
}

const stubPage = (respond: (request: PageRequest) => unknown, calls: PageRequest[]): Page =>
  ({
    evaluate: (_callback: unknown, argument: EvaluateArgument) => {
      const request = { limit: argument.request.limit, start: argument.request.offset };
      calls.push(request);
      return Promise.resolve({
        status: 200,
        body: JSON.stringify(respond(request)),
      });
    },
  }) as unknown as Page;

const otherItem = (index: number) => ({ id: `id-${index}`, metadata: { name: `other-${index}` } });

test('finds a match on the second page and requests the expected offset', async () => {
  const calls: PageRequest[] = [];
  const page = stubPage(({ limit, start }) => {
    if (start === 0) {
      return { items: Array.from({ length: limit }, (_, index) => otherItem(index)), total: 101 };
    }
    return { items: [{ id: 'target-id', metadata: { name: 'external-ip-e2e-1' } }], total: 101 };
  }, calls);

  await expect(readExternalIpId(page, 'external-ip-e2e-1')).resolves.toBe('target-id');
  expect(calls).toEqual([
    { limit: 100, start: 0 },
    { limit: 100, start: 100 },
  ]);
});

test('returns undefined once the reported total is consumed', async () => {
  const calls: PageRequest[] = [];
  const page = stubPage(
    ({ limit }) => ({
      items: Array.from({ length: limit }, (_, index) => otherItem(index)),
      total: 2,
    }),
    calls,
  );

  await expect(readExternalIpId(page, 'missing')).resolves.toBeUndefined();
  expect(calls).toEqual([{ limit: 100, start: 0 }]);
});

test('rejects a failed ownership lookup before using the create wizard', async () => {
  const page = {
    evaluate: () => Promise.resolve({ status: 500, body: '{}' }),
  } as unknown as Page;

  await expect(createExternalIp(page, { name: 'test-ip', poolName: 'test-pool' })).rejects.toThrow(
    /ExternalIPs\/List returned HTTP 500/,
  );
});
