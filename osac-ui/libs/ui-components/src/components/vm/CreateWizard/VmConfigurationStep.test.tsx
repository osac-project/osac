import { createRef } from 'react';
import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik, type FormikProps } from 'formik';
import { assert, describe, expect, it } from 'vitest';

import {
  ComputeInstanceCatalogItemSchema,
  DiskImageLifecycle,
  DiskImageSchema,
  GuestOSFamily,
} from '@osac/types';

import { type ComputeInstanceWizardValues, getComputeInstanceInitialValues } from './fields';
import { buildComputeInstanceCreatePayload, createEmptyComputeInstanceValues } from './payload';
import { VmConfigurationStep } from './VmConfigurationStep';
import { VmReviewStep } from './VmReviewStep';
import { getResourceSelectInput } from '../../../test-utils/query';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const diskImages = [
  create(DiskImageSchema, {
    id: 'disk-image-fedora',
    metadata: { name: 'fedora' },
    spec: { lifecycle: DiskImageLifecycle.AVAILABLE, sourceRef: 'quay.io/fedora:latest' },
  }),
  create(DiskImageSchema, {
    id: 'disk-image-rhel',
    metadata: { name: 'rhel' },
    spec: { lifecycle: DiskImageLifecycle.AVAILABLE, sourceRef: 'quay.io/rhel:latest' },
  }),
];

describe('VmConfigurationStep', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Linux', 'secret'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', 'secret'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', 'inline'],
  ] as const)('clears user data from %s to %s with %s selected', async (family, next, source) => {
    const form = createRef<FormikProps<ComputeInstanceWizardValues>>();
    const initial = createEmptyComputeInstanceValues();
    initial.spec.guestOsFamily = family;
    initial.spec.userData.value = { source, secret: 'old-init', inline: '#cloud-config' };
    const { user } = renderWithProviders(
      <Formik innerRef={form} initialValues={initial} onSubmit={() => undefined}>
        <>
          <VmConfigurationStep />
          <VmReviewStep />
        </>
      </Formik>,
    );

    await screen.findByText(source === 'secret' ? 'old-init' : 'Provided (hidden)');
    await user.click(screen.getByText(next));
    assert(form.current);
    const { values } = form.current;
    expect(values.spec.userData.value).toEqual({ source: 'inline', inline: '', secret: '' });
    expect(screen.getByText('Not configured')).toBeInTheDocument();
    expect(buildComputeInstanceCreatePayload(values).spec?.userDataSource).toEqual({});
  });

  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Linux', false],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', true],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, 'Microsoft Windows', false],
  ] as const)('preserves user data from %s to %s with locked=%s', async (family, next, locked) => {
    const initial = createEmptyComputeInstanceValues();
    initial.spec.guestOsFamily = family;
    initial.spec.userData.locked = locked;
    initial.spec.userData.value = { source: 'secret', secret: 'catalog-init', inline: '' };
    const { user } = renderWithProviders(
      <Formik initialValues={initial} onSubmit={() => undefined}>
        {({ values }) => (
          <>
            <VmConfigurationStep />
            <output aria-label="Selected secret">{values.spec.userData.value.secret}</output>
          </>
        )}
      </Formik>,
    );

    await user.click(screen.getByText(next));
    expect(screen.getByLabelText('Selected secret')).toHaveTextContent('catalog-init');
  });

  it('allows the user to select a disk image from the available images', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={createEmptyComputeInstanceValues()} onSubmit={() => undefined}>
        <VmConfigurationStep />
      </Formik>,
      {
        apiFixtures: { diskImages },
      },
    );

    expect(screen.getByRole('separator')).toBeInTheDocument();

    await waitFor(() =>
      expect(screen.getByRole('button', { name: /^Select the image reference/ })).toBeEnabled(),
    );
    await user.click(screen.getByRole('button', { name: /^Select the image reference/ }));

    expect(screen.getByRole('option', { name: /fedora/ })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: /rhel/ })).toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: /rhel/ }));

    await waitFor(() =>
      expect(getResourceSelectInput(/^Select the image reference/)).toHaveValue('rhel'),
    );
  });

  it('shows the catalog item disk image when the wizard opens', async () => {
    const catalogItem = create(ComputeInstanceCatalogItemSchema, {
      id: 'catalog-rhel-9',
      fields: {
        diskImage: {
          behavior: {
            case: 'locked',
            value: { id: 'disk-image-rhel', name: 'rhel' },
          },
        },
      },
    });

    renderWithProviders(
      <Formik
        initialValues={getComputeInstanceInitialValues(catalogItem)}
        onSubmit={() => undefined}
      >
        <VmConfigurationStep />
      </Formik>,
      {
        apiFixtures: { diskImages },
      },
    );

    await waitFor(() =>
      expect(getResourceSelectInput(/^Select the image reference/)).toHaveValue('rhel'),
    );
  });
});
