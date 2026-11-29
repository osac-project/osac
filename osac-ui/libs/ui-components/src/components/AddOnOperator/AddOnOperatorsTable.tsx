import { Link } from 'react-router-dom';
import { Label } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { AddOnOperator as PrivateAddOnOperator } from '@osac/types/private';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorPublicationAction from './AddOnOperatorPublicationAction';

interface AddOnOperatorsTableProps {
  operators: PrivateAddOnOperator[];
}

const AddOnOperatorsTable = ({ operators }: AddOnOperatorsTableProps) => {
  const { t } = useTranslation();

  return (
    <Table aria-label={t('Add-on operators')} variant="compact">
      <Thead>
        <Tr>
          <Th>{t('Name')}</Th>
          <Th>{t('Publication')}</Th>
          <Th>{t('Minimum OpenShift version')}</Th>
          <Th>{t('Maximum OpenShift version')}</Th>
          <Th aria-label={t('Actions')} />
        </Tr>
      </Thead>
      <Tbody>
        {operators.map((operator) => {
          const published = operator.published === true;
          return (
            <Tr key={operator.id}>
              <Td dataLabel={t('Name')}>
                <Link
                  to={'/admin/infrastructure/add-on-operators/' + encodeURIComponent(operator.id)}
                >
                  {operator.title || operator.id}
                </Link>
              </Td>
              <Td dataLabel={t('Publication')}>
                <Label color={published ? 'green' : 'grey'}>
                  {published ? t('Published') : t('Unpublished')}
                </Label>
              </Td>
              <Td dataLabel={t('Minimum OpenShift version')}>{operator.minOcpVersion || '—'}</Td>
              <Td dataLabel={t('Maximum OpenShift version')}>{operator.maxOcpVersion || '—'}</Td>
              <Td dataLabel={t('Actions')} isActionCell>
                <AddOnOperatorPublicationAction operator={operator} variant="menu" />
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default AddOnOperatorsTable;
