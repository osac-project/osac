import type { MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingProviderState,
  type Tenant,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  type TenantBillingAssignmentSchema,
  type TenantSchema,
} from '@osac/types/private';

import { getErrorMessage } from '../../../utils/error';
import {
  type BillingListRefetchResult,
  assignmentChangedMessage,
  assignmentSelectionMessage,
  assignmentUpdateObject,
  createAssignmentAfterRevalidation,
  hasPendingRemediation,
  isCurrentAssignment,
  refetchBillingLists,
} from '../../Billing/Assignments/billingAssignment';
import { TENANTS_LIST_PATH, tenantDetailsPath } from '../routes';
import { currentTenantAssignment } from '../tenantBilling';
import { buildTenantCreatePayload, buildTenantUpdatePayload } from './payload';
import type { TenantBillingStepMode } from './steps/TenantBillingStep';
import type { TenantBillingValidationMode } from './validation';
import { type TenantValues, isBillingStepModified } from './values';

// Every billing decision the tenant wizard makes, free of React: which step to show,
// which warning a write produces, and what a save does to the tenant and its
// assignment. The component supplies the query and mutation callbacks.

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

/** What the validation schema requires of the billing fields for the step shown. */
export const billingValidationModeFor = (
  mode: TenantBillingStepMode,
): TenantBillingValidationMode =>
  mode === 'available' ? 'configured' : mode === 'legacy' ? 'legacy' : 'later';

/** The billing warning the tenant details page renders after a save. */
export interface TenantBillingCreationWarningData {
  state: 'pending' | 'failed';
  message: string;
  operation?: 'registered' | 'updated' | 'reassigned';
}

// Whether the API accepted the assignment write. Only a write that failed leaves the
// manual billing ID to restore; a successful one may still carry a remediation warning.
interface AssignmentLinkOutcome {
  writeSucceeded: boolean;
  warning?: TenantBillingCreationWarningData;
}

/** What the wizard must remember between saves about the tenant's billing ID. */
export interface TenantBillingFlowState {
  /** The ID the API stores now, which a save can move away from the mount baseline. */
  persistedBillingId: string;
  /** An ID a save removed and has not put back, so a retried link cannot lose it. */
  unrestoredBillingId?: string;
}

export interface TenantBillingSubmitContext {
  tenant?: Tenant;
  currentAssignment?: TenantBillingAssignment;
  stepMode: TenantBillingStepMode;
  billingStatusFailed: boolean;
  providerState?: BillingProviderState;
  originalValues: TenantValues;
}

type TenantCreate = (request: {
  object: MessageInitShape<typeof TenantSchema>;
}) => Promise<{ object?: Tenant }>;

type TenantUpdate = (request: {
  object: MessageInitShape<typeof TenantSchema> & { id: string };
}) => Promise<unknown>;

type AssignmentWrite = (request: {
  object: MessageInitShape<typeof TenantBillingAssignmentSchema>;
}) => Promise<{ object?: TenantBillingAssignment }>;

export interface TenantBillingFlowDeps {
  t: TFunction;
  refetchAccounts: () => Promise<BillingListRefetchResult<BillingAccount>>;
  refetchAssignments: () => Promise<BillingListRefetchResult<TenantBillingAssignment>>;
  createAssignment: AssignmentWrite;
  updateAssignment: AssignmentWrite;
  createTenant: TenantCreate;
  updateTenant: TenantUpdate;
  /** Clears the mutation error a failed billing-ID restore would otherwise show. */
  resetUpdateError: () => void;
}

/** Where the wizard goes afterwards, and the warning the details page must render. */
export type TenantBillingSubmitOutcome =
  | { kind: 'navigate'; to: string; warning?: TenantBillingCreationWarningData }
  | { kind: 'link-error'; message: string };

