import { Code, ConnectError } from '@connectrpc/connect';
import { Alert, Content, Spinner, Stack, StackItem } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import {
  BillingAccounts,
  BillingProviderState,
  type TenantBillingAssignment,
  TenantBillingAssignments,
} from '@osac/types/private';

import { billingAccountSelectOptions } from './BillingAccountField';
import BillingStepStatusAlert from './BillingStepStatusAlert';
import LinkBillingAccountFields from './LinkBillingAccountFields';
import { useListAllResources, useListResource } from '../../../../api/use-resource';
import { useTranslation } from '../../../../hooks/useTranslation';
import { BILLING_ASSIGNMENT_CURRENT_LIST_FILTER } from '../../../Billing/Assignments/billingAssignment';
import {
  BILLING_ACCOUNT_LIST_FILTER,
  billingAccountDisplayName,
} from '../../../Billing/billingAccount';
import TextField from '../../../Form/base/TextField';
import CardRadioField from '../../../Form/CardRadioField';
import OsacForm from '../../../Form/OsacForm';
import { TenantValues } from '../values';

export type TenantBillingStepMode =
  | 'legacy'
  | 'loading'
  | 'status-error'
  | 'permission-denied'
  | 'unavailable'
  | 'assignment-error'
  | 'available';

interface TenantBillingStepProps {
  mode: TenantBillingStepMode;
  providerKey?: string;
  providerName?: string;
  isEdit?: boolean;
  currentAssignment?: TenantBillingAssignment;
}

interface BillingStepSignals {
  isLoading: boolean;
  isError: boolean;
  error?: unknown;
}

const isPermissionDenied = (error: unknown) =>
  error instanceof ConnectError && error.code === Code.PermissionDenied;

export interface BillingStepModeInput {
  isEdit: boolean;
  providerState?: BillingProviderState;
  status: BillingStepSignals;
  assignments: BillingStepSignals & { isPlaceholderData: boolean };
  accounts: BillingStepSignals;
  hasCurrentAssignment: boolean;
}

/** The step the billing data supports, from the queries the wizard already holds. */
export const billingStepModeFor = ({
  isEdit,
  providerState,
  status,
  assignments,
  accounts,
  hasCurrentAssignment,
}: BillingStepModeInput): TenantBillingStepMode => {
  if (isEdit) {
    if (status.isLoading) {
      return 'loading';
    }
    if (status.isError) {
      return isPermissionDenied(status.error) ? 'permission-denied' : 'assignment-error';
    }
    if (providerState === BillingProviderState.NOT_CONFIGURED) {
      return 'legacy';
    }
    if (assignments.isLoading || assignments.isPlaceholderData) {
      return 'loading';
    }
    if (assignments.isError) {
      return 'assignment-error';
    }
    if (providerState === BillingProviderState.AVAILABLE) {
      if (hasCurrentAssignment && accounts.isLoading) {
        return 'loading';
      }
      if (hasCurrentAssignment && accounts.isError) {
        return 'assignment-error';
      }
      return 'available';
    }
    if (providerState === BillingProviderState.UNAVAILABLE) {
      return hasCurrentAssignment ? 'assignment-error' : 'unavailable';
    }
    return 'assignment-error';
  }
  if (status.isLoading) {
    return 'loading';
  }
  if (status.isError) {
    return isPermissionDenied(status.error) ? 'permission-denied' : 'status-error';
  }
  if (providerState === BillingProviderState.AVAILABLE) {
    return 'available';
  }
  if (providerState === BillingProviderState.UNAVAILABLE) {
    return 'unavailable';
  }
  return providerState !== BillingProviderState.NOT_CONFIGURED ? 'status-error' : 'legacy';
};

