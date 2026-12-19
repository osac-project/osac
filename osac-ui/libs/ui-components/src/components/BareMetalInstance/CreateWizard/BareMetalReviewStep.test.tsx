import { screen, within } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { BareMetalInstanceSecureBootIntention } from '@osac/types';

import { BareMetalReviewStep } from './BareMetalReviewStep';
import { createEmptyBareMetalInstanceValues } from './fields';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('BareMetalReviewStep', () => {
  it.each([
    [BareMetalInstanceSecureBootIntention.PREFERRED, 'Preferred'],
    [BareMetalInstanceSecureBootIntention.DISABLED, 'Disabled'],
    [BareMetalInstanceSecureBootIntention.REQUIRED, 'Required'],
  ] as const)('shows Secure Boot intention %s as %s', (secureBoot, label) => {
    const values = createEmptyBareMetalInstanceValues();
    values.spec.secureBoot = secureBoot;

    renderWithProviders(
      <Formik initialValues={values} onSubmit={() => undefined}>
        <BareMetalReviewStep />
      </Formik>,
    );

    const term = screen.getByText('Secure Boot intention').closest('dt');
    const description = term?.nextElementSibling;
    expect(term).toBeInTheDocument();
    expect(description).not.toBeNull();
    expect(within(description as HTMLElement).getByText(label)).toBeInTheDocument();
  });
});
