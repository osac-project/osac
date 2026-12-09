import {
  Alert,
  Button,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import {
  type QuotaLimitRequest,
  QuotaLimitRequestState,
  QuotaLimitRequests,
  QuotaLimits,
  QuotaUsage,
} from '@osac/types';
import { useUpdateResource } from '@osac/ui-components/api/use-resource';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { describeQuotaDimension } from '../utils/quotaDimensions';

const CONFIRM_TITLE_ID = 'quota-request-confirm-title';

interface QuotaRequestReviewDialogProps {
  request: QuotaLimitRequest;
  state: QuotaLimitRequestState.APPROVED | QuotaLimitRequestState.DENIED;
  onClose: () => void;
}

const QuotaRequestReviewDialog = ({ request, state, onClose }: QuotaRequestReviewDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const updateRequest = useUpdateResource(QuotaLimitRequests, {
    invalidate: [QuotaLimits, QuotaUsage],
  });

  const info = request.spec?.dimension ? describeQuotaDimension(request.spec.dimension) : undefined;

  const review = async () => {
    try {
      await updateRequest.mutateAsync({
        object: {
          id: request.id,
          status: { state },
        },
      });
      addToast({
        title:
          state === QuotaLimitRequestState.APPROVED ? t('Request approved') : t('Request denied'),
        variant: 'success',
      });
      onClose();
    } catch {
      // ignore
    }
  };

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen
      onClose={updateRequest.isPending ? undefined : onClose}
      aria-labelledby={CONFIRM_TITLE_ID}
    >
      <ModalHeader
        title={
          state === QuotaLimitRequestState.APPROVED
            ? t('Approve quota request?')
            : t('Deny quota request?')
        }
        titleIconVariant={state === QuotaLimitRequestState.DENIED ? 'warning' : undefined}
        labelId={CONFIRM_TITLE_ID}
      />
      <ModalBody>
        <Stack hasGutter>
          {info ? (
            <>
              <StackItem>
                {t('{{tenant}} asked for {{value}} {{unit}} of {{dimension}}.', {
                  tenant: request.metadata?.tenant ?? '',
                  value: request.spec?.requestedValue?.toString() ?? '0',
                  unit: info.unit,
                  dimension: info.label,
                })}
              </StackItem>
              <StackItem>
                {state === QuotaLimitRequestState.APPROVED
                  ? t('Approving sets this as the tenant override.')
                  : t('Denying changes no limit. The request becomes final.')}
              </StackItem>
            </>
          ) : null}
          {updateRequest.error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Quota request action failed')}>
                {getErrorMessage(updateRequest.error)}
              </Alert>
            </StackItem>
          ) : null}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button
          variant={state === QuotaLimitRequestState.DENIED ? 'danger' : 'primary'}
          isDisabled={updateRequest.isPending}
          isLoading={updateRequest.isPending}
          onClick={() => void review()}
        >
          {state === QuotaLimitRequestState.APPROVED ? t('Approve') : t('Deny')}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={updateRequest.isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default QuotaRequestReviewDialog;
