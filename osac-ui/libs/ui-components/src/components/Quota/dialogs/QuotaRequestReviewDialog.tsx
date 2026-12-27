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

import {
  describeQuotaDimension,
  formatQuotaValue,
  formatSignedQuotaValue,
} from '../utils/quotaDimensions';
import { storedRequestDelta } from '../utils/requestDelta';

const CONFIRM_TITLE_ID = 'quota-request-confirm-title';

interface QuotaRequestReviewDialogProps {
  request: QuotaLimitRequest;
  emphasis?: 'deny';
  onClose: () => void;
}

const QuotaRequestReviewDialog = ({
  request,
  emphasis,
  onClose,
}: QuotaRequestReviewDialogProps) => {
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
  const usageReady = usageReply !== undefined && !usageLoading && !usageError;
  const current =
    info && usageReady
      ? ((usageReply.report?.dimensions ?? []).find((dimension) => dimension.dimension === info.id)
          ?.limit ?? 0n)
      : undefined;
  const liveDelta =
    requested === undefined || current === undefined ? undefined : requested - current;
  const originalDelta = storedRequestDelta(request);
  const usageUnavailable = !usageReady;

  const review = async (state: QuotaLimitRequestState.APPROVED | QuotaLimitRequestState.DENIED) => {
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
        titleIconVariant={emphasis === 'deny' ? 'warning' : undefined}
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
                ) : current === undefined || liveDelta === undefined ? (
                  <Content component="p">{t('Current limit unavailable')}</Content>
                ) : (
                  <Content component="p">
                    <strong>
                      {t('{{current}} → {{next}} ({{delta}})', {
                        current: formatQuotaValue(current, info.unit),
                        next: formatQuotaValue(requested, info.unit),
                        delta: formatSignedQuotaValue(liveDelta, info.unit),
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
                      {current === undefined ? '—' : formatQuotaValue(current, info.unit)}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Requested change')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {liveDelta === undefined ? '—' : formatSignedQuotaValue(liveDelta, info.unit)}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  {originalDelta !== undefined ? (
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Original request')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        {formatSignedQuotaValue(originalDelta, info.unit)}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  ) : null}
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Resulting limit')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {requested === undefined ? '—' : formatQuotaValue(requested, info.unit)}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </StackItem>
              <StackItem>
                <Content component="p">
                  {t('Approving sets this as the tenant override.')}{' '}
                  {t('Denying changes no limit. The request becomes final.')}
                </Content>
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
          variant="primary"
          isDisabled={updateRequest.isPending || usageUnavailable || requested === undefined}
          isLoading={updateRequest.isPending}
          onClick={() => void review(QuotaLimitRequestState.APPROVED)}
        >
          {t('Approve')}
        </Button>
        <Button
          variant="danger"
          isDisabled={updateRequest.isPending}
          isLoading={updateRequest.isPending}
          onClick={() => void review(QuotaLimitRequestState.DENIED)}
        >
          {t('Deny')}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={updateRequest.isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default QuotaRequestReviewDialog;
