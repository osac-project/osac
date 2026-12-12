import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import {
  ComputeInstanceCatalogItemSchema,
  DiskImageLifecycle,
  DiskImageSchema,
  GuestOSFamily,
} from '@osac/types';

import { getComputeInstanceInitialValues } from './fields';
import { createEmptyComputeInstanceValues } from './payload';
import { VmConfigurationStep } from './VmConfigurationStep';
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

describe('VM user-data selection on OS changes', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', false, 'secret', ''],
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Linux', false, 'secret', ''],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', false, 'inline', ''],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Linux', false, 'secret', 'initial-secret'],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, 'Linux', false, 'secret', 'initial-secret'],
    [undefined, 'Linux', false, 'secret', 'initial-secret'],
    [undefined, 'Microsoft Windows', false, 'secret', ''],
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Microsoft Windows', false, 'secret', 'initial-secret'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Microsoft Windows', true, 'secret', 'initial-secret'],
  ] as const)(
    'handles family %s to %s with locked=%s and source=%s',
    async (family, nextFamily, locked, source, expectedSecret) => {
      const initialValues = createEmptyComputeInstanceValues();
      initialValues.spec.guestOsFamily = family;
      initialValues.spec.userData = {
        locked,
        value: { source, secret: 'initial-secret', inline: 'preserved inline text' },
      };
      const { user } = renderWithProviders(
        <Formik initialValues={initialValues} onSubmit={() => undefined}>
          {({ values }) => (
            <>
              <VmConfigurationStep />
              <output aria-label="user-data">{JSON.stringify(values.spec.userData)}</output>
            </>
          )}
        </Formik>,
        { apiFixtures: { diskImages } },
      );

      await user.click(screen.getByText(nextFamily));

      await waitFor(() => {
        expect(JSON.parse(screen.getByLabelText('user-data').textContent || '{}')).toEqual({
          locked,
          value: { source, secret: expectedSecret, inline: 'preserved inline text' },
        });
      });
    },
  );

  it.each([false, true])(
    'preserves the initial Windows default during image hydration (locked=%s)',
    async (locked) => {
      const initialValues = createEmptyComputeInstanceValues();
      initialValues.spec.diskImage.value = { id: 'windows-image', name: 'windows' };
      initialValues.spec.userData = {
        locked,
        value: { source: 'secret', secret: 'windows-default', inline: '' },
      };
      renderWithProviders(
        <Formik initialValues={initialValues} onSubmit={() => undefined}>
          {({ values }) => (
            <>
              <VmConfigurationStep />
              <output aria-label="guest-family">{values.spec.guestOsFamily}</output>
              <output aria-label="user-data">{JSON.stringify(values.spec.userData)}</output>
            </>
          )}
        </Formik>,
        {
          apiFixtures: {
            diskImages: [
              create(DiskImageSchema, {
                id: 'windows-image',
                metadata: { name: 'windows' },
                spec: {
                  guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
                  lifecycle: DiskImageLifecycle.AVAILABLE,
                },
              }),
            ],
          },
        },
      );
      await waitFor(() =>
        expect(screen.getByLabelText('guest-family')).toHaveTextContent(
          String(GuestOSFamily.GUEST_OS_FAMILY_WINDOWS),
        ),
      );
      expect(JSON.parse(screen.getByLabelText('user-data').textContent || '{}')).toEqual(
        initialValues.spec.userData,
      );
    },
  );
});
