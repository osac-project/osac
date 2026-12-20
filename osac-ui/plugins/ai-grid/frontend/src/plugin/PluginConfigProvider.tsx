import { useQuery } from '@tanstack/react-query';
import { ServiceError } from '../api/ConsoleService';
import { ConsoleSessionContext, useConsoleSession } from '../context/useConsoleSession';
import { parseApiRouting } from './apiRouting';
import { getPluginConfig } from './pluginConsoleService';
import { PluginRoutingContext } from './pluginRoutingContext';

export const PluginConfigProvider: React.FC<React.PropsWithChildren> = ({ children }) => {
  const session = useConsoleSession();
  const {
    data,
    error: configError,
    refetch,
  } = useQuery({
    queryKey: ['ai-grid', 'console-config', session.user?.username],
    queryFn: async () => {
      try {
        const config = await getPluginConfig();
        return { config, routing: parseApiRouting(config.apiRouting) };
      } catch (error) {
        if (error instanceof ServiceError && error.isUnauthenticated) session.checkSession?.();
        throw error;
      }
    },
    retry: false,
    enabled: !!session.user?.isProviderAdmin,
    refetchInterval: 30_000,
  });

  return (
    <ConsoleSessionContext.Provider
      value={{
        ...session,
        config: data?.config,
        configError: configError ?? undefined,
        reloadConfig: async () => void (await refetch()),
      }}
    >
      <PluginRoutingContext.Provider value={configError ? undefined : data?.routing}>
        {children}
      </PluginRoutingContext.Provider>
    </ConsoleSessionContext.Provider>
  );
};
