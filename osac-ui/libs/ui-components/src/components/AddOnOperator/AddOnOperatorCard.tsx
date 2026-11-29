import { Link } from 'react-router-dom';
import { CardBody, Content, Label } from '@patternfly/react-core';
import { CubeIcon } from '@patternfly/react-icons/dist/esm/icons/cube-icon';

import type { AddOnOperator as PrivateAddOnOperator } from '@osac/types/private';
import ListPageCard from '@osac/ui-components/components/Page/ListPageCard';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorPublicationAction from './AddOnOperatorPublicationAction';

interface AddOnOperatorCardProps {
  operator: PrivateAddOnOperator;
}

const AddOnOperatorCard = ({ operator }: AddOnOperatorCardProps) => {
  const { t } = useTranslation();
  const published = operator.published === true;

  return (
    <ListPageCard
      title={
        <Link to={'/admin/infrastructure/add-on-operators/' + encodeURIComponent(operator.id)}>
          {operator.title || operator.id}
        </Link>
      }
      icon={<CubeIcon />}
      statusLabel={
        <Label color={published ? 'green' : 'grey'}>
          {published ? t('Published') : t('Unpublished')}
        </Label>
      }
      actionMenu={<AddOnOperatorPublicationAction operator={operator} variant="switch" />}
    >
      <CardBody>
        <Content component="p">{operator.description || t('No description available.')}</Content>
      </CardBody>
    </ListPageCard>
  );
};

export default AddOnOperatorCard;
