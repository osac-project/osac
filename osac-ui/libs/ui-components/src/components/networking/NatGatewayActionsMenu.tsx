import { useState } from 'react';
import { Dropdown, DropdownList, MenuToggle } from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

import type { NATGateway } from '@osac/types';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';

import NatGatewayDeleteModal from './NatGatewayDeleteModal';
import { isDefaultNetworkingResource } from './networking';
import { useTranslation } from '../../hooks/useTranslation';
import { defaultResourceDeleteReason } from '../../utils/networking';

interface NatGatewayActionsMenuProps {
  natGateway: NATGateway;
}

const NatGatewayActionsMenu = ({ natGateway }: NatGatewayActionsMenuProps) => {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const isDefault = isDefaultNetworkingResource(natGateway);
  const name = natGateway.metadata?.name ?? natGateway.id;

  return (
    <>
      {deleteOpen && (
        <NatGatewayDeleteModal
          natGateway={natGateway}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => setDeleteOpen(false)}
        />
      )}
      <Dropdown
        isOpen={open}
        onOpenChange={setOpen}
        onSelect={() => setOpen(false)}
        toggle={(ref) => (
          <MenuToggle
            ref={ref}
            variant="plain"
            onClick={() => setOpen((wasOpen) => !wasOpen)}
            isExpanded={open}
            aria-label={t('Actions for {{name}}', { name })}
          >
            <EllipsisVIcon />
          </MenuToggle>
        )}
        popperProps={{ position: 'right' }}
      >
        <DropdownList>
          <DeleteResourceButton
            isDropdown
            canDelete={!isDefault}
            disabledReason={isDefault ? defaultResourceDeleteReason(t) : undefined}
            onClick={() => {
              if (isDefault) {
                return;
              }
              setDeleteOpen(true);
              setOpen(false);
            }}
          />
        </DropdownList>
      </Dropdown>
    </>
  );
};

export default NatGatewayActionsMenu;
