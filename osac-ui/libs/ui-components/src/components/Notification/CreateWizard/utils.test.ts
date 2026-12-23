import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { NotificationSeverity } from '@osac/types';

import type { SubscriptionWizardValues } from './types';
import { filterSyntaxError } from '../webhookUrl';
import {
  CEL_EXAMPLE_TEMPLATES,
  celFieldReference,
  composeSubscriptionFilter,
  subscriptionSummary,
  subscriptionValuesFromFilter,
} from './utils';

const t = ((key: string) => key) as unknown as TFunction;

const baseValues: SubscriptionWizardValues = {
  name: '',
  target: '',
  mode: 'category',
  severityInfo: false,
  severityWarning: false,
  severityCritical: false,
};

describe('filterSyntaxError', () => {
  it.each([
    'this.spec.severity in [2, 3]',
    'this.spec.title.contains("quota")',
    '(this.spec.severity == 2 || this.spec.severity == 3) && this.spec.title.contains("a(b")',
    "this.spec.title.contains('it''s')",
    'this.spec.severity == 2 // severity only',
    '/* lead comment */ this.spec.severity == 2',
    'this.spec.title.contains("/* not a comment */")',
  ])('accepts the balanced expression %j', (filter) => {
    expect(filterSyntaxError(filter)).toBe(false);
  });

  it.each([
    'this.spec.severity in [garbage((',
    '((this.spec.severity == 2',
    'this.spec.severity == 2))',
    '[this.spec.severity == 2',
    '{this.spec.severity == 2',
    'this.spec.title.contains("unterminated',
    "this.spec.title.contains('unterminated",
    'unterminated /* comment',
  ])('rejects the broken expression %j', (filter) => {
    expect(filterSyntaxError(filter)).toBe(true);
  });
});

