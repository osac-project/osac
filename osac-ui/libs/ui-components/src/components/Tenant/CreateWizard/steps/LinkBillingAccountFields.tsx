import {
  Alert,
  AlertActionLink,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { useTranslation } from '../../../../hooks/useTranslation';
import { SelectField, type SelectFieldOption } from '../../../Form/SelectField';

interface LinkBillingAccountFieldsProps {
  providerOptions: SelectFieldOption[];
  options: SelectFieldOption[];
  providerName: string;
  isLoading: boolean;
  hasLoadError: boolean;
  isEmpty: boolean;
  allowBillingLater?: boolean;
  onSelect: (accountId: string | number) => void;
  onRetry: () => void;
}

const LinkBillingAccountFields = ({
  providerOptions,
  options,
  providerName,
  isLoading,
  hasLoadError,
  isEmpty,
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
