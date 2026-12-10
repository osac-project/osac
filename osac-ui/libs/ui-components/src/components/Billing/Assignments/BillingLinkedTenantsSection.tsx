import {
  Button,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { BillingAccount, TenantBillingAssignment } from '@osac/types/private';

import { hasPendingRemediation } from './billingAssignment';
import BillingAssignmentsTable from './BillingAssignmentsTable';
import PendingBillingAssignmentPanel from './PendingBillingAssignmentPanel';
import { useTranslation } from '../../../hooks/useTranslation';
import ListPageBody from '../../Page/ListPageBody';
import QueryErrorState from '../../Resource/QueryErrorState';

interface BillingLinkedTenantsSectionProps {
  assignments: TenantBillingAssignment[];
  assignmentsError: unknown;
  assignmentsLoading: boolean;
  accountsById: ReadonlyMap<string, BillingAccount>;
  tenantNames: ReadonlyMap<string, string>;
  isSubmitting: boolean;
  resubmittingAssignmentId: string;
  onRefresh: () => void;
  onResubmit: (assignment: TenantBillingAssignment) => void;
}

const BillingLinkedTenantsSection = ({
  assignments,
  assignmentsError,
  assignmentsLoading,
  accountsById,
  tenantNames,
  isSubmitting,
  resubmittingAssignmentId,
  onRefresh,
  onResubmit,
}: BillingLinkedTenantsSectionProps) => {
  const { t } = useTranslation();

  const renderContent = () => {
    if (assignmentsError) {
      return (
        <QueryErrorState title={t('Could not load linked tenants')} error={assignmentsError} />
      );
    }
    if (assignmentsLoading) {
      return <ListPageBody isLoading />;
    }
    if (assignments.length === 0) {
      return (
        <EmptyState titleText={t('No tenants are linked')} headingLevel="h3">
          <EmptyStateBody>
            {t(
              'No billing accounts are linked to a tenant yet. Link an account during tenant onboarding, or open a billing platform to manage linking.',
            )}
          </EmptyStateBody>
        </EmptyState>
      );
    }
    return (
      <Stack hasGutter>
        <StackItem>
          <BillingAssignmentsTable
            assignments={assignments}
            accountsById={accountsById}
            tenantNames={tenantNames}
          />
        </StackItem>
        {assignments.filter(hasPendingRemediation).map((assignment) => {
          const tenantId = assignment.metadata?.tenant ?? '';
          return (
            <StackItem key={`remediation-${assignment.id}`}>
              <PendingBillingAssignmentPanel
                assignment={assignment}
                account={accountsById.get(assignment.spec?.billingAccount?.id ?? '')}
                tenantName={tenantId ? tenantNames.get(tenantId) || tenantId : undefined}
                isSubmitting={isSubmitting && resubmittingAssignmentId === assignment.id}
                onResubmit={onResubmit}
              />
            </StackItem>
          );
        })}
      </Stack>
    );
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="xl">
          {t('Linked tenants')}
        </Title>
      </StackItem>
      <StackItem>
        <Button variant="secondary" onClick={onRefresh} isDisabled={isSubmitting}>
          {t('Refresh')}
        </Button>
      </StackItem>
      <StackItem>{renderContent()}</StackItem>
    </Stack>
  );
};

export default BillingLinkedTenantsSection;
