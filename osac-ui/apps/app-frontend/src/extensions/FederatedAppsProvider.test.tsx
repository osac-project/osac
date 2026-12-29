import { registerRemotes } from '@module-federation/runtime';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, render } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { PluginDescriptor } from '@osac/extensions';

import { FederatedAppsProvider, registerPluginRemotes } from './FederatedAppsProvider';

vi.mock('@module-federation/runtime', () => ({ registerRemotes: vi.fn() }));

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const descriptor = (id: string): PluginDescriptor => ({
  apiVersion: 'osac.ui.plugin.v1',
  id,
  name: id,
  extensions: [],
});

describe('registerPluginRemotes', () => {
  it('keeps healthy plugins when one remote registration fails and logs that plugin failure', () => {
    const registerRemote = vi.fn(({ name }: { name: string }) => {
      if (name === 'broken') {
        throw new Error('remote registration failed');
      }
    });
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);

    const result = registerPluginRemotes(
      [
        { descriptor: descriptor('healthy'), entryUrl: 'https://healthy.example/mf-manifest.json' },
        { descriptor: descriptor('broken'), entryUrl: 'https://broken.example/mf-manifest.json' },
      ],
      registerRemote,
    );

    expect(result.map(({ id }) => id)).toEqual(['healthy']);
    expect(registerRemote).toHaveBeenCalledTimes(2);
    expect(consoleError).toHaveBeenCalledWith('OSAC UI plugin failed', {
      pluginId: 'broken',
      stage: 'register remote',
      message: 'remote registration failed',
    });

    consoleError.mockRestore();
  });
});

describe('FederatedAppsProvider', () => {
  it.each(['fetch', 'response body'] as const)(
    'aborts a descriptor %s that exceeds its deadline and registers healthy sources',
    async (stalledStage) => {
      vi.useFakeTimers();
      const descriptorBody = JSON.stringify({
        apiVersion: 'osac.ui.plugin.v1',
        id: 'healthy',
        name: 'healthy',
        extensions: [],
      });
      let markStalledOperationStarted: () => void = () => undefined;
      const stalledOperationStarted = new Promise<void>((resolve) => {
        markStalledOperationStarted = resolve;
      });
      let stalledSignal: AbortSignal | undefined;
      const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = input instanceof Request ? input.url : input.toString();
        if (url === '/api/plugins') {
          return Promise.resolve({
            ok: true,
            json: () =>
              Promise.resolve([
                { id: 'stalled', url: 'https://stalled.example' },
                { id: 'healthy', url: 'https://healthy.example' },
              ]),
          } as Response);
        }

        if (url.includes('stalled.example')) {
          stalledSignal = init?.signal ?? undefined;
          if (stalledStage === 'fetch') {
            markStalledOperationStarted();
            return new Promise<Response>((_resolve, reject) => {
              stalledSignal?.addEventListener('abort', () => reject(new Error('aborted')), {
                once: true,
              });
            });
          }

          return Promise.resolve({
            ok: true,
            text: () => {
              markStalledOperationStarted();
              return new Promise<string>((_resolve, reject) => {
                stalledSignal?.addEventListener('abort', () => reject(new Error('aborted')), {
                  once: true,
                });
              });
            },
          } as Response);
        }

        const responseText = url.endsWith('/mf-manifest.json')
          ? JSON.stringify({ shared: [] })
          : descriptorBody;

        return Promise.resolve({
          ok: true,
          text: () => Promise.resolve(responseText),
        } as Response);
      });
      vi.stubGlobal('fetch', fetchMock);
      vi.spyOn(console, 'error').mockImplementation(() => undefined);

      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <QueryClientProvider client={queryClient}>
          <FederatedAppsProvider>Plugin host</FederatedAppsProvider>
        </QueryClientProvider>,
      );

      await act(async () => stalledOperationStarted);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });

      expect(stalledSignal?.aborted).toBe(true);
      expect(registerRemotes).toHaveBeenCalledWith([
        {
          name: 'healthy',
          entry: 'https://healthy.example/mf-manifest.json',
          type: 'module',
        },
      ]);
    },
  );
});
