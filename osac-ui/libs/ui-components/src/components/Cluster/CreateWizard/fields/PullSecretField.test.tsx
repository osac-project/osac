import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { SecretSchema, SecretType } from '@osac/types';

import PullSecretField from './PullSecretField';
import { renderWithProviders } from '../../../../test-utils/TestProviders';

const secrets = [
  create(SecretSchema, {
    id: 'tenant-pull-secret',
    metadata: { name: 'tenant-pull-secret', project: 'project-a', tenant: 'tenant-a' },
    type: SecretType.PULL_SECRET,
  }),
  create(SecretSchema, {
    id: 'shared-pull-secret',
    metadata: { name: 'shared-pull-secret', project: 'project-a', tenant: 'shared' },
    type: SecretType.PULL_SECRET,
  }),
];

describe('PullSecretField', () => {
  it('keeps shared-tenant secrets out of the selectable options', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={{ pullSecret: '' }} onSubmit={() => undefined}>
        <PullSecretField name="pullSecret" project="project-a" />
      </Formik>,
      { apiFixtures: { secrets } },
    );

    await user.click(await screen.findByLabelText('Pull secret secret'));

    expect(await screen.findByRole('option', { name: 'tenant-pull-secret' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'shared-pull-secret' })).not.toBeInTheDocument();
  });
});
