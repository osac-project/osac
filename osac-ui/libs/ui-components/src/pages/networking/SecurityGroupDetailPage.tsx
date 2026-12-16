import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import {
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  Flex,
  FlexItem,
  Grid,
  GridItem,
  Stack,
  StackItem,
  Tooltip,
} from '@patternfly/react-core';

import { SecurityGroupState, SecurityGroups, VirtualNetworks } from '@osac/types';

import { useGetResource, useListResource } from '../../api/use-resource';
import { useSecurityGroupConsumers } from '../../components/Cluster/networking-consumers';
import { resourceDisplayName } from '../../components/networking/networking';
import { networkingResourceOrigin } from '../../components/networking/networking-resource-origin';
import NetworkingResourceOriginBadge from '../../components/networking/NetworkingResourceOriginBadge';
import SecurityGroupDeleteConfirmModal from '../../components/networking/SecurityGroupDeleteConfirmModal';
import SecurityGroupEditRulesModal from '../../components/networking/SecurityGroupEditRulesModal';
import SecurityGroupOriginInfoAlert from '../../components/networking/SecurityGroupOriginInfoAlert';
import { SecurityGroupRulesTable } from '../../components/networking/SecurityGroupRulesTable';
import {
  securityGroupDeleteDisabledReason,
  securityGroupRulesEditingDisabledReason,
} from '../../components/networking/securityGroupRuleUtils';
import { SecurityGroupStatusLabel } from '../../components/networking/SecurityGroupStatusLabel';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import { Timestamp } from '../../components/Primitives/Timestamp';
import DeleteResourceButton from '../../components/Resource/DeleteResourceButton';
import { useTranslation } from '../../hooks/useTranslation';

// Fits the table header plus eight compact rule rows; longer lists scroll.
const RULES_CARD_BODY_STYLE = {
  maxHeight: '22rem',
  overflowY: 'auto' as const,
};

