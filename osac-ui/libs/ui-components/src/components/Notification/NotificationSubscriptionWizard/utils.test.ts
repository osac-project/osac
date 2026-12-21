import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import type { SubscriptionWizardValues } from './types';
import { filterSyntaxError } from '../webhookUrl';
import { matchSummary, selectedSeverities } from './utils';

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

describe('selectedSeverities', () => {
  it('returns nothing when no checkbox is set', () => {
    expect(
      selectedSeverities({
        name: '',
        target: '',
        severityInfo: false,
        severityWarning: false,
        severityCritical: false,
        advancedFilter: '',
      } satisfies SubscriptionWizardValues),
    ).toEqual([]);
  });
});

describe('matchSummary', () => {
  it('lists the selected severities in fixed order', () => {
    expect(
      matchSummary(
        {
          name: '',
          target: '',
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
