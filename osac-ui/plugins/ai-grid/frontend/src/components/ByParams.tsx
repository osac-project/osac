import { Fragment } from 'react';
import { useParams } from 'react-router-dom';

/** Mounts its page afresh for each record, so another :id loads that record and resets its form. */
export const ByParams: React.FC<React.PropsWithChildren> = ({ children }) => (
  <Fragment key={Object.values(useParams()).join('/')}>{children}</Fragment>
);
