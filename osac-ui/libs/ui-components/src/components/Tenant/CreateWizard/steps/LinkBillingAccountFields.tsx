import { Alert, AlertActionLink, Stack, StackItem } from '@patternfly/react-core';

import type { BillingAccount, TenantBillingAssignment } from '@osac/types/private';

import BillingAccountField from './BillingAccountField';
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
          accounts={accounts}
          assignments={assignments}
          ignoredAssignmentId={ignoredAssignmentId}
          providerName={providerName}
          isLoading={isLoading}
          hasLoadError={hasLoadError}
          allowBillingLater={allowBillingLater}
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
    </Stack>
  );
};

export default LinkBillingAccountFields;
