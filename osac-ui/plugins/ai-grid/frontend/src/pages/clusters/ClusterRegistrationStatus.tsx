import { Alert } from '@patternfly/react-core';
import { DetailsList } from '../../components/DetailsList';
import { LABEL_LOCATION, type ClusterView } from './clusterView';

const provisioningText = (status?: string) => {
  switch (status) {
    case 'Compliant':
      return 'The hub reports provisioning complete.';
    case 'NonCompliant':
      return 'The hub reports a provisioning problem.';
    case 'Pending':
      return 'The hub is provisioning the cluster.';
    default:
      return 'Provisioning status is unavailable.';
  }
};

const ClusterRegistrationStatus = ({ cluster }: { cluster: ClusterView }) => {
  const registration = cluster.registration;
  if (!registration) return null;
  const condition = registration.reconciliation;
  const failed = condition?.status === 'False';
  const applied = condition?.status === 'True';
  const title = failed
    ? 'Unable to apply requested cluster settings'
    : applied
      ? 'The hub applied the requested cluster settings'
      : 'Waiting for the hub to confirm the requested cluster settings';
  return (
    <Alert isInline variant={failed ? 'danger' : 'info'} title={title}>
      {failed && condition.message && <p>{condition.message}</p>}
      <DetailsList
        aria-label="Cluster settings"
        items={[
          { term: 'Requested location label', value: cluster.labels[LABEL_LOCATION] },
          { term: 'Observed location label', value: cluster.location },
          { term: 'Provisioning', value: provisioningText(registration.provisioning) },
        ]}
      />
    </Alert>
  );
};

export default ClusterRegistrationStatus;
