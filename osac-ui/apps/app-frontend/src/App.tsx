import { Navigate, Route, Routes } from 'react-router-dom';
import {
  Bullseye,
  Button,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  Spinner,
} from '@patternfly/react-core';
import { useQuery } from '@tanstack/react-query';

import VmConsolePage from '@osac/ui-components/components/vm/VmConsolePage';
import { SessionProvider, useSession } from '@osac/ui-components/hooks/use-session';

import { AI_GRID_ENABLED_PATH } from './ai-grid/plugin/pluginPaths';
import { FederatedContextProviders } from './extensions/FederatedContextProviders';
import { useOIDCLogin } from './hooks/oidc-login';
import { AppShell } from './shell/AppShell';
import { defaultRouteForRole } from './shell/shellRoutes';

const LoggedInHomeRedirect = () => {
  const { role } = useSession();
  return <Navigate to={defaultRouteForRole(role)} replace />;
};

const fetchAIGridEnabled = async (signal: AbortSignal) => {
  const response = await fetch(AI_GRID_ENABLED_PATH, { signal });
  if (!response.ok) {
    return false;
  }
  const payload: unknown = await response.json();
  return (
    typeof payload === 'object' &&
    payload !== null &&
    'enabled' in payload &&
    payload.enabled === true
  );
};

const App = () => {
  const [username, role, tenantId, isLoading, error, logout] = useOIDCLogin();

  const aiGrid = useQuery({
    queryKey: ['ai-grid-enabled'],
    queryFn: ({ signal }) => fetchAIGridEnabled(signal),
    staleTime: Infinity,
    refetchInterval: false,
    retry: false,
  });

  if (isLoading) {
    return (
      <Bullseye>
        <Spinner size="xl" />
      </Bullseye>
    );
  }

  if (error) {
    return (
      <Bullseye>
        <EmptyState titleText="Sign-in failed" headingLevel="h4">
          <EmptyStateBody>{error}</EmptyStateBody>
          <EmptyStateFooter>
            <EmptyStateActions>
              <Button variant="primary">Retry</Button>
            </EmptyStateActions>
          </EmptyStateFooter>
        </EmptyState>
      </Bullseye>
    );
  }

  return (
    <SessionProvider role={role} username={username} tenantId={tenantId}>
      <FederatedContextProviders>
        <Routes>
          <Route path="/" element={<LoggedInHomeRedirect />} />

          {role !== 'admin' && <Route path="/vms/:id/console" element={<VmConsolePage />} />}

          <Route
            path="/*"
            element={
              <AppShell
                logout={logout}
                aiGridEnabled={aiGrid.data ?? false}
                aiGridLoading={aiGrid.isPending}
              />
            }
          />
        </Routes>
      </FederatedContextProviders>
    </SessionProvider>
  );
};

export default App;
