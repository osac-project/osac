import { useMemo, useState } from 'react';
import { MenuToggle, Select, SelectList, SelectOption } from '@patternfly/react-core';
import { RhUiFolderOpenFillIcon } from '@patternfly/react-icons/dist/esm/icons/rh-ui-folder-open-fill-icon';

import { type Project } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { type ProjectTreeNode, buildProjectTree, getProjectName } from './utils';

interface FlatProject {
  project: Project;
  level: number;
}

const flattenProjectTree = (nodes: ProjectTreeNode[], level = 0): FlatProject[] =>
  nodes.flatMap(({ project, children }) => [
    { project, level },
    ...flattenProjectTree(children, level + 1),
  ]);

interface ProjectSelectProps {
  projects: Project[];
  isLoading: boolean;
  error: unknown;
  mode: 'single' | 'multiple';
  selected: string[];
  onChange: (projects: string[]) => void;
  fieldId: string;
  label?: string;
  togglePrefix?: string;
  describedBy?: string;
  isDisabled?: boolean;
}

const ProjectToggleLabel = ({
  selectedProjects,
  isLoading,
  togglePrefix,
}: Pick<ProjectSelectProps, 'isLoading' | 'togglePrefix'> & {
  selectedProjects: Project[];
}) => {
  const { t } = useTranslation();

  if (isLoading) {
    return t('Loading projects...');
  }

  const name = selectedProjects[0] ? getProjectName(selectedProjects[0], t) : t('Root');
  return <>{togglePrefix ? `${togglePrefix}: ${name}` : name}</>;
};

const ProjectSelect = ({
  projects,
  isLoading,
  error,
  mode,
  selected,
  fieldId,
  onChange,
  isDisabled,
  describedBy,
  label,
  togglePrefix,
}: ProjectSelectProps) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const flatProjects = useMemo(() => flattenProjectTree(buildProjectTree(projects)), [projects]);
  const selectedProjects = selected
    .map((value) => projects.find((project) => project.metadata?.name === value))
    .filter((project): project is Project => project !== undefined);

  const options = useMemo(() => {
    return flatProjects.map(({ project, level }) => {
      const value = project.metadata?.name || '';
      const projectName = getProjectName(project, t);
      return {
        value,
        label: {
          key: project.id,
          node: (
            <span>
              {'\u00a0'.repeat(level * 4)}
              {projectName}
            </span>
          ),
        },
        chipLabel: projectName,
      };
    });
  }, [flatProjects, t]);

  if (mode === 'multiple') {
    return (
      <MultiSelectFilter
        toggleIcon={<RhUiFolderOpenFillIcon />}
        label={t('Project')}
        isLoading={isLoading}
        errorTitle={t('Failed to fetch projects')}
        error={error}
        options={options}
        selected={selected}
        isDisabled={isDisabled}
        onToggle={(value) => {
          onChange(
            selected.includes(value)
              ? selected.filter((project) => project !== value)
              : [...selected, value],
          );
        }}
        onClear={() => onChange([])}
      />
    );
  }

  return (
    <Select
      maxMenuHeight="25rem"
      id={`${fieldId}-select`}
      isOpen={isOpen}
      selected={selected}
      onSelect={(_, value: string) => {
        if (value === null) {
          onChange([]);
          setIsOpen(false);
          return;
        }
        onChange([value]);
        setIsOpen(false);
      }}
      onOpenChange={setIsOpen}
      toggle={(toggleRef) => (
        <MenuToggle
          ref={toggleRef}
          id={fieldId}
          onClick={() => setIsOpen((open) => !open)}
          isExpanded={isOpen}
          isDisabled={!!isDisabled || isLoading || !!error}
          isFullWidth
          icon={<RhUiFolderOpenFillIcon />}
          aria-describedby={describedBy}
        >
          <ProjectToggleLabel
            isLoading={isLoading}
            selectedProjects={selectedProjects}
            togglePrefix={togglePrefix}
          />
        </MenuToggle>
      )}
      shouldFocusToggleOnSelect
      aria-label={label}
    >
      <SelectList>
        {flatProjects.map(({ project, level }) => {
          const value = project.metadata?.name || '';
          return (
            <SelectOption key={project.id} value={value} isSelected={selected.includes(value)}>
              <span>
                {'\u00a0'.repeat(level * 4)}
                {getProjectName(project, t)}
              </span>
            </SelectOption>
          );
        })}
      </SelectList>
    </Select>
  );
};

export default ProjectSelect;
