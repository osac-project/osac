import { navigateIfHubAuthRequired } from '../api/hubAuth';
import { PLUGIN_API_PREFIX } from './pluginConsoleService';

export const ensureHubAuth = async (signal: AbortSignal): Promise<boolean> => {
  const url = `${PLUGIN_API_PREFIX}/api/v1/hub-auth?returnTo=${encodeURIComponent(window.location.href)}`;
  const response = await fetch(url, { signal, headers: { Accept: 'application/json' }, credentials: 'same-origin' });
  if (response.ok) return false;
  const body: unknown = await response.json();
  signal.throwIfAborted();
  if (navigateIfHubAuthRequired(response, body)) return true;
  throw new Error(`The console answered with status ${response.status}.`);
};
