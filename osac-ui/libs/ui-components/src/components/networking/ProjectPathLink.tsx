import { Link } from 'react-router-dom';

import type { Project } from '@osac/types';
import { projectDetailsPath, projectPathKey } from '@osac/ui-components/api/v1/projects';

import { useTranslation } from '../../hooks/useTranslation';

interface ProjectPathLinkProps {
  projectPath?: string;
  tenant?: string;
  projectsByPath: Map<string, Project>;
}

/**
 * Renders a resource's project path as a link to that project's details page.
 * It falls back to plain text when the owning tenant is unknown or the project
 * is not in the visible list, so it never links to another tenant's project.
 */
const ProjectPathLink = ({ projectPath, tenant, projectsByPath }: ProjectPathLinkProps) => {
  const { t } = useTranslation();

  if (projectPath === undefined) {
    return <>—</>;
  }

  const label = projectPath === '' ? t('Root') : projectPath;
  const project =
    tenant === undefined ? undefined : projectsByPath.get(projectPathKey(tenant, projectPath));

  return project ? <Link to={projectDetailsPath(project.id)}>{label}</Link> : <>{label}</>;
};

export default ProjectPathLink;