const TenantBillingStep = ({
  mode,
  providerKey = '',
  providerName = '',
  isEdit = false,
  currentAssignment,
}: TenantBillingStepProps) => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<TenantValues>();
  const shouldLoadAccounts = mode === 'available' && values.billingChoice === 'link';
  const accountsQuery = useListResource(
    BillingAccounts,
    { filter: BILLING_ACCOUNT_LIST_FILTER },
    { enabled: shouldLoadAccounts },
  );
  const assignmentsQuery = useListAllResources(
    TenantBillingAssignments,
    BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
    { enabled: shouldLoadAccounts },
  );

  const renderExternalBillingIdField = (helperText?: string) => (
    <TextField
      name="externalBillingId"
      label={t('External billing ID')}
      fieldId="tenant-external-billing-id"
      placeholder={t('e.g. A00078421')}
      helperText={helperText}
    />
  );

  if (mode === 'legacy') {
    return (
      <Stack hasGutter>
        <StackItem>
          <Content component="p">
            {t(
              'Enter an optional external billing ID for this tenant. You can leave it blank and add it later.',
            )}
          </Content>
        </StackItem>
        <StackItem>
          <OsacForm>{renderExternalBillingIdField()}</OsacForm>
        </StackItem>
      </Stack>
    );
  }

  if (mode === 'assignment-error') {
    return (
      <Alert variant="warning" isInline title={t('Billing assignment could not be verified')}>
        {t(
          'The current billing assignment could not be verified. Billing changes are unavailable.',
        )}
      </Alert>
    );
  }

  if (mode === 'loading') {
    return (
      <Stack hasGutter>
        <StackItem>
          <Spinner size="md" aria-label={t('Checking billing setup')} />
        </StackItem>
        <StackItem>
          <Content component="p">{t('Checking billing setup…')}</Content>
        </StackItem>
      </Stack>
    );
  }

  const selectedChoice = mode === 'available' ? values.billingChoice : 'later';
  const isLinking = selectedChoice === 'link';
  // A current assignment already covers billing and cannot be removed here.
  const choices =
    mode === 'available'
      ? currentAssignment
        ? (['link'] as const)
        : (['link', 'later'] as const)
      : (['later'] as const);
  const choiceOptions = choices.map((choice) => {
    const isLink = choice === 'link';
    return {
      value: choice,
      title: isLink
        ? currentAssignment
          ? t('Keep or change the billing account')
          : t('Link a billing account now')
        : t('Set up billing later'),
      description: isLink
        ? currentAssignment
          ? t('Keep the current account or replace it with a different one.')
          : t('Recommended when the account is already available on a billing platform.')
        : isEdit
          ? t('Save without billing now and link an account later.')
          : t('Register without billing now and link an account from tenant details later.'),
    };
  });
  const accounts = accountsQuery.data?.items ?? [];
  const assignments = assignmentsQuery.data?.items ?? [];
  const accountOptions = billingAccountSelectOptions(
    accounts,
    assignments,
    t,
    currentAssignment?.id,
  );
  const isLoading = shouldLoadAccounts && (accountsQuery.isLoading || assignmentsQuery.isLoading);
  const hasLoadError = shouldLoadAccounts && (accountsQuery.isError || assignmentsQuery.isError);
  const isEmpty = shouldLoadAccounts && !isLoading && !hasLoadError && accountOptions.length === 0;

  const handleAccountSelect = (accountId: string | number) => {
    const selected = accounts.find((account) => account.id === accountId);
    void setFieldValue(
      'billingAccountName',
      selected ? billingAccountDisplayName(selected, t) : '',
      false,
    );
  };

  const retryLists = () => {
    void accountsQuery.refetch();
    void assignmentsQuery.refetch();
  };

  return (
    <OsacForm>
      <Stack hasGutter>
        {mode === 'available' ? (
          <StackItem>
            <Content component="p">
              {currentAssignment
                ? t('Keep the current billing account or select a different account.')
                : isEdit
                  ? t('Link a billing account to this tenant, or set it up later.')
                  : t(
                      'Billing is optional at registration. Link an account now, or finish and set it up later.',
                    )}
            </Content>
          </StackItem>
        ) : (
          <StackItem>
            <BillingStepStatusAlert mode={mode} isEdit={isEdit} />
          </StackItem>
        )}

        <StackItem>
          <CardRadioField
            name="billingChoice"
            label={t('Billing choice')}
            selectedLabel={t('Selected')}
            fieldId="tenant-billing-choice"
            options={choiceOptions}
            selectedValue={selectedChoice}
          />
        </StackItem>

        {isLinking ? (
          <StackItem>
            <LinkBillingAccountFields
              providerOptions={[{ value: providerKey, label: providerName }]}
              options={accountOptions}
              providerName={providerName}
              allowBillingLater={!currentAssignment}
              isLoading={isLoading}
              hasLoadError={hasLoadError}
              isEmpty={isEmpty}
              onSelect={handleAccountSelect}
              onRetry={retryLists}
            />
          </StackItem>
        ) : (
          <StackItem>
            {renderExternalBillingIdField(t('Optional. Not checked against the platform.'))}
          </StackItem>
        )}
      </Stack>
    </OsacForm>
  );
};

export default TenantBillingStep;
