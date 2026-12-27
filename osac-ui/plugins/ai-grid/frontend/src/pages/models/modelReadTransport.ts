import type { Transport } from '@connectrpc/connect';
import { createContext, useContext } from 'react';

export const ModelReadTransportContext = createContext<Transport | undefined>(undefined);

export const useModelReadTransport = () => useContext(ModelReadTransportContext);

export const FULFILLMENT_MODEL_CATALOG_KEY = ['ai-grid', 'all-model-pages'] as const;

export const ModelWriteTransportContext = createContext<Transport | undefined>(undefined);

export const useModelWriteTransport = () => useContext(ModelWriteTransportContext);

export const mixedModelDeletionReason = 'Model and subscription APIs must use the same service to delete models.';
