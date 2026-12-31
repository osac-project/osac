import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

import { type VirtualNetwork, VirtualNetworks } from '@osac/types';
import { useDeleteResource } from '@osac/ui-components/api/use-resource';
import type { VirtualNetworkDeleteGuard } from '@osac/ui-components/components/networking/virtual-network-delete-reason';
import { getVirtualNetworkName } from '@osac/ui-components/components/networking/virtual-network-list-utils';

import { useTranslation } from '../../hooks/useTranslation';
import DeleteResourceButton from '../Resource/DeleteResourceButton';
import DeleteResourceModal from '../Resource/DeleteResourceModal';

interface VirtualNetworkActionsMenuProps {
  virtualNetwork: VirtualNetwork;
  deleteGuard: VirtualNetworkDeleteGuard;
}

const VirtualNetworkActionsMenu = ({
  virtualNetwork,
  deleteGuard,
}: VirtualNetworkActionsMenuProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const deleteVirtualNetwork = useDeleteResource(VirtualNetworks);
  const name = getVirtualNetworkName(virtualNetwork);

  return (
    <>
      {deleteOpen && (
        <DeleteResourceModal
          resourceName={name}
          label={t(
            'This will permanently delete the virtual network. This action cannot be undone. Remove all dependent resources first.',
          )}
          errorLabel={t('Failed to delete virtual network')}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => setDeleteOpen(false)}
          mutation={deleteVirtualNetwork}
          variables={{ id: virtualNetwork.id }}
        />
      )}
      <Dropdown
        isOpen={open}
        onOpenChange={setOpen}
        toggle={(ref) => (
          <MenuToggle
            ref={ref}
            variant="plain"
            onClick={() => setOpen((o) => !o)}
            isExpanded={open}
            aria-label={t('Actions for {{name}}', { name })}
          >
            <EllipsisVIcon />
          </MenuToggle>
        )}
        popperProps={{ position: 'right' }}
      >
        <DropdownList>
          <DropdownItem
            value="view-details"
            onClick={() => navigate(`/networking/virtual-networks/${virtualNetwork.id}`)}
          >
            {t('View details')}
          </DropdownItem>
          <DeleteResourceButton
            isDropdown
            value="delete"
            canDelete={deleteGuard.canDelete}
            disabledReason={deleteGuard.disabledReason}
            onClick={() => {
              if (!deleteGuard.canDelete) {
                return;
              }
              setDeleteOpen(true);
              setOpen(false);
            }}
          >
            {t('Delete')}
          </DeleteResourceButton>
        </DropdownList>
      </Dropdown>
    </>
  );
};

export default VirtualNetworkActionsMenu;
