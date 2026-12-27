import { HttpConsoleService } from '../api/HttpConsoleService';
import { PERSES_API } from '../api/monitoring';
import type { ConsoleConfig } from '../api/types';

export const PLUGIN_API_PREFIX = '/api/plugin/ai-grid-provider-console';

export const PLUGIN_PERSES_API = `${PLUGIN_API_PREFIX}${PERSES_API}`;

export const pluginConsoleService = new HttpConsoleService(undefined, `${PLUGIN_API_PREFIX}/api/v1`, PLUGIN_PERSES_API);

export const getPluginConfig = () => pluginConsoleService.request<ConsoleConfig>('GET', '/provider-config');
