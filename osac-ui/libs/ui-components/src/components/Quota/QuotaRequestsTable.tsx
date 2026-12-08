import { useState } from 'react';
import {
  Alert,
  Content,
  EmptyState,
  EmptyStateBody,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type QuotaLimitRequest, QuotaLimitRequestState } from '@osac/types';
import {
  useDeleteQuotaLimitRequest,
  useEnabledQuotaServices,
  useQuotaLimitRequests,
  useUpdateQuotaLimitRequest,
} from '@osac/ui-components/api/v1/quota';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaActionsMenu, { type QuotaAction } from './QuotaActionsMenu';
import { describeQuotaDimension, isQuotaDimensionEnabled } from './quotaDimensions';

interface QuotaRequestsTableProps {
  tenant?: string;
  canReview: boolean;
  canWithdraw: boolean;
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

const QuotaRequestsTable = ({ tenant, canReview, canWithdraw }: QuotaRequestsTableProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const { data, isLoading, error } = useQuotaLimitRequests(tenant);
  const updateRequest = useUpdateQuotaLimitRequest();
  const deleteRequest = useDeleteQuotaLimitRequest();
  const [actionError, setActionError] = useState<string>();

  const requests = (data?.items ?? [])
    .filter((request) => isQuotaDimensionEnabled(request.spec?.dimension ?? '', enabledServices))
    .slice()
    .sort((left, right) => {
      const leftCreated = left.metadata?.creationTimestamp?.seconds ?? 0n;
      const rightCreated = right.metadata?.creationTimestamp?.seconds ?? 0n;
      return leftCreated < rightCreated ? 1 : -1;
    });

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

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">
          {canReview
            ? t(
                'Approving sets the requested tenant override. Denying changes no limit. Existing usage is never evicted.',
              )
            : t('Requests for this tenant. A Cloud Provider Admin approves or denies them.')}
        </Content>
      </StackItem>
      {actionError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Quota request action failed')}>
            {actionError}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error}>
          {requests.length === 0 ? (
            <EmptyState titleText={t('No quota requests found')} headingLevel="h2">
              <EmptyStateBody>{t('No quota requests have been made yet.')}</EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Quota increase requests')} variant="compact" borders>
              <Thead>
                <Tr>
                  {tenant ? null : <Th>{t('Tenant')}</Th>}
                  <Th>{t('Dimension')}</Th>
                  <Th>{t('Requested limit')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {requests.map((request) => {
                  const info = describeQuotaDimension(request.spec?.dimension ?? '');
                  const state = request.status?.state;
                  const actions: QuotaAction[] = [];
                  if (state === QuotaLimitRequestState.PENDING) {
                    if (canReview) {
                      actions.push({
                        label: t('Approve'),
                        isDisabled: updateRequest.isPending || deleteRequest.isPending,
                        onClick: () => void review(request, QuotaLimitRequestState.APPROVED),
                      });
                      actions.push({
                        label: t('Deny'),
                        isDanger: true,
                        isDisabled: updateRequest.isPending || deleteRequest.isPending,
                        onClick: () => void review(request, QuotaLimitRequestState.DENIED),
                      });
                    }
                    if (canWithdraw) {
                      actions.push({
                        label: t('Withdraw'),
                        isDanger: true,
                        onClick: () => void withdraw(request),
                      });
                    }
                  }
                  return (
                    <Tr key={request.id}>
                      {tenant ? null : <Td dataLabel={t('Tenant')}>{request.metadata?.tenant}</Td>}
                      <Td dataLabel={t('Dimension')}>{info.label}</Td>
                      <Td dataLabel={t('Requested limit')}>
                        {request.spec?.requestedValue !== undefined
                          ? `${request.spec.requestedValue.toString()} ${info.unit}`
                          : '—'}
                      </Td>
                      <Td dataLabel={t('Status')}>
                        <Label
                          color={stateColor[state ?? QuotaLimitRequestState.UNSPECIFIED]}
                          isCompact
                        >
                          {stateLabel(state, t)}
                        </Label>
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <QuotaActionsMenu
                          ariaLabel={t('Actions for {{label}} request', { label: info.label })}
                          actions={actions}
                        />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </StackItem>
    </Stack>
  );
};

export default QuotaRequestsTable;
