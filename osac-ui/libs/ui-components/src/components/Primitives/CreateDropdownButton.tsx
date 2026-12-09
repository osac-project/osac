import { type ComponentPropsWithRef, type PropsWithChildren, type Ref, useState } from 'react';
import { Link } from 'react-router-dom';
import { Dropdown, DropdownItem, DropdownList, MenuToggle } from '@patternfly/react-core';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';

export interface CreateDropdownButtonItem {
  to: string;
  title: string;
}

export interface CreateDropdownButtonProps extends Omit<
  ComponentPropsWithRef<typeof MenuToggle>,
  'children' | 'isExpanded' | 'icon' | 'variant' | 'onClick'
> {
  items: CreateDropdownButtonItem[];
}

const setRef = <T,>(ref: Ref<T> | undefined, value: T | null) => {
  if (!ref) {
    return;
  }
  if (typeof ref === 'function') {
    ref(value);
    return;
  }
  ref.current = value;
};

const mergeRefs =
  <T,>(...refs: Array<Ref<T> | undefined>) =>
  (value: T | null) => {
    refs.forEach((ref) => setRef(ref, value));
  };

const CreateDropdownButton = ({
  items,
  children,
  isDisabled = false,
  ref,
  ...toggleProps
}: PropsWithChildren<CreateDropdownButtonProps>) => {
  const [isOpen, setIsOpen] = useState(false);

  return (
    <Dropdown
      isOpen={isOpen}
      onOpenChange={setIsOpen}
      onSelect={() => {
        setIsOpen(false);
      }}
      toggle={(toggleRef) => (
        <MenuToggle
          {...toggleProps}
          ref={mergeRefs(toggleRef, ref)}
          variant="primary"
          icon={<PlusIcon />}
          isExpanded={isOpen}
          isDisabled={isDisabled}
          onClick={() => {
            if (!isDisabled) {
              setIsOpen((open) => !open);
            }
          }}
        >
          {children}
        </MenuToggle>
      )}
    >
      <DropdownList>
        {items.map(({ to, title }) => (
          <DropdownItem
            key={to}
            component={(props) => <Link {...props} to={to} />}
            onClick={() => setIsOpen(false)}
          >
            {title}
          </DropdownItem>
        ))}
      </DropdownList>
    </Dropdown>
  );
};

export default CreateDropdownButton;
