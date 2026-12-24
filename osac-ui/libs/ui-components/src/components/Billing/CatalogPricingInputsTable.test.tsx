import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type CatalogPricingInput, CatalogPricingInputSchema } from '@osac/types/private';

import CatalogPricingInputsTable from './CatalogPricingInputsTable';
import { renderWithProviders } from '../../test-utils/TestProviders';

const makeInput = (init: MessageInitShape<typeof CatalogPricingInputSchema>): CatalogPricingInput =>
  create(CatalogPricingInputSchema, init);

const vmSmall = { id: 'vm-small', name: 'small-vm', title: 'Small VM' };
const vmLarge = { id: 'vm-large', name: 'large-vm', title: 'Large VM' };
const clusterBasic = { id: 'cluster-basic', name: 'basic', title: 'Basic cluster' };

const inputs = [
  makeInput({
    service: 'compute_instance',
    dimension: 'instance_type',
    value: 'm6i.large',
    catalogItems: [vmSmall, vmLarge],
  }),
  makeInput({
    service: 'compute_instance',
    dimension: 'instance_type',
    value: 'c7i.large',
    catalogItems: [vmSmall],
  }),
  makeInput({
    service: 'cluster',
    dimension: 'node_count',
    value: '3',
    catalogItems: [clusterBasic],
  }),
];

describe('CatalogPricingInputsTable', () => {
  it('groups input values under each catalog item and keeps service visible', async () => {
    const { user } = renderWithProviders(<CatalogPricingInputsTable inputs={inputs} />);

    expect(screen.getByRole('grid', { name: 'Catalog pricing inputs' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Small VM' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-small',
    );
    expect(screen.getByRole('link', { name: 'Large VM' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-large',
    );
    expect(screen.getByRole('link', { name: 'Basic cluster' })).toHaveAttribute(
      'href',
      '/catalog/clusters/cluster-basic',
    );
    expect(
      within(screen.getByRole('row', { name: /Small VM/ })).getByText('compute_instance'),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole('row', { name: /Basic cluster/ })).getByText('cluster'),
    ).toBeInTheDocument();

    await user.click(within(screen.getByRole('row', { name: /Small VM/ })).getByRole('button'));

    const dimensionsTable = screen.getByRole('grid', {
      name: 'Catalog item dimensions and values',
    });
    const instanceTypeRow = within(dimensionsTable).getByRole('row', { name: /instance_type/ });
    expect(instanceTypeRow).toHaveTextContent('m6i.large, c7i.large');
  });

  it('filters groups by catalog item and offers distinct items in the select', async () => {
    const { user } = renderWithProviders(<CatalogPricingInputsTable inputs={inputs} />);

    await user.click(screen.getByRole('button', { name: 'Catalog item' }));
    expect(screen.getAllByRole('option')).toHaveLength(3);
    await user.click(screen.getByRole('option', { name: 'Basic cluster (cluster)' }));

    expect(screen.getByRole('link', { name: 'Basic cluster' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Small VM' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Large VM' })).not.toBeInTheDocument();
    expect(screen.getByRole('row', { name: /Basic cluster/ })).toHaveTextContent('cluster');
  });

  it('labels open-ended inputs and preserves the empty-value fallback', async () => {
    const { user } = renderWithProviders(
      <CatalogPricingInputsTable
        inputs={[
          makeInput({
            service: 'compute_instance',
            dimension: 'region',
            acceptsAnyValue: true,
            catalogItems: [vmSmall],
          }),
          makeInput({
            service: 'compute_instance',
            dimension: 'image',
            catalogItems: [vmSmall],
          }),
        ]}
      />,
    );

    await user.click(within(screen.getByRole('row', { name: /Small VM/ })).getByRole('button'));

    const dimensionsTable = screen.getByRole('grid', {
      name: 'Catalog item dimensions and values',
    });
    expect(within(dimensionsTable).getByText('Any value')).toBeInTheDocument();
    expect(within(dimensionsTable).getByText('—')).toBeInTheDocument();
    expect(within(dimensionsTable).queryByText('Accepts any value')).not.toBeInTheDocument();
  });

  it('shows a read-only empty state when the inventory has no rows', () => {
    renderWithProviders(<CatalogPricingInputsTable inputs={[]} />);

    expect(screen.getByText('No catalog pricing inputs found')).toBeInTheDocument();
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});
