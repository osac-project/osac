import { beforeEach, describe, expect, it, vi } from 'vitest';

import { fireEvent, render, screen } from '@testing-library/react';

import SigningSecretDialog from './SigningSecretDialog';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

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

    expect(screen.getByText('whsec_test_123')).toBeInTheDocument();
    expect(
      screen.getByText('This is the only time the signing secret is shown.'),
    ).toBeInTheDocument();
  });

  it('copies the secret to the clipboard', async () => {
    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={vi.fn()} />
      </TestProviders>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));

    expect(writeText).toHaveBeenCalledWith('whsec_test_123');
    expect(await screen.findByRole('button', { name: 'Copied' })).toBeInTheDocument();
  });

  it('shows an inline alert when the clipboard write fails', async () => {
    writeText.mockRejectedValue(new Error('clipboard denied'));

    render(
      <TestProviders>
        <SigningSecretDialog secret="whsec_test_123" onDone={vi.fn()} />
      </TestProviders>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));

    expect(
      await screen.findByText('Failed to copy the signing secret'),
    ).toBeInTheDocument();
    expect(screen.getByText('clipboard denied')).toBeInTheDocument();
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
