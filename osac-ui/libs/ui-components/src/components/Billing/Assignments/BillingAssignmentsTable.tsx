import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { BillingAccount, TenantBillingAssignment } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import ResourceLink from '../../Resource/ResourceLink';
import { ResourceStatusLabel } from '../../Resource/ResourceStatusLabel';
import { billingAccountDisplayName } from '../../Tenant/billing-account';
import { TENANTS_LIST_PATH } from '../../Tenant/routes';
import { billingAccountStatusLabel, billingAssignmentStatusLabel } from '../billingStatusLabel';

interface BillingAssignmentsTableProps {
  assignments: TenantBillingAssignment[];
  accountsById: ReadonlyMap<string, BillingAccount>;
  tenantNames: ReadonlyMap<string, string>;
}

const BillingAssignmentsTable = ({
  assignments,
  accountsById,
  tenantNames,
}: BillingAssignmentsTableProps) => {
  const { t } = useTranslation();
  const columns = {
    tenant: t('Linked tenant'),
    account: t('Billing account'),
    status: t('Status'),
    assignment: t('Assignment'),
    externalId: t('External ID'),
  };

  return (
    <Table aria-label={t('Linked tenants')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columns.tenant}</Th>
          <Th>{columns.account}</Th>
          <Th>{columns.status}</Th>
          <Th>{columns.assignment}</Th>
          <Th>{columns.externalId}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {assignments.map((assignment) => {
          const tenantId = assignment.metadata?.tenant ?? '';
          const accountId = assignment.spec?.billingAccount?.id ?? '';
          const account = accountsById.get(accountId);
          return (
            <Tr key={assignment.id}>
              <Td dataLabel={columns.tenant}>
                {tenantId ? (
                  <ResourceLink
                    basePath={TENANTS_LIST_PATH}
                    id={tenantId}
                    name={tenantNames.get(tenantId) || tenantId}
                  />
                ) : (
                  '—'
                )}
              </Td>
              <Td dataLabel={columns.account}>
                {account ? billingAccountDisplayName(account, t) || '—' : '—'}
              </Td>
              <Td dataLabel={columns.status}>
                <ResourceStatusLabel {...billingAccountStatusLabel(account?.status?.state, t)} />
              </Td>
              <Td dataLabel={columns.assignment}>
                <ResourceStatusLabel
                  {...billingAssignmentStatusLabel(assignment.status?.connectionState, t)}
                />
              </Td>
              <Td dataLabel={columns.externalId}>
                {account?.status?.externalBillingAccountId || '—'}
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default BillingAssignmentsTable;
