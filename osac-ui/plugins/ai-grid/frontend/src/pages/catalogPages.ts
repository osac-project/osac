import { createContext, useContext } from 'react';

type CatalogPages = {
  modelsPath: string;
  subscriptionsPath: string;
  modelMapPath?: string;
  showSkeleton?: boolean;
};

export const CatalogPagesContext = createContext<CatalogPages>({
  modelsPath: '/models',
  subscriptionsPath: '/subscriptions',
  modelMapPath: '/ai-grid',
});

export const useCatalogPages = () => useContext(CatalogPagesContext);
