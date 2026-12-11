import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { type Project } from '@osac/types';

import ProjectFilter from './ProjectFilter';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.mock('@osac/ui-components/hooks/use-session', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@osac/ui-components/hooks/use-session')>()),
  useSession: vi.fn(),
}));

const { useSession } = await import('@osac/ui-components/hooks/use-session');

const makeProject = (id: string, name: string, parent = ''): Project =>
  ({
    id,
    metadata: { name, project: parent },
    spec: { title: name },
  }) as Project;

const projects = [
  makeProject('project-root', ''),
  makeProject('project-foo', 'foo'),
  makeProject('project-foo-bar', 'foo.bar', 'foo'),
];

describe('ProjectFilter', () => {
  const setProjects = vi.fn();

  const mockSessionProjects = (selectedProjects: string[]) => {
    vi.mocked(useSession).mockReturnValue({
      projects: selectedProjects,
      setProjects,
      role: 'tenant-admin',
      tenantId: 'tenant-1',
    } as unknown as ReturnType<typeof useSession>);
  };

  beforeEach(() => {
    vi.clearAllMocks();
    mockSessionProjects([]);
  });

  it('renders projects as an indented list and stores the full path when selected', async () => {
    const { user } = renderWithProviders(<ProjectFilter />, { apiFixtures: { projects } });

    await user.click(await screen.findByRole('button', { name: /All projects/ }));

    expect(screen.queryByRole('tree')).not.toBeInTheDocument();
    expect(
      screen.getByRole('listbox').querySelector('.osac-project-select__list'),
    ).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'Root' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'foo' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'bar' })).toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: 'bar' }));

    expect(setProjects).toHaveBeenCalledWith(['foo.bar']);
  });

  it('lists each project path once when several tenants have it', async () => {
    const withTenant = (project: Project, tenant: string): Project =>
      ({
        ...project,
        id: `${project.id}-${tenant}`,
        metadata: { ...project.metadata, tenant },
      }) as Project;
    const { user } = renderWithProviders(<ProjectFilter />, {
      apiFixtures: {
        projects: [
          ...projects.map((project) => withTenant(project, 'tenant-1')),
          ...projects.map((project) => withTenant(project, 'tenant-2')),
        ],
      },
    });

    await user.click(await screen.findByRole('button', { name: /All projects/ }));

    expect(screen.getAllByRole('option', { name: 'Root' })).toHaveLength(1);
    expect(screen.getAllByRole('option', { name: 'foo' })).toHaveLength(1);
    expect(screen.getAllByRole('option', { name: 'bar' })).toHaveLength(1);

    await user.click(screen.getByRole('option', { name: 'Root' }));

    expect(setProjects).toHaveBeenCalledWith(['']);
  });

  it('keeps the menu open while adding and removing selected projects', async () => {
    mockSessionProjects(['foo']);
    const { user, rerender } = renderWithProviders(<ProjectFilter />, {
      apiFixtures: { projects },
    });

    await user.click(await screen.findByRole('button', { name: /Project:\s*foo/ }));
    await user.click(screen.getByRole('option', { name: 'bar' }));

    expect(setProjects).toHaveBeenLastCalledWith(['foo', 'foo.bar']);
    expect(screen.getByRole('listbox')).toBeInTheDocument();

    mockSessionProjects(['foo', 'foo.bar']);
    rerender(<ProjectFilter />);
    await user.click(screen.getByRole('option', { name: 'foo' }));

    expect(setProjects).toHaveBeenLastCalledWith(['foo.bar']);
    expect(screen.getByRole('listbox')).toBeInTheDocument();
  });

  it('supports a controlled single-project selection without the root', async () => {
    const onChange = vi.fn();
    const { user } = renderWithProviders(
      <ProjectFilter
        mode="single"
        selected={['foo.bar']}
        onChange={onChange}
        syncUrl={false}
        includeRoot={false}
      />,
      { apiFixtures: { projects } },
    );

    await user.click(await screen.findByRole('button', { name: /Project:\s*bar/ }));

    expect(screen.queryByRole('option', { name: 'Root' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('option', { name: 'foo' }));

    expect(onChange).toHaveBeenCalledWith(['foo']);
  });

  it('distinguishes selecting Root from clearing the filter with All projects', async () => {
    const { user } = renderWithProviders(<ProjectFilter />, { apiFixtures: { projects } });

    await user.click(await screen.findByRole('button', { name: /All projects/ }));
    await user.click(screen.getByRole('option', { name: 'Root' }));

    expect(setProjects).toHaveBeenLastCalledWith(['']);
    expect(screen.getByRole('listbox')).toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: 'All projects' }));

    expect(setProjects).toHaveBeenLastCalledWith([]);
    await waitFor(() => {
      expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
    });
  });
});
