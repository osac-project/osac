import { type ReactNode } from 'react';
import { act, renderHook, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  PluginDescriptorsContext,
  isContextProvider,
  useResolvedExtensions,
} from '@osac/extensions';
import type { PluginDescriptor } from '@osac/extensions';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

const loadRemote = vi.hoisted(() => vi.fn());

vi.mock('@module-federation/runtime', () => ({ loadRemote }));

import { FederatedContextProviders } from './FederatedContextProviders';

const Provider = ({ children }: { children: ReactNode }) => (
  <section data-testid="healthy-provider">{children}</section>
);

const descriptors: PluginDescriptor[] = [
  {
    apiVersion: 'osac.ui.plugin.v1',
    id: 'broken-plugin',
    name: 'Broken plugin',
    extensions: [
      {
        id: 'broken-plugin:0',
        type: 'osac.ui.extension.v1.ContextProvider',
        properties: { component: { $codeRef: 'Context' } },
      },
    ],
  },
  {
    apiVersion: 'osac.ui.plugin.v1',
    id: 'healthy-plugin',
    name: 'Healthy plugin',
    extensions: [
      {
        id: 'healthy-plugin:0',
        type: 'osac.ui.extension.v1.ContextProvider',
        properties: { component: { $codeRef: 'Context' } },
      },
    ],
  },
];

describe('FederatedContextProviders', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    loadRemote.mockReset();
  });

  it('skips a failed provider import while rendering healthy siblings and children', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    loadRemote.mockImplementation((specifier: string) => {
      if (specifier.startsWith('broken-plugin/')) {
        return Promise.reject(new Error('sensitive remote detail'));
      }
      return Promise.resolve({ default: Provider });
    });

    renderWithProviders(
      <PluginDescriptorsContext.Provider value={{ descriptors, isLoading: false }}>
        <FederatedContextProviders>
          <main>Application content</main>
        </FederatedContextProviders>
      </PluginDescriptorsContext.Provider>,
    );

    expect(await screen.findByText('Application content')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByTestId('healthy-provider')).toBeInTheDocument();
    await waitFor(() => {
      expect(consoleError).toHaveBeenCalledWith('OSAC UI context provider failed', {
        pluginId: 'broken-plugin',
        extensionId: 'broken-plugin:0',
        stage: 'resolve extension module',
        message: 'sensitive remote detail',
      });
    });
  });

  it('settles stalled extension loads independently and clears settled deadlines', async () => {
    vi.useFakeTimers();
    let markHealthyLoadStarted: () => void = () => undefined;
    const healthyLoadStarted = new Promise<void>((resolve) => {
      markHealthyLoadStarted = resolve;
    });
    loadRemote.mockImplementation((specifier: string) => {
      if (specifier.startsWith('broken-plugin/')) {
        return new Promise(() => undefined);
      }
      markHealthyLoadStarted();
      return Promise.resolve({ default: Provider });
    });

    const wrapper = ({ children }: { children: ReactNode }) => (
      <PluginDescriptorsContext.Provider value={{ descriptors, isLoading: false }}>
        {children}
      </PluginDescriptorsContext.Provider>
    );

    const { result } = renderHook(() => useResolvedExtensions(isContextProvider), { wrapper });
    await act(async () => {
      await healthyLoadStarted;
      await Promise.resolve();
    });

    expect(vi.getTimerCount()).toBe(2);
    expect(result.current[1]).toBe(true);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });

    expect(result.current[1]).toBe(false);
    expect(result.current[0]).toHaveLength(1);
    expect(result.current[0][0]?.pluginId).toBe('healthy-plugin');
    expect(result.current[2]).toEqual([
      {
        pluginId: 'broken-plugin',
        extensionId: 'broken-plugin:0',
        stage: 'resolve extension module',
        message: 'Extension resolution timed out after 10000 ms',
      },
    ]);
    expect(vi.getTimerCount()).toBe(0);
  });

  it('skips a provider that throws while rendering healthy siblings and children', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    loadRemote.mockImplementation((specifier: string) => {
      if (specifier.startsWith('broken-plugin/')) {
        return Promise.resolve({
          default: () => {
            throw new Error('private provider failure');
          },
        });
      }
      return Promise.resolve({ default: Provider });
    });

    renderWithProviders(
      <PluginDescriptorsContext.Provider value={{ descriptors, isLoading: false }}>
        <FederatedContextProviders>
          <main>Application content</main>
        </FederatedContextProviders>
      </PluginDescriptorsContext.Provider>,
    );

    expect(await screen.findByTestId('healthy-provider')).toBeInTheDocument();
    expect(screen.getByText('Application content')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(consoleError).toHaveBeenCalledWith('OSAC UI context provider failed', {
      pluginId: 'broken-plugin',
      extensionId: 'broken-plugin:0',
      stage: 'render context provider',
      error: expect.objectContaining({ message: 'private provider failure' }) as Error,
    });
  });
});
