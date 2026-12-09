import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { BillingAccount } from '@osac/types/private';

import { billingAccountStatusLabel } from '../billingStatusLabel';
import { billingAccountDisplayName } from '../../Tenant/billing-account';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceStatusLabel } from '../../Resource/ResourceStatusLabel';

interface BillingAccountsTableProps {
  accounts: BillingAccount[];
}

const BillingAccountsTable = ({ accounts }: BillingAccountsTableProps) => {
  const { t } = useTranslation();
  const columns = {
    account: t('Billing account'),
    externalId: t('External ID'),
    status: t('Status'),
    currency: t('Base currency'),
  };

  return (
    <Table aria-label={t('Billing accounts')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columns.account}</Th>
          <Th>{columns.externalId}</Th>
          <Th>{columns.status}</Th>
          <Th>{columns.currency}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {accounts.map((account) => (
          <Tr key={account.id}>
            <Td dataLabel={columns.account}>{billingAccountDisplayName(account, t)}</Td>
            <Td dataLabel={columns.externalId}>
              {account.status?.externalBillingAccountId || '—'}
            </Td>
            <Td dataLabel={columns.status}>
              <ResourceStatusLabel {...billingAccountStatusLabel(account.status?.state, t)} />
            </Td>
            <Td dataLabel={columns.currency}>
              {account.status?.baseCurrency || t('Not provided')}
            </Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  );
};

export default BillingAccountsTable;