export const SecurityGroupDetailPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id = '' } = useParams<{ id: string }>();
  const [showDeleteModal, setShowDeleteModal] = useState(false);
  const [showEditModal, setShowEditModal] = useState(false);

  const { data: securityGroupResponse, isLoading, error } = useGetResource(SecurityGroups, { id });
  const sg = securityGroupResponse?.object;
  const { data: virtualNetworksResponse } = useListResource(VirtualNetworks);
  const virtualNetworks = virtualNetworksResponse?.items ?? [];
  const { consumers } = useSecurityGroupConsumers(id);

  const sgName = sg?.metadata?.name ?? id;
  const origin = networkingResourceOrigin(sg);
  const isFailed = sg?.status?.state === SecurityGroupState.FAILED;

  const vnId = sg?.spec?.virtualNetwork?.id ?? '';
  const vn = virtualNetworks.find((network) => network.id === vnId);
  const vnName = resourceDisplayName(vn?.metadata, vnId);

  const editingDisabledReason = securityGroupRulesEditingDisabledReason(sg, t);
  const canEditRules = Boolean(sg) && editingDisabledReason === undefined;
  const deleteDisabledReason = securityGroupDeleteDisabledReason(sg, consumers, t);
  const canDelete = Boolean(sg) && deleteDisabledReason === undefined;

  const ingressRules = sg?.spec?.ingress ?? [];
  const egressRules = sg?.spec?.egress ?? [];

  const title = origin ? (
    <Flex
      component="span"
      alignItems={{ default: 'alignItemsCenter' }}
      spaceItems={{ default: 'spaceItemsSm' }}
    >
      <FlexItem component="span">{sgName}</FlexItem>
      <FlexItem component="span">
        <NetworkingResourceOriginBadge origin={origin} labels={sg?.metadata?.labels} />
      </FlexItem>
    </Flex>
  ) : (
    sgName
  );

  return (
    <ListPage
      title={title}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate('/networking/security-groups')}>
              {t('Security groups')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{sgName}</BreadcrumbItem>
        </Breadcrumb>
      }
      actions={
        <Flex spaceItems={{ default: 'spaceItemsSm' }} flexWrap={{ default: 'wrap' }}>
          <FlexItem>
            {editingDisabledReason ? (
              <Tooltip content={editingDisabledReason}>
                <Button variant="primary" isAriaDisabled>
                  {t('Edit rules')}
                </Button>
              </Tooltip>
            ) : (
              <Button
                variant="primary"
                onClick={() => {
                  if (canEditRules) {
                    setShowEditModal(true);
                  }
                }}
              >
                {t('Edit rules')}
              </Button>
            )}
          </FlexItem>
          <FlexItem>
            <DeleteResourceButton
              showIcon
              canDelete={canDelete}
              disabledReason={deleteDisabledReason}
              onClick={() => {
                if (canDelete) {
                  setShowDeleteModal(true);
                }
              }}
            />
          </FlexItem>
        </Flex>
      }
    >
      <ListPageBody isLoading={isLoading} error={error}>
        <Stack hasGutter>
          <StackItem>
            <Divider />
          </StackItem>

          <StackItem>
            <SecurityGroupOriginInfoAlert origin={origin} />
          </StackItem>

          {isFailed && sg?.status?.message && (
            <StackItem>
              <Alert variant="danger" title={t('Provisioning failed')} isInline>
                {sg.status.message}
              </Alert>
            </StackItem>
          )}

          <StackItem>
            <Card>
              <CardTitle component="h2">{t('Details')}</CardTitle>
              <CardBody>
                <Grid hasGutter>
                  <GridItem md={6}>
                    <DescriptionList>
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          <SecurityGroupStatusLabel
                            state={sg?.status?.state}
                            message={sg?.status?.message}
                          />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          {sg?.metadata?.project || t('Root')}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          <Timestamp value={sg?.metadata?.creationTimestamp} />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    </DescriptionList>
                  </GridItem>
                  <GridItem md={6}>
                    <DescriptionList>
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('Virtual network')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          {vnId ? (
                            <Link to={`/networking/virtual-networks/${vnId}`}>{vnName}</Link>
                          ) : (
                            vnName
                          )}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    </DescriptionList>
                  </GridItem>
                </Grid>
              </CardBody>
            </Card>
          </StackItem>

          <StackItem>
            <Grid hasGutter>
              <GridItem md={6}>
                <Card isFullHeight>
                  <CardTitle component="h2">
                    {t('Inbound rules')} ({ingressRules.length})
                  </CardTitle>
                  <CardBody style={RULES_CARD_BODY_STYLE}>
                    <SecurityGroupRulesTable
                      rules={ingressRules}
                      direction="ingress"
                      onEditRules={canEditRules ? () => setShowEditModal(true) : undefined}
                    />
                  </CardBody>
                </Card>
              </GridItem>

              <GridItem md={6}>
                <Card isFullHeight>
                  <CardTitle component="h2">
                    {t('Outbound rules')} ({egressRules.length})
                  </CardTitle>
                  <CardBody style={RULES_CARD_BODY_STYLE}>
                    <SecurityGroupRulesTable
                      rules={egressRules}
                      direction="egress"
                      onEditRules={canEditRules ? () => setShowEditModal(true) : undefined}
                    />
                  </CardBody>
                </Card>
              </GridItem>
            </Grid>
          </StackItem>
        </Stack>
      </ListPageBody>

      {showDeleteModal && canDelete && sg && (
        <SecurityGroupDeleteConfirmModal
          securityGroup={sg}
          onClose={() => setShowDeleteModal(false)}
          onSuccess={() => navigate('/networking/security-groups')}
        />
      )}

      {showEditModal && canEditRules && sg && (
        <SecurityGroupEditRulesModal securityGroup={sg} onClose={() => setShowEditModal(false)} />
      )}
    </ListPage>
  );
};

export default SecurityGroupDetailPage;
