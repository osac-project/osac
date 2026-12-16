import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import {
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  Dropdown,
  DropdownItem,
  DropdownList,
  Grid,
  GridItem,
  MenuToggle,
  Stack,
  StackItem,
  Title,
  Tooltip,
} from '@patternfly/react-core';
import EllipsisVIcon from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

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

export const SecurityGroupDetailPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id = '' } = useParams<{ id: string }>();
  const [showDeleteModal, setShowDeleteModal] = useState(false);
  const [showEditModal, setShowEditModal] = useState(false);
  const [actionsOpen, setActionsOpen] = useState(false);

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
    <>
      {sgName} <NetworkingResourceOriginBadge origin={origin} />
    </>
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
        <Dropdown
          isOpen={actionsOpen}
          onOpenChange={setActionsOpen}
          toggle={(ref) => (
            <MenuToggle
              ref={ref}
              variant="plain"
              aria-label={t('Actions for {{name}}', { name: sgName })}
              isExpanded={actionsOpen}
              onClick={() => setActionsOpen((open) => !open)}
            >
              <EllipsisVIcon />
            </MenuToggle>
          )}
          popperProps={{ position: 'right' }}
        >
          <DropdownList>
            <DropdownItem
              isAriaDisabled={!canEditRules}
              onClick={() => {
                if (!canEditRules) {
                  return;
                }
                setShowEditModal(true);
                setActionsOpen(false);
              }}
            >
              {editingDisabledReason ? (
                <Tooltip content={editingDisabledReason}>
                  <span>{t('Edit rules')}</span>
                </Tooltip>
              ) : (
                t('Edit rules')
              )}
            </DropdownItem>
            <DeleteResourceButton
              isDropdown
              value="delete"
              canDelete={canDelete}
              description={deleteDisabledReason}
              onClick={() => {
                if (!canDelete) {
                  return;
                }
                setShowDeleteModal(true);
                setActionsOpen(false);
              }}
            />
          </DropdownList>
        </Dropdown>
      }
    >
      <ListPageBody isLoading={isLoading} error={error}>
        <Stack hasGutter>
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
            <Grid hasGutter>
              <GridItem md={6}>
                <Title headingLevel="h2" size="lg">
                  {t('Details')}
                </Title>
                <DescriptionList isHorizontal>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {sg?.metadata?.project || t('Default')}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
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
                    <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      <Timestamp value={sg?.metadata?.creationTimestamp} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </GridItem>

              <GridItem md={6}>
                <Title headingLevel="h2" size="lg">
                  {t('Parent network')}
                </Title>
                <DescriptionList isHorizontal>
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
          </StackItem>

          <StackItem>
            <Divider />
          </StackItem>

          <StackItem>
            <Title headingLevel="h2" size="lg">
              {t('Inbound rules')} ({ingressRules.length})
            </Title>
            <SecurityGroupRulesTable rules={ingressRules} direction="ingress" />
          </StackItem>

          <StackItem>
            <Divider />
          </StackItem>

          <StackItem>
            <Title headingLevel="h2" size="lg">
              {t('Outbound rules')} ({egressRules.length})
            </Title>
            <SecurityGroupRulesTable rules={egressRules} direction="egress" />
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
