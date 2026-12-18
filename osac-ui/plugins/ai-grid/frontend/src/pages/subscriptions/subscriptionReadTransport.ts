import type { Transport } from '@connectrpc/connect';
import { createContext, useContext } from 'react';
import { useModelReadTransport } from '../models/modelReadTransport';

export const SubscriptionReadTransportContext = createContext<Transport | undefined>(undefined);
export const useSubscriptionReadTransport = () => useContext(SubscriptionReadTransportContext);

export const useSharedCatalogSource = () => {
  const models = useModelReadTransport();
  const subscriptions = useSubscriptionReadTransport();
  return !!models === !!subscriptions;
};

export const SubscriptionWriteTransportContext = createContext<Transport | undefined>(undefined);
export const useSubscriptionWriteTransport = () => useContext(SubscriptionWriteTransportContext);

export const FULFILLMENT_SUBSCRIPTION_CATALOG_KEY = ['ai-grid', 'all-subscription-pages'] as const;
