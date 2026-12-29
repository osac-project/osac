import { describe, expect, it } from 'vitest';

import { MAX_FILTER_LENGTH, filterSyntaxError, isValidWebhookUrl } from './webhookUrl';

describe('isValidWebhookUrl', () => {
  it('accepts an https URL without userinfo', () => {
    expect(isValidWebhookUrl('https://hooks.example.com/abc')).toBe(true);
  });

  it('rejects http URLs', () => {
    expect(isValidWebhookUrl('http://hooks.example.com/abc')).toBe(false);
  });

  it('rejects URLs with a username or password', () => {
    expect(isValidWebhookUrl('https://u:p@hooks.example.com/')).toBe(false);
    expect(isValidWebhookUrl('https://u@hooks.example.com/')).toBe(false);
  });

  it('rejects URLs with control characters or whitespace', () => {
    expect(isValidWebhookUrl('https://hooks.example.com/\tabc')).toBe(false);
    expect(isValidWebhookUrl('https://hooks.example.com/ abc')).toBe(false);
    expect(isValidWebhookUrl('https://hooks.example.com/\nabc')).toBe(false);
    expect(isValidWebhookUrl('https://hooks.example.com/\u007fabc')).toBe(false);
  });

  it('rejects unparseable input', () => {
    expect(isValidWebhookUrl('not a url')).toBe(false);
    expect(isValidWebhookUrl('')).toBe(false);
    expect(isValidWebhookUrl('https://')).toBe(false);
  });
});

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

  it('caps the filter length at the server limit', () => {
    expect(MAX_FILTER_LENGTH).toBe(2048);
  });
});
