import type { Transport } from '@connectrpc/connect';
import { createContext, useContext } from 'react';

export const FulfillmentTransportContext = createContext<Transport | undefined>(undefined);

export const useFulfillmentTransport = (): Transport => {
  const transport = useContext(FulfillmentTransportContext);
  if (!transport) {
    throw new Error('The OSAC Fulfillment transport requires the AI grid plugin context.');
  }
  return transport;
};
