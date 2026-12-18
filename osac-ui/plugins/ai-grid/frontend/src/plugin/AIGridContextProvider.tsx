import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useMatch } from 'react-router-dom';
import { QueryClient } from '@tanstack/react-query';
import { BackendProvider } from '../api/connect/BackendProvider';
import type { ConsoleSession } from '../context/useConsoleSession';
import { ConsoleSessionContext } from '../context/useConsoleSession';
import { BackgroundWritesProvider } from '../notifications/BackgroundWritesProvider';
import { NotificationsProvider } from '../notifications/NotificationsProvider';
import { NotificationWatcherProvider } from '../notifications/NotificationWatcherProvider';
import { browserStorage } from '../utilities/signInAgain';
import { PluginNotifications } from './PluginNotifications';
import { PLUGIN_API_PREFIX, pluginConsoleService } from './pluginConsoleService';
import { AI_GRID_PATH, pluginActionPath, storedPluginActionPath } from './pluginPaths';

type State = Pick<ConsoleSession, 'user' | 'userLoaded' | 'userError'>;

const AIGridContextProvider: React.FC<React.PropsWithChildren> = ({ children }) => {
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
        userError: cause instanceof Error ? cause : new Error('Unable to load the signed-in user.'),
      };
    }
    if (pending.generation !== generation) return;
    const owner = session.user?.isProviderAdmin ? session.user.username : undefined;
    if (owner !== pending.owner) {
      queryClient.clear();
      pending.owner = owner;
    }
    setState(session);
  }, [queryClient]);

  useEffect(() => {
    if (inAIGrid) void loadUser();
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

  // OSAC remounts the route on navigation. Keep the query cache and writes above its routes.
  return (
    <ConsoleSessionContext.Provider value={session}>
      <BackendProvider
        checkSession={loadUser}
        baseUrl={`${window.location.origin}${PLUGIN_API_PREFIX}`}
        queryClient={queryClient}
      >
        <NotificationsProvider
          storage={browserStorage}
          owner={owner}
          actionPath={pluginActionPath}
          storedActionPath={storedPluginActionPath}
        >
          <NotificationWatcherProvider>
            <BackgroundWritesProvider storage={browserStorage} owner={owner}>
              {owner && <PluginNotifications showTrigger={inAIGrid} />}
              {children}
            </BackgroundWritesProvider>
          </NotificationWatcherProvider>
        </NotificationsProvider>
      </BackendProvider>
    </ConsoleSessionContext.Provider>
  );
};

export default AIGridContextProvider;
