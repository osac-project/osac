import type { ReactNode } from 'react';
import { Tr } from '@patternfly/react-table';

export const TableSkeletonRows = ({ children }: { children: ReactNode }) =>
  [1, 2, 3, 4, 5].map((row) => (
    <Tr key={row} aria-hidden="true">
      {children}
    </Tr>
  ));
