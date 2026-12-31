import type { ReactElement, ReactNode } from 'react';
import { I18nextProvider } from 'react-i18next';
import { type InitialEntry, RouterProvider, createMemoryRouter } from 'react-router-dom';
import type { Transport } from '@connectrpc/connect';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { type RenderOptions, type RenderResult, render } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import userEvent from '@testing-library/user-event';
import i18n from 'i18next';

import { Capabilities, ServiceTier } from '@osac/types';

import {
  type MockApiFixtures,
  type MockTransportOverrides,
  type NotificationsCaller,
  createMockConnectTransport,
} from './createMockConnectTransport';
import en from '../../../i18n/locales/en/translation.json';
import { ApiProvider } from '../api/api-context';
import ToastProvider from '../components/Toast/ToastProvider';
import { SessionProvider } from '../hooks/use-session';
import type { UserRole } from '../shellTypes';

const createTestI18n = () => {
  const instance = i18n.createInstance();
  instance.init({
    initImmediate: false,
    lng: 'en',
    fallbackLng: 'en',
    resources: { en: { translation: en } },
    interpolation: { escapeValue: false },
  });
  return instance;
};

type TestSession = {
  role?: UserRole;
  username?: string;
  tenantId?: string;
};

export type TestProvidersProps = {
  children: ReactNode;
  apiFixtures?: MockApiFixtures;
  transport?: Transport;
  transportOverrides?: MockTransportOverrides;
  routerEntries?: InitialEntry[];
  session?: TestSession;
  queryClient?: QueryClient;
};

export const TestProviders = ({
  children,
  apiFixtures,
  transport: transportOverride,
  transportOverrides,
  routerEntries,
  session = {},
  queryClient: queryClientOverride,
}: TestProvidersProps) => {
  const i18nInstance = createTestI18n();
  const effectiveSession = {
    role: session.role ?? 'admin',
    username: session.username ?? 'test-user',
    tenantId: session.tenantId ?? 'test-tenant',
  };
  // The mock transport authenticates as the session's user the way the real
  // transport carries the signed-in identity; an explicit caller fixture wins.
  const notificationsCaller: NotificationsCaller = apiFixtures?.notificationsCaller ?? {
    username: effectiveSession.username,
    isPlatformAdmin: effectiveSession.role === 'admin',
    tenantAdminTenants:
      effectiveSession.role === 'tenant-admin' ? [effectiveSession.tenantId] : undefined,
  };
  const transport =
    transportOverride ??
    createMockConnectTransport(
      apiFixtures ? { ...apiFixtures, notificationsCaller } : { notificationsCaller },
      transportOverrides,
    );
  const queryClient =
    queryClientOverride ??
    new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
  // Keep the session's capabilities ready on the first render.
  queryClient.setQueryData([Capabilities.typeName, 'get', {}], {
    enabledServices: apiFixtures?.enabledServices ?? [
      ServiceTier.CAAS,
      ServiceTier.VMAAS,
      ServiceTier.BMAAS,
    ],
  });
  // A data router (rather than a plain <MemoryRouter>) is required so that
  // data-router-only hooks like useBlocker (used by LeaveFormConfirmation) work in tests.
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <SessionProvider
            role={effectiveSession.role}
            username={effectiveSession.username}
            tenantId={effectiveSession.tenantId}
          >
            {children}
          </SessionProvider>
        ),
      },
    ],
    { initialEntries: routerEntries },
  );

  return (
    <I18nextProvider i18n={i18nInstance}>
      <ApiProvider transport={transport}>
        <QueryClientProvider client={queryClient}>
          <ToastProvider>
            <RouterProvider router={router} />
          </ToastProvider>
        </QueryClientProvider>
      </ApiProvider>
    </I18nextProvider>
  );
};

export type RenderWithProvidersOptions = Omit<RenderOptions, 'wrapper'> & {
  apiFixtures?: MockApiFixtures;
  transport?: Transport;
  transportOverrides?: MockTransportOverrides;
  routerEntries?: InitialEntry[];
  session?: TestSession;
  queryClient?: QueryClient;
};

export type RenderWithProvidersResult = RenderResult & {
  user: UserEvent;
};

export const renderWithProviders = (
  ui: ReactElement,
  options: RenderWithProvidersOptions = {},
): RenderWithProvidersResult => {
  const {
    apiFixtures,
    transport,
    transportOverrides,
    routerEntries,
    session,
    queryClient,
    ...renderOptions
  } = options;

  const view = render(ui, {
    wrapper: ({ children }) => (
      <TestProviders
        apiFixtures={apiFixtures}
        transport={transport}
        transportOverrides={transportOverrides}
        routerEntries={routerEntries}
        session={session}
        queryClient={queryClient}
      >
        {children}
      </TestProviders>
    ),
    ...renderOptions,
  });

  return { ...view, user: userEvent.setup() };
};
