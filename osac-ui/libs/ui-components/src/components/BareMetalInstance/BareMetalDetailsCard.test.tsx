import { create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { BareMetalInstanceSchema, BareMetalInstanceSecureBootIntention } from '@osac/types';

import BareMetalDetailsCard from './BareMetalDetailsCard';
import { renderWithProviders } from '../../test-utils/TestProviders';

const getDescription = (term: string): HTMLElement => {
  const description = screen.getByText(term).closest('dt')?.nextElementSibling;
  expect(description).not.toBeNull();
  return description as HTMLElement;
};

const renderDetails = (
  secureBoot: BareMetalInstanceSecureBootIntention,
  secureBootRequested?: boolean,
) => {
  const instance = create(BareMetalInstanceSchema, {
    id: 'bmi-1',
    metadata: { name: 'secure-host', creator: 'tenant-admin' },
    spec: {
      catalogItem: { name: 'bare-metal.large' },
      secureBoot,
    },
    status: {
      ...(secureBootRequested === undefined ? {} : { secureBootRequested }),
    },
  });

  renderWithProviders(<BareMetalDetailsCard instance={instance} />);
};

describe('BareMetalDetailsCard', () => {
  it.each([
    [BareMetalInstanceSecureBootIntention.PREFERRED, 'Preferred'],
    [BareMetalInstanceSecureBootIntention.DISABLED, 'Disabled'],
    [BareMetalInstanceSecureBootIntention.REQUIRED, 'Required'],
    [BareMetalInstanceSecureBootIntention.UNSPECIFIED, 'Unspecified'],
  ] as const)('shows stored Secure Boot intention %s as %s', (secureBoot, label) => {
    renderDetails(secureBoot);

    expect(within(getDescription('Secure Boot intention')).getByText(label)).toBeInTheDocument();
  });

  it.each([
    [true, 'Yes'],
    [false, 'No'],
    [undefined, 'Not available'],
  ] as const)('shows provider request %s as %s', (secureBootRequested, label) => {
    renderDetails(BareMetalInstanceSecureBootIntention.PREFERRED, secureBootRequested);

    expect(
      within(getDescription('Secure Boot provider request')).getByText(label),
    ).toBeInTheDocument();
  });

  it('keeps existing details alongside Secure Boot decisions', () => {
    renderDetails(BareMetalInstanceSecureBootIntention.PREFERRED, true);

    expect(screen.getByText('secure-host')).toBeInTheDocument();
    expect(screen.getByText('bare-metal.large')).toBeInTheDocument();
    expect(screen.getByText('tenant-admin')).toBeInTheDocument();
  });
});
