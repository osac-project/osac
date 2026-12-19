import { Code, ConnectError } from '@connectrpc/connect';
import {
  Alert,
  AlertGroup,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';

import {
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatuses,
  TenantBillingAssignments,
  Tenants,
} from '@osac/types/private';

import BillingAccountsSection from './AccountsList/BillingAccountsSection';
import { BILLING_ASSIGNMENT_CURRENT_LIST_FILTER } from './Assignments/billingAssignment';
import BillingAssignmentErrorAlert from './Assignments/BillingAssignmentErrorAlert';
import BillingLinkedTenantsSection from './Assignments/BillingLinkedTenantsSection';
import { useBillingAssignmentActions } from './Assignments/useBillingAssignmentActions';
import { BILLING_ACCOUNT_LIST_FILTER } from './billingAccount';
import { billingProviderDisplayName } from './billingProvider';
import BillingProviderUnavailableAlert from './BillingProviderUnavailableAlert';
import BillingSummaryCards from './BillingSummaryCards';
import SpendStatusSection from './SpendStatusSection';
import { useGetResource, useListAllResources, useListResource } from '../../api/use-resource';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import QueryErrorState from '../../components/Resource/QueryErrorState';
import UnauthorizedErrorState from '../../components/Resource/UnauthorizedErrorState';
import { usePermissions } from '../../hooks/use-permissions';
import { useTranslation } from '../../hooks/useTranslation';

const isPermissionDenied = (error: unknown) =>
  error instanceof ConnectError && error.code === Code.PermissionDenied;

export const BillingPage = () => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(BillingProviderStatuses, 'get');
  const status = useGetResource(BillingProviderStatuses, {}, { enabled: allowed });
  const providerStatus = status.data?.object;
  const billingConfigured =
    providerStatus !== undefined && providerStatus.state !== BillingProviderState.NOT_CONFIGURED;
  const accounts = useListResource(
    BillingAccounts,
    { filter: BILLING_ACCOUNT_LIST_FILTER },
    { enabled: billingConfigured },
  );
  const assignments = useListResource(
    TenantBillingAssignments,
    { filter: BILLING_ASSIGNMENT_CURRENT_LIST_FILTER },
    { enabled: billingConfigured },
  );
  const tenants = useListAllResources(Tenants, undefined, { enabled: billingConfigured });
  const actions = useBillingAssignmentActions({
    refetchAccounts: accounts.refetch,
    refetchAssignments: assignments.refetch,
  });
  const { operationAlert, operationResult, isSubmitting, resubmittingAssignmentId } = actions;

  if (
    !allowed ||
    [status.error, accounts.error, assignments.error, tenants.error].some(isPermissionDenied)
  ) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  const providerName = providerStatus?.providerKey
    ? billingProviderDisplayName(providerStatus.providerKey)
    : t('billing provider');
  const accountList = (accounts.data?.items ?? []).filter(
    (account) => (account.status?.displayName ?? '').trim() !== '',
  );
  const currentAssignments = assignments.data?.items ?? [];
  const tenantList = tenants.data?.items ?? [];
  const accountsById = new Map(accountList.map((account) => [account.id, account]));
  const tenantNames = new Map(
    tenantList.map((tenant) => [tenant.id, tenant.metadata?.name || tenant.id]),
  );
  const spendStatusTenants = tenantList.map((tenant) => ({
    id: tenant.id,
    name: tenant.metadata?.name || tenant.id,
  }));
  const activeAccountCount = accounts.data
    ? accountList.filter((account) => account.status?.state === BillingAccountState.ACTIVE).length
    : undefined;
  const linkedTenantCount = assignments.data ? currentAssignments.length : undefined;

  const operationErrorAlert = operationAlert ? (
    <BillingAssignmentErrorAlert alert={operationAlert} />
  ) : undefined;
  const renderBody = () => {
    if (status.isLoading || tenants.isLoading) {
      return <ListPageBody isLoading />;
    }
    if (status.error) {
      return <QueryErrorState title={t('Could not check billing status')} error={status.error} />;
    }
    if (tenants.error) {
      return <ListPageBody isLoading={false} error={tenants.error} />;
    }
    if (!billingConfigured) {
      return (
        <EmptyState
          icon={InfoCircleIcon}
          titleText={t('Billing is not configured')}
          headingLevel="h2"
        >
          <EmptyStateBody>
            {t(
              'Billing is off for this deployment. Set OSAC_BILLING_PROVIDER on the fulfillment service to enable it; see the metering and billing admin guide.',
            )}
          </EmptyStateBody>
        </EmptyState>
      );
    }
    return (
      <Stack hasGutter>
        {providerStatus?.state === BillingProviderState.UNAVAILABLE && (
          <StackItem>
            <BillingProviderUnavailableAlert />
          </StackItem>
        )}
        <StackItem>
          <Alert
            variant="info"
            isInline
            title={t('Spend status is read live from {{provider}}', { provider: providerName })}
          >
            {t('Balances are read when you select a tenant and are not stored by OSAC.')}
          </Alert>
        </StackItem>
        {operationErrorAlert && <StackItem>{operationErrorAlert}</StackItem>}
        {operationResult && (
          <StackItem>
            <AlertGroup isLiveRegion>
              <Alert variant="success" title={operationResult} isInline />
            </AlertGroup>
          </StackItem>
        )}
        <StackItem>
          <BillingSummaryCards
            providerName={providerName}
            activeAccountCount={activeAccountCount}
            linkedTenantCount={linkedTenantCount}
          />
        </StackItem>
        <StackItem>
          <SpendStatusSection tenants={spendStatusTenants} />
        </StackItem>
        <StackItem>
          <BillingLinkedTenantsSection
            assignments={currentAssignments}
            assignmentsError={assignments.error}
            assignmentsLoading={assignments.isLoading}
            accountsById={accountsById}
            tenantNames={tenantNames}
            isSubmitting={isSubmitting}
            resubmittingAssignmentId={resubmittingAssignmentId}
            onResubmit={(assignment) => void actions.resubmitAssignment(assignment)}
          />
        </StackItem>
        <StackItem>
          <BillingAccountsSection
            accounts={accountList}
            accountsError={accounts.error}
            accountsLoading={accounts.isLoading}
            providerName={providerName}
          />
        </StackItem>
      </Stack>
    );
  };

  return (
    <ListPage
      title={t('Billing')}
      description={
        billingConfigured
          ? t(
              'Account status comes from {{provider}}. Linked tenants are {{provider}} accounts with an External ID set for this platform.',
              { provider: providerName },
            )
          : t('Manage billing accounts and tenant billing assignments for this cloud platform.')
      }
    >
      {renderBody()}
    </ListPage>
  );
};
