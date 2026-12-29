import { useNavigate } from 'react-router-dom';
import { Breadcrumb, BreadcrumbItem, Button } from '@patternfly/react-core';

import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { NAT_GATEWAYS_LIST_PATH } from '../../components/networking/nat-gateway-list-utils';
import NatGatewayCreateForm from '../../components/networking/NatGatewayCreateForm';

const NatGatewayCreatePage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();

  return (
    <ListPage
      title={t('Create NAT gateway')}
      description={t(
        'Gives workloads in the virtual network outbound access to destinations outside it, through external IP.',
      )}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(NAT_GATEWAYS_LIST_PATH)}>
              {t('NAT gateways')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Create NAT gateway')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <ListPageBody isLoading={false}>
        <NatGatewayCreateForm />
      </ListPageBody>
    </ListPage>
  );
};

export default NatGatewayCreatePage;
