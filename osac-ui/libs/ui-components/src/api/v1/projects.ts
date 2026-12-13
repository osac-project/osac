import { useMemo } from 'react';

import { type Project, Projects } from '@osac/types';

import { cel } from '../cel';
import { useListAllResources } from '../use-resource';

export const projectDetailsPath = (projectId: string): string =>
  `/projects/${encodeURIComponent(projectId)}`;

/**
 * Project paths repeat across tenants, so the lookup key includes the tenant to
 * keep a provider admin's project list unambiguous.
 */
export const projectPathKey = (tenant: string | undefined, path: string): string =>
  `${tenant ?? ''}\u0000${path}`;

export interface ProjectReference {
  tenant?: string;
  path?: string;
}

/**
 * Projects are referenced by their full path (`metadata.project` on a resource),
 * but the project details route uses the project id. Only the projects the
 * visible resources reference are loaded, so the join does not grow with the
 * tenant's whole project tree.
 */
export const useProjectsByPath = (references: readonly ProjectReference[]) => {
  const paths = useMemo(
    () => [
      ...new Set(
        references
          .map((reference) => reference.path)
          .filter((path): path is string => path !== undefined),
      ),
    ],
    [references],
  );

  const filter = paths.length
    ? cel<Project>((builder) => builder.field('metadata.name').isIn(paths))
    : undefined;
  const { data } = useListAllResources(Projects, filter, { enabled: paths.length > 0 });

  return useMemo(
    () =>
      new Map(
        (data?.items ?? []).map((project) => [
          projectPathKey(project.metadata?.tenant, project.metadata?.name ?? ''),
          project,
        ]),
      ),
    [data?.items],
  );
};
