import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { NotificationSeverity } from '@osac/types';

import type {
  CategorySubscriptionWizardValues,
  CustomSubscriptionWizardValues,
  ResourceSubscriptionWizardValues,
} from './types';
import {
  CEL_EXAMPLE_TEMPLATES,
  celFieldReference,
  subscriptionMatchFromValues,
  subscriptionSummary,
} from './utils';
import { filterSyntaxError } from '../webhookUrl';

/** Interpolates like i18next so the assertions cover the values, not just the key. */
const t = ((key: string, options?: Record<string, unknown>) =>
  options
    ? key.replace(/\{\{(\w+)\}\}/g, (_match, name: string) => String(options[name]))
    : key) as unknown as TFunction;

describe('subscriptionMatchFromValues', () => {
  it('narrows a category subscription with its severities', () => {
    const values: CategorySubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'category',
      category: 'computeInstance',
      severities: [NotificationSeverity.WARNING, NotificationSeverity.CRITICAL],
    };
    expect(subscriptionMatchFromValues(values)).toEqual({
      mode: 'category',
      category: 'computeInstance',
      severities: [NotificationSeverity.WARNING, NotificationSeverity.CRITICAL],
    });
  });

  it('trims the resource id', () => {
    const values: ResourceSubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'resource',
      resourceType: 'cluster',
      resourceId: '  prod-42  ',
      severities: [],
    };
    expect(subscriptionMatchFromValues(values)).toEqual({
      mode: 'resource',
      resourceType: 'cluster',
      resourceId: 'prod-42',
      severities: [],
    });
  });

  it('passes a custom expression through trimmed', () => {
    const values: CustomSubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'custom',
      advancedFilter: '  this.spec.title.contains("quota")  ',
    };
    expect(subscriptionMatchFromValues(values)).toEqual({
      mode: 'custom',
      expression: 'this.spec.title.contains("quota")',
    });
  });

  it('throws on a category subscription without a category', () => {
    const values: CategorySubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'category',
      category: undefined,
      severities: [],
    };
    expect(() => subscriptionMatchFromValues(values)).toThrow(/missing its category/);
  });

  it('throws on a resource subscription without a resource', () => {
    const values: ResourceSubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'resource',
      resourceType: 'cluster',
      resourceId: '',
      severities: [],
    };
    expect(() => subscriptionMatchFromValues(values)).toThrow(/missing its resource/);
  });

  it('throws on a custom subscription without an expression', () => {
    const values: CustomSubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'custom',
      advancedFilter: '   ',
    };
    expect(() => subscriptionMatchFromValues(values)).toThrow(/missing its expression/);
  });
});

describe('SubscriptionWizardValues union', () => {
  it("scopes each mode's fields to its own arm", () => {
    const category: CategorySubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'category',
      category: 'cluster',
      severities: [],
    };
    // Reading another mode's field fails the build: each arm carries exactly
    // the mode's own fields.
    // @ts-expect-error -- a category subscription has no resource id
    expect(category.resourceId).toBeUndefined();
    // @ts-expect-error -- a category subscription has no custom expression
    expect(category.advancedFilter).toBeUndefined();

    const custom: CustomSubscriptionWizardValues = {
      name: '',
      target: '',
      mode: 'custom',
      advancedFilter: 'this.spec.severity == 2',
    };
    // @ts-expect-error -- a custom expression carries no severity checkboxes
    expect(custom.severities).toBeUndefined();
    // @ts-expect-error -- a custom expression has no resource fields
    expect(custom.resourceType).toBeUndefined();
  });
});

describe('subscriptionSummary', () => {
  it('summarizes a category with one severity semantically', () => {
    expect(
      subscriptionSummary(
        {
          mode: 'category',
          category: 'computeInstance',
          severities: [NotificationSeverity.CRITICAL],
        },
        t,
      ),
    ).toBe('Virtual machines — failed only');
  });

  it('summarizes a category that matches all severities', () => {
    expect(subscriptionSummary({ mode: 'category', category: 'cluster', severities: [] }, t)).toBe(
      'Clusters — all severities',
    );
  });

  it('summarizes a specific resource with its id', () => {
    expect(
      subscriptionSummary(
        {
          mode: 'resource',
          resourceType: 'cluster',
          resourceId: 'prod-42',
          severities: [NotificationSeverity.CRITICAL],
        },
        t,
      ),
    ).toBe('Cluster prod-42 — failed only');
  });

  it('lists the labels when two severities are selected', () => {
    expect(
      subscriptionSummary(
        {
          mode: 'resource',
          resourceType: 'bareMetalInstance',
          resourceId: 'bm-1',
          severities: [NotificationSeverity.INFO, NotificationSeverity.WARNING],
        },
        t,
      ),
    ).toBe('Bare metal instance bm-1 — Info, Warning');
  });

  it('labels a custom expression', () => {
    expect(subscriptionSummary({ mode: 'custom', expression: 'this.spec.severity == 2' }, t)).toBe(
      'Custom expression',
    );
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
