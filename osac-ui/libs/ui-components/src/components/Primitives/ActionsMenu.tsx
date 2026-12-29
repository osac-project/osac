import { useState } from 'react';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';
import { EllipsisVIcon } from '@patternfly/react-icons/dist/esm/icons/ellipsis-v-icon';

export interface Action {
  label: string;
  onClick: () => void;
  isDanger?: boolean;
  isDisabled?: boolean;
}

interface ActionsMenuProps {
  actions: readonly Action[];
  ariaLabel: string;
  /**
   * Controlled open state. Callers that own which menu is open — such as the
   * notification drawer, whose rows share one open menu — pass it; callers
   * that omit it let the menu manage its own state.
   */
  isOpen?: boolean;
  /** Notifies the owner of every open-state change. */
  onOpenChange?: (open: boolean) => void;
}

const ActionsMenu = ({
  actions,
  ariaLabel,
  isOpen: controlledIsOpen,
  onOpenChange,
}: ActionsMenuProps) => {
  const [internalIsOpen, setInternalIsOpen] = useState(false);
  const isControlled = controlledIsOpen !== undefined;
  const isOpen = isControlled ? controlledIsOpen : internalIsOpen;

  const setOpen = (open: boolean) => {
    if (!isControlled) {
      setInternalIsOpen(open);
    }
    onOpenChange?.(open);
  };

  if (actions.length === 0) {
    return null;
  }

  return (
    <Dropdown
      isOpen={isOpen}
      onOpenChange={setOpen}
      toggle={(ref) => (
        <MenuToggle
          ref={ref}
          variant="plain"
          onClick={() => setOpen(!isOpen)}
          aria-label={ariaLabel}
          isExpanded={isOpen}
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

export default ActionsMenu;
