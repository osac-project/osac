import { useCallback, useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Bullseye, PageSection, Spinner, WizardStep } from '@patternfly/react-core';

import {
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatuses,
  type Tenant,
  type TenantBillingAssignment,
  TenantBillingAssignments,
  Tenants,
} from '@osac/types/private';
import {
  useCreateResource,
  useGetResource,
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ResourceWizardShell from '@osac/ui-components/components/Resource/ResourceWizardShell';

import {
  type TenantBillingFlowState,
  billingStepModeFor,
  billingValidationModeFor,
  pendingReassignment,
  submitTenantWizard,
} from './billingFlow';
import TenantBillingStep from './steps/TenantBillingStep';
import TenantGeneralStep from './steps/TenantGeneralStep';
import TenantReviewStep from './steps/TenantReviewStep';
import TenantBillingReassignmentConfirmation from './TenantBillingReassignmentConfirmation';
import { getTenantSchema, tenantStepHasErrors } from './validation';
import { type TenantValues, getTenantValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import { BILLING_ASSIGNMENT_CURRENT_LIST_FILTER } from '../../Billing/Assignments/billingAssignment';
import { BILLING_ACCOUNT_LIST_FILTER } from '../../Billing/billingAccount';
import { billingProviderDisplayName } from '../../Billing/billingProvider';
import { OSACWizardFooter } from '../../Wizard/OSACWizardFooter';
import { TENANTS_LIST_PATH } from '../routes';
import { currentTenantAssignment } from '../tenantBilling';

export type TenantWizardStartStep = 'general' | 'billing';

interface TenantWizardProps {
  tenant?: Tenant;
  startStep?: TenantWizardStartStep;
}

const START_INDEX: Record<TenantWizardStartStep, number> = {
  general: 1,
  billing: 2,
};

const TenantWizard = ({ tenant, startStep = 'general' }: TenantWizardProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [currentStep, setCurrentStep] = useState<string>(
    startStep === 'billing' ? 'billing' : 'general',
  );

  const [reassignmentConfirmation, setReassignmentConfirmation] = useState<{
    assignment: TenantBillingAssignment;
    values: TenantValues;
    settle: () => void;
  }>();
  const [isConfirmingReassignment, setIsConfirmingReassignment] = useState(false);
  const [billingLinkError, setBillingLinkError] = useState<string>();
  // Latches once the initial billing data has settled, so later reloads keep the
  // wizard and its Formik draft mounted with complete initial values.
  const [billingHydrated, setBillingHydrated] = useState(false);
  const billingStatus = useGetResource(BillingProviderStatuses, {});
  const providerStatus = billingStatus.data?.object;
  const isBillingConfigured =
    providerStatus !== undefined && providerStatus.state !== BillingProviderState.NOT_CONFIGURED;
  // Every current assignment, including other tenants', so revalidation can reject an
  // account another tenant already holds.
  const billingAssignments = useListAllResources(
    TenantBillingAssignments,
    BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
    {
      enabled:
        Boolean(tenant) &&
        !billingStatus.isLoading &&
        !billingStatus.isError &&
        isBillingConfigured,
    },
  );
  const currentAssignment = tenant
    ? currentTenantAssignment(tenant.id, billingAssignments.data?.items)
    : undefined;
  const billingAccounts = useListResource(
    BillingAccounts,
    { filter: BILLING_ACCOUNT_LIST_FILTER },
    {
      enabled:
        Boolean(tenant) &&
        providerStatus?.state === BillingProviderState.AVAILABLE &&
        Boolean(currentAssignment),
    },
  );
  const billingAccountList = billingAccounts.data?.items ?? [];
  const currentAccount = currentAssignment
    ? billingAccountList.find(
        (account) => account.id === currentAssignment.spec?.billingAccount?.id,
      )
    : undefined;
  const initialValues = getTenantValues(
    tenant,
    currentAssignment,
    t,
    providerStatus?.providerKey,
    currentAccount,
  );
  // Formik keeps the values it mounted with, so the baseline for "did the user change
  // billing?" is frozen too; the billing lists keep reloading underneath.
  const originalValuesRef = useRef<TenantValues | undefined>(undefined);
  const originalValues = originalValuesRef.current ?? initialValues;
  const billingStateRef = useRef<TenantBillingFlowState | undefined>(undefined);
  const billingState = (): TenantBillingFlowState =>
    (billingStateRef.current ??= { persistedBillingId: originalValues.externalBillingId });
  const createBillingAssignment = useCreateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });
  const updateBillingAssignment = useUpdateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });

  const billingStepMode = billingStepModeFor({
    isEdit: Boolean(tenant),
    providerState: providerStatus?.state,
    status: billingStatus,
    assignments: billingAssignments,
    accounts: billingAccounts,
    hasCurrentAssignment: Boolean(currentAssignment),
  });
  const billingMode = billingValidationModeFor(billingStepMode);
  const providerName = providerStatus?.providerKey
    ? billingProviderDisplayName(providerStatus.providerKey)
    : '';

  const {
    mutateAsync: createTenant,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(Tenants);
  const {
    mutateAsync: updateTenant,
    error: updateError,
    reset: resetUpdateError,
  } = useUpdateResource(Tenants);

  const handleErrorReset = useCallback(() => {
    resetCreateError();
    resetUpdateError();
  }, [resetCreateError, resetUpdateError]);

  const performSubmit = async (
    values: TenantValues,
    confirmedAssignment?: TenantBillingAssignment,
  ) => {
    setBillingLinkError(undefined);
    try {
      const outcome = await submitTenantWizard(
        {
          t,
          refetchAccounts: billingAccounts.refetch,
          refetchAssignments: billingAssignments.refetch,
          createAssignment: createBillingAssignment.mutateAsync,
          updateAssignment: updateBillingAssignment.mutateAsync,
          createTenant,
          updateTenant,
          resetUpdateError,
        },
        {
          tenant,
          currentAssignment,
          stepMode: billingStepMode,
          billingStatusFailed: billingStatus.isError,
          providerState: providerStatus?.state,
          originalValues,
        },
        billingState(),
        { values, confirmedAssignment },
      );
      if (outcome.kind === 'link-error') {
        setBillingLinkError(outcome.message);
        return;
      }
      if (outcome.warning) {
        navigate(outcome.to, { state: { billingCreationWarning: outcome.warning } });
        return;
      }
      navigate(outcome.to);
    } catch {
      // The footer alert shows the mutation error.
    }
  };

  const onSubmit = async (values: TenantValues) => {
    const reassigned = pendingReassignment({
      isEdit: Boolean(tenant),
      currentAssignment,
      stepMode: billingStepMode,
      values,
      originalValues,
    });
    if (reassigned) {
      // Keep the Formik submission open until the dialog settles, so navigating after a
      // confirmed reassignment is not treated as leaving with unsaved changes.
      await new Promise<void>((settle) => {
        setReassignmentConfirmation({ assignment: reassigned, values, settle });
      });
      return;
    }
    await performSubmit(values);
  };

  const isEditTenant = Boolean(tenant);
  const shouldLoadBillingAssignments = !billingStatus.isError && isBillingConfigured;
  const isBillingAssignmentListLoading =
    billingAssignments.isLoading || billingAssignments.isPlaceholderData;
  const isCurrentBillingAccountLoading =
    providerStatus?.state === BillingProviderState.AVAILABLE &&
    Boolean(currentAssignment) &&
    billingAccounts.isLoading;
  const editBillingDataLoading =
    isEditTenant &&
    (billingStatus.isLoading ||
      (shouldLoadBillingAssignments &&
        (isBillingAssignmentListLoading || isCurrentBillingAccountLoading)));

  useEffect(() => {
    if (!editBillingDataLoading) {
      setBillingHydrated(true);
      originalValuesRef.current ??= initialValues;
      billingStateRef.current ??= {
        persistedBillingId: originalValuesRef.current.externalBillingId,
      };
    }
  }, [editBillingDataLoading, initialValues]);

  if (editBillingDataLoading && !billingHydrated) {
    return (
      <PageSection hasBodyWrapper={false}>
        <Bullseye>
          <Spinner aria-label={t('Checking billing setup')} />
        </Bullseye>
      </PageSection>
    );
  }

  return (
    <>
      <ResourceWizardShell<TenantValues, string>
        initialValues={originalValues}
        validationSchema={getTenantSchema(t, billingMode)}
        onSubmit={onSubmit}
        parentTo={TENANTS_LIST_PATH}
        parentLabel={t('Tenants')}
        title={tenant ? t('Edit tenant') : t('Register tenant')}
        navAriaLabel={t('Tenant steps')}
        startIndex={START_INDEX[startStep]}
        isVisitRequired={!tenant}
        onStepChange={setCurrentStep}
        footer={
          <OSACWizardFooter
            onCancel={() => navigate(TENANTS_LIST_PATH)}
            stepHasErrors={tenantStepHasErrors}
            isEdit={Boolean(tenant)}
            isNextDisabled={billingHydrated && editBillingDataLoading}
            submitLabel={tenant ? t('Save') : t('Register tenant')}
            disableSubmitWhenPristine={Boolean(tenant)}
            errorTitle={tenant ? t('Unable to save tenant') : t('Unable to register tenant')}
            error={createError || updateError}
            onErrorReset={handleErrorReset}
          />
        }
      >
        <WizardStep id="general" name={t('General')}>
          {currentStep === 'general' && <TenantGeneralStep isEdit={Boolean(tenant)} />}
        </WizardStep>
        <WizardStep id="billing" name={t('Billing')}>
          {currentStep === 'billing' && (
            <TenantBillingStep
              mode={billingStepMode}
              providerKey={providerStatus?.providerKey}
              providerName={providerName}
              isEdit={Boolean(tenant)}
              currentAssignment={currentAssignment}
            />
          )}
        </WizardStep>
        <WizardStep id="review" name={t('Review')}>
          {currentStep === 'review' && (
            <TenantReviewStep
              tenant={tenant}
              initialValues={originalValues}
              billingMode={billingMode}
              providerName={providerName}
              currentAssignment={currentAssignment}
              billingChoiceUnavailable={billingStepMode === 'assignment-error'}
              billingLinkError={billingLinkError}
            />
          )}
        </WizardStep>
      </ResourceWizardShell>
      {reassignmentConfirmation && (
        <TenantBillingReassignmentConfirmation
          assignment={reassignmentConfirmation.assignment}
          currentAccountName={originalValues.billingAccountName}
          replacementAccountName={reassignmentConfirmation.values.billingAccountName}
          isSubmitting={isConfirmingReassignment}
          onCancel={() => {
            reassignmentConfirmation.settle();
            setReassignmentConfirmation(undefined);
          }}
          onConfirm={async () => {
            setIsConfirmingReassignment(true);
            await performSubmit(
              reassignmentConfirmation.values,
              reassignmentConfirmation.assignment,
            );
            setIsConfirmingReassignment(false);
            setReassignmentConfirmation(undefined);
            reassignmentConfirmation.settle();
          }}
        />
      )}
    </>
  );
};

export default TenantWizard;
