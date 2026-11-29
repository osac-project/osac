import { create } from '@bufbuild/protobuf';
import { QueryClient } from '@tanstack/react-query';
import { screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import {
  BareMetalInstanceCatalogItemSchema,
  BareMetalInstanceTypeSchema,
  BareMetalInstanceTypes,
  DiskImageLifecycle,
  DiskImageSchema,
  GuestOSFamily,
  type BareMetalInstanceType,
} from '@osac/types';

import BareMetalConfigurationStep from './BareMetalConfigurationStep';
import { createEmptyBareMetalInstanceValues, getBareMetalInstanceInitialValues } from './fields';
import { provisioningFieldValue } from '../../ProvisioningWizard/fields/provisioningFieldValue';
import { architectureDiskImages } from '../../../test-utils/architectureDiskImages';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const seedBareMetalInstanceTypes = (
  queryClient: QueryClient,
  instanceTypes: BareMetalInstanceType[],
) => {
  queryClient.setQueryData([BareMetalInstanceTypes.typeName, 'list', {}], {
    items: instanceTypes,
    size: instanceTypes.length,
    total: instanceTypes.length,
  });
};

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

describe('BareMetalConfigurationStep', () => {
  it('allows the user to select a disk image from the available images', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={createEmptyBareMetalInstanceValues()} onSubmit={() => undefined}>
        <BareMetalConfigurationStep />
      </Formik>,
      {
        apiFixtures: { diskImages },
        transportOverrides: {
          onBaremetalInstanceTypeList: () => ({ items: [], size: 0, total: 0 }),
        },
      },
    );

    const diskImageToggle = await screen.findByRole('button', {
      name: 'Select the image reference',
    });
    await user.click(diskImageToggle);

    expect(screen.getByRole('option', { name: /fedora/ })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: /rhel/ })).toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: /rhel/ }));

    await waitFor(() => expect(screen.getByRole('combobox')).toHaveValue('rhel'));
  });

  it('shows the catalog item disk image when the wizard opens', async () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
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
        initialValues={getBareMetalInstanceInitialValues(catalogItem)}
        onSubmit={() => undefined}
      >
        <BareMetalConfigurationStep />
      </Formik>,
      {
        apiFixtures: { diskImages },
        transportOverrides: {
          onBaremetalInstanceTypeList: () => ({ items: [], size: 0, total: 0 }),
        },
      },
    );

    await waitFor(() => expect(screen.getByRole('combobox')).toHaveValue('rhel'));
  });

  it('disables instance type selection when the catalog item locks its value', async () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      fields: {
        instanceType: {
          behavior: {
            case: 'locked',
            value: { name: 'worker' },
          },
        },
      },
    });

    renderWithProviders(
      <Formik
        initialValues={getBareMetalInstanceInitialValues(catalogItem)}
        onSubmit={() => undefined}
      >
        <BareMetalConfigurationStep />
      </Formik>,
      {
        apiFixtures: { diskImages },
        transportOverrides: {
          onBaremetalInstanceTypeList: () => ({ items: [], size: 0, total: 0 }),
        },
      },
    );

    const instanceTypeSelect = await screen.findByRole('button', {
      name: 'Instance type',
    });
    expect(instanceTypeSelect).toBeDisabled();
  });

  it('disables incompatible disk images after the effective instance type is amd64', async () => {
    const instanceTypes = [
      create(BareMetalInstanceTypeSchema, {
        id: 'type-amd64',
        metadata: { name: 'bm-amd64' },
        spec: { hardware: { cpu: { architecture: 'amd64' } } },
      }),
    ];
    const values = {
      ...createEmptyBareMetalInstanceValues(),
      instanceTypeArchitecture: 'amd64',
      spec: {
        ...createEmptyBareMetalInstanceValues().spec,
        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
        instanceType: provisioningFieldValue('bm-amd64', false),
      },
    };

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, gcTime: 0 } },
    });
    seedBareMetalInstanceTypes(queryClient, instanceTypes);

    const { user } = renderWithProviders(
      <Formik initialValues={values} onSubmit={() => undefined}>
        {({ values: formValues }) => (
          <>
            <BareMetalConfigurationStep />
            <output aria-label="type-architecture">{formValues.instanceTypeArchitecture}</output>
            <output aria-label="selected-disk-image">
              {JSON.stringify(formValues.spec.diskImage.value)}
            </output>
          </>
        )}
      </Formik>,
      {
        apiFixtures: {
          diskImages: [...diskImages, ...architectureDiskImages],
          publicBaremetalInstanceTypes: instanceTypes,
        },
        queryClient,
      },
    );

    await waitFor(() => expect(screen.getByLabelText('type-architecture')).toHaveTextContent('amd64'));
    await user.click(await screen.findByRole('button', { name: 'Select the image reference' }));

    const incompatible = await screen.findByRole('option', { name: 'rhcos-4-22-arm64' });
    await user.click(incompatible);
    expect(screen.getByLabelText('selected-disk-image')).toHaveTextContent(
      '{"id":"","name":""}',
    );

    await user.keyboard('{Escape}');
    await user.click(screen.getByRole('button', { name: 'Select the image reference' }));
    await user.click(await screen.findByRole('option', { name: 'rhcos-4-22-amd64' }));
    await waitFor(() =>
      expect(screen.getByLabelText('selected-disk-image')).toHaveTextContent('rhcos-4-22-amd64'),
    );
  });
});