/** The warning the tenant details page shows for an assignment the API accepted. */
const assignmentWarning = (
  assignment: TenantBillingAssignment | undefined,
  t: TFunction,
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

const providerUnavailableWarning = (t: TFunction): TenantBillingCreationWarningData => ({
  state: 'failed',
  message: t('The billing provider is unavailable. Try again later.'),
});

const isBillingAvailable = (context: TenantBillingSubmitContext): boolean =>
  !context.billingStatusFailed && context.providerState === BillingProviderState.AVAILABLE;

const createAssignmentForTenant = async (
  deps: TenantBillingFlowDeps,
  tenantId: string,
  accountId: string,
): Promise<AssignmentLinkOutcome> => {
  try {
    const outcome = await createAssignmentAfterRevalidation(
      deps.refetchAccounts,
      deps.refetchAssignments,
      (object) => deps.createAssignment({ object }),
      tenantId,
      accountId,
      deps.t,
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
    return { writeSucceeded: true, warning: assignmentWarning(outcome.response.object, deps.t) };
  } catch (error) {
    return {
      writeSucceeded: false,
      warning: { state: 'failed', message: getErrorMessage(error) },
    };
  }
};

const updateAssignmentForTenant = async (
  deps: TenantBillingFlowDeps,
  assignment: TenantBillingAssignment,
  tenantId: string,
  accountId: string,
): Promise<TenantBillingCreationWarningData | undefined> => {
  try {
    const fresh = await refetchBillingLists(deps.refetchAccounts, deps.refetchAssignments);
    if (!fresh.ok) {
      return { state: 'failed', message: getErrorMessage(fresh.error) };
    }
    // The refreshed assignment is the write target, so a missing one ends the save first.
    const current = fresh.assignments.find(
      (candidate) => candidate.id === assignment.id && isCurrentAssignment(candidate),
    );
    if (!current) {
      return { state: 'failed', message: assignmentChangedMessage(deps.t) };
    }
    const selectionMessage = assignmentSelectionMessage(
      fresh.accounts,
      fresh.assignments,
      tenantId,
      accountId,
      deps.t,
      assignment.id,
    );
    if (selectionMessage) {
      return { state: 'failed', message: selectionMessage };
    }
    const response = await deps.updateAssignment({
      object: assignmentUpdateObject(current, accountId),
    });
    return assignmentWarning(response.object, deps.t);
  } catch (error) {
    return { state: 'failed', message: getErrorMessage(error) };
  }
};

type RestoreOutcome = { ok: true; restoredBillingId?: string } | { ok: false; message: string };

// An assignment and a manual ID must never coexist; the wizard is the only place that
// enforces it today. A failed link puts the stored ID back only when the refreshed list
// still shows no current assignment.
const restoreManualBillingId = async (
  deps: TenantBillingFlowDeps,
  tenantId: string,
  manualId: string,
): Promise<RestoreOutcome> => {
  const assignments = await deps.refetchAssignments();
  if (assignments.isError) {
    return {
      ok: false,
      message: deps.t(
        'The billing account could not be linked or verified. The stored external billing ID {{billingId}} was not restored; set it again before this tenant is billed.',
        { billingId: manualId },
      ),
    };
  }
  if (currentTenantAssignment(tenantId, assignments.data?.items)) {
    return { ok: true };
  }
  try {
    await deps.updateTenant({ object: { id: tenantId, spec: { externalBillingId: manualId } } });
    return { ok: true, restoredBillingId: manualId };
  } catch (error) {
    // Only this message is accurate: the footer would say the tenant was not saved.
    deps.resetUpdateError();
    return {
      ok: false,
      message: deps.t(
        'The billing account could not be linked and the stored external billing ID {{billingId}} could not be restored: {{message}}',
        { billingId: manualId, message: getErrorMessage(error) },
      ),
    };
  }
};

const navigateWithWarning = (
  to: string,
  warning: TenantBillingCreationWarningData,
  operation: TenantBillingCreationWarningData['operation'],
): TenantBillingSubmitOutcome => ({ kind: 'navigate', to, warning: { ...warning, operation } });

/** The assignment a save must confirm before replacing, if any. */
export const pendingReassignment = (input: {
  isEdit: boolean;
  currentAssignment?: TenantBillingAssignment;
  stepMode: TenantBillingStepMode;
  values: TenantValues;
  originalValues: TenantValues;
}): TenantBillingAssignment | undefined => {
  const { isEdit, currentAssignment, stepMode, values, originalValues } = input;
  const replacesAssignment =
    values.billingAccountId !== currentAssignment?.spec?.billingAccount?.id;
  if (
    isEdit &&
    currentAssignment &&
    stepMode === 'available' &&
    values.billingChoice === 'link' &&
    replacesAssignment &&
    isBillingStepModified(values, originalValues)
  ) {
    return currentAssignment;
  }
  return undefined;
};

const submitEdit = async (
  deps: TenantBillingFlowDeps,
  context: TenantBillingSubmitContext & { tenant: Tenant },
  state: TenantBillingFlowState,
  values: TenantValues,
  confirmedAssignment: TenantBillingAssignment | undefined,
): Promise<TenantBillingSubmitOutcome> => {
  const { tenant, currentAssignment, originalValues } = context;
  const tenantId = tenant.id;
  // Only a change the user made may clear the stored ID or move the assignment;
  // the default radio choice alone must not.
  const linksBilling =
    context.stepMode === 'available' &&
    values.billingChoice === 'link' &&
    isBillingStepModified(values, originalValues);
  const clearsManualBillingId =
    linksBilling && !currentAssignment && state.persistedBillingId !== '';
  // The ID this save has to put back: the one it clears now, or the one an earlier
  // failed restore still owes. Nothing is owed while an assignment owns billing.
  const billingIdToRestore = clearsManualBillingId
    ? state.persistedBillingId
    : currentAssignment
      ? undefined
      : state.unrestoredBillingId;
  const includeExternalBillingId =
    context.stepMode === 'legacy' ||
    (!currentAssignment && (context.stepMode !== 'available' || values.billingChoice === 'later'));
  const savedBillingId = linksBilling ? '' : values.externalBillingId;
  const payload = buildTenantUpdatePayload(
    linksBilling ? { ...values, externalBillingId: '' } : values,
    { ...originalValues, externalBillingId: state.persistedBillingId },
    includeExternalBillingId || linksBilling,
  );
  if (Object.keys(payload.spec ?? {}).length > 0) {
    await deps.updateTenant({ object: { id: tenantId, ...payload } });
    if (payload.spec !== undefined && 'externalBillingId' in payload.spec) {
      state.persistedBillingId = savedBillingId;
      // Writing the ID back settles the obligation; clearing it starts one that
      // only restoration or a new assignment can end.
      state.unrestoredBillingId = savedBillingId === '' ? billingIdToRestore : undefined;
    }
  }

  if (confirmedAssignment) {
    // The user already confirmed the reassignment, so it must not depend on
    // billing still being available when the dialog settles. Report a failure
    // instead of navigating as though the reassignment ran.
    const warning = isBillingAvailable(context)
      ? await updateAssignmentForTenant(
          deps,
          confirmedAssignment,
          tenantId,
          values.billingAccountId,
        )
      : providerUnavailableWarning(deps.t);
    return warning
      ? navigateWithWarning(tenantDetailsPath(tenantId), warning, 'reassigned')
      : { kind: 'navigate', to: TENANTS_LIST_PATH };
  }

  let warning: TenantBillingCreationWarningData | undefined;
  if (linksBilling && !currentAssignment) {
    const link = await createAssignmentForTenant(deps, tenantId, values.billingAccountId);
    warning = link.warning;
    if (link.writeSucceeded) {
      // The API accepted the assignment, so billing no longer comes from the manual
      // ID and a pending connection is not a reason to put it back.
      state.unrestoredBillingId = undefined;
    } else if (state.unrestoredBillingId !== undefined) {
      // The obligation survives retries until the ID is back or an assignment exists.
      const restore = await restoreManualBillingId(deps, tenantId, state.unrestoredBillingId);
      if (!restore.ok) {
        return { kind: 'link-error', message: restore.message };
      }
      state.persistedBillingId = restore.restoredBillingId ?? state.persistedBillingId;
      state.unrestoredBillingId = undefined;
    }
  } else if (
    linksBilling &&
    currentAssignment &&
    values.billingAccountId !== currentAssignment.spec?.billingAccount?.id
  ) {
    warning = await updateAssignmentForTenant(
      deps,
      confirmedAssignment ?? currentAssignment,
      tenantId,
      values.billingAccountId,
    );
  }
  if (warning) {
    return navigateWithWarning(
      tenantDetailsPath(tenantId),
      warning,
      currentAssignment ? 'reassigned' : 'updated',
    );
  }
  return { kind: 'navigate', to: TENANTS_LIST_PATH };
};

const submitCreate = async (
  deps: TenantBillingFlowDeps,
  context: TenantBillingSubmitContext,
  values: TenantValues,
): Promise<TenantBillingSubmitOutcome> => {
  // The account the owner picked, not the live provider state, decides whether this
  // registration links billing: a provider flip must not drop the selection.
  const linksBilling = values.billingChoice === 'link' && values.billingAccountId !== '';
  const created = await deps.createTenant({
    object: buildTenantCreatePayload(values, linksBilling),
  });
  if (!created.object?.id) {
    return { kind: 'navigate', to: TENANTS_LIST_PATH };
  }
  const tenantId = created.object.id;
  if (linksBilling) {
    const link: AssignmentLinkOutcome = isBillingAvailable(context)
      ? await createAssignmentForTenant(deps, tenantId, values.billingAccountId)
      : { writeSucceeded: false, warning: providerUnavailableWarning(deps.t) };
    if (link.warning) {
      return navigateWithWarning(tenantDetailsPath(tenantId), link.warning, 'registered');
    }
  }
  return { kind: 'navigate', to: tenantDetailsPath(tenantId) };
};

/**
 * Saves the tenant and its billing assignment, returning where to go next. A
 * tenant write that throws propagates so the wizard footer can show it.
 */
export const submitTenantWizard = async (
  deps: TenantBillingFlowDeps,
  context: TenantBillingSubmitContext,
  state: TenantBillingFlowState,
  {
    values,
    confirmedAssignment,
  }: {
    values: TenantValues;
    confirmedAssignment?: TenantBillingAssignment;
  },
): Promise<TenantBillingSubmitOutcome> => {
  const { tenant } = context;
  return tenant
    ? submitEdit(deps, { ...context, tenant }, state, values, confirmedAssignment)
    : submitCreate(deps, context, values);
};
