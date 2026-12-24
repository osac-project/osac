import { List, ListItem } from '@patternfly/react-core';

import { AddOnOperatorInstallState, type Cluster } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorInstallStatusLabel from '../AddOnOperatorInstallStatusLabel';

interface ClusterOperatorStatusCellProps {
  cluster: Cluster;
}

const ClusterOperatorStatusCell = ({ cluster }: ClusterOperatorStatusCellProps) => {
  const { t } = useTranslation();
  const failures = (cluster.status?.addOnOperators ?? []).filter(
    (operator) => operator.state === AddOnOperatorInstallState.FAILED,
  );

  if (failures.length === 0) {
    return <>—</>;
  }

  return (
    <List isPlain>
      {failures.map(({ name }, index) => (
        <ListItem key={`${name}-${index}`}>
          {name || t('Unnamed operator')}{' '}
          <AddOnOperatorInstallStatusLabel state={AddOnOperatorInstallState.FAILED} />
        </ListItem>
      ))}
    </List>
  );
};

export default ClusterOperatorStatusCell;
