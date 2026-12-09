import QueryErrorState from '../Resource/QueryErrorState';

interface BillingErrorStateProps {
  title: string;
  error: unknown;
}

const BillingErrorState = ({ title, error }: BillingErrorStateProps) => (
  <QueryErrorState error={error} title={title} headingLevel="h2" />
);

export default BillingErrorState;
