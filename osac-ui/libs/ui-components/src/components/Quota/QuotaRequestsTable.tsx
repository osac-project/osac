import { useState } from 'react';
import {
  Alert,
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Flex,
  FlexItem,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type QuotaLimitRequest, QuotaLimitRequestState } from '@osac/types';
import {
  useDeleteQuotaLimitRequest,
  useQuotaLimitRequests,
  useUpdateQuotaLimitRequest,
} from '@osac/ui-components/api/v1/quota';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { describeQuotaDimension } from './quotaDimensions';
import QuotaRequestDialog from './QuotaRequestDialog';

interface QuotaRequestsTableProps {
  tenant?: string;
  canReview: boolean;
  canWithdraw: boolean;
  suggestedDimensions?: readonly string[];
}

const stateColor = {
  [QuotaLimitRequestState.PENDING]: 'orange',
  [QuotaLimitRequestState.APPROVED]: 'green',
  [QuotaLimitRequestState.DENIED]: 'red',
  [QuotaLimitRequestState.UNSPECIFIED]: 'grey',
} as const;

const stateLabel = (state: QuotaLimitRequestState | undefined, t: (key: string) => string) => {
  switch (state) {
    case QuotaLimitRequestState.APPROVED:
      return t('Approved');
    case QuotaLimitRequestState.DENIED:
      return t('Denied');
    case QuotaLimitRequestState.PENDING:
      return t('Pending');
    default:
      return t('Unknown');
  }
};

const QuotaRequestsTable = ({
  tenant,
  canReview,
  canWithdraw,
  suggestedDimensions = [],
}: QuotaRequestsTableProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const { data, isLoading, error } = useQuotaLimitRequests(tenant);
  const updateRequest = useUpdateQuotaLimitRequest();
  const deleteRequest = useDeleteQuotaLimitRequest();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [actionError, setActionError] = useState<string>();

  const requests = (data?.items ?? []).slice().sort((left, right) => {
    const leftCreated = left.metadata?.creationTimestamp?.seconds ?? 0n;
    const rightCreated = right.metadata?.creationTimestamp?.seconds ?? 0n;
    return leftCreated < rightCreated ? 1 : -1;
  });

  const pendingDimensions = requests
    .filter((request) => request.status?.state === QuotaLimitRequestState.PENDING)
    .map((request) => request.spec?.dimension ?? '');

  const review = async (
    request: QuotaLimitRequest,
    state: QuotaLimitRequestState.APPROVED | QuotaLimitRequestState.DENIED,
  ) => {
    setActionError(undefined);
    try {
      await updateRequest.mutateAsync({
        object: {
          id: request.id,
          metadata: {
            name: request.metadata?.name,
            tenant: request.metadata?.tenant,
            version: request.metadata?.version,
          },
          status: { state },
        },
        updateMask: { paths: ['status.state'] },
        lock: true,
      });
      addToast({
        title:
          state === QuotaLimitRequestState.APPROVED ? t('Request approved') : t('Request denied'),
        variant: 'success',
      });
    } catch (caught) {
      setActionError(getErrorMessage(caught));
    }
  };

  const withdraw = async (request: QuotaLimitRequest) => {
    setActionError(undefined);
    try {
      await deleteRequest.mutateAsync({ id: request.id });
      addToast({ title: t('Request withdrawn'), variant: 'success' });
    } catch (caught) {
      setActionError(getErrorMessage(caught));
    }
  };

  if (isLoading) {
    return <Content component="p">{t('Loading quota requests…')}</Content>;
  }

  if (error) {
    return (
      <Content component="p">
        {t('Failed to load quota requests: {{error}}', { error: getErrorMessage(error) })}
      </Content>
    );
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex
          justifyContent={{ default: 'justifyContentSpaceBetween' }}
          alignItems={{ default: 'alignItemsFlexStart' }}
        >
          <FlexItem>
            <Content component="p">
              {canReview
                ? t(
                    'Approving sets the requested tenant override. Denying changes no limit. Existing usage is never evicted.',
                  )
                : t('Requests for this tenant. A Cloud Provider Admin approves or denies them.')}
            </Content>
          </FlexItem>
          {canWithdraw ? (
            <FlexItem>
              <Button variant="secondary" onClick={() => setDialogOpen(true)}>
                {t('Request quota increase')}
              </Button>
            </FlexItem>
          ) : null}
        </Flex>
      </StackItem>
      {actionError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Quota request action failed')}>
            {actionError}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        {requests.length === 0 ? (
          <EmptyState>
            <EmptyStateBody>{t('No quota requests yet.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label={t('Quota increase requests')} variant="compact">
            <Thead>
              <Tr>
                {tenant ? null : <Th>{t('Tenant')}</Th>}
                <Th>{t('Dimension')}</Th>
                <Th>{t('Requested limit')}</Th>
                <Th>{t('Requested by')}</Th>
                <Th>{t('Created')}</Th>
                <Th>{t('State')}</Th>
                <Th aria-label={t('Actions')} />
              </Tr>
            </Thead>
            <Tbody>
              {requests.map((request) => {
                const info = describeQuotaDimension(request.spec?.dimension ?? '');
                const state = request.status?.state;
                return (
                  <Tr key={request.id}>
                    {tenant ? null : <Td dataLabel={t('Tenant')}>{request.metadata?.tenant}</Td>}
                    <Td dataLabel={t('Dimension')}>{info.label}</Td>
                    <Td dataLabel={t('Requested limit')}>
                      {request.spec?.requestedValue !== undefined
                        ? `${request.spec.requestedValue.toString()} ${info.unit}`
                        : '—'}
                    </Td>
                    <Td dataLabel={t('Requested by')}>{request.metadata?.creator || '—'}</Td>
                    <Td dataLabel={t('Created')}>
                      <Timestamp value={request.metadata?.creationTimestamp} />
                    </Td>
                    <Td dataLabel={t('State')}>
                      <Label
                        color={stateColor[state ?? QuotaLimitRequestState.UNSPECIFIED]}
                        isCompact
                      >
                        {stateLabel(state, t)}
                      </Label>
                    </Td>
                    <Td dataLabel={t('Actions')} isActionCell>
                      {state === QuotaLimitRequestState.PENDING ? (
                        <Flex gap={{ default: 'gapSm' }}>
                          {canReview ? (
                            <>
                              <Button
                                variant="link"
                                isInline
                                isDisabled={updateRequest.isPending || deleteRequest.isPending}
                                onClick={() =>
                                  void review(request, QuotaLimitRequestState.APPROVED)
                                }
                              >
                                {t('Approve')}
                              </Button>
                              <Button
                                variant="link"
                                isInline
                                isDanger
                                isDisabled={updateRequest.isPending || deleteRequest.isPending}
                                onClick={() => void review(request, QuotaLimitRequestState.DENIED)}
                              >
                                {t('Deny')}
                              </Button>
                            </>
                          ) : null}
                          {canWithdraw ? (
                            <Button
                              variant="link"
                              isInline
                              isDanger
                              onClick={() => void withdraw(request)}
                            >
                              {t('Withdraw')}
                            </Button>
                          ) : null}
                        </Flex>
                      ) : (
                        <Content component="p">—</Content>
                      )}
                    </Td>
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        )}
      </StackItem>
      <QuotaRequestDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant ?? ''}
        pendingDimensions={pendingDimensions}
        suggestedDimensions={suggestedDimensions}
      />
    </Stack>
  );
};

export default QuotaRequestsTable;
