import { Alert, EmptyState, EmptyStateBody, Stack, StackItem } from '@patternfly/react-core';

import {
  BillingAccountState,
  BillingProviderState,
  BillingProviderStatuses,
  Tenants,
} from '@osac/types/private';

import { useListAllResources } from '../../api/use-resource';
import {
  useBillingAccounts,
  useBillingProviderStatus,
  useTenantBillingAssignments,
} from '../../api/v1/billing';
import { mapBillingConnectError } from '../../api/v1/billing-errors';
import { billingProviderDisplayName } from '../../api/v1/billing-provider';
import BillingAccountsSection from '../../components/Billing/BillingAccountsSection';
import { isCurrentAssignment } from '../../components/Billing/billingAssignment';
import BillingAssignmentErrorAlert from '../../components/Billing/BillingAssignmentErrorAlert';
import BillingErrorState from '../../components/Billing/BillingErrorState';
import BillingLinkedTenantsSection from '../../components/Billing/BillingLinkedTenantsSection';
import BillingProviderUnavailableAlert from '../../components/Billing/BillingProviderUnavailableAlert';
import BillingSummaryCards from '../../components/Billing/BillingSummaryCards';
import { useBillingAssignmentActions } from '../../components/Billing/useBillingAssignmentActions';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import UnauthorizedErrorState from '../../components/Resource/UnauthorizedErrorState';
import { usePermissions } from '../../hooks/use-permissions';
import { useTranslation } from '../../hooks/useTranslation';

const isPermissionDenied = (error: unknown) =>
  mapBillingConnectError(error).kind === 'permission_denied';

export const BillingPage = () => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(BillingProviderStatuses, 'get');
  const status = useBillingProviderStatus({ enabled: allowed });
  const providerStatus = status.data;
  const billingConfigured =
    providerStatus !== undefined && providerStatus.state !== BillingProviderState.NOT_CONFIGURED;
  const accounts = useBillingAccounts({}, { enabled: billingConfigured });
  const assignments = useTenantBillingAssignments({}, { enabled: billingConfigured });
  const tenants = useListAllResources(Tenants, undefined, {
    enabled: billingConfigured,
    refetchInterval: false,
  });
  const actions = useBillingAssignmentActions({
    refetchAccounts: accounts.refetch,
    refetchAssignments: assignments.refetch,
  });
  const { operationError, operationResult, isSubmitting, resubmittingAssignmentId } = actions;

  if (
    !allowed ||
    [status.error, accounts.error, assignments.error, tenants.error].some(isPermissionDenied)
  ) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  const providerName = providerStatus?.providerKey
    ? billingProviderDisplayName(providerStatus.providerKey)
    : t('billing provider');
  const accountList = accounts.data ?? [];
  const assignmentList = assignments.data ?? [];
  const currentAssignments = assignmentList.filter(isCurrentAssignment);
  const tenantList = tenants.data?.items ?? [];
  const accountsById = new Map(accountList.map((account) => [account.id, account]));
  const tenantNames = new Map(
    tenantList.map((tenant) => [tenant.id, tenant.metadata?.name || tenant.id]),
  );
  const activeAccountCount = accounts.data
    ? accountList.filter((account) => account.status?.state === BillingAccountState.ACTIVE).length
    : undefined;
  const linkedTenantCount = assignments.data ? currentAssignments.length : undefined;

  const refresh = () => {
    void accounts.refetch();
    void assignments.refetch();
    void tenants.refetch();
  };

  const operationErrorAlert = operationError ? (
    <BillingAssignmentErrorAlert error={operationError} />
  ) : undefined;
  const renderBody = () => {
    if (status.isLoading) {
      return <ListPageBody isLoading />;
    }
    if (status.error) {
      return <BillingErrorState title={t('Could not check billing status')} error={status.error} />;
    }
    if (!billingConfigured) {
      return (
        <EmptyState titleText={t('Billing is not configured')} headingLevel="h2">
          <EmptyStateBody>
            {t(
              'Billing is off for this deployment, so billing accounts and tenant assignments are not shown.',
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
            title={t('Account balances are not shown in this console')}
          >
            {t('{{provider}} is used for account status and tenant linking only.', {
              provider: providerName,
            })}
          </Alert>
        </StackItem>
        {operationErrorAlert && <StackItem>{operationErrorAlert}</StackItem>}
        {operationResult && (
          <StackItem>
            <Alert variant="success" title={operationResult} isInline />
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
          <BillingLinkedTenantsSection
            assignments={currentAssignments}
            assignmentsError={assignments.error}
            assignmentsLoading={assignments.isLoading}
            accountsById={accountsById}
            tenantNames={tenantNames}
            isSubmitting={isSubmitting}
            resubmittingAssignmentId={resubmittingAssignmentId}
            onRefresh={refresh}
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
          : undefined
      }
    >
      {renderBody()}
    </ListPage>
  );
};
