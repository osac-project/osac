import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';

import { type Project, Projects } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import { serializePageFilter } from '@osac/ui-components/hooks/use-page-filter';
import { PAGE_PARAM } from '@osac/ui-components/hooks/use-pagination-params';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ProjectSelect from '../Project/ProjectSelect';

interface ProjectFilterProps {
  /** A single-selection filter for a page that acts on one project. */
  mode?: 'single' | 'multiple';
  selected?: string[];
  onChange?: (projects: string[]) => void;
  /** Keep the selection local instead of mirroring it into the URL. */
  syncUrl?: boolean;
  /** A project-scoped page cannot act on the tenant root. */
  includeRoot?: boolean;
}

const ProjectFilter = ({
  mode = 'multiple',
  selected: selectedProp,
  onChange,
  syncUrl = mode === 'multiple',
  includeRoot = true,
}: ProjectFilterProps = {}) => {
  const { t } = useTranslation();
  const session = useSession();
  const selected = selectedProp ?? session.projects;
  const setSelected = onChange ?? session.setProjects;
  const { data, isLoading, error } = useListAllResources(
    Projects,
    cel<Project>((builder) => builder.field('metadata.tenant').notEquals('shared')),
  );
  const [searchParams, setSearchParams] = useSearchParams();
  // The filter selects by project path, so a provider admin, who sees every tenant's projects,
  // gets one option per path: one Root, not one per tenant.
  const projectOptions = useMemo(
    () =>
      [
        ...new Map(
          (data?.items ?? []).map((project) => [project.metadata?.name ?? '', project]),
        ).values(),
      ].filter((project) => includeRoot || (project.metadata?.name ?? '') !== ''),
    [data, includeRoot],
  );

  useEffect(() => {
    if (!syncUrl || selected === undefined) {
      return;
    }

    const serialized = serializePageFilter(selected);
    const current = searchParams.get(PROJECT_FILTER_PARAM);
    if (serialized === current || (!serialized && !current)) {
      return;
    }

    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (!serialized) {
          next.delete(PROJECT_FILTER_PARAM);
        } else {
          next.set(PROJECT_FILTER_PARAM, serialized);
        }
        // Persist session selection into a link with no project param without
        // dropping URL-backed pagination; reset page only on user-driven changes.
        if (current) {
          next.delete(PAGE_PARAM);
        }
        return next;
      },
      { replace: true },
    );
  }, [searchParams, setSearchParams, selected, syncUrl]);

  const selectedProjects: Project[] = [];

  selected.forEach((p) => {
    const project = projectOptions.find((d) => d.metadata?.name === p);
    if (project) {
      selectedProjects.push(project);
    }
  });

  const hasAllProjects = selected.length === selectedProjects.length;

  useEffect(() => {
    if (onChange || !syncUrl || isLoading || hasAllProjects) {
      return;
    }
    setSelected(selectedProjects.map((p) => p.metadata?.name || ''));
    // trigger based on hasAllProjects + isLoading only
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasAllProjects, isLoading]);

  return (
    <ProjectSelect
      mode={mode}
      projects={projectOptions}
      selected={selected}
      onChange={setSelected}
      isLoading={isLoading}
      error={error}
      fieldId="metadata.project"
      togglePrefix={mode === 'single' ? t('Project') : undefined}
    />
  );
};

export default ProjectFilter;
