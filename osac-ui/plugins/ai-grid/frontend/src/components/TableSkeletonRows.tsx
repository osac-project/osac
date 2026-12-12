import { Tr } from '@patternfly/react-table';
import type { ReactNode } from 'react';

export const TableSkeletonRows = ({ children }: { children: ReactNode }) =>
  [1, 2, 3, 4, 5].map((row) => (
    <Tr key={row} aria-hidden="true">
      {children}
    </Tr>
  ));
