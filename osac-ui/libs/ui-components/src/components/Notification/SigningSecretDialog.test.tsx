import { fireEvent, render, screen } from '@testing-library/react';
import { within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import SigningSecretDialog from './SigningSecretDialog';

describe('SigningSecretDialog', () => {
  const writeText = vi.fn();

  beforeEach(() => {
    vi.clearAllMocks();
    writeText.mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
  });

  it('shows the secret and warns it will not be shown again', () => {
    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={vi.fn()} />
      </TestProviders>,
    );

    expect(screen.getByDisplayValue('whsec_test_123')).toBeInTheDocument();
    expect(
      screen.getByText('This is the only time the signing secret is shown.'),
    ).toBeInTheDocument();
  });

  it('renders the copy button inside the field through ClipboardCopy', () => {
    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={vi.fn()} />
      </TestProviders>,
    );

    const input = screen.getByDisplayValue('whsec_test_123');
    const group = input.closest('.pf-v6-c-clipboard-copy__group');
    expect(group).not.toBeNull();
    expect(within(group as HTMLElement).getByRole('button', { name: 'Copy' })).toBeInTheDocument();
  });

  it('copies the secret to the clipboard', async () => {
    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={vi.fn()} />
      </TestProviders>,
    );

    const input = screen.getByDisplayValue('whsec_test_123');
    const group = input.closest('.pf-v6-c-clipboard-copy__group');
    fireEvent.click(within(group as HTMLElement).getByRole('button', { name: 'Copy' }));

    expect(writeText).toHaveBeenCalledWith('whsec_test_123');
    expect(await screen.findByText('Copied')).toBeInTheDocument();
  });

  it('calls onDone when the user confirms', () => {
    const onDone = vi.fn();
    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={onDone} />
      </TestProviders>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'I saved it' }));
    expect(onDone).toHaveBeenCalledTimes(1);
  });
});
