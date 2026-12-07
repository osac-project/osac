import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type CatalogPricingInput, CatalogPricingInputSchema } from '@osac/types/private';

import CatalogPricingInputsTable from './CatalogPricingInputsTable';
import { renderWithProviders } from '../../test-utils/TestProviders';

const makeInput = (init: MessageInitShape<typeof CatalogPricingInputSchema>): CatalogPricingInput =>
  create(CatalogPricingInputSchema, init);

describe('CatalogPricingInputsTable', () => {
  it('shows input values and links catalog items for both supported services', () => {
    renderWithProviders(
      <CatalogPricingInputsTable
        inputs={[
          makeInput({
            service: 'compute_instance',
            dimension: 'instance_type',
            value: 'm6i.large',
            catalogItems: [
              { id: 'vm-small', name: 'small-vm', title: 'Small VM', published: true },
            ],
          }),
          makeInput({
            service: 'cluster',
            dimension: 'node_count',
            value: '3',
            catalogItems: [{ id: 'cluster-basic', name: 'basic', title: 'Basic cluster' }],
          }),
        ]}
      />,
    );

    expect(screen.getByRole('grid', { name: 'Catalog pricing inputs' })).toBeInTheDocument();
    expect(screen.getByText('compute_instance')).toBeInTheDocument();
    expect(screen.getByText('instance_type')).toBeInTheDocument();
    expect(screen.getByText('m6i.large')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Small VM' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-small',
    );
    expect(screen.getByText('cluster')).toBeInTheDocument();
    expect(screen.getByText('node_count')).toBeInTheDocument();
    expect(screen.getByText('3')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Basic cluster' })).toHaveAttribute(
      'href',
      '/catalog/clusters/cluster-basic',
    );
  });

  it('labels open-ended inputs and keeps all catalog items visible', () => {
    renderWithProviders(
      <CatalogPricingInputsTable
        inputs={[
          makeInput({
            service: 'compute_instance',
            dimension: 'region',
            acceptsAnyValue: true,
            catalogItems: [
              { id: 'vm-1', name: 'one', title: 'VM one' },
              { id: 'vm-2', name: 'two', title: 'VM two' },
            ],
          }),
        ]}
      />,
    );

    expect(screen.getByText('Any value')).toBeInTheDocument();
    expect(screen.queryByText('Accepts any value')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'VM one' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'VM two' })).toBeInTheDocument();
    expect(
      within(screen.getByRole('row', { name: /compute_instance/ })).getAllByRole('link'),
    ).toHaveLength(2);
  });

  it('shows a read-only empty state when the inventory has no rows', () => {
    renderWithProviders(<CatalogPricingInputsTable inputs={[]} />);

    expect(screen.getByText('No catalog pricing inputs found')).toBeInTheDocument();
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});
