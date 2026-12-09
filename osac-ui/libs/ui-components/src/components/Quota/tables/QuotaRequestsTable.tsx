import { useEffect, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Pagination,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import {
  type QuotaLimitRequest,
  QuotaLimitRequestState,
  QuotaLimitRequests,
  QuotaLimits,
  QuotaUsage,
} from '@osac/types';
import {
  useDeleteResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { enabledQuotaLimitRequestsFilter } from '@osac/ui-components/components/Quota/utils/quotaFilters';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaActionsMenu, { type QuotaAction } from '../shared/QuotaActionsMenu';
import QuotaDimensionName from '../shared/QuotaDimensionName';
import { describeQuotaDimension, quotaDomainLabel } from '../utils/quotaDimensions';

interface QuotaRequestsTableProps {
  tenant?: string;
  canReview: boolean;
  canWithdraw: boolean;
}

interface PendingReview {
  request: QuotaLimitRequest;
  state: QuotaLimitRequestState.APPROVED | QuotaLimitRequestState.DENIED;
}

const PAGE_SIZE = 10;
const CONFIRM_TITLE_ID = 'quota-request-confirm-title';

const stateColor = {
  [QuotaLimitRequestState.PENDING]: 'orange',
  [QuotaLimitRequestState.APPROVED]: 'green',
  [QuotaLimitRequestState.DENIED]: 'red',
  [QuotaLimitRequestState.UNSPECIFIED]: 'grey',
} as const;

const stateLabel = (state: QuotaLimitRequestState | undefined, t: TFunction) => {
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
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [actionError, setActionError] = useState<string>();
  const [pendingReview, setPendingReview] = useState<PendingReview>();
  const [withdrawing, setWithdrawing] = useState<QuotaLimitRequest>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(QuotaLimitRequests, {
    filter: enabledQuotaLimitRequestsFilter(tenant, enabledServices),
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const updateRequest = useUpdateResource(QuotaLimitRequests, {
    invalidate: [QuotaLimits, QuotaUsage],
  });
  const deleteRequest = useDeleteResource(QuotaLimitRequests);

  const requests = data?.items ?? [];
  const total = data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

  useEffect(() => {
    setPage(1);
  }, [tenant]);

  useEffect(() => {
    if (page > lastPage) {
      setPage(lastPage);
    }
  }, [lastPage, page]);

  const review = async (request: QuotaLimitRequest, state: PendingReview['state']) => {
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
      setPendingReview(undefined);
    } catch (caught) {
      setActionError(getErrorMessage(caught));
    }
  };

  const confirming = pendingReview?.request;
  const confirmingInfo = confirming?.spec?.dimension
    ? describeQuotaDimension(confirming.spec.dimension)
    : undefined;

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
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error}>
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
                  <Th>{t('Service')}</Th>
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
                        onClick: () => {
                          setActionError(undefined);
                          setPendingReview({
                            request,
                            state: QuotaLimitRequestState.APPROVED,
                          });
                        },
                      });
                      actions.push({
                        label: t('Deny'),
                        isDanger: true,
                        isDisabled: updateRequest.isPending || deleteRequest.isPending,
                        onClick: () => {
                          setActionError(undefined);
                          setPendingReview({
                            request,
                            state: QuotaLimitRequestState.DENIED,
                          });
                        },
                      });
                    }
                    if (canWithdraw) {
                      actions.push({
                        label: t('Withdraw'),
                        isDanger: true,
                        isDisabled: updateRequest.isPending || deleteRequest.isPending,
                        onClick: () => {
                          setActionError(undefined);
                          setWithdrawing(request);
                        },
                      });
                    }
                  }
                  return (
                    <Tr key={request.id}>
                      {tenant ? null : <Td dataLabel={t('Tenant')}>{request.metadata?.tenant}</Td>}
                      <Td dataLabel={t('Dimension')}>
                        <QuotaDimensionName dimension={info.id} secondary="id" />
                      </Td>
                      <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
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
                          ariaLabel={t('Actions for {{label}} request from {{tenant}}', {
                            label: info.label,
                            tenant: request.metadata?.tenant ?? '',
                          })}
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
      {total > PAGE_SIZE ? (
        <StackItem>
          <Pagination
            itemCount={total}
            perPage={PAGE_SIZE}
            page={currentPage}
            onSetPage={(_event, next) => setPage(next)}
            isCompact
          />
        </StackItem>
      ) : null}
      <Modal
        variant={ModalVariant.small}
        isOpen={pendingReview !== undefined}
        onClose={updateRequest.isPending ? undefined : () => setPendingReview(undefined)}
        aria-labelledby={CONFIRM_TITLE_ID}
      >
        <ModalHeader
          title={
            pendingReview?.state === QuotaLimitRequestState.APPROVED
              ? t('Approve quota request?')
              : t('Deny quota request?')
          }
          titleIconVariant={
            pendingReview?.state === QuotaLimitRequestState.DENIED ? 'warning' : undefined
          }
          labelId={CONFIRM_TITLE_ID}
        />
        <ModalBody>
          {actionError ? (
            <Alert variant="danger" isInline title={t('Quota request action failed')}>
              {actionError}
            </Alert>
          ) : null}
          {confirming && confirmingInfo ? (
            <Stack hasGutter>
              <StackItem>
                {t('{{tenant}} asked for {{value}} {{unit}} of {{dimension}}.', {
                  tenant: confirming.metadata?.tenant ?? '',
                  value: confirming.spec?.requestedValue?.toString() ?? '0',
                  unit: confirmingInfo.unit,
                  dimension: confirmingInfo.label,
                })}
              </StackItem>
              <StackItem>
                {pendingReview?.state === QuotaLimitRequestState.APPROVED
                  ? t('Approving sets this as the tenant override.')
                  : t('Denying changes no limit. The request becomes final.')}
              </StackItem>
            </Stack>
          ) : null}
        </ModalBody>
        <ModalFooter>
          <Button
            variant={pendingReview?.state === QuotaLimitRequestState.DENIED ? 'danger' : 'primary'}
            isDisabled={updateRequest.isPending}
            isLoading={updateRequest.isPending}
            onClick={() => {
              if (pendingReview) {
                void review(pendingReview.request, pendingReview.state);
              }
            }}
          >
            {pendingReview?.state === QuotaLimitRequestState.APPROVED ? t('Approve') : t('Deny')}
          </Button>
          <Button
            variant="link"
            onClick={() => setPendingReview(undefined)}
            isDisabled={updateRequest.isPending}
          >
            {t('Cancel')}
          </Button>
        </ModalFooter>
      </Modal>
      {withdrawing ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(withdrawing.spec?.dimension ?? '').label}
          title={t('Withdraw {{name}} request?', {
            name: describeQuotaDimension(withdrawing.spec?.dimension ?? '').label,
          })}
          confirmLabel={t('Withdraw')}
          label={t('The tenant can ask for this dimension again later.')}
          errorLabel={t('Failed to withdraw the request')}
          mutation={deleteRequest}
          variables={{ id: withdrawing.id }}
          onClose={() => setWithdrawing(undefined)}
          onSuccess={() => {
            addToast({ title: t('Request withdrawn'), variant: 'success' });
            setWithdrawing(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaRequestsTable;
