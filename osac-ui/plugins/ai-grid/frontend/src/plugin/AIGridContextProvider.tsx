import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useMatch } from 'react-router-dom';
import { Code, ConnectError } from '@connectrpc/connect';
import { createConsoleTransport } from '../api/connect/transport';
import { QueryClient } from '@tanstack/react-query';
import { createConsoleTransport } from '../api/connect/transport';
import { BackendProvider } from '../api/connect/BackendProvider';
import type { ConsoleSession } from '../context/useConsoleSession';
import { ConsoleSessionContext, useConsoleSession } from '../context/useConsoleSession';
import { BackgroundWritesProvider } from '../notifications/BackgroundWritesProvider';
import { NotificationsProvider } from '../notifications/NotificationsProvider';
import { NotificationWatcherProvider } from '../notifications/NotificationWatcherProvider';
import { browserStorage } from '../utilities/signInAgain';
import type { WriteSubject } from '../notifications/writeText';
import { groupForWrite, writesArePaused } from './apiRouting';
import { PluginConfigProvider } from './PluginConfigProvider';
import { PluginNotifications } from './PluginNotifications';
import { PLUGIN_API_PREFIX, pluginConsoleService } from './pluginConsoleService';
import { AI_GRID_PATH, pluginActionPath, storedPluginActionPath } from './pluginPaths';
import { usePluginRouting } from './pluginRoutingContext';

type State = Pick<ConsoleSession, 'user' | 'userLoaded' | 'userError'>;

const PluginWrites = ({ children, inAIGrid }: React.PropsWithChildren<{ inAIGrid: boolean }>) => {
  const { user, checkSession } = useConsoleSession();
  const fulfillmentTransport = useMemo(
    () =>
      createConsoleTransport({
        baseUrl: `${window.location.origin}/api/fulfillment`,
        checkSession,
      }),
    [checkSession],
  );
  const owner = user?.isProviderAdmin ? user.username : undefined;
  const routing = usePluginRouting();
  const currentRouting = useRef(routing);
  useLayoutEffect(() => {
    currentRouting.current = routing;
  }, [routing]);
  const recoveryPolicy = useMemo(
    () => ({
      canReplayCreate: (subject: WriteSubject) => {
        const group = groupForWrite[subject];
        const policy = currentRouting.current;
        if (!policy) return undefined;
        return policy[group] === 'provider' && !writesArePaused(policy, group);
      },
      canRecordVerifiedOutcome: (subject: WriteSubject) =>
        currentRouting.current?.writesPaused.includes(groupForWrite[subject]) ?? false,
    }),
    [],
  );
  const canReadPublic = import.meta.env.DEV && !!owner && !!routing;
  const fulfillmentStatusTransport = useMemo(
    () =>
      canReadPublic
        ? createConsoleTransport({
            baseUrl: `${window.location.origin}/api/fulfillment`,
            checkSession,
            guards: [
              (next) => (request) => {
                if (
                  !['osac.public.v1.Models', 'osac.public.v1.Subscriptions'].includes(request.service.typeName) ||
                  request.method.name !== 'Get'
                ) {
                  throw new ConnectError(
                    'Only public model and subscription status checks are allowed on this connection.',
                    Code.PermissionDenied,
                  );
                }
                return next(request);
              },
            ],
          })
        : undefined,
    [canReadPublic, checkSession],
  );
  return (
    <NotificationsProvider
      storage={browserStorage}
      owner={owner}
      actionPath={pluginActionPath}
      storedActionPath={storedPluginActionPath}
    >
      <NotificationWatcherProvider>
        <BackgroundWritesProvider
          storage={browserStorage}
          owner={owner}
          recoveryPolicy={recoveryPolicy}
          fulfillmentStatusTransport={fulfillmentStatusTransport}
          fulfillmentTransport={fulfillmentTransport}
        >
          {owner && <PluginNotifications showTrigger={inAIGrid} />}
          {children}
        </BackgroundWritesProvider>
      </NotificationWatcherProvider>
    </NotificationsProvider>
  );
};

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
  // OSAC remounts the route on navigation. Keep the query cache and writes above its routes.
  return (
    <ConsoleSessionContext.Provider value={session}>
      <BackendProvider
        checkSession={loadUser}
        baseUrl={`${window.location.origin}${PLUGIN_API_PREFIX}`}
        queryClient={queryClient}
      >
        <PluginConfigProvider>
          <PluginWrites inAIGrid={inAIGrid}>{children}</PluginWrites>
        </PluginConfigProvider>
      </BackendProvider>
    </ConsoleSessionContext.Provider>
  );
};

export default AIGridContextProvider;
