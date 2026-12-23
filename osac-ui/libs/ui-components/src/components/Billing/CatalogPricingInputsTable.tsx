import { useState } from 'react';
import { Link } from 'react-router-dom';
import {
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarGroup,
} from '@patternfly/react-core';
import { ExpandableRowContent, Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { CatalogPricingInput } from '@osac/types/private';

import { catalogItemPath, groupCatalogPricingInputsByItem } from './catalogPricingInputLookup';
import { useTranslation } from '../../hooks/useTranslation';
import ListPageToolbar from '../Page/ListPageToolbar';
import SingleSelectFilter from '../Primitives/SingleSelectFilter';

interface CatalogPricingInputsTableProps {
  inputs: readonly CatalogPricingInput[];
}

const CatalogPricingInputsTable = ({ inputs }: CatalogPricingInputsTableProps) => {
  const { t } = useTranslation();
  const [selectedItemKey, setSelectedItemKey] = useState<string>();
  const [expandedGroups, setExpandedGroups] = useState<Set<string>>(() => new Set());

  const groups = groupCatalogPricingInputsByItem(inputs);

  if (groups.length === 0) {
    return (
      <EmptyState titleText={t('No catalog pricing inputs found')} headingLevel="h2">
        <EmptyStateBody>
          {t('No catalog items currently use or offer billable values.')}
        </EmptyStateBody>
      </EmptyState>
    );
  }

  const itemOptions = groups.flatMap((group) =>
    group.catalogItem
      ? [
          {
            value: group.key,
            label: t('{{name}} ({{service}})', {
              name: group.catalogItem.title || group.catalogItem.name,
              service: group.service,
            }),
          },
        ]
      : [],
  );
  const selected = itemOptions.some((option) => option.value === selectedItemKey)
    ? selectedItemKey
    : undefined;
  const visibleGroups = selected ? groups.filter((group) => group.key === selected) : groups;

  const toggleGroup = (key: string) => {
    setExpandedGroups((previous) => {
      const next = new Set(previous);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
      }
      return next;
    });
  };

  return (
    <Stack hasGutter>
      {itemOptions.length > 0 && (
        <StackItem>
          <ListPageToolbar clearAllFilters={() => setSelectedItemKey(undefined)}>
            <ToolbarContent>
              <ToolbarGroup>
                <SingleSelectFilter
                  label={t('Catalog item')}
                  options={itemOptions}
                  selected={selected}
                  onSelect={setSelectedItemKey}
                  onClear={() => setSelectedItemKey(undefined)}
                />
              </ToolbarGroup>
            </ToolbarContent>
          </ListPageToolbar>
        </StackItem>
      )}
      <StackItem>
        <Table aria-label={t('Catalog pricing inputs')} variant="compact" isExpandable>
          <Thead>
            <Tr>
              <Th screenReaderText={t('Expand catalog item')} />
              <Th>{t('Catalog item')}</Th>
              <Th>{t('Service')}</Th>
              <Th>{t('Dimensions')}</Th>
            </Tr>
          </Thead>
          {visibleGroups.map((group, rowIndex) => {
            const isExpanded = expandedGroups.has(group.key);
            const itemName =
              group.catalogItem?.title || group.catalogItem?.name || t('No catalog items');
            const path = group.catalogItem
              ? catalogItemPath(group.service, group.catalogItem.id)
              : undefined;

            return (
              <Tbody key={group.key} isExpanded={isExpanded}>
                <Tr isControlRow>
                  <Td
                    expand={{
                      rowIndex,
                      isExpanded,
                      onToggle: () => toggleGroup(group.key),
                      expandId: `catalog-pricing-input-toggle-${rowIndex}`,
                    }}
                  />
                  <Td dataLabel={t('Catalog item')}>
                    {path ? <Link to={path}>{itemName}</Link> : itemName}
                  </Td>
                  <Td dataLabel={t('Service')}>{group.service}</Td>
                  <Td dataLabel={t('Dimensions')}>{group.dimensions.length}</Td>
                </Tr>
                <Tr isExpanded={isExpanded} id={`catalog-pricing-input-content-${rowIndex}`}>
                  <Td colSpan={4}>
                    <ExpandableRowContent>
                      {isExpanded && (
                        <Table
                          aria-label={t('Catalog item dimensions and values')}
                          variant="compact"
                        >
                          <Thead>
                            <Tr>
                              <Th>{t('Dimension')}</Th>
                              <Th>{t('Values')}</Th>
                            </Tr>
                          </Thead>
                          <Tbody>
                            {group.dimensions.map(({ dimension, values }) => (
                              <Tr key={dimension}>
                                <Td dataLabel={t('Dimension')}>{dimension}</Td>
                                <Td dataLabel={t('Values')}>
                                  {values
                                    .map(
                                      (input) =>
                                        input.value ||
                                        (input.acceptsAnyValue ? t('Any value') : '—'),
                                    )
                                    .join(', ')}
                                </Td>
                              </Tr>
                            ))}
                          </Tbody>
                        </Table>
                      )}
                    </ExpandableRowContent>
                  </Td>
                </Tr>
              </Tbody>
            );
          })}
        </Table>
      </StackItem>
    </Stack>
  );
};

export default CatalogPricingInputsTable;
