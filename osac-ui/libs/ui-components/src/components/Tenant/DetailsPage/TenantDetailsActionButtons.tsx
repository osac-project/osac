import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button, Flex } from '@patternfly/react-core';
import PencilAltIcon from '@patternfly/react-icons/dist/esm/icons/pencil-alt-icon';

import type { Tenant } from '@osac/types/private';
import { Tenants } from '@osac/types/private';
import { useDeleteResource } from '@osac/ui-components/api/use-resource';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';

import { useTranslation } from '../../../hooks/useTranslation';
import { tenantEditPath } from '../routes';

interface TenantDetailsActionButtonsProps {
  tenant: Tenant;
}

const TenantDetailsActionButtons = ({ tenant }: TenantDetailsActionButtonsProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const deleteTenant = useDeleteResource(Tenants);
  const tenantName = tenant.metadata?.name ?? tenant.id;

  return (
    <>
      {deleteOpen && (
        <DeleteResourceModal
          resourceName={tenantName}
          label={t(
            'This permanently deletes the tenant and all its resources. This action cannot be undone.',
          )}
          errorLabel={t('Failed to delete tenant')}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => navigate('/admin/tenants', { replace: true })}
          mutation={deleteTenant}
          variables={{ id: tenant.id }}
        />
      )}
      <Flex
        justifyContent={{ default: 'justifyContentFlexEnd' }}
        spaceItems={{ default: 'spaceItemsSm' }}
        flexWrap={{ default: 'wrap' }}
      >
        <Button
          variant="secondary"
          icon={<PencilAltIcon />}
          onClick={() => navigate(tenantEditPath(tenant.id))}
        >
          {t('Edit')}
        </Button>
        <DeleteResourceButton showIcon onClick={() => setDeleteOpen(true)} />
      </Flex>
    </>
  );
};

export default TenantDetailsActionButtons;
