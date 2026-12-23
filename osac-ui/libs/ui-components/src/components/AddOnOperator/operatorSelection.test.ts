import { create } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { AddOnOperatorReferenceSchema, AddOnOperatorSchema } from '@osac/types';

import {
  operatorDisabledReason,
  requiredDependencyIds,
  resolveOperatorReference,
  selectedReferencesWithDependencies,
  toggleOperatorSelection,
} from './operatorSelection';

const t = ((key: string) => key) as TFunction;

const core = create(AddOnOperatorSchema, {
  id: 'core',
  title: 'Core',
  metadata: { name: 'core', tenant: 'shared' },
});
const metrics = create(AddOnOperatorSchema, {
  id: 'metrics',
  title: 'Metrics',
  metadata: { name: 'metrics', tenant: 'shared' },
  dependencies: [{ id: 'core', name: 'core' }],
});
const tracing = create(AddOnOperatorSchema, {
  id: 'tracing',
  title: 'Tracing',
  metadata: { name: 'tracing', tenant: 'shared' },
  dependencies: [{ id: 'metrics', name: 'metrics' }],
});

describe('operator selection', () => {
  it('shows required dependencies once alongside catalog-selected operators', () => {
    const selected = [{ id: 'metrics', name: 'metrics', tenant: 'shared', project: '' }];
    const required = requiredDependencyIds([core, metrics], ['metrics']);
    expect(
      selectedReferencesWithDependencies([core, metrics], selected, required).map(({ id }) => id),
    ).toEqual(['metrics', 'core']);
    expect(
      selectedReferencesWithDependencies(
        [core, metrics],
        [...selected, { id: 'core', name: 'core', tenant: 'shared', project: '' }],
        required,
      ).map(({ id }) => id),
    ).toEqual(['metrics', 'core']);
    expect(
      selectedReferencesWithDependencies(
        [core, metrics],
        [...selected, { id: '', name: 'core', tenant: 'shared', project: '' }],
        required,
      ).map(({ name }) => name),
    ).toEqual(['metrics', 'core']);
  });

  it('includes transitive dependencies and prevents removal while required', () => {
    const selected = toggleOperatorSelection([core, metrics, tracing], [], 'tracing');
    expect(selected.map(({ id }) => id)).toEqual(['tracing', 'metrics', 'core']);
    expect(
      requiredDependencyIds(
        [core, metrics, tracing],
        selected.map(({ id }) => id),
      ),
    ).toEqual(new Set(['metrics', 'core']));
    expect(
      operatorDisabledReason(
        [core, metrics, tracing],
        selected.map(({ id }) => id),
        'core',
        undefined,
        t,
      ),
    ).toBe('Required by another selected operator');
    expect(toggleOperatorSelection([core, metrics, tracing], selected, 'core')).toEqual(selected);
    const withoutTracing = toggleOperatorSelection([core, metrics, tracing], selected, 'tracing');
    const withoutMetrics = toggleOperatorSelection(
      [core, metrics, tracing],
      withoutTracing,
      'metrics',
    );
    expect(toggleOperatorSelection([core, metrics, tracing], withoutMetrics, 'core')).toEqual([]);
  });

  it('explains compatibility and bidirectional exclusion conflicts', () => {
    const gpu = create(AddOnOperatorSchema, {
      id: 'gpu',
      title: 'GPU',
      minOcpVersion: '4.18',
      exclusions: [{ id: 'core' }],
    });
    expect(operatorDisabledReason([core, gpu], [], 'gpu', '4.17.0', t)).toContain('incompatible');
    expect(operatorDisabledReason([core, gpu], ['core'], 'gpu', '4.19.0', t)).toContain(
      'cannot be used',
    );
    expect(operatorDisabledReason([core, gpu], ['gpu'], 'core', '4.19.0', t)).toContain(
      'cannot be used',
    );
  });

  it('compares prerelease versions without discarding prerelease bounds', () => {
    const preview = create(AddOnOperatorSchema, {
      id: 'preview',
      minOcpVersion: '4.18.0-rc.2',
      maxOcpVersion: '4.18.0-rc.4',
    });
    expect(operatorDisabledReason([preview], [], 'preview', '4.18.0-rc.1', t)).toContain(
      'incompatible',
    );
    expect(operatorDisabledReason([preview], [], 'preview', '4.18.0-rc.3', t)).toBeUndefined();
    expect(operatorDisabledReason([preview], [], 'preview', '4.18.0-rc.5', t)).toContain(
      'incompatible',
    );
    const release = create(AddOnOperatorSchema, { id: 'release', minOcpVersion: '4.18.0' });
    expect(operatorDisabledReason([release], [], 'release', '4.18.0-rc.1', t)).toContain(
      'incompatible',
    );
    expect(operatorDisabledReason([release], [], 'release', '4.18', t)).toBeUndefined();
  });

  it('keeps missing dependency choices unavailable while preserving stored references', () => {
    const operators = [metrics];
    expect(operatorDisabledReason(operators, [], 'metrics', undefined, t)).toContain('unavailable');
    const stored = [{ id: 'missing', name: 'missing', tenant: 'shared', project: '' }];
    expect(toggleOperatorSelection(operators, stored, 'unknown')).toEqual(stored);
  });

  it('does not treat an empty ID as every name-only reference', () => {
    const stored = [
      { id: '', name: 'core', tenant: 'shared', project: '' },
      { id: '', name: 'metrics', tenant: 'shared', project: '' },
    ];
    expect(toggleOperatorSelection([], stored, '')).toEqual(stored);
  });

  it('resolves name-only dependencies and exclusions within the operator scope', () => {
    const otherCore = create(AddOnOperatorSchema, {
      id: 'other-core',
      metadata: { name: 'core', tenant: 'other' },
    });
    const dependent = create(AddOnOperatorSchema, {
      id: 'dependent',
      metadata: { name: 'dependent', tenant: 'shared' },
      dependencies: [{ name: 'core' }],
    });
    expect(
      toggleOperatorSelection([otherCore, core, dependent], [], 'dependent').map(({ id }) => id),
    ).toEqual(['dependent', 'core']);
    expect(operatorDisabledReason([otherCore, dependent], [], 'dependent', undefined, t)).toContain(
      'unavailable',
    );

    const exclusive = create(AddOnOperatorSchema, {
      id: 'exclusive',
      metadata: { name: 'exclusive', tenant: 'shared' },
      exclusions: [{ name: 'core' }],
    });
    expect(
      operatorDisabledReason([otherCore, exclusive], ['other-core'], 'exclusive', undefined, t),
    ).toBeUndefined();
  });

  it('uses stored reference scope and never substitutes a different ID', () => {
    const otherCore = create(AddOnOperatorSchema, {
      id: 'other-core',
      metadata: { name: 'core', tenant: 'other' },
    });
    expect(
      resolveOperatorReference(
        [otherCore, core],
        create(AddOnOperatorReferenceSchema, { name: 'core', tenant: 'shared' }),
      ),
    ).toEqual(core);
    expect(
      resolveOperatorReference(
        [otherCore, core],
        create(AddOnOperatorReferenceSchema, { name: 'core' }),
      ),
    ).toBeUndefined();
    expect(
      resolveOperatorReference(
        [otherCore, core],
        create(AddOnOperatorReferenceSchema, { id: 'missing', name: 'core' }),
      ),
    ).toBeUndefined();
  });
});
