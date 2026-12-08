import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useMatch } from 'react-router-dom';
import { QueryClient } from '@tanstack/react-query';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { PLUGIN_API_PREFIX, pluginConsoleService } from './pluginConsoleService';
import { PluginNotifications } from './PluginNotifications';
import { AI_GRID_PATH } from './pluginPaths';
import { BackendProvider } from '../api/connect/BackendProvider';
import { createConsoleTransport } from '../api/connect/transport';
import type { ConsoleSession } from '../context/useConsoleSession';
import { ConsoleSessionContext } from '../context/useConsoleSession';
import { BackgroundWritesProvider } from '../notifications/BackgroundWritesProvider';
import { NotificationsProvider } from '../notifications/NotificationsProvider';
import { NotificationWatcherProvider } from '../notifications/NotificationWatcherProvider';
import { browserStorage } from '../utilities/signInAgain';

type State = Pick<ConsoleSession, 'user' | 'userLoaded' | 'userError'>;

interface AIGridContextProviderProps {
  route: ReactNode;
  children: (route: ReactNode) => ReactNode;
}

const AIGridContextProvider = ({ route, children }: AIGridContextProviderProps) => {
  const { t } = useTranslation();
  const [{ user, userLoaded, userError }, setState] = useState<State>({ userLoaded: false });
  const [queryClient] = useState(() => new QueryClient());
  const request = useRef<{ generation: number; owner?: string }>({ generation: 0 });
  const inAIGrid = !!useMatch(`${AI_GRID_PATH}/*`);

  const loadUser = useCallback(async () => {
    const pending = request.current;
    const generation = ++pending.generation;
    let session: State;
    try {
      session = { user: await pluginConsoleService.getUser(), userLoaded: true };
    } catch (cause) {
      session = {
        userLoaded: true,
        userError:
          cause instanceof Error ? cause : new Error(t('Unable to load the signed-in user.')),
      };
    }
    if (pending.generation !== generation) {
      return;
    }
    const owner = session.user?.isProviderAdmin ? session.user.username : undefined;
    if (owner !== pending.owner) {
      queryClient.clear();
      pending.owner = owner;
    }
    setState(session);
  }, [queryClient, t]);

  useEffect(() => {
    if (inAIGrid) {
      void loadUser();
    }
  }, [inAIGrid, loadUser]);

  useEffect(() => {
    const pending = request.current;
    return () => {
      pending.generation++;
    };
  }, []);

  const session = useMemo(
    () => ({ user, userLoaded, userError, checkSession: loadUser }),
    [user, userLoaded, userError, loadUser],
  );
  const owner = user?.isProviderAdmin ? user.username : undefined;
  const transport = useMemo(
    () =>
      createConsoleTransport({
        checkSession: loadUser,
        baseUrl: window.location.origin + PLUGIN_API_PREFIX,
      }),
    [loadUser],
  );

  // Keep pending writes and the query cache alive across OSAC navigation.
  return (
    <ConsoleSessionContext.Provider value={session}>
      <NotificationsProvider storage={browserStorage} owner={owner}>
        <NotificationWatcherProvider>
          <BackgroundWritesProvider
            storage={browserStorage}
            owner={owner}
            routePrefix={AI_GRID_PATH}
            queryClient={queryClient}
            transport={transport}
          >
            {owner && <PluginNotifications showTrigger={inAIGrid} />}
            {children(
              <BackendProvider
                checkSession={loadUser}
                queryClient={queryClient}
                transport={transport}
              >
                {route}
              </BackendProvider>,
            )}
          </BackgroundWritesProvider>
        </NotificationWatcherProvider>
      </NotificationsProvider>
    </ConsoleSessionContext.Provider>
  );
};

export default AIGridContextProvider;
