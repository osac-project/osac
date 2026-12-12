import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';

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
  const [open, setOpen] = useState(false);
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
      <Dropdown
        isOpen={open}
        onOpenChange={setOpen}
        toggle={(ref) => (
          <MenuToggle ref={ref} isExpanded={open} onClick={() => setOpen((current) => !current)}>
            {t('Actions')}
          </MenuToggle>
        )}
        popperProps={{ position: 'right' }}
      >
        <DropdownList>
          <DropdownItem
            onClick={() => {
              navigate(tenantEditPath(tenant.id));
              setOpen(false);
            }}
          >
            {t('Edit')}
          </DropdownItem>
          <DeleteResourceButton
            isDropdown
            onClick={() => {
              setDeleteOpen(true);
              setOpen(false);
            }}
          >
            {t('Remove')}
          </DeleteResourceButton>
        </DropdownList>
      </Dropdown>
    </>
  );
};

export default TenantDetailsActionButtons;
