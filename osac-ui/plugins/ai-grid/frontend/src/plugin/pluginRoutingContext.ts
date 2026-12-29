import { createContext, useContext } from 'react';
import type { ApiRouting } from './apiRouting';

export const PluginRoutingContext = createContext<ApiRouting | undefined>(undefined);

export const usePluginRouting = () => useContext(PluginRoutingContext);
