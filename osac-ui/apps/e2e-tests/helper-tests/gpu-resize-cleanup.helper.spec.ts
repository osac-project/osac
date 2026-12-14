import { expect, test } from '@playwright/test';

import { cleanupGpuResizeResources } from '../src/vmaas/resize/resize.gpu.cleanup';

test('continues independent cleanup after an instance type deletion fails', async () => {
  const calls: string[] = [];
  const failure = new Error('type deletion failed');
  const errors = await cleanupGpuResizeResources({
    vmCreated: true,
    currentType: 'small',
    createdTypes: ['small', 'medium', 'incompatible'],
    deleteVm: () => {
      calls.push('vm');
      return Promise.resolve();
    },
    deleteType: (name) => {
      calls.push(name);
      if (name === 'medium') {
        return Promise.reject(failure);
      }
      return Promise.resolve();
    },
    deleteQuota: () => {
      calls.push('quota');
      return Promise.resolve();
    },
    close: () => {
      calls.push('close');
      return Promise.resolve();
    },
    reportRetainedType: (name) => {
      calls.push(`retained:${name}`);
    },
  });
  expect(calls).toEqual(['vm', 'incompatible', 'medium', 'small', 'quota', 'close']);
  expect(errors).toEqual([failure]);
});

test('preserves resources referenced by a VM whose deletion was not confirmed', async () => {
  const calls: string[] = [];
  const failure = new Error('VM deletion timed out');
  const errors = await cleanupGpuResizeResources({
    vmCreated: true,
    currentType: 'small',
    createdTypes: ['small', 'medium', 'incompatible'],
    deleteVm: () => {
      calls.push('vm');
      return Promise.reject(failure);
    },
    deleteType: (name) => {
      calls.push(name);
      return Promise.resolve();
    },
    deleteQuota: () => {
      calls.push('quota');
      return Promise.resolve();
    },
    close: () => {
      calls.push('close');
      return Promise.resolve();
    },
    reportRetainedType: (name) => {
      calls.push(`retained:${name}`);
    },
  });
  expect(calls).toEqual(['vm', 'incompatible', 'medium', 'retained:small', 'close']);
  expect(errors).toEqual([failure]);
});
