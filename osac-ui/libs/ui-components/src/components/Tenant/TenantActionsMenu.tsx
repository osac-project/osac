import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

import { type Tenant, Tenants } from '@osac/types/private';
import { useDeleteResource } from '@osac/ui-components/api/use-resource';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';

import { TENANTS_LIST_PATH, tenantDetailsPath, tenantEditPath } from './routes';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantActionsMenuProps {
  tenant: Tenant;
  isDetailsPage?: boolean;
}

const TenantActionsMenu = ({ tenant, isDetailsPage = false }: TenantActionsMenuProps) => {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const navigate = useNavigate();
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
          onSuccess={() => {
            setDeleteOpen(false);
            if (isDetailsPage) {
              navigate(TENANTS_LIST_PATH, { replace: true });
            }
          }}
          mutation={deleteTenant}
          variables={{ id: tenant.id }}
        />
      )}
      <Dropdown
        isOpen={open}
        onOpenChange={setOpen}
        toggle={(ref) => (
          <MenuToggle
            ref={ref}
            variant={isDetailsPage ? 'secondary' : 'plain'}
            onClick={() => setOpen((o) => !o)}
            aria-label={
              isDetailsPage ? t('Actions') : t('Actions for {{name}}', { name: tenantName })
            }
          >
            {isDetailsPage ? t('Actions') : <EllipsisVIcon />}
          </MenuToggle>
        )}
        popperProps={{ position: 'right' }}
      >
        <DropdownList>
          {!isDetailsPage && (
            <DropdownItem
              component={(props) => <Link {...props} to={tenantDetailsPath(tenant.id)} />}
              onClick={() => setOpen(false)}
            >
              {t('View details')}
            </DropdownItem>
          )}
          <DropdownItem
            component={(props) => <Link {...props} to={tenantEditPath(tenant.id)} />}
            onClick={() => setOpen(false)}
          >
            {t('Edit')}
          </DropdownItem>
          <DeleteResourceButton
            isDropdown
            onClick={() => {
              setDeleteOpen(true);
              setOpen(false);
            }}
          />
        </DropdownList>
      </Dropdown>
    </>
  );
};

export default TenantActionsMenu;
