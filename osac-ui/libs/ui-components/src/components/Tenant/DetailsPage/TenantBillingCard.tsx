import { Link } from 'react-router-dom';
import {
  Alert,
  Button,
  Card,
  CardBody,
  CardHeader,
  CardTitle,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import { hasPendingRemediation } from '../../Billing/Assignments/billingAssignment';
import BillingAssignmentErrorAlert from '../../Billing/Assignments/BillingAssignmentErrorAlert';
import PendingBillingAssignmentPanel from '../../Billing/Assignments/PendingBillingAssignmentPanel';
import { useBillingAssignmentActions } from '../../Billing/Assignments/useBillingAssignmentActions';
import BillingProviderUnavailableAlert from '../../Billing/BillingProviderUnavailableAlert';
import { Timestamp } from '../../Primitives/Timestamp';
import { tenantBillingStepPath } from '../routes';
import { currentTenantAssignment } from '../tenantBilling';
import TenantBillingStatus from '../TenantBillingStatus';
import type { TenantBilling } from '../useTenantBilling';

interface TenantBillingCardProps {
  tenant: Tenant;
  billing: TenantBilling;
}

const TenantBillingCard = ({ tenant, billing }: TenantBillingCardProps) => {
  const { t } = useTranslation();
  const actions = useBillingAssignmentActions({
    refetchAccounts: billing.refetchAccounts,
    refetchAssignments: billing.refetchAssignments,
  });
  const { operationError, operationResult, isSubmitting, resubmittingAssignmentId } = actions;
  const assignment = currentTenantAssignment(tenant.id, billing.assignments);
  const canResubmit = !billing.isLoading && !billing.listError;
  const canCompleteBillingSetup = !assignment && !billing.isLoading && !billing.listError;
  const accounts = billing.accounts ?? [];
  const pendingAccount = accounts.find(
    (account) => account.id === assignment?.spec?.billingAccount?.id,
  );
  const operationErrorAlert = operationError ? (
    <BillingAssignmentErrorAlert error={operationError} />
  ) : undefined;

  return (
    <Card isFullHeight>
      <CardHeader>
        <CardTitle>{t('Billing')}</CardTitle>
      </CardHeader>
      <CardBody>
        <Stack hasGutter>
          {billing.isProviderUnavailable && (
            <StackItem>
              <BillingProviderUnavailableAlert />
            </StackItem>
          )}
          {operationErrorAlert && <StackItem>{operationErrorAlert}</StackItem>}
          {operationResult && (
            <StackItem>
              <Alert variant="success" title={operationResult} isInline />
            </StackItem>
          )}
          <StackItem>
            <Content component="p">
              <TenantBillingStatus tenant={tenant} billing={billing} />
            </Content>
          </StackItem>
          {canCompleteBillingSetup && (
            <StackItem>
              <Button
                variant="link"
                isInline
                component={(props) => <Link {...props} to={tenantBillingStepPath(tenant.id)} />}
              >
                {t('Complete billing setup')}
              </Button>
            </StackItem>
          )}
          {assignment && (
            <StackItem>
              <DescriptionList isCompact>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Effective interval')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Timestamp value={assignment.status?.effectiveFromTimestamp} /> – {t('Current')}
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            </StackItem>
          )}
          {assignment && canResubmit && hasPendingRemediation(assignment) && (
            <StackItem>
              <PendingBillingAssignmentPanel
                assignment={assignment}
                account={pendingAccount}
                isSubmitting={isSubmitting && resubmittingAssignmentId === assignment.id}
                onResubmit={(current) => void actions.resubmitAssignment(current)}
              />
            </StackItem>
          )}
        </Stack>
      </CardBody>
    </Card>
  );
};

export default TenantBillingCard;
