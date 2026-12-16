import {
  Alert,
  Button,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Spinner,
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

import { describeQuotaDimension, signedQuotaDelta } from '../utils/quotaDimensions';
import { storedRequestDelta } from '../utils/requestDelta';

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
  const {
    data: usageReply,
    isLoading: usageLoading,
    error: usageError,
  } = useGetResource(QuotaUsage, { tenant }, { enabled: tenant !== '' });

  const info = request.spec?.dimension ? describeQuotaDimension(request.spec.dimension) : undefined;
  const requested = request.spec?.requestedValue;
  const current = info
    ? ((usageReply?.report?.dimensions ?? []).find((dimension) => dimension.dimension === info.id)
        ?.limit ?? 0n)
    : 0n;
  const delta =
    requested === undefined ? undefined : (storedRequestDelta(request) ?? requested - current);
  const deltaLabel = delta === undefined ? undefined : signedQuotaDelta(delta);
  const usagePending = usageLoading || !!usageError;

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
                    tenant,
                    dimension: info.label,
                  })}
                </Content>
              </StackItem>
              {usageError ? (
                <StackItem>
                  <Alert variant="danger" isInline title={t('Failed to load the current limit')}>
                    {getErrorMessage(usageError)}
                  </Alert>
                </StackItem>
              ) : null}
              <StackItem>
                {usageLoading ? (
                  <Spinner size="md" aria-label={t('Loading current limit…')} />
                ) : requested === undefined ? (
                  <Content component="p">
                    {t('No requested value is stored for this request.')}
                  </Content>
                ) : (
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
                )}
              </StackItem>
              <StackItem>
                <DescriptionList isHorizontal isCompact aria-label={t('Quota change')}>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Current limit')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {usagePending || requested === undefined
                        ? '—'
                        : `${current.toString()} ${info.unit}`}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Requested change')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {usagePending || deltaLabel === undefined
                        ? '—'
                        : `${deltaLabel} ${info.unit}`}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Resulting limit')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {requested === undefined ? '—' : `${requested.toString()} ${info.unit}`}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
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
          isDisabled={
            updateRequest.isPending ||
            (state === QuotaLimitRequestState.APPROVED && (usagePending || requested === undefined))
          }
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
