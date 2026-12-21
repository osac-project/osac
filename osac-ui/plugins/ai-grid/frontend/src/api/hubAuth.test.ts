// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { ensureHubAuth } from '../plugin/ensureHubAuth';
import { navigateIfHubAuthRequired } from './hubAuth';

const authorize = 'https://oauth.example/oauth/authorize?state=fixture';
const challenge = () => new Response(null, { status: 401, headers: { 'X-AI-Grid-Hub-Auth': 'required' } });

afterEach(() => {
  vi.unstubAllGlobals();
});

it('follows the BFF OAuth challenge without exposing a hub token', () => {
  const assign = vi.fn();
  vi.stubGlobal('location', { assign });
  expect(navigateIfHubAuthRequired(challenge(), { code: 'HUB_AUTH_REQUIRED', authorizationUrl: authorize })).toBe(true);
  expect(assign).toHaveBeenCalledWith(authorize);
});

it('ignores a challenge-shaped Perses response without the BFF header', () => {
  const assign = vi.fn();
  vi.stubGlobal('location', { assign });
  expect(
    navigateIfHubAuthRequired(new Response(null, { status: 401 }), {
      code: 'HUB_AUTH_REQUIRED',
      authorizationUrl: authorize,
    }),
  ).toBe(false);
  expect(assign).not.toHaveBeenCalled();
});

it.each(['javascript:void(0)', 'http://oauth.example/oauth/authorize', 'https://user@oauth.example/oauth/authorize'])(
  'rejects an invalid OAuth authorization URL (%s)',
  (authorizationUrl) => {
    const assign = vi.fn();
    vi.stubGlobal('location', { assign });
    expect(navigateIfHubAuthRequired(challenge(), { code: 'HUB_AUTH_REQUIRED', authorizationUrl })).toBe(false);
    expect(assign).not.toHaveBeenCalled();
  },
);

it('uses the authenticated plugin status endpoint with the exact Monitoring return URL', async () => {
  const href = 'https://ui.example/extensions/ai-grid/monitoring?dashboard=fleet#panel';
  const assign = vi.fn();
  const fetch = vi
    .fn()
    .mockResolvedValue(
      Response.json(
        { code: 'HUB_AUTH_REQUIRED', authorizationUrl: authorize },
        { status: 401, headers: { 'X-AI-Grid-Hub-Auth': 'required' } },
      ),
    );
  vi.stubGlobal('fetch', fetch);
  vi.stubGlobal('location', { href, assign });
  const signal = new AbortController().signal;
  await expect(ensureHubAuth(signal)).resolves.toBe(true);
  expect(fetch).toHaveBeenCalledWith(
    `/api/plugin/ai-grid-provider-console/api/v1/hub-auth?returnTo=${encodeURIComponent(href)}`,
    { signal, headers: { Accept: 'application/json' }, credentials: 'same-origin' },
  );
  expect(assign).toHaveBeenCalledWith(authorize);
});
