import { FC } from 'react';
import { Toolbar, ToolbarProps } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import './ListPageToolbar.css';

const ListPageToolbar: FC<Omit<ToolbarProps, 'ref'>> = ({
  clearAllFilters,
  clearFiltersButtonText,
  numberOfFiltersText,
  collapseListedFiltersBreakpoint = 'md',
  className,
  children,
  ...props
}) => {
  const { t } = useTranslation();

  return (
    <Toolbar
      className={`list-page-toolbar${className ? ` ${className}` : ''}`}
      numberOfFiltersText={
        numberOfFiltersText ?? ((count) => t('{{count}} applied filter', { count }))
      }
      collapseListedFiltersBreakpoint={collapseListedFiltersBreakpoint}
      clearAllFilters={clearAllFilters}
      clearFiltersButtonText={clearFiltersButtonText ?? t('Clear all filters')}
      {...props}
    >
      {children}
    </Toolbar>
  );
};

export default ListPageToolbar;
