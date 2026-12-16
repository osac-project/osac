import { Dropdown, DropdownList, MenuToggle } from '@patternfly/react-core';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import DeleteResourceButton from './DeleteResourceButton';
import { renderWithProviders } from '../../test-utils/TestProviders';

const renderDropdown = (props: { canDelete?: boolean; description?: string }) =>
  renderWithProviders(
    <Dropdown
      isOpen
      toggle={(ref) => (
        <MenuToggle ref={ref} aria-label="Actions">
          Actions
        </MenuToggle>
      )}
    >
      <DropdownList>
        <DeleteResourceButton
          isDropdown
          canDelete={props.canDelete}
          description={props.description}
        >
          Delete
        </DeleteResourceButton>
      </DropdownList>
    </Dropdown>,
    { routerEntries: ['/'] },
  );

describe('DeleteResourceButton', () => {
  it('renders the description under a disabled dropdown item without a tooltip', async () => {
    const user = userEvent.setup();
    renderDropdown({ canDelete: false, description: 'System managed' });

    const item = screen.getByRole('menuitem', { name: /Delete/ });
    expect(item).toHaveAttribute('aria-disabled', 'true');
    expect(item).toHaveTextContent('System managed');

    await user.hover(item);
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument();
  });

  it('uses a neutral style for a disabled dropdown Delete', () => {
    renderDropdown({ canDelete: false, description: 'Auto' });

    expect(screen.getByRole('menuitem', { name: /Delete/ }).closest('li')).not.toHaveClass(
      'pf-m-danger',
    );
  });

  it('uses the danger style for an enabled dropdown Delete', () => {
    renderDropdown({ canDelete: true });

    expect(screen.getByRole('menuitem', { name: /Delete/ }).closest('li')).toHaveClass(
      'pf-m-danger',
    );
  });

  it('keeps the tooltip behaviour in button mode', async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <DeleteResourceButton canDelete={false} disabledReason="System managed">
        Delete
      </DeleteResourceButton>,
      { routerEntries: ['/'] },
    );

    await user.hover(screen.getByRole('button', { name: /Delete/ }));
    expect(await screen.findByRole('tooltip')).toHaveTextContent('System managed');
  });
});
