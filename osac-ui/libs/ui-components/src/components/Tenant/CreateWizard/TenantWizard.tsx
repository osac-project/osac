import { useCallback, useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Code, ConnectError } from '@connectrpc/connect';
import { Bullseye, PageSection, Spinner, WizardStep } from '@patternfly/react-core';

import {
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatuses,
  type Tenant,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignments,
  Tenants,
} from '@osac/types/private';
import {
  useCreateResource,
  useGetResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ResourceWizardShell from '@osac/ui-components/components/Resource/ResourceWizardShell';

import { buildTenantCreatePayload, buildTenantUpdatePayload } from './payload';
import TenantBillingStep from './steps/TenantBillingStep';
import type { TenantBillingStepMode } from './steps/TenantBillingStep';
import TenantGeneralStep from './steps/TenantGeneralStep';
import TenantReviewStep from './steps/TenantReviewStep';
import TenantBillingReassignmentConfirmation from './TenantBillingReassignmentConfirmation';
import {
  type TenantBillingValidationMode,
  getTenantSchema,
  tenantStepHasErrors,
} from './validation';
import { type TenantValues, getTenantValues, isBillingStepModified } from './values';
import { cel } from '../../../api/cel';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import {
  assignmentSelectionMessage,
  assignmentUpdateObject,
  createAssignmentAfterRevalidation,
  hasPendingRemediation,
  isCurrentAssignment,
  refetchBillingLists,
} from '../../Billing/Assignments/billingAssignment';
import { BILLING_ACCOUNT_LIST_FILTER } from '../../Billing/billingAccount';
import { billingProviderDisplayName } from '../../Billing/billingProvider';
import { OSACWizardFooter } from '../../Wizard/OSACWizardFooter';
import type { TenantBillingCreationWarningData } from '../DetailsPage/TenantBillingCreationWarning';
import { TENANTS_LIST_PATH, tenantDetailsPath } from '../routes';
import { currentTenantAssignment } from '../tenantBilling';

export type TenantWizardStartStep = 'general' | 'billing';

// Whether the API accepted the assignment write. Only a write that failed leaves the
// manual billing ID to restore; a successful one may still carry a remediation warning.
interface AssignmentLinkOutcome {
  writeSucceeded: boolean;
  warning?: TenantBillingCreationWarningData;
}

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
  const assignmentFilter = tenant
    ? cel<TenantBillingAssignment>((builder) => builder.field('metadata.tenant').equals(tenant.id))
    : undefined;
  const billingAssignments = useListResource(
    TenantBillingAssignments,
    { filter: assignmentFilter },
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
  // What the API now stores, which differs from the mount baseline once this wizard writes
  // the ID itself. A retry after a failed restore must compare against this value.
  const persistedBillingIdRef = useRef<string | undefined>(undefined);
  const persistedBillingId = persistedBillingIdRef.current ?? originalValues.externalBillingId;
  // The ID a save removed and has not put back. It outlives a failed restore so a retried
  // link cannot leave the tenant with neither the assignment nor the stored ID.
  const unrestoredBillingIdRef = useRef<string | undefined>(undefined);
  const createBillingAssignment = useCreateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });
  const updateBillingAssignment = useUpdateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });

  let billingStepMode: TenantBillingStepMode = 'legacy';
  if (tenant) {
    if (billingStatus.isLoading) {
      billingStepMode = 'loading';
    } else if (billingStatus.isError) {
      billingStepMode = 'assignment-error';
    } else if (providerStatus?.state === BillingProviderState.NOT_CONFIGURED) {
      billingStepMode = 'legacy';
    } else if (billingAssignments.isLoading || billingAssignments.isPlaceholderData) {
      billingStepMode = 'loading';
    } else if (billingAssignments.isError) {
      billingStepMode = 'assignment-error';
    } else if (providerStatus?.state === BillingProviderState.AVAILABLE) {
      if (currentAssignment && billingAccounts.isLoading) {
        billingStepMode = 'loading';
      } else if (currentAssignment && billingAccounts.isError) {
        billingStepMode = 'assignment-error';
      } else {
        billingStepMode = 'available';
      }
    } else if (providerStatus?.state === BillingProviderState.UNAVAILABLE) {
      billingStepMode = currentAssignment ? 'assignment-error' : 'unavailable';
    } else {
      billingStepMode = 'assignment-error';
    }
  } else if (billingStatus.isLoading) {
    billingStepMode = 'loading';
  } else if (billingStatus.isError) {
    billingStepMode =
      billingStatus.error instanceof ConnectError &&
      billingStatus.error.code === Code.PermissionDenied
        ? 'permission-denied'
        : 'status-error';
  } else if (providerStatus?.state === BillingProviderState.AVAILABLE) {
    billingStepMode = 'available';
  } else if (providerStatus?.state === BillingProviderState.UNAVAILABLE) {
    billingStepMode = 'unavailable';
  } else if (providerStatus?.state !== BillingProviderState.NOT_CONFIGURED) {
    billingStepMode = 'status-error';
  }
  const billingMode: TenantBillingValidationMode =
    billingStepMode === 'available'
      ? 'configured'
      : billingStepMode === 'legacy'
        ? 'legacy'
        : 'later';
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

  const assignmentWarning = (
    assignment: TenantBillingAssignment | undefined,
  ): TenantBillingCreationWarningData | undefined => {
    if (assignment?.status?.connectionState === TenantBillingAssignmentConnectionState.CONNECTED) {
      return undefined;
    }
    if (assignment?.status?.connectionState === TenantBillingAssignmentConnectionState.PENDING) {
      return {
        state: 'pending',
        message: t(
          hasPendingRemediation(assignment)
            ? 'The assignment needs provider-side verification. Follow the pending remediation on the Billing page.'
            : 'The billing assignment is pending. An administrator can review it from the Billing page.',
        ),
      };
    }
    return {
      state: 'failed',
      message: t(
        'The billing assignment failed. An administrator can review it from the Billing page.',
      ),
    };
  };

  const createAssignmentForTenant = async (
    tenantId: string,
    accountId: string,
  ): Promise<AssignmentLinkOutcome> => {
    try {
      const outcome = await createAssignmentAfterRevalidation(
        billingAccounts.refetch,
        billingAssignments.refetch,
        (object) => createBillingAssignment.mutateAsync({ object }),
        tenantId,
        accountId,
        t,
      );
      if (!outcome.ok) {
        return {
          writeSucceeded: false,
          warning: {
            state: 'failed',
            message: 'error' in outcome ? getErrorMessage(outcome.error) : outcome.message,
          },
        };
      }
      // The API accepted the write, so the assignment owns billing from here on even when
      // the provider still reports it as pending or failed.
      return { writeSucceeded: true, warning: assignmentWarning(outcome.response.object) };
    } catch (error) {
      return {
        writeSucceeded: false,
        warning: { state: 'failed', message: getErrorMessage(error) },
      };
    }
  };

  const updateAssignmentForTenant = async (
    assignment: TenantBillingAssignment,
    tenantId: string,
    accountId: string,
  ): Promise<TenantBillingCreationWarningData | undefined> => {
    try {
      const fresh = await refetchBillingLists(billingAccounts.refetch, billingAssignments.refetch);
      if (!fresh.ok) {
        return { state: 'failed', message: getErrorMessage(fresh.error) };
      }
      const selectionMessage = assignmentSelectionMessage(
        fresh.accounts,
        fresh.assignments,
        tenantId,
        accountId,
        t,
        assignment.id,
      );
      if (selectionMessage) {
        return { state: 'failed', message: selectionMessage };
      }
      const current = fresh.assignments.find(
        (candidate) => candidate.id === assignment.id && isCurrentAssignment(candidate),
      );
      if (!current) {
        return {
          state: 'failed',
          message: t(
            'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
          ),
        };
      }
      const response = await updateBillingAssignment.mutateAsync({
        object: assignmentUpdateObject(current, accountId),
      });
      return assignmentWarning(response.object);
    } catch (error) {
      return { state: 'failed', message: getErrorMessage(error) };
    }
  };

  // An assignment and a manual ID must never coexist; the wizard is the only place that
  // enforces it today. A failed link puts the stored ID back only when the refreshed list
  // still shows no current assignment.
  const restoreManualBillingId = async (
    tenantId: string,
    manualId: string,
  ): Promise<string | undefined> => {
    const assignments = await billingAssignments.refetch();
    if (assignments.isError) {
      return t(
        'The billing account could not be linked or verified. The stored external billing ID {{billingId}} was not restored; set it again before this tenant is billed.',
        { billingId: manualId },
      );
    }
    if (currentTenantAssignment(tenantId, assignments.data?.items)) {
      unrestoredBillingIdRef.current = undefined;
      return undefined;
    }
    try {
      await updateTenant({ object: { id: tenantId, spec: { externalBillingId: manualId } } });
      persistedBillingIdRef.current = manualId;
      unrestoredBillingIdRef.current = undefined;
      return undefined;
    } catch (error) {
      // Only this message is accurate: the footer would say the tenant was not saved.
      resetUpdateError();
      return t(
        'The billing account could not be linked and the stored external billing ID {{billingId}} could not be restored: {{message}}',
        { billingId: manualId, message: getErrorMessage(error) },
      );
    }
  };

  const performSubmit = async (
    values: TenantValues,
    confirmedAssignment?: TenantBillingAssignment,
  ) => {
    try {
      setBillingLinkError(undefined);
      if (tenant) {
        // Only a change the user made may clear the stored ID or move the assignment;
        // the default radio choice alone must not.
        const billingChanged = isBillingStepModified(values, originalValues);
        const linksBilling =
          billingStepMode === 'available' && values.billingChoice === 'link' && billingChanged;
        const clearsManualBillingId =
          linksBilling && !currentAssignment && persistedBillingId !== '';
        // The ID this save has to put back: the one it clears now, or the one an earlier
        // failed restore still owes. Nothing is owed while an assignment owns billing.
        const billingIdToRestore = clearsManualBillingId
          ? persistedBillingId
          : currentAssignment
            ? undefined
            : unrestoredBillingIdRef.current;
        const includeExternalBillingId =
          billingStepMode === 'legacy' ||
          (!currentAssignment &&
            (billingStepMode !== 'available' || values.billingChoice === 'later'));
        const savedBillingId = linksBilling ? '' : values.externalBillingId;
        const payload = buildTenantUpdatePayload(
          linksBilling ? { ...values, externalBillingId: '' } : values,
          { ...originalValues, externalBillingId: persistedBillingId },
          includeExternalBillingId || linksBilling,
        );
        if (Object.keys(payload.spec ?? {}).length > 0) {
          await updateTenant({ object: { id: tenant.id, ...payload } });
          if (payload.spec !== undefined && 'externalBillingId' in payload.spec) {
            persistedBillingIdRef.current = savedBillingId;
            // Writing the ID back settles the obligation; clearing it starts one that
            // only restoration or a new assignment can end.
            unrestoredBillingIdRef.current = savedBillingId === '' ? billingIdToRestore : undefined;
          }
        }

        if (confirmedAssignment) {
          // The user already confirmed the reassignment, so it must not depend on
          // billing still being available when the dialog settles. Report a failure
          // instead of navigating as though the reassignment ran.
          const billingAvailable =
            !billingStatus.isError && providerStatus?.state === BillingProviderState.AVAILABLE;
          const warning: TenantBillingCreationWarningData | undefined = billingAvailable
            ? await updateAssignmentForTenant(
                confirmedAssignment,
                tenant.id,
                values.billingAccountId,
              )
            : {
                state: 'failed',
                message: t('The billing provider is unavailable. Try again later.'),
              };
          if (warning) {
            navigate(tenantDetailsPath(tenant.id), {
              state: { billingCreationWarning: { ...warning, operation: 'reassigned' } },
            });
            return;
          }
          navigate(TENANTS_LIST_PATH);
          return;
        }

        let warning: TenantBillingCreationWarningData | undefined;
        if (linksBilling && !currentAssignment) {
          const link = await createAssignmentForTenant(tenant.id, values.billingAccountId);
          warning = link.warning;
          if (link.writeSucceeded) {
            // The API accepted the assignment, so billing no longer comes from the manual
            // ID and a pending connection is not a reason to put it back.
            unrestoredBillingIdRef.current = undefined;
          } else {
            // The obligation survives retries until the ID is back or an assignment exists.
            const restoreId = unrestoredBillingIdRef.current;
            if (restoreId !== undefined) {
              const restoreError = await restoreManualBillingId(tenant.id, restoreId);
              if (restoreError) {
                setBillingLinkError(restoreError);
                return;
              }
            }
          }
        } else if (
          linksBilling &&
          currentAssignment &&
          values.billingAccountId !== currentAssignment.spec?.billingAccount?.id
        ) {
          warning = await updateAssignmentForTenant(
            confirmedAssignment ?? currentAssignment,
            tenant.id,
            values.billingAccountId,
          );
        }
        if (warning) {
          navigate(tenantDetailsPath(tenant.id), {
            state: {
              billingCreationWarning: {
                ...warning,
                operation: currentAssignment ? 'reassigned' : 'updated',
              },
            },
          });
          return;
        }
        navigate(TENANTS_LIST_PATH);
        return;
      }

      // The account the owner picked, not the live provider state, decides whether this
      // registration links billing: a provider flip must not drop the selection.
      const linksBilling = values.billingChoice === 'link' && values.billingAccountId !== '';
      const created = await createTenant({
        object: buildTenantCreatePayload(values, linksBilling),
      });
      if (created.object?.id) {
        const tenantId = created.object.id;
        if (linksBilling) {
          const billingAvailable =
            !billingStatus.isError && providerStatus?.state === BillingProviderState.AVAILABLE;
          const link: AssignmentLinkOutcome = billingAvailable
            ? await createAssignmentForTenant(tenantId, values.billingAccountId)
            : {
                writeSucceeded: false,
                warning: {
                  state: 'failed',
                  message: t('The billing provider is unavailable. Try again later.'),
                },
              };
          if (link.warning) {
            navigate(tenantDetailsPath(tenantId), {
              state: { billingCreationWarning: { ...link.warning, operation: 'registered' } },
            });
            return;
          }
        }
        navigate(tenantDetailsPath(tenantId));
      } else {
        navigate(TENANTS_LIST_PATH);
      }
    } catch {
      // The footer alert shows the mutation error.
    }
  };

  const onSubmit = async (values: TenantValues) => {
    if (
      tenant &&
      currentAssignment &&
      billingStepMode === 'available' &&
      values.billingChoice === 'link' &&
      isBillingStepModified(values, originalValues) &&
      values.billingAccountId !== currentAssignment.spec?.billingAccount?.id
    ) {
      // Keep the Formik submission open until the dialog settles, so navigating after a
      // confirmed reassignment is not treated as leaving with unsaved changes.
      await new Promise<void>((settle) => {
        setReassignmentConfirmation({ assignment: currentAssignment, values, settle });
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
