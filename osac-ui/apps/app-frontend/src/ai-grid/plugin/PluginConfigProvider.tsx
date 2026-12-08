import { useQuery } from '@tanstack/react-query';

import { pluginConsoleService } from './pluginConsoleService';
import { ServiceError } from '../api/ConsoleService';
import { ConsoleSessionContext, useConsoleSession } from '../context/useConsoleSession';

export const PluginConfigProvider: React.FC<React.PropsWithChildren> = ({ children }) => {
  const session = useConsoleSession();
  const {
    data: config,
    error: configError,
    refetch,
  } = useQuery({
    queryKey: ['ai-grid', 'console-config'],
    queryFn: async () => {
      try {
        return await pluginConsoleService.getConfig();
      } catch (error) {
        if (error instanceof ServiceError && error.isUnauthenticated) {
          session.checkSession?.();
        }
        throw error;
      }
    },
    retry: false,
  });

  return (
    <ConsoleSessionContext.Provider
      value={{
        ...session,
        config,
        configError: configError ?? undefined,
        reloadConfig: async () => void (await refetch()),
      }}
    >
      {children}
    </ConsoleSessionContext.Provider>
  );
};
