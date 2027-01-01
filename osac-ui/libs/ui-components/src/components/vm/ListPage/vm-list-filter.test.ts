import { describe, expect, it } from 'vitest';

import { ComputeInstanceState } from '@osac/types';

import { type VmListFilterCriteria, buildVmListFilter } from './vm-list-filter';
import { type VmListFilterableItem, vmMatchesListFilter } from '../../../test-utils/vm-list-filter';

describe('buildVmListFilter', () => {
  const cases: Array<[string, VmListFilterCriteria, string | undefined]> = [
    ['no criteria', { diskImages: [] }, undefined],
    [
      'search only',
      { diskImages: [], search: 'fedora' },
      '(this.metadata.name.contains("fedora") || this.id.contains("fedora"))',
    ],
    [
      'power states only',
      { diskImages: [], powerStates: ['running', 'failed'] },
      `this.status.state in [${ComputeInstanceState.RUNNING}, ${ComputeInstanceState.FAILED}]`,
    ],
    [
      'instance types only',
      { diskImages: [], instanceTypes: ['standard-2'] },
      'this.spec.instance_type.name in ["standard-2"]',
    ],
    [
      'disk images only',
      { diskImages: ['fedora-41', 'rhel-9.5'] },
      'this.spec.disk_image.name in ["fedora-41", "rhel-9.5"]',
    ],
    [
      'all dimensions combine with &&',
      {
        diskImages: ['fedora-41'],
        instanceTypes: ['standard-2'],
        powerStates: ['running'],
        search: 'fedora',
      },
      `(this.metadata.name.contains("fedora") || this.id.contains("fedora")) && ` +
        `this.status.state in [${ComputeInstanceState.RUNNING}] && ` +
        'this.spec.instance_type.name in ["standard-2"] && ' +
        'this.spec.disk_image.name in ["fedora-41"]',
    ],
  ];

  it.each(cases)('%s', (_name, criteria, expected) => {
    expect(buildVmListFilter(undefined, criteria)).toBe(expected);
  });
});

describe('vmMatchesListFilter', () => {
  const vm: VmListFilterableItem = {
    id: 'vm-fedora-workstation',
    metadata: { name: 'fedora-workstation' },
    spec: {
      instanceType: { name: 'standard-2' },
      diskImage: { name: 'fedora-41' },
    },
    status: { state: ComputeInstanceState.RUNNING },
  };

  it('matches when filter is undefined', () => {
    expect(vmMatchesListFilter(vm, undefined)).toBe(true);
  });

  it('matches search terms against name and id', () => {
    expect(
      vmMatchesListFilter(vm, buildVmListFilter(undefined, { diskImages: [], search: 'work' })),
    ).toBe(true);
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, { diskImages: [], search: 'vm-fedora' }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(vm, buildVmListFilter(undefined, { diskImages: [], search: 'missing' })),
    ).toBe(false);
  });

  it('matches power state clauses', () => {
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, { diskImages: [], powerStates: ['running'] }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, { diskImages: [], powerStates: ['starting', 'failed'] }),
      ),
    ).toBe(false);
  });

  it('matches instance type and disk image clauses', () => {
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, {
          diskImages: ['fedora-41', 'rhel-9.5'],
          instanceTypes: ['standard-2', 'standard-4'],
        }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, { diskImages: ['rhel-9.5'], instanceTypes: ['standard-2'] }),
      ),
    ).toBe(false);
  });

  it('matches instance type and disk image names containing brackets', () => {
    const bracketVm: VmListFilterableItem = {
      metadata: { name: 'bracket-vm' },
      spec: {
        instanceType: { name: 'standard [2]' },
        diskImage: { name: 'Fedora [x86_64]' },
      },
      status: { state: ComputeInstanceState.RUNNING },
    };
    expect(
      vmMatchesListFilter(
        bracketVm,
        buildVmListFilter(undefined, { diskImages: ['Fedora [x86_64]'] }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(vm, buildVmListFilter(undefined, { diskImages: ['Fedora [x86_64]'] })),
    ).toBe(false);
    expect(
      vmMatchesListFilter(
        bracketVm,
        buildVmListFilter(undefined, { diskImages: [], instanceTypes: ['standard [2]'] }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, { diskImages: [], instanceTypes: ['standard [2]'] }),
      ),
    ).toBe(false);
  });

  it('matches predicate-shaped search text literally without imposing filters', () => {
    const predicateVm: VmListFilterableItem = {
      id: 'vm-audit',
      metadata: { name: 'this.status.state in [999]' },
      spec: { instanceType: { name: 'standard-2' }, diskImage: { name: 'fedora-41' } },
      status: { state: ComputeInstanceState.RUNNING },
    };
    expect(
      vmMatchesListFilter(
        predicateVm,
        buildVmListFilter(undefined, {
          diskImages: [],
          search: 'this.status.state in [999]',
        }),
      ),
    ).toBe(true);
    expect(
      vmMatchesListFilter(
        vm,
        buildVmListFilter(undefined, {
          diskImages: [],
          search: 'this.status.state in [999]',
        }),
      ),
    ).toBe(false);
  });

  it('requires every combined clause to match', () => {
    const filter = buildVmListFilter(undefined, {
      diskImages: ['fedora-41'],
      instanceTypes: ['standard-2'],
      powerStates: ['running'],
      search: 'fedora',
    });
    expect(vmMatchesListFilter(vm, filter)).toBe(true);
    expect(
      vmMatchesListFilter({ ...vm, status: { state: ComputeInstanceState.STARTING } }, filter),
    ).toBe(false);
    expect(
      vmMatchesListFilter(
        { ...vm, id: 'vm-rhel-builder', metadata: { name: 'rhel-builder' } },
        filter,
      ),
    ).toBe(false);
  });
});