describe('composeSubscriptionFilter', () => {
  it('composes a category filter that matches any object of the flow', () => {
    expect(composeSubscriptionFilter({ ...baseValues, category: 'vmaas' })).toBe(
      'this.spec.object.compute_instance.id != ""',
    );
  });

  it.each([
    ['vmaas', 'compute_instance'],
    ['bmaas', 'bare_metal_instance'],
    ['caas', 'cluster'],
  ] as const)('maps %s to the %s object field', (category, objectType) => {
    expect(composeSubscriptionFilter({ ...baseValues, category })).toBe(
      `this.spec.object.${objectType}.id != ""`,
    );
  });

  it('ands the severity clause onto the category clause', () => {
    expect(
      composeSubscriptionFilter({
        ...baseValues,
        category: 'caas',
        severityWarning: true,
        severityCritical: true,
      }),
    ).toBe(
      `this.spec.object.cluster.id != "" && this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('composes a resource filter that matches one object id', () => {
    expect(
      composeSubscriptionFilter({
        ...baseValues,
        mode: 'resource',
        resourceType: 'cluster',
        resourceId: 'prod-42',
      }),
    ).toBe('this.spec.object.cluster.id == "prod-42"');
  });

  it('ands the severity clause onto the resource clause', () => {
    expect(
      composeSubscriptionFilter({
        ...baseValues,
        mode: 'resource',
        resourceType: 'compute_instance',
        resourceId: 'vm-1',
        severityCritical: true,
      }),
    ).toBe(
      `this.spec.object.compute_instance.id == "vm-1" && this.spec.severity in [${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('escapes quotes in the resource id literal', () => {
    expect(
      composeSubscriptionFilter({
        ...baseValues,
        mode: 'resource',
        resourceType: 'cluster',
        resourceId: 'a"b\\c',
      }),
    ).toBe('this.spec.object.cluster.id == "a\\"b\\\\c"');
  });

  it('returns the custom expression verbatim', () => {
    expect(
      composeSubscriptionFilter({
        ...baseValues,
        mode: 'custom',
        advancedFilter: 'this.spec.title.contains("quota")',
      }),
    ).toBe('this.spec.title.contains("quota")');
  });

  it('throws on an empty custom expression instead of papering over it', () => {
    expect(() =>
      composeSubscriptionFilter({ ...baseValues, mode: 'custom', advancedFilter: '   ' }),
    ).toThrow(/empty custom expression/);
  });

  it('throws on a category preference without a category', () => {
    expect(() => composeSubscriptionFilter({ ...baseValues, mode: 'category' })).toThrow(
      /without a category/,
    );
  });

  it('throws on a resource preference without a resource', () => {
    expect(() =>
      composeSubscriptionFilter({ ...baseValues, mode: 'resource', resourceType: 'cluster' }),
    ).toThrow(/without a resource/);
  });
});

describe('subscriptionSummary', () => {
  it('summarizes a category with one severity semantically', () => {
    expect(
      subscriptionSummary({ ...baseValues, category: 'vmaas', severityCritical: true }, t),
    ).toBe('Virtual machines — failed only');
  });

  it('summarizes a category that matches all severities', () => {
    expect(subscriptionSummary({ ...baseValues, category: 'caas' }, t)).toBe(
      'Clusters — all severities',
    );
  });

  it('summarizes a specific resource with its id', () => {
    expect(
      subscriptionSummary(
        {
          ...baseValues,
          mode: 'resource',
          resourceType: 'cluster',
          resourceId: 'prod-42',
        },
        t,
      ),
    ).toBe('Cluster prod-42 — all severities');
  });

  it('summarizes a resource with every severity selected', () => {
    expect(
      subscriptionSummary(
        {
          ...baseValues,
          mode: 'resource',
          resourceType: 'bare_metal_instance',
          resourceId: 'bm-1',
          severityInfo: true,
          severityWarning: true,
          severityCritical: true,
        },
        t,
      ),
    ).toBe('Bare metal instance bm-1 — all severities');
  });

  it('labels a custom expression', () => {
    expect(
      subscriptionSummary(
        { ...baseValues, mode: 'custom', advancedFilter: 'this.spec.title.contains("quota")' },
        t,
      ),
    ).toBe('Custom expression');
  });
});

describe('subscriptionValuesFromFilter', () => {
  it('round-trips a category filter with severities', () => {
    const values = subscriptionValuesFromFilter(
      `this.spec.object.compute_instance.id != "" && this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    );
    expect(values).toEqual({
      ...baseValues,
      category: 'vmaas',
      severityWarning: true,
      severityCritical: true,
    });
  });

  it('round-trips a category filter without severities', () => {
    expect(subscriptionValuesFromFilter('this.spec.object.cluster.id != ""')).toEqual({
      ...baseValues,
      category: 'caas',
    });
  });

  it('round-trips a resource filter, unescaping the id', () => {
    expect(
      subscriptionValuesFromFilter('this.spec.object.bare_metal_instance.id == "a\\"b\\\\c"'),
    ).toEqual({
      ...baseValues,
      mode: 'resource',
      resourceType: 'bare_metal_instance',
      resourceId: 'a"b\\c',
    });
  });

  it('treats any other shape as a custom expression', () => {
    expect(subscriptionValuesFromFilter('this.spec.severity in [2, 3]')).toEqual({
      ...baseValues,
      mode: 'custom',
      advancedFilter: 'this.spec.severity in [2, 3]',
    });
  });

  it('round-trips every filter it composes', () => {
    const cases: SubscriptionWizardValues[] = [
      { ...baseValues, category: 'vmaas' },
      {
        ...baseValues,
        category: 'bmaas',
        severityInfo: true,
      },
      {
        ...baseValues,
        mode: 'resource',
        resourceType: 'cluster',
        resourceId: 'prod-42',
        severityCritical: true,
      },
      { ...baseValues, mode: 'custom', advancedFilter: 'this.spec.title.contains("quota")' },
    ];
    for (const values of cases) {
      expect(subscriptionValuesFromFilter(composeSubscriptionFilter(values))).toEqual(values);
    }
  });
});

describe('CEL help content', () => {
  it('ships three click-to-insert example templates', () => {
    expect(CEL_EXAMPLE_TEMPLATES).toHaveLength(3);
    for (const template of CEL_EXAMPLE_TEMPLATES) {
      expect(filterSyntaxError(template)).toBe(false);
    }
  });

  it('documents the matchable fields', () => {
    const reference = celFieldReference(t);
    const fields = reference.map((entry) => entry.field);
    expect(fields).toContain('this.spec.kind');
    expect(fields).toContain('this.spec.severity');
    expect(fields).toContain('this.spec.type');
    expect(fields).toContain('this.spec.source');
    expect(fields).toContain('this.spec.title');
    expect(fields).toContain('this.spec.object.compute_instance.id');
    expect(fields).toContain('this.spec.object.bare_metal_instance.id');
    expect(fields).toContain('this.spec.object.cluster.id');
    expect(fields.some((field) => field.startsWith('this.spec.details'))).toBe(true);
    for (const entry of reference) {
      expect(entry.description).not.toBe('');
    }
  });
});
