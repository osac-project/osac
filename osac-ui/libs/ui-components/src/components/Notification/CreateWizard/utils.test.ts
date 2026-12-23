import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { NotificationKind } from '@osac/types';

import type { SubscriptionWizardValues } from './types';
import { filterSyntaxError } from '../webhookUrl';
import {
  composeSubscriptionFilter,
  matchSummary,
  selectedKinds,
  selectedSeverities,
} from './utils';

const t = ((key: string) => key) as unknown as TFunction;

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

describe('selectedKinds', () => {
  it('returns nothing when no kind checkbox is set', () => {
    expect(
      selectedKinds({
        name: '',
        target: '',
        kindEvent: false,
        kindQuota: false,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '',
      }),
    ).toEqual([]);
  });

  it('returns the kinds in canonical order', () => {
    expect(
      selectedKinds({
        name: '',
        target: '',
        kindBilling: true,
        kindEvent: true,
        kindMeter: true,
        kindQuota: true,
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '',
      }),
    ).toEqual([
      NotificationKind.EVENT,
      NotificationKind.QUOTA,
      NotificationKind.METER,
      NotificationKind.BILLING,
    ]);
  });
});

describe('matchSummary', () => {
  it('returns nothing when no checkbox is set', () => {
    expect(
      selectedSeverities({
        name: '',
        target: '',
        kindEvent: false,
        kindQuota: false,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '',
      } satisfies SubscriptionWizardValues),
    ).toEqual([]);
  });
});

describe('composeSubscriptionFilter', () => {
  it('falls back to the severities when the advanced filter is only whitespace', () => {
    expect(
      composeSubscriptionFilter({
        name: '',
        target: '',
        kindEvent: false,
        kindQuota: false,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: true,
        severityCritical: true,
        advancedFilter: '    ',
      }),
    ).toBe('this.spec.severity in [2, 3]');
  });

  it('composes a kind-only filter', () => {
    expect(
      composeSubscriptionFilter({
        name: '',
        target: '',
        kindEvent: false,
        kindQuota: true,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '',
      }),
    ).toBe('this.spec.kind in [2]');
  });

  it('composes kind and severity clauses together', () => {
    expect(
      composeSubscriptionFilter({
        name: '',
        target: '',
        kindEvent: true,
        kindQuota: true,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: true,
        severityCritical: true,
        advancedFilter: '',
      }),
    ).toBe('this.spec.kind in [1, 2] && this.spec.severity in [2, 3]');
  });

  it('trims the advanced filter before returning it', () => {
    expect(
      composeSubscriptionFilter({
        name: '',
        target: '',
        kindEvent: false,
        kindQuota: false,
        kindMeter: false,
        kindBilling: false,
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '  this.spec.severity == 2  ',
      }),
    ).toBe('this.spec.severity == 2');
  });
});

describe('matchSummary', () => {
  it('lists the selected severities in fixed order', () => {
    expect(
      matchSummary(
        {
          name: '',
          target: '',
          kindEvent: false,
          kindQuota: false,
          kindMeter: false,
          kindBilling: false,
          severityInfo: true,
          severityWarning: false,
          severityCritical: true,
          advancedFilter: '',
        },
        t,
      ),
    ).toBe('Info, Critical');
  });

  it('returns the raw advanced filter verbatim', () => {
    expect(
      matchSummary(
        {
          name: '',
          target: '',
          kindEvent: false,
          kindQuota: false,
          kindMeter: false,
          kindBilling: false,
          severityInfo: true,
          severityWarning: true,
          severityCritical: true,
          advancedFilter: 'this.spec.severity == 2',
        },
        t,
      ),
    ).toBe('this.spec.severity == 2');
  });
});
