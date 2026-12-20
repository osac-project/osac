import { useLocation } from 'react-router-dom';
import type { QueryParamAdapterComponent } from 'use-query-params';
import { ReactRouter6Adapter } from 'use-query-params/adapters/react-router-6';

const MonitoringQueryAdapter: QueryParamAdapterComponent = ({ children }) => {
  const { pathname } = useLocation();
  return (
    <ReactRouter6Adapter>
      {(adapter) => {
        // Perses can initialize its query parameters while a route transition is still rendering.
        const onMonitoringPage = () => {
          const current = adapter.location;
          return 'pathname' in current && current.pathname === pathname;
        };
        return children({
          get location() {
            return adapter.location;
          },
          push: (location) => {
            if (onMonitoringPage()) adapter.push(location);
          },
          replace: (location) => {
            if (onMonitoringPage()) adapter.replace(location);
          },
        });
      }}
    </ReactRouter6Adapter>
  );
};

export default MonitoringQueryAdapter;
