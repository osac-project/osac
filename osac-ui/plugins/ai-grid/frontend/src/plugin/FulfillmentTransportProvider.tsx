import { useMemo, type PropsWithChildren } from 'react';
import { FulfillmentDirectoryContext } from '../pages/organizations/tenantDirectory';
import { createConsoleTransport } from '../api/connect/transport';
import { ModelReadTransportContext, ModelWriteTransportContext } from '../pages/models/modelReadTransport';
import { type ApiRouting, guardApiRouting } from './apiRouting';
import { FulfillmentTransportContext } from './fulfillmentTransport';

interface Props extends PropsWithChildren {
  checkSession?: () => void;
  routing: ApiRouting;
  getRouting: () => ApiRouting;
}

const FulfillmentTransportProvider = ({ children, checkSession, routing, getRouting }: Props) => {
  const transport = useMemo(
    () =>
      createConsoleTransport({
        baseUrl: `${window.location.origin}/api/fulfillment`,
        checkSession,
        guards: [(next) => (request) => guardApiRouting(getRouting(), 'fulfillment')(next)(request)],
      }),
    [checkSession, getRouting],
  );
  const directory = useMemo(
    () =>
      routing.tenants === 'fulfillment'
        ? { transport, tenantOrganizationIds: routing.tenantOrganizationIds }
        : undefined,
    [routing, transport],
  );
  return (
    <FulfillmentTransportContext.Provider value={transport}>
      <FulfillmentDirectoryContext.Provider value={directory}>
        <ModelReadTransportContext.Provider value={routing.models === 'fulfillment' ? transport : undefined}>
          <ModelWriteTransportContext.Provider value={routing.models === 'fulfillment' ? transport : undefined}>
            {children}
          </ModelWriteTransportContext.Provider>
        </ModelReadTransportContext.Provider>
      </FulfillmentDirectoryContext.Provider>
    </FulfillmentTransportContext.Provider>
  );
};

export default FulfillmentTransportProvider;
