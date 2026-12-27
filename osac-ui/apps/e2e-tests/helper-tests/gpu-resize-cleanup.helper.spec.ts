import { expect, test } from '@playwright/test';

import {
  cleanupGpuResizeResources,
  confirmPossiblyCreatedVm,
} from '../src/vmaas/resize/resize.gpu.cleanup';

test('identifies a VM after an uncertain create and rejects inconclusive results', () => {
  expect(() =>
    confirmPossiblyCreatedVm('[{"metadata":{"name":"test-vm"}}]', 'test-vm'),
  ).not.toThrow();
  expect(() => confirmPossiblyCreatedVm('[]', 'test-vm')).toThrow('retaining its resources');
  expect(() => confirmPossiblyCreatedVm('[{"metadata":{"name":"other"}}]', 'test-vm')).toThrow(
    'retaining its resources',
  );
  expect(() => confirmPossiblyCreatedVm('invalid JSON', 'test-vm')).toThrow();
});

test('continues independent cleanup after an instance type deletion fails', async () => {
  const calls: string[] = [];
  const failure = new Error('type deletion failed');
  const errors = await cleanupGpuResizeResources({
    vmCreationAttempted: true,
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
    vmCreationAttempted: true,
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

test('closes the admin context when reporting a retained type fails', async () => {
  const calls: string[] = [];
  const vmFailure = new Error('VM deletion failed');
  const reportFailure = new Error('report failed');
  const errors = await cleanupGpuResizeResources({
    vmCreationAttempted: true,
    currentType: 'small',
    createdTypes: ['small', 'medium'],
    deleteVm: () => Promise.reject(vmFailure),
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
    reportRetainedType: () => {
      throw reportFailure;
    },
  });
  expect(calls).toEqual(['medium', 'close']);
  expect(errors).toEqual([vmFailure, reportFailure]);
});

test('retains dependent resources when an attempted VM creation cannot be confirmed', async () => {
  const calls: string[] = [];
  const errors = await cleanupGpuResizeResources({
    vmCreationAttempted: true,
    currentType: 'small',
    createdTypes: ['small', 'medium'],
    deleteVm: () => {
      calls.push('lookup');
      confirmPossiblyCreatedVm('[]', 'test-vm');
      calls.push('delete');
      return Promise.resolve();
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
  expect(calls).toEqual(['lookup', 'medium', 'retained:small', 'close']);
  expect(errors).toHaveLength(1);
});

test('deletes a VM found after an uncertain create before its dependent resources', async () => {
  const calls: string[] = [];
  const errors = await cleanupGpuResizeResources({
    vmCreationAttempted: true,
    currentType: 'small',
    createdTypes: ['small'],
    deleteVm: () => {
      calls.push('lookup');
      confirmPossiblyCreatedVm('[{"metadata":{"name":"test-vm"}}]', 'test-vm');
      calls.push('delete-vm');
      return Promise.resolve();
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
  expect(calls).toEqual(['lookup', 'delete-vm', 'small', 'quota', 'close']);
  expect(errors).toEqual([]);
});
