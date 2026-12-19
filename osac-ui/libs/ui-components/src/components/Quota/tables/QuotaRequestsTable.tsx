import { useEffect, useMemo, useState } from 'react';
import {
  Content,
  EmptyState,
  EmptyStateBody,
  Pagination,
  Spinner,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import {
  QuotaDefaultLimits,
  type QuotaLimitRequest,
  QuotaLimitRequestState,
  QuotaLimitRequests,
  QuotaLimits,
  QuotaUsage,
} from '@osac/types';
import {
  useDeleteResource,
  useGetResource,
  useListAllResources,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { enabledQuotaLimitRequestsFilter } from '@osac/ui-components/components/Quota/utils/quotaFilters';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import {
  ResourceStatusLabel,
  type StatusKind,
} from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaRequestReviewDialog from '../dialogs/QuotaRequestReviewDialog';
import QuotaActionsMenu, { type QuotaAction } from '../shared/QuotaActionsMenu';
import QuotaDimensionName from '../shared/QuotaDimensionName';
import {
  describeQuotaDimension,
  formatQuotaValue,
  formatSignedQuotaValue,
  quotaDomainLabel,
} from '../utils/quotaDimensions';
import { quotaLimitsFilter } from '../utils/quotaFilters';
import { storedRequestDelta } from '../utils/requestDelta';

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

const statusKind: Record<QuotaLimitRequestState, StatusKind> = {
  [QuotaLimitRequestState.PENDING]: 'progressing',
  [QuotaLimitRequestState.APPROVED]: 'ready',
  [QuotaLimitRequestState.DENIED]: 'failed',
  [QuotaLimitRequestState.UNSPECIFIED]: 'unspecified',
};

const QuotaRequestsTable = ({ tenant, canReview, canWithdraw }: QuotaRequestsTableProps) => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [pendingReview, setPendingReview] = useState<PendingReview>();
  const [withdrawing, setWithdrawing] = useState<QuotaLimitRequest>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(QuotaLimitRequests, {
    filter: enabledQuotaLimitRequestsFilter(tenant, enabledServices),
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const deleteRequest = useDeleteResource(QuotaLimitRequests);
  const requests = data?.items ?? [];
  const hasPendingRequests = requests.some(
    (request) => request.status?.state === QuotaLimitRequestState.PENDING,
  );

  // Pending rows show from -> to, so they need the tenant's effective
  // tenant-scope limit. Tenant admins can read the tenant's usage report (its
  // per-dimension limit IS the effective limit); they cannot list
  // QuotaDefaultLimits. The provider view spans tenants, so it merges the
  // platform defaults with tenant-scope overrides itself, filtered server-side.
  const providerMode = tenant === undefined || tenant === '';
  const {
    data: defaultsData,
    isLoading: defaultsLoading,
    error: defaultsError,
  } = useListAllResources(QuotaDefaultLimits, undefined, {
    enabled: providerMode && hasPendingRequests,
  });
  const {
    data: limitsData,
    isLoading: limitsLoading,
    error: limitsError,
  } = useListAllResources(QuotaLimits, quotaLimitsFilter('', ''), {
    enabled: providerMode && hasPendingRequests,
  });
  const {
    data: usageReply,
    isLoading: usageLoading,
    error: usageError,
  } = useGetResource(
    QuotaUsage,
    { tenant: tenant ?? '' },
    { enabled: !providerMode && hasPendingRequests },
  );
  const defaultByDimension = useMemo(
    () =>
      new Map(
        (defaultsData?.items ?? []).map((item) => [
          item.spec?.dimension ?? '',
          item.spec?.value ?? 0n,
        ]),
      ),
    [defaultsData?.items],
  );
  const overrideByTenantDimension = useMemo(
    () =>
      new Map(
        (limitsData?.items ?? []).map((limit) => [
          `${limit.metadata?.tenant ?? ''}/${limit.spec?.dimension ?? ''}`,
          limit.spec?.value ?? 0n,
        ]),
      ),
    [limitsData?.items],
  );
  const usageByDimension = useMemo(
    () =>
      new Map(
        (usageReply?.report?.dimensions ?? []).map((dimension) => [
          dimension.dimension,
          dimension.limit,
        ]),
      ),
    [usageReply?.report],
  );
  const effectiveLimit = (tenantName: string, dimension: string): bigint => {
    if (!providerMode) {
      return usageByDimension.get(dimension) ?? 0n;
    }
    return (
      overrideByTenantDimension.get(`${tenantName}/${dimension}`) ??
      defaultByDimension.get(dimension) ??
      0n
    );
  };
  const auxiliaryLoading = providerMode ? defaultsLoading || limitsLoading : usageLoading;
  const auxiliaryError = providerMode ? (defaultsError ?? limitsError) : usageError;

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
                  <Th>{t('Change')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {requests.map((request) => {
                  const info = describeQuotaDimension(request.spec?.dimension ?? '');
                  const state = request.status?.state;
                  const requested = request.spec?.requestedValue;
                  const actions: QuotaAction[] = [];
                  if (state === QuotaLimitRequestState.PENDING) {
                    if (canReview) {
                      actions.push({
                        label: t('Approve'),
                        isDisabled: deleteRequest.isPending,
                        onClick: () => {
                          setPendingReview({
                            request,
                            state: QuotaLimitRequestState.APPROVED,
                          });
                        },
                      });
                      actions.push({
                        label: t('Deny'),
                        isDanger: true,
                        isDisabled: deleteRequest.isPending,
                        onClick: () => {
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
                        isDisabled: deleteRequest.isPending,
                        onClick: () => {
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
                      <Td dataLabel={t('Change')}>
                        {requested === undefined ? (
                          '—'
                        ) : state !== QuotaLimitRequestState.PENDING ? (
                          formatQuotaValue(requested, info.unit)
                        ) : auxiliaryLoading ? (
                          <Stack>
                            <StackItem>{formatQuotaValue(requested, info.unit)}</StackItem>
                            <StackItem>
                              <Spinner size="sm" aria-label={t('Loading current limit…')} />
                            </StackItem>
                          </Stack>
                        ) : auxiliaryError ? (
                          <Stack>
                            <StackItem>{formatQuotaValue(requested, info.unit)}</StackItem>
                            <StackItem>
                              <Content component="small">
                                {t('Failed to load the current limit')}
                              </Content>
                            </StackItem>
                          </Stack>
                        ) : (
                          (() => {
                            const current = effectiveLimit(request.metadata?.tenant ?? '', info.id);
                            const liveDelta = requested - current;
                            const originalDelta = storedRequestDelta(request);
                            return (
                              <Stack>
                                <StackItem>
                                  {t('{{current}} → {{next}}', {
                                    current: formatQuotaValue(current, info.unit),
                                    next: formatQuotaValue(requested, info.unit),
                                  })}
                                </StackItem>
                                <StackItem>
                                  <Content component="small">
                                    {t('Change: {{delta}}', {
                                      delta: formatSignedQuotaValue(liveDelta, info.unit),
                                    })}
                                  </Content>
                                </StackItem>
                                {originalDelta !== undefined ? (
                                  <StackItem>
                                    <Content component="small">
                                      {t('Original request: {{delta}}', {
                                        delta: formatSignedQuotaValue(originalDelta, info.unit),
                                      })}
                                    </Content>
                                  </StackItem>
                                ) : null}
                              </Stack>
                            );
                          })()
                        )}
                      </Td>
                      <Td dataLabel={t('Status')}>
                        <ResourceStatusLabel
                          status={statusKind[state ?? QuotaLimitRequestState.UNSPECIFIED]}
                          text={stateLabel(state, t)}
                        />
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
      {pendingReview ? (
        <QuotaRequestReviewDialog
          request={pendingReview.request}
          state={pendingReview.state}
          onClose={() => setPendingReview(undefined)}
        />
      ) : null}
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
