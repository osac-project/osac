import { EmptyState, EmptyStateBody, Stack, StackItem } from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  type TenantBillingAssignment,
} from '@osac/types/private';

import { useTranslation } from '../../../../hooks/useTranslation';
import { isCurrentAssignment } from '../../../Billing/Assignments/billingAssignment';
import { billingAccountDisplayName } from '../../../Billing/billingAccount';
import { SelectField, type SelectFieldOption } from '../../../Form/SelectField';

export const isBillingAccountSelectable = (
  state: BillingAccountState | undefined,
  alreadyLinked: boolean,
): boolean => state === BillingAccountState.ACTIVE && !alreadyLinked;

export const billingAccountAvailabilityLabel = (
  state: BillingAccountState | undefined,
  alreadyLinked: boolean,
  t: TFunction,
): string | undefined => {
  if (state === BillingAccountState.INACTIVE) {
    return t('Billing account inactive');
  }
  if (state !== BillingAccountState.ACTIVE) {
    return t('Billing account state unknown');
  }
  if (alreadyLinked) {
    return t('Already linked');
  }
  return undefined;
};

const currentLinkedAccountIds = (assignments: TenantBillingAssignment[]) =>
  new Set(
    assignments
      .filter(isCurrentAssignment)
      .map((assignment) => assignment.spec?.billingAccount?.id ?? ''),
  );

export const billingAccountSelectOptions = (
  accounts: BillingAccount[],
  assignments: TenantBillingAssignment[],
  t: TFunction,
  ignoredAssignmentId?: string,
): SelectFieldOption[] => {
  const linkedAccountIds = currentLinkedAccountIds(
    ignoredAssignmentId
      ? assignments.filter((assignment) => assignment.id !== ignoredAssignmentId)
      : assignments,
  );
  const currentAccountId = ignoredAssignmentId
    ? assignments.find((assignment) => assignment.id === ignoredAssignmentId)?.spec?.billingAccount
        ?.id
    : undefined;
  const activeAccounts = accounts.filter(
    (account) =>
      account.status?.state === BillingAccountState.ACTIVE &&
      (account.status.displayName ?? '').trim() !== '',
  );
  const accountNames = activeAccounts.map((account) => billingAccountDisplayName(account, t));
  const accountNameCounts = accountNames.reduce((counts, accountName) => {
    if (accountName) {
      counts.set(accountName, (counts.get(accountName) ?? 0) + 1);
    }
    return counts;
  }, new Map<string, number>());
  return activeAccounts.map((account, index) => {
    const alreadyLinked = linkedAccountIds.has(account.id);
    const availability = billingAccountAvailabilityLabel(account.status?.state, alreadyLinked, t);
    const accountName = accountNames[index];
    const label =
      (accountNameCounts.get(accountName) ?? 0) > 1
        ? `${accountName} (${account.id})`
        : accountName;
    return {
      value: account.id,
      label: availability ? `${label} — ${availability}` : label,
      description: availability,
      isAriaDisabled:
        account.id !== currentAccountId &&
        !isBillingAccountSelectable(account.status?.state, alreadyLinked),
    };
  });
};

interface BillingAccountFieldProps {
  accounts: BillingAccount[];
  assignments: TenantBillingAssignment[];
  ignoredAssignmentId?: string;
  providerName: string;
  isLoading: boolean;
  hasLoadError: boolean;
  allowBillingLater?: boolean;
  onSelect: (accountId: string | number) => void;
}

const BillingAccountField = ({
  accounts,
  assignments,
  ignoredAssignmentId,
  providerName,
  isLoading,
  hasLoadError,
  allowBillingLater = true,
  onSelect,
}: BillingAccountFieldProps) => {
  const { t } = useTranslation();
  const options = billingAccountSelectOptions(accounts, assignments, t, ignoredAssignmentId);
  const isEmpty = !isLoading && !hasLoadError && options.length === 0;

  return (
    <Stack hasGutter>
      <StackItem>
        <SelectField
          name="billingAccountId"
          label={t('Billing account')}
          fieldId="tenant-billing-account"
          options={options}
          popperProps={{ maxWidth: 'trigger', preventOverflow: true }}
          isScrollable
          maxMenuHeight="min(320px, 50vh)"
          isRequired
          isDisabled={hasLoadError}
          isLoading={isLoading}
          placeholder={t('Select a billing account')}
          loadingPlaceholder={t('Retrieving {{provider}} billing accounts…', {
            provider: providerName,
          })}
          helperText={t(
            'Create the External ID on the billing account in your billing provider first, then link the tenant. This list refreshes automatically.',
          )}
          onSelect={onSelect}
        />
      </StackItem>
      {isEmpty && (
        <StackItem>
          <EmptyState titleText={t('No billing accounts are available')} headingLevel="h3">
            <EmptyStateBody>
              {allowBillingLater
                ? t(
                    'No billing accounts are available. Create an account in the billing provider or choose Set up billing later.',
                  )
                : t(
                    'No billing accounts are available. Create an account in the billing provider first.',
                  )}
            </EmptyStateBody>
          </EmptyState>
        </StackItem>
      )}
    </Stack>
  );
};

export default BillingAccountField;
