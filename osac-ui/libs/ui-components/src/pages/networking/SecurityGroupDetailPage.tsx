import { useState } from 'react';
import { useNavigate, useParams, useSearchParams } from 'react-router-dom';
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
  Flex,
  FlexItem,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
  Title,
  Tooltip,
} from '@patternfly/react-core';

import { SecurityGroupState, SecurityGroups, VirtualNetworks } from '@osac/types';
import { securityGroupDetailsPath } from '@osac/ui-components/components/networking/security-group-list-utils';
import SecurityGroupDeleteConfirmModal from '@osac/ui-components/components/networking/SecurityGroupDeleteConfirmModal';
import { securityGroupRulesEditingDisabledReason } from '@osac/ui-components/components/networking/securityGroupRuleUtils';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';

import { useGetResource, useListResource } from '../../api/use-resource';
import {
  isDefaultNetworkingResource,
  resourceDisplayName,
} from '../../components/networking/networking';
import { SecurityGroupRulesTable } from '../../components/networking/SecurityGroupRulesTable';
import { SecurityGroupStatusLabel } from '../../components/networking/SecurityGroupStatusLabel';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import { useTranslation } from '../../hooks/useTranslation';
import { defaultResourceDeleteReason } from '../../utils/networking';

const DETAILS_TAB = 'details';
const RULES_TAB = 'rules';
type SecurityGroupTabKey = typeof DETAILS_TAB | typeof RULES_TAB;

export const SecurityGroupDetailPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id } = useParams() as { id: string };
  const [searchParams, setSearchParams] = useSearchParams();
  const [showDeleteSgModal, setShowDeleteSgModal] = useState(false);

  const activeTabKey: SecurityGroupTabKey =
    searchParams.get('tab') === RULES_TAB ? RULES_TAB : DETAILS_TAB;

  const { data: securityGroupResponse, isLoading, error } = useGetResource(SecurityGroups, { id });
  const sg = securityGroupResponse?.object;
  const { data: virtualNetworksResponse } = useListResource(VirtualNetworks);
  const virtualNetworks = virtualNetworksResponse?.items ?? [];

  const editingDisabledReason = securityGroupRulesEditingDisabledReason(sg, t);
  const canEditRules = Boolean(sg) && editingDisabledReason === undefined;

  const sgName = sg?.metadata?.name ?? id;
  const isFailed = sg?.status?.state === SecurityGroupState.FAILED;

  const vnId = sg?.spec?.virtualNetwork?.id ?? '';
  const vn = virtualNetworks.find((v) => v.id === vnId);
  const vnName = resourceDisplayName(vn?.metadata, vnId);
  const isDefault = isDefaultNetworkingResource(sg);
  const canDeleteSg = Boolean(sg) && !isDefault;

  const ingressRules = sg?.spec?.ingress ?? [];
  const egressRules = sg?.spec?.egress ?? [];

  const onSelectTab = (_event: unknown, tabKey: string | number) => {
    const nextTab: SecurityGroupTabKey = tabKey === RULES_TAB ? RULES_TAB : DETAILS_TAB;
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (nextTab === RULES_TAB) {
          next.set('tab', RULES_TAB);
        } else {
          next.delete('tab');
        }
        return next;
      },
      { replace: true },
    );
  };

  const editRulesButton = (
    <Button
      variant="primary"
      isAriaDisabled={!canEditRules}
      onClick={() => {
        if (canEditRules) {
          navigate(`${securityGroupDetailsPath(id)}/edit-rules`);
        }
      }}
    >
      {t('Edit rules')}
    </Button>
  );

  return (
    <ListPage
      title={sgName}
      actions={
        <Flex spaceItems={{ default: 'spaceItemsSm' }}>
          <FlexItem>
            {editingDisabledReason ? (
              <Tooltip content={editingDisabledReason}>{editRulesButton}</Tooltip>
            ) : (
              editRulesButton
            )}
          </FlexItem>
          <FlexItem>
            <DeleteResourceButton
              canDelete={canDeleteSg}
              disabledReason={isDefault ? defaultResourceDeleteReason(t) : undefined}
              onClick={() => {
                if (canDeleteSg) {
                  setShowDeleteSgModal(true);
                }
              }}
            />
          </FlexItem>
        </Flex>
      }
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
    >
      <ListPageBody isLoading={isLoading} error={error}>
        {isFailed && sg?.status?.message && (
          <Alert
            variant="danger"
            title={t('Provisioning failed')}
            isInline
            style={{ marginBottom: '1rem' }}
          >
            {sg.status.message}
          </Alert>
        )}

        <Tabs activeKey={activeTabKey} onSelect={onSelectTab} aria-label="Security group tabs">
          <Tab eventKey={DETAILS_TAB} title={<TabTitleText>{t('Details')}</TabTitleText>}>
            <Card>
              <CardTitle>{t('Details')}</CardTitle>
              <CardBody>
                <DescriptionList isHorizontal>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {sg?.metadata?.name ?? '—'}
                    </DescriptionListDescription>
                  </DescriptionListGroup>

                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Virtual Network')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {vnId ? (
                        <Button
                          variant="link"
                          isInline
                          onClick={() => navigate(`/networking/virtual-networks/${vnId}`)}
                        >
                          {vnName}
                        </Button>
                      ) : (
                        vnName
                      )}
                    </DescriptionListDescription>
                  </DescriptionListGroup>

                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      <SecurityGroupStatusLabel securityGroup={sg} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>

                  {sg?.status?.message && (
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Message')}</DescriptionListTerm>
                      <DescriptionListDescription>{sg.status.message}</DescriptionListDescription>
                    </DescriptionListGroup>
                  )}
                </DescriptionList>
              </CardBody>
            </Card>
          </Tab>

          <Tab eventKey={RULES_TAB} title={<TabTitleText>{t('Rules')}</TabTitleText>}>
            <Stack hasGutter>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Inbound rules')} ({ingressRules.length})
                </Title>
                <SecurityGroupRulesTable rules={ingressRules} direction="ingress" />
              </StackItem>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Outbound rules')} ({egressRules.length})
                </Title>
                <SecurityGroupRulesTable rules={egressRules} direction="egress" />
              </StackItem>
            </Stack>
          </Tab>
        </Tabs>
      </ListPageBody>

      {showDeleteSgModal && canDeleteSg && sg && (
        <SecurityGroupDeleteConfirmModal
          securityGroup={sg}
          onClose={() => setShowDeleteSgModal(false)}
          onSuccess={() => navigate('/networking/security-groups')}
        />
      )}
    </ListPage>
  );
};

export default SecurityGroupDetailPage;
