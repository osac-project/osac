import {
  Alert,
  AlertActionLink,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import type { BillingAccount, TenantBillingAssignment } from '@osac/types/private';

import BillingAccountField, { billingAccountSelectOptions } from './BillingAccountField';
import { useTranslation } from '../../../../hooks/useTranslation';
import { SelectField, type SelectFieldOption } from '../../../Form/SelectField';

interface LinkBillingAccountFieldsProps {
  providerOptions: SelectFieldOption[];
  providerName: string;
  accounts: BillingAccount[];
  assignments: TenantBillingAssignment[];
  ignoredAssignmentId?: string;
  isLoading: boolean;
  hasLoadError: boolean;
  allowBillingLater?: boolean;
  onSelect: (accountId: string | number) => void;
  onRetry: () => void;
}

const LinkBillingAccountFields = ({
  providerOptions,
  providerName,
  accounts,
  assignments,
  ignoredAssignmentId,
  isLoading,
  hasLoadError,
  allowBillingLater = true,
  onSelect,
  onRetry,
}: LinkBillingAccountFieldsProps) => {
  const { t } = useTranslation();
  const options = billingAccountSelectOptions(accounts, assignments, t, ignoredAssignmentId);
  const isEmpty = !isLoading && !hasLoadError && options.length === 0;

  return (
    <Stack hasGutter>
      <StackItem>
        <SelectField
          name="billingProvider"
          label={t('Billing provider')}
          fieldId="tenant-billing-provider"
          options={providerOptions}
          isRequired
          autoSelectSingleOption
          helperText={t('Link an existing {{provider}} billing account to this tenant.', {
            provider: providerName,
          })}
        />
      </StackItem>
      <StackItem>
        <BillingAccountField
          options={options}
          providerName={providerName}
          isLoading={isLoading}
          hasLoadError={hasLoadError}
          onSelect={onSelect}
        />
      </StackItem>
      {hasLoadError && (
        <StackItem>
          <Alert
            variant="danger"
            isInline
            title={
              allowBillingLater
                ? t('Could not load billing accounts. Try again, or choose Set up billing later.')
                : t('Could not load billing accounts. Try again.')
            }
            actionLinks={<AlertActionLink onClick={onRetry}>{t('Retry')}</AlertActionLink>}
          />
        </StackItem>
      )}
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

export default LinkBillingAccountFields;
