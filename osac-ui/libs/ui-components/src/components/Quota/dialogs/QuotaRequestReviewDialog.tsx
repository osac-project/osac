import {
  Alert,
  Button,
  Content,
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
import { useGetResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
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
  const tenant = request.metadata?.tenant ?? '';
  const { data: usageReply } = useGetResource(QuotaUsage, { tenant }, { enabled: tenant !== '' });

  const info = request.spec?.dimension ? describeQuotaDimension(request.spec.dimension) : undefined;
  const requested = request.spec?.requestedValue ?? 0n;
  const current = info
    ? ((usageReply?.report?.dimensions ?? []).find((dimension) => dimension.dimension === info.id)
        ?.limit ?? 0n)
    : 0n;
  const delta = requested - current;
  const deltaLabel = `${delta >= 0n ? '+' : ''}${delta.toString()}`;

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
        title={t('Review quota change')}
        titleIconVariant={state === QuotaLimitRequestState.DENIED ? 'warning' : undefined}
        labelId={CONFIRM_TITLE_ID}
      />
      <ModalBody>
        <Stack hasGutter>
          {info ? (
            <>
              <StackItem>
                <Content component="p">
                  {t('{{tenant}} · {{dimension}}', {
                    tenant: tenant || '—',
                    dimension: info.label,
                  })}
                </Content>
              </StackItem>
              <StackItem>
                <Content component="p">
                  <strong>
                    {t('{{current}} {{unit}} → {{next}} {{unit}} ({{delta}} {{unit}})', {
                      current: current.toString(),
                      unit: info.unit,
                      next: requested.toString(),
                      delta: deltaLabel,
                    })}
                  </strong>
                </Content>
              </StackItem>
              <StackItem>
                <Content component="small">
                  {t('Current limit: {{current}} {{unit}}', {
                    current: current.toString(),
                    unit: info.unit,
                  })}
                </Content>
              </StackItem>
              <StackItem>
                <Content component="small">
                  {t('Requested change: {{delta}} {{unit}}', {
                    delta: deltaLabel,
                    unit: info.unit,
                  })}
                </Content>
              </StackItem>
              <StackItem>
                <Content component="small">
                  {t('Resulting limit: {{next}} {{unit}}', {
                    next: requested.toString(),
                    unit: info.unit,
                  })}
                </Content>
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
