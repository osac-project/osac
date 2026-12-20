import * as React from 'react';

import type { UserRole } from '@osac/ui-components/shellTypes';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { unauthenticatedEvent } from '@osac/ui-components/utils/unauthorizedError';

import { type LoginInfo, exchangeCode, fetchLoginInfo } from './oidc-session';
import { clearSessionExpiry, saveSessionExpiry, startSessionRefresh } from './session-refresh';

export const roleFromRoles = (roles: string[] = [], groups: string[] = []): UserRole => {
  if (groups.includes('admins') || roles.includes('cloud-provider-admin')) {
    return 'admin';
  }
  if (roles.includes('tenant-admin')) {
    return 'tenant-admin';
  }
  if (roles.includes('tenant-idp-manager')) {
    return 'tenant-idp-manager';
  }
  return 'tenant-user';
};

const readSession = async (): Promise<LoginInfo | null> => {
  if (window.location.pathname === '/callback') {
    const params = new URLSearchParams(window.location.search);
    const code = params.get('code');
    const state = params.get('state');
    const callbackError = params.get('error');
    if (callbackError) {
      throw new Error(params.get('error_description') ?? callbackError);
    }
    if (!code || !state) {
      throw new Error('Missing code or state in callback URL.');
    }
    const expiresIn = await exchangeCode(code, state);
    saveSessionExpiry(expiresIn);
  }

  return fetchLoginInfo();
};

export const useOIDCLogin = (): [
  string,
  UserRole,
  string,
  boolean,
  string | undefined,
  () => Promise<void>,
] => {
  const [session, setSession] = React.useState<LoginInfo | null>(null);
  const [error, setError] = React.useState<string>();
  const redirecting = React.useRef(false);
  const initialSession = React.useRef<Promise<LoginInfo | null> | null>(null);

  const startLogin = React.useCallback(async () => {
    if (redirecting.current) {
      return;
    }
    redirecting.current = true;
    setSession(null);
    setError(undefined);
    try {
      const redirectBase = encodeURIComponent(window.location.origin);
      const resp = await fetch(`/api/login?redirect_base=${redirectBase}`, {
        credentials: 'include',
      });
      if (!resp.ok) {
        throw new Error((await resp.text()) || `Failed to start login (HTTP ${resp.status})`);
      }
      const { url } = (await resp.json()) as { url?: string };
      if (!url) {
        throw new Error('No authorization URL returned by proxy');
      }
      window.location.href = url;
    } catch (err) {
      setError(getErrorMessage(err));
      redirecting.current = false;
    }
  }, []);

  React.useEffect(() => {
    let active = true;
    // StrictMode can mount the effect twice. A callback code can only be exchanged once.
    initialSession.current ??= readSession();
    void initialSession.current.then(
      (info) => {
        if (active && !redirecting.current) {
          if (info) {
            setSession(info);
          } else {
            void startLogin();
          }
        }
      },
      (err: unknown) => {
        if (active) {
          setError(getErrorMessage(err));
        }
      },
    );
    window.addEventListener(unauthenticatedEvent, startLogin);
    return () => {
      active = false;
      window.removeEventListener(unauthenticatedEvent, startLogin);
    };
  }, [startLogin]);

  React.useEffect(() => {
    if (!session) {
      return;
    }
    return startSessionRefresh(async (signal) => {
      const response = await fetch('/api/login/refresh', { credentials: 'include', signal });
      if (response.status === 401) {
        void startLogin();
        return;
      }
      if (!response.ok) {
        if (response.status >= 500) {
          throw new Error(`Session refresh failed (HTTP ${response.status})`);
        }
        return;
      }
      return ((await response.json()) as { expiresIn: number }).expiresIn;
    });
  }, [session, startLogin]);

  const logout = async () => {
    const resp = await fetch('/api/logout', { method: 'POST', credentials: 'include' });
    if (!resp.ok && resp.status !== 401) {
      throw new Error((await resp.text()) || `Logout failed (HTTP ${resp.status})`);
    }
    clearSessionExpiry();
    await startLogin();
  };

  return [
    session?.username ?? '',
    roleFromRoles(session?.roles, session?.groups),
    session?.tenantId ?? '',
    !session && error === undefined,
    error,
    logout,
  ];
};
