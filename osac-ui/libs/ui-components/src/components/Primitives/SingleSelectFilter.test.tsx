import type { ReactElement, ReactNode } from 'react';
import { Toolbar, ToolbarContent, ToolbarGroup } from '@patternfly/react-core';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import SingleSelectFilter from './SingleSelectFilter';
import { renderWithProviders } from '../../test-utils/TestProviders';

const FilterToolbar = ({ children }: { children: ReactNode }) => (
  <Toolbar>
    <ToolbarContent>
      <ToolbarGroup>{children}</ToolbarGroup>
    </ToolbarContent>
  </Toolbar>
);

const renderFilterInToolbar = (filter: ReactElement) =>
  renderWithProviders(<FilterToolbar>{filter}</FilterToolbar>);

const options = [
  { value: 'enabled', label: 'Enabled' },
  { value: 'disabled', label: 'Disabled' },
] as const;

type Enablement = (typeof options)[number]['value'];

describe('SingleSelectFilter', () => {
  it('shows the filter label on the toggle when nothing is selected', () => {
    renderWithProviders(
      <SingleSelectFilter
        label="Enablement"
        options={[...options]}
        onSelect={vi.fn()}
        onClear={vi.fn()}
      />,
    );

    expect(screen.getByRole('button', { name: 'Enablement' })).toBeInTheDocument();
  });

  it('shows the selected option on the toggle when a value is chosen', () => {
    renderWithProviders(
      <SingleSelectFilter
        label="Enablement"
        options={[...options]}
        selected="enabled"
        onSelect={vi.fn()}
        onClear={vi.fn()}
      />,
    );

    expect(screen.getByRole('button', { name: 'Enablement: Enabled' })).toBeInTheDocument();
  });

  it('calls onSelect when the user picks an option', async () => {
    const onSelect = vi.fn();
    const onClear = vi.fn();

    const { user } = renderWithProviders(
      <SingleSelectFilter
        label="Enablement"
        options={[...options]}
        onSelect={onSelect}
        onClear={onClear}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Enablement' }));
    await user.click(screen.getByRole('option', { name: 'Disabled' }));

    expect(onSelect).toHaveBeenCalledWith('disabled');
  });

  it('closes the menu after a selection', async () => {
    const { user } = renderWithProviders(
      <SingleSelectFilter
        label="Enablement"
        options={[...options]}
        onSelect={vi.fn()}
        onClear={vi.fn()}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Enablement' }));
    await user.click(screen.getByRole('option', { name: 'Enabled' }));

    await waitFor(() => {
      expect(screen.queryByRole('option', { name: 'Enabled' })).not.toBeInTheDocument();
    });
  });

  it('calls onClear when the active filter chip is removed', async () => {
    const onSelect = vi.fn();
    const onClear = vi.fn();

    const { user } = renderFilterInToolbar(
      <SingleSelectFilter
        label="Enablement"
        options={[...options]}
        selected={'enabled' satisfies Enablement}
        onSelect={onSelect}
        onClear={onClear}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Close Enabled' }));

    expect(onClear).toHaveBeenCalledTimes(1);
  });
});
