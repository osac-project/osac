import { useState } from 'react';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

export interface ResourceAction {
  label: string;
  onClick: () => void;
  isDanger?: boolean;
  isDisabled?: boolean;
}

interface ResourceActionsMenuProps {
  actions: readonly ResourceAction[];
  ariaLabel: string;
}

/** The kebab menu list pages use for row actions. */
const ResourceActionsMenu = ({ actions, ariaLabel }: ResourceActionsMenuProps) => {
  const [open, setOpen] = useState(false);

  if (actions.length === 0) {
    return null;
  }

  return (
    <Dropdown
      isOpen={open}
      onOpenChange={setOpen}
      toggle={(ref) => (
        <MenuToggle
          ref={ref}
          variant="plain"
          onClick={() => setOpen((current) => !current)}
          aria-label={ariaLabel}
          isExpanded={open}
        >
          <EllipsisVIcon />
        </MenuToggle>
      )}
      popperProps={{ position: 'right' }}
    >
      <DropdownList>
        {actions.map((action) => (
          <DropdownItem
            key={action.label}
            value={action.label}
            isDanger={action.isDanger}
            isDisabled={action.isDisabled}
            onClick={() => {
              setOpen(false);
              action.onClick();
            }}
          >
            {action.label}
          </DropdownItem>
        ))}
      </DropdownList>
    </Dropdown>
  );
};

export default ResourceActionsMenu;
