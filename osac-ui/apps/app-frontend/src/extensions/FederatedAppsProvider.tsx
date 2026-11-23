import { type ReactNode } from 'react';
import { registerRemotes, satisfy } from '@module-federation/runtime';
import { useQuery } from '@tanstack/react-query';

import {
  PluginDescriptor,
  PluginDescriptorsContext,
  parsePluginDescriptor,
} from '@osac/extensions';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { moduleFederationShared } from './module-federation-shared';

type PluginSource = {
  id: string;
  url: string;
};

type PluginRemote = {
  descriptor: PluginDescriptor;
  entryUrl: string;
};

type RemoteRegistration = {
  name: string;
  entry: string;
  type: 'module';
};

const EMPTY_PLUGIN_DESCRIPTORS: PluginDescriptor[] = [];
const PLUGIN_RESOURCE_TIMEOUT_MS = 10_000;

const logPluginFailure = (pluginId: string, stage: string, error: unknown): void => {
  // eslint-disable-next-line no-console -- plugin load diagnostics are requested in the browser console
  console.error('OSAC UI plugin failed', {
    pluginId,
    stage,
    message: getErrorMessage(error),
  });
};

const fetchPluginText = async (url: URL, resourceName: string): Promise<string> => {
  const controller = new AbortController();
  const timeoutId = setTimeout(
    () => controller.abort(new Error(`${resourceName} request timed out`)),
    PLUGIN_RESOURCE_TIMEOUT_MS,
  );

  try {
    const response = await fetch(url, { signal: controller.signal });

    if (!response.ok) {
      throw new Error(`HTTP ${response.status}`);
    }

    return await response.text();
  } finally {
    clearTimeout(timeoutId);
  }
};

const validateSharedVersions = (manifestText: string): void => {
  let manifest: { shared?: { name?: string; version?: string; singleton?: boolean }[] };
  try {
    manifest = JSON.parse(manifestText) as typeof manifest;
  } catch {
    throw new Error('Module Federation manifest is not valid JSON');
  }

  if (!Array.isArray(manifest?.shared)) {
    throw new Error('Module Federation manifest has no shared dependency list');
  }

  for (const [name, shareConfig] of Object.entries(moduleFederationShared)) {
    const pluginDependency = manifest.shared.find((dependency) => dependency?.name === name);
    if (!pluginDependency) {
      continue;
    }
    if (shareConfig.singleton && pluginDependency.singleton !== true) {
      throw new Error(`Plugin ${name} must also mark this shared dependency as a singleton`);
    }
    if (
      typeof pluginDependency.version !== 'string' ||
      !satisfy(pluginDependency.version, shareConfig.requiredVersion)
    ) {
      throw new Error(
        `Plugin ${name} version ${String(pluginDependency.version)} does not satisfy ` +
          `OSAC UI requirement ${shareConfig.requiredVersion}`,
      );
    }
  }
};

export const registerPluginRemotes = (
  remotes: PluginRemote[],
  registerRemote: (remote: RemoteRegistration) => void,
): PluginDescriptor[] => {
  const descriptors: PluginDescriptor[] = [];

  remotes.forEach(({ descriptor, entryUrl }) => {
    try {
      registerRemote({ name: descriptor.id, entry: entryUrl, type: 'module' });
      descriptors.push(descriptor);
    } catch (error) {
      logPluginFailure(descriptor.id, 'register remote', error);
    }
  });

  return descriptors;
};

const loadPluginDescriptors = async (): Promise<PluginDescriptor[]> => {
  let sources: PluginSource[];
  try {
    const sourcesResponse = await fetch('/api/plugins');

    if (!sourcesResponse.ok) {
      throw new Error(`HTTP ${sourcesResponse.status}`);
    }

    sources = (await sourcesResponse.json()) as PluginSource[];
  } catch (error) {
    logPluginFailure('plugin-registry', 'fetch plugin list', error);
    return [];
  }

  const attempts = await Promise.all(
    sources.map(async (source) => {
      let stage = 'resolve plugin URL';
      try {
        const pluginBaseUrl = new URL(source.url.endsWith('/') ? source.url : `${source.url}/`);
        const descriptorUrl = new URL('./osac-plugin.json', pluginBaseUrl);
        stage = 'fetch plugin descriptor';
        const descriptorText = await fetchPluginText(descriptorUrl, 'Plugin descriptor');

        stage = 'validate plugin descriptor';
        const descriptor = parsePluginDescriptor(descriptorText, source.id);

        const entryUrl = new URL('./mf-manifest.json', pluginBaseUrl);
        stage = 'fetch Module Federation manifest';
        const manifestText = await fetchPluginText(entryUrl, 'Module Federation manifest');

        stage = 'validate shared dependency versions';
        validateSharedVersions(manifestText);

        return {
          descriptor,
          entryUrl: entryUrl.href,
        } satisfies PluginRemote;
      } catch (error) {
        logPluginFailure(source.id, stage, error);
        return null;
      }
    }),
  );

  const remotes = attempts.filter((attempt): attempt is PluginRemote => attempt !== null);
  return registerPluginRemotes(remotes, (remote) => registerRemotes([remote]));
};

export const FederatedAppsProvider = ({ children }: { children: ReactNode }) => {
  const { data = EMPTY_PLUGIN_DESCRIPTORS, isLoading } = useQuery({
    queryKey: ['pluginDescriptors'],
    queryFn: loadPluginDescriptors,
    staleTime: Infinity,
    gcTime: Infinity,
    refetchOnMount: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: false,
  });

  return (
    <PluginDescriptorsContext.Provider
      value={{
        descriptors: data,
        isLoading,
      }}
    >
      {children}
    </PluginDescriptorsContext.Provider>
  );
};
