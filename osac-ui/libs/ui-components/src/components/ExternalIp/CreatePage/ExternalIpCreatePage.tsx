import { useNavigate } from 'react-router-dom';
import { Breadcrumb, BreadcrumbItem, Button } from '@patternfly/react-core';

import type { ExternalIP } from '@osac/types';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ExternalIpCreateForm from '../ExternalIpCreateForm';
import { EXTERNAL_IPS_LIST_PATH, getExternalIpValues } from './values';

const ExternalIpCreatePage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { addToast } = useToast();

  const onCreated = (externalIp: ExternalIP) => {
    addToast({
      variant: 'success',
      title: t('External IP {{name}} created', {
        name: externalIp.metadata?.name ?? externalIp.id,
      }),
    });
    navigate(EXTERNAL_IPS_LIST_PATH);
  };

  return (
    <ListPage
      title={t('Create external IP')}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(EXTERNAL_IPS_LIST_PATH)}>
              {t('External IPs')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Create external IP')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <ListPageBody isLoading={false}>
        <ExternalIpCreateForm
          initialValues={getExternalIpValues()}
          poolFieldId="create-external-ip-pool"
          confirmLeave
          onCreated={onCreated}
          onCancel={() => navigate(EXTERNAL_IPS_LIST_PATH)}
        />
      </ListPageBody>
    </ListPage>
  );
};

export default ExternalIpCreatePage;
