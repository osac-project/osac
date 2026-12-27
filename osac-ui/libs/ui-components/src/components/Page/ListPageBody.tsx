import * as React from 'react';
import { Bullseye, Spinner } from '@patternfly/react-core';

import ErrorBoundary from '../ErrorBoundary/ErrorBoundary';
import QueryErrorState from '../Resource/QueryErrorState';

type ListPageBodyProps = {
  isLoading: boolean;
  error?: unknown;
  /** Inline keeps the error heading inside a panel instead of starting a page. */
  mode?: 'inline' | 'page';
};

const ListPageBody = ({
  isLoading,
  error,
  mode = 'page',
  children,
}: React.PropsWithChildren<ListPageBodyProps>) => {
  if (isLoading) {
    return (
      <Bullseye>
        <Spinner />
      </Bullseye>
    );
  }
  if (error) {
    return <QueryErrorState error={error} mode={mode} />;
  }

  return <ErrorBoundary>{children}</ErrorBoundary>;
};

export default ListPageBody;
