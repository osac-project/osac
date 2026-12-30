import { FC, useState } from 'react';
import {
  Dropdown,
  DropdownItem,
  DropdownList,
  MenuToggle,
  MenuToggleElement,
  Tooltip,
} from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

import { Secret } from '@osac/types';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { getSecretEditDisabledReason } from './utils';

interface SecretActionsMenuProps {
  secret: Secret;
  onEdit: () => void;
  onDelete: () => void;
}

const SecretActionsMenu: FC<SecretActionsMenuProps> = ({ secret, onEdit, onDelete }) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const disabledReason = getSecretEditDisabledReason(t, secret.type);
  const editItem = (
    <DropdownItem isAriaDisabled={!!disabledReason} onClick={disabledReason ? undefined : onEdit}>
      {t('Edit')}
    </DropdownItem>
  );

  const onSelect = () => {
    setIsOpen(!isOpen);
  };

  return (
    <Dropdown
      onSelect={onSelect}
      toggle={(toggleRef: React.Ref<MenuToggleElement>) => (
        <MenuToggle
          ref={toggleRef}
          variant="plain"
          isExpanded={isOpen}
          onClick={() => setIsOpen(!isOpen)}
          aria-label={t('Actions for {{name}}', { name: secret.metadata?.name })}
        >
          <EllipsisVIcon />
        </MenuToggle>
      )}
      isOpen={isOpen}
      onOpenChange={(isOpen: boolean) => setIsOpen(isOpen)}
    >
      <DropdownList>
        {disabledReason ? <Tooltip content={disabledReason}>{editItem}</Tooltip> : editItem}
        <DeleteResourceButton
          isDropdown
          onClick={() => {
            onDelete();
            setIsOpen(false);
          }}
        />
      </DropdownList>
    </Dropdown>
  );
};

export default SecretActionsMenu;
