import { type ComponentType, Suspense, lazy, useMemo } from 'react';
import { useLocation } from 'react-router-dom';
import { Spinner } from '@patternfly/react-core';

import type { CodeRef } from '@osac/extensions';
import ErrorBoundary from '@osac/ui-components/components/ErrorBoundary/ErrorBoundary';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type LazyComponentProps<P extends object> = {
  codeRef: CodeRef<ComponentType<P>>;
  componentProps: P;
  pluginId: string;
  extensionId: string;
  fallback?: React.ReactNode;
};

const LazyComponent = <P extends object>({
  codeRef,
  componentProps,
  pluginId,
  extensionId,
  fallback,
}: LazyComponentProps<P>) => {
  const { pathname } = useLocation();
  const { t } = useTranslation();
  const Component = useMemo(
    () =>
      lazy(async () => ({
        default: await codeRef(),
      })),
    [codeRef],
  );

  return (
    <ErrorBoundary
      key={pathname}
      onError={(error) => {
        // eslint-disable-next-line no-console -- plugin extension failures need browser diagnostics
        console.error('OSAC UI plugin extension failed', {
          pluginId,
          extensionId,
          stage: 'load or render route extension',
          error,
        });
      }}
    >
      <Suspense fallback={fallback ?? <Spinner aria-label={t('Loading extensions')} />}>
        <Component {...componentProps} />
      </Suspense>
    </ErrorBoundary>
  );
};

export default LazyComponent;
