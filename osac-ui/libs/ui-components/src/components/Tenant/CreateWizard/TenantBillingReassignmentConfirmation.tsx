import {
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { type TenantBillingAssignment } from '@osac/types/private';

import type { TenantBillingStepMode } from './steps/TenantBillingStep';
import { type TenantValues, isBillingStepModified } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import { tenantBillingAssignmentStateLabel } from '../../Billing/billingAccount';
import { Timestamp } from '../../Primitives/Timestamp';

interface TenantBillingReassignmentConfirmationProps {
  assignment: TenantBillingAssignment;
  currentAccountName?: string;
  replacementAccountName?: string;
  isSubmitting: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}

const TenantBillingReassignmentConfirmation = ({
  assignment,
  currentAccountName,
  replacementAccountName,
  isSubmitting,
  onCancel,
  onConfirm,
}: TenantBillingReassignmentConfirmationProps) => {
  const { t } = useTranslation();
  const stateLabel = tenantBillingAssignmentStateLabel(assignment.status?.connectionState, t);

  return (
    <Modal
      variant="small"
      isOpen
      onClose={isSubmitting ? undefined : onCancel}
      aria-labelledby="tenant-billing-reassignment-title"
      aria-describedby="tenant-billing-reassignment-description"
      elementToFocus="#tenant-billing-reassignment-cancel"
    >
      <ModalHeader
        title={t('Confirm billing account reassignment')}
        labelId="tenant-billing-reassignment-title"
      />
      <ModalBody>
        <Stack hasGutter>
          <StackItem id="tenant-billing-reassignment-description">
            {t('The current billing interval closes and a new interval starts now.')}
          </StackItem>
          <StackItem>
            <DescriptionList isCompact>
              {replacementAccountName && (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Billing account')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {currentAccountName && (
                      <>
                        <span
                          className="pf-v6-u-text-color-subtle"
                          style={{ textDecoration: 'line-through' }}
                        >
                          {currentAccountName}
                        </span>
                        {' → '}
                      </>
                    )}
                    <strong>{replacementAccountName}</strong>
                  </DescriptionListDescription>
                </DescriptionListGroup>
              )}
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Effective interval')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={assignment.status?.effectiveFromTimestamp} />
                  {' — '}
                  {assignment.status?.effectiveToTimestamp ? (
                    <Timestamp value={assignment.status.effectiveToTimestamp} />
                  ) : (
                    t('Current')
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Billing status')}</DescriptionListTerm>
                <DescriptionListDescription>{stateLabel}</DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </StackItem>
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button
          variant="primary"
          onClick={onConfirm}
          isDisabled={isSubmitting}
          isLoading={isSubmitting}
        >
          {t('Confirm reassignment')}
        </Button>
        <Button
          id="tenant-billing-reassignment-cancel"
          variant="link"
          onClick={onCancel}
          isDisabled={isSubmitting}
        >
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default TenantBillingReassignmentConfirmation;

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
