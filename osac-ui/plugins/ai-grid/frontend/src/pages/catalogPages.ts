import { createContext, useContext } from 'react';
import { modelPath } from './models/modelUtils';

type CatalogPages = {
  modelsPath: string;
  modelDeployPath: string;
  modelViewPath: (id: string) => string;
  modelEditPath: (id: string) => string;
  subscriptionsPath: string;
  modelMapPath?: string;
  showSkeleton?: boolean;
};

export const CatalogPagesContext = createContext<CatalogPages>({
  modelsPath: '/models',
  modelDeployPath: '/models/deploy',
  modelViewPath: (id) => modelPath({ id }),
  modelEditPath: (id) => `${modelPath({ id })}/edit`,
  subscriptionsPath: '/subscriptions',
  modelMapPath: '/ai-grid',
});

export const useCatalogPages = () => useContext(CatalogPagesContext);
