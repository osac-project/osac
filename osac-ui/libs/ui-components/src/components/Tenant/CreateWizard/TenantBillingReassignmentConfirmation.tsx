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

import {
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import { tenantBillingAssignmentStateLabel } from '../../../api/v1/billing-account';
import { useTranslation } from '../../../hooks/useTranslation';
import { Timestamp } from '../../Primitives/Timestamp';

interface TenantBillingReassignmentConfirmationProps {
  assignment: TenantBillingAssignment;
  isSubmitting: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}

const TenantBillingReassignmentConfirmation = ({
  assignment,
  isSubmitting,
  onCancel,
  onConfirm,
}: TenantBillingReassignmentConfirmationProps) => {
  const { t } = useTranslation();
  const stateLabel = tenantBillingAssignmentStateLabel(
    assignment.status?.connectionState ?? TenantBillingAssignmentConnectionState.UNSPECIFIED,
    t,
  );

  return (
    <Modal
      variant="small"
      isOpen
      onClose={isSubmitting ? undefined : onCancel}
      aria-labelledby="tenant-billing-reassignment-title"
    >
      <ModalHeader
        title={t('Confirm billing account reassignment')}
        labelId="tenant-billing-reassignment-title"
      />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            {t('The current billing interval closes and a new interval starts now.')}
          </StackItem>
          <StackItem>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Effective interval')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={assignment.status?.effectiveFromTimestamp} />
                  {' – '}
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
        <Button variant="link" onClick={onCancel} isDisabled={isSubmitting}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default TenantBillingReassignmentConfirmation;
