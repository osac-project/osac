import type { ReactElement, ReactNode } from 'react';
import { useState } from 'react';
import { Toolbar, ToolbarContent, ToolbarGroup } from '@patternfly/react-core';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import MultiSelectFilter from './MultiSelectFilter';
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
  { value: 'running', label: 'Running' },
  { value: 'stopped', label: 'Stopped' },
] as const;

type Status = (typeof options)[number]['value'];

const MultiSelectFilterHarness = ({
  initialSelected = [] as Status[],
  isLoading,
  error,
  errorTitle,
  isDisabled,
}: {
  initialSelected?: Status[];
  isLoading?: boolean;
  error?: unknown;
  errorTitle?: string;
  isDisabled?: boolean;
}) => {
  const [selected, setSelected] = useState<Status[]>(initialSelected);

  return (
    <MultiSelectFilter
      label="Status"
      options={[...options]}
      selected={selected}
      isLoading={isLoading}
      error={error}
      errorTitle={errorTitle}
      isDisabled={isDisabled}
      onToggle={(value) => {
        setSelected((prev) =>
          prev.includes(value) ? prev.filter((item) => item !== value) : [...prev, value],
        );
      }}
      onClear={() => setSelected([])}
    />
  );
};

describe('MultiSelectFilter', () => {
  it('renders the filter toggle with its label', () => {
    renderWithProviders(<MultiSelectFilterHarness />);

    expect(screen.getByRole('button', { name: 'Status' })).toBeInTheDocument();
  });

  it('shows a badge with the selection count when values are selected', () => {
    renderWithProviders(<MultiSelectFilterHarness initialSelected={['running', 'stopped']} />);

    expect(screen.getByText('2')).toBeInTheDocument();
  });

  it('calls onToggle when the user selects an option', async () => {
    const onToggle = vi.fn();
    const onClear = vi.fn();

    const { user } = renderWithProviders(
      <MultiSelectFilter
        label="Status"
        options={[...options]}
        selected={[]}
        onToggle={onToggle}
        onClear={onClear}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Status' }));
    await user.click(screen.getByRole('checkbox', { name: 'Running' }));

    expect(onToggle).toHaveBeenCalledWith('running');
  });

  it('disables an individual option', async () => {
    const onToggle = vi.fn();
    const { user } = renderWithProviders(
      <MultiSelectFilter
        label="Status"
        options={[{ value: 'running', label: 'Running', isDisabled: true }, options[1]]}
        selected={[]}
        onToggle={onToggle}
        onClear={vi.fn()}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Status' }));

    expect(screen.getByRole('checkbox', { name: 'Running' })).toBeDisabled();
    expect(onToggle).not.toHaveBeenCalled();
  });

  it('shows a spinner while loading options', async () => {
    const { user } = renderWithProviders(<MultiSelectFilterHarness isLoading />);

    await user.click(screen.getByRole('button', { name: 'Status' }));

    expect(screen.getByRole('progressbar')).toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Running' })).not.toBeInTheDocument();
  });

  it('shows an error alert when loading failed', async () => {
    const { user } = renderWithProviders(
      <MultiSelectFilterHarness error={new Error('load failed')} errorTitle="Could not load" />,
    );

    await user.click(screen.getByRole('button', { name: 'Status' }));

    expect(screen.getByRole('heading', { name: /Could not load/ })).toBeInTheDocument();
    expect(screen.getByText('load failed')).toBeInTheDocument();
  });

  it('disables the toggle when isDisabled is set', () => {
    renderWithProviders(<MultiSelectFilterHarness isDisabled />);

    expect(screen.getByRole('button', { name: 'Status' })).toBeDisabled();
  });

  it('clears all selections when the chip group is dismissed', async () => {
    const onToggle = vi.fn();
    const onClear = vi.fn();

    const { user } = renderFilterInToolbar(
      <MultiSelectFilter
        label="Status"
        options={[...options]}
        selected={['running', 'stopped']}
        onToggle={onToggle}
        onClear={onClear}
      />,
    );

    await user.click(screen.getByRole('button', { name: /Close label group Status/ }));

    expect(onClear).toHaveBeenCalledTimes(1);
  });

  it('shows a chip for a selected value that is not in the current options', () => {
    renderFilterInToolbar(
      <MultiSelectFilter
        label="Status"
        options={[...options]}
        selected={['running', 'unknown']}
        onToggle={vi.fn()}
        onClear={vi.fn()}
      />,
    );

    expect(screen.getByText('unknown')).toBeInTheDocument();
    expect(screen.getByText('Running')).toBeInTheDocument();
  });

  it('removes an unknown selection when its chip close control is activated', async () => {
    const onToggle = vi.fn();

    const { user } = renderFilterInToolbar(
      <MultiSelectFilter
        label="Status"
        options={[...options]}
        selected={['unknown']}
        onToggle={onToggle}
        onClear={vi.fn()}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Close unknown' }));

    await waitFor(() => {
      expect(onToggle).toHaveBeenCalledWith('unknown');
    });
  });

  it('removes one selection when a chip close control is activated', async () => {
    const onToggle = vi.fn();
    const onClear = vi.fn();

    const { user } = renderFilterInToolbar(
      <MultiSelectFilter
        label="Status"
        options={[...options]}
        selected={['running', 'stopped']}
        onToggle={onToggle}
        onClear={onClear}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Close Running' }));

    await waitFor(() => {
      expect(onToggle).toHaveBeenCalledWith('running');
    });
  });
});
