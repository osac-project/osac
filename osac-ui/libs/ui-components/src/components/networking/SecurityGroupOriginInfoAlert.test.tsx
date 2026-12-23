import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import SecurityGroupOriginInfoAlert from './SecurityGroupOriginInfoAlert';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => {
  const actual = await importOriginal<typeof resourceApi>();
  return {
    ...actual,
    useGetResource: vi.fn(),
  };
});

const mockClusterResult = (
  name: string | undefined,
  isLoading = false,
): ReturnType<typeof resourceApi.useGetResource> =>
  ({
    data: name ? { object: { id: 'cluster-1', metadata: { name } } } : undefined,
    isLoading,
    error: null,
  }) as unknown as ReturnType<typeof resourceApi.useGetResource>;

const renderAlert = (props: React.ComponentProps<typeof SecurityGroupOriginInfoAlert>) =>
  render(
    <MemoryRouter initialEntries={['/networking/security-groups/sg-1']}>
      <Routes>
        <Route path="/clusters/:id" element={<div>cluster-page</div>} />
        <Route path="*" element={<SecurityGroupOriginInfoAlert {...props} />} />
      </Routes>
    </MemoryRouter>,
  );

describe('SecurityGroupOriginInfoAlert', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('explains a system-managed group under a Default security group title', () => {
    renderAlert({ origin: 'default' });

    expect(screen.getByText('Default security group')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This security group is managed by the system as a tenant default. You can edit its rules, but it cannot be deleted.',
      ),
    ).toBeInTheDocument();
  });

  it('explains an auto-created group under an Automatically created title', () => {
    renderAlert({ origin: 'auto' });

    expect(screen.getByText('Automatically created')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
      ),
    ).toBeInTheDocument();
  });

  it('links to the owning cluster by name', () => {
    vi.mocked(resourceApi.useGetResource).mockReturnValue(mockClusterResult('my-cluster'));

    renderAlert({
      origin: 'auto',
      labels: {
        'osac.openshift.io/auto-created-for': 'cluster-1',
        'osac.openshift.io/auto-created-kind': 'cluster',
      },
    });

    expect(screen.queryByText(/\{\{kind\}\}/)).not.toBeInTheDocument();
    const link = screen.getByRole('link', { name: 'my-cluster' });
    expect(link).toHaveAttribute('href', '/clusters/cluster-1');
    expect(screen.getByText('Automatically created').closest('.pf-v6-c-alert')).toHaveTextContent(
      'Created automatically for cluster my-cluster. This security group is deleted together with the cluster, and its rules cannot be edited.',
    );
  });

  it('falls back to the owner ID while the cluster name is unavailable', () => {
    vi.mocked(resourceApi.useGetResource).mockReturnValue(mockClusterResult(undefined, true));

    renderAlert({
      origin: 'auto',
      labels: {
        'osac.openshift.io/auto-created-for': 'cluster-1',
        'osac.openshift.io/auto-created-kind': 'cluster',
      },
    });

    expect(screen.getByRole('link', { name: 'cluster-1' })).toHaveAttribute(
      'href',
      '/clusters/cluster-1',
    );
  });

  it('uses the generic sentence when the auto owner kind is not a cluster', () => {
    vi.mocked(resourceApi.useGetResource).mockReturnValue(mockClusterResult('my-cluster'));

    renderAlert({
      origin: 'auto',
      labels: {
        'osac.openshift.io/auto-created-for': 'vm-1',
        'osac.openshift.io/auto-created-kind': 'compute_instance',
      },
    });

    expect(
      screen.getByText(
        'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
  });

  it('renders nothing for an ordinary group', () => {
    const { container } = render(<SecurityGroupOriginInfoAlert origin={undefined} />);

    expect(container).toBeEmptyDOMElement();
  });
});
