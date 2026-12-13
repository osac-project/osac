import { useEffect, useEffectEvent, useState } from 'react';

import { type AddOnOperator, AddOnOperators } from '@osac/types';

import {
  type OperatorReferenceValue,
  resolveOperatorDependency,
  resolveOperatorReference,
} from './operatorSelection';
import { cel } from '../../api/cel';
import { useListResource } from '../../api/use-resource';

const LOOKUP_PAGE_SIZE = 50;
type LookupField = 'id' | 'metadata.name';

const missingReferences = (
  operators: AddOnOperator[],
  visible: AddOnOperator[],
  selected: OperatorReferenceValue[],
  checked: ReadonlySet<string>,
) => {
  const missing = new Map<string, { field: LookupField; value: string }>();
  const visited = new Set<string>();
  const add = (field: LookupField, value: string) => {
    const key = `${field}:${value}`;
    if (!checked.has(key)) {
      missing.set(key, { field, value });
    }
  };
  const visit = (operator: AddOnOperator) => {
    if (visited.has(operator.id)) {
      return;
    }
    visited.add(operator.id);
    for (const dependency of operator.dependencies) {
      const resolved = resolveOperatorDependency(operators, operator, dependency);
      if (dependency.id) {
        if (!resolved) {
          add('id', dependency.id);
        }
      } else if (dependency.name) {
        add('metadata.name', dependency.name);
      }
      if (resolved) {
        visit(resolved);
      }
    }
  };
  visible.forEach(visit);
  for (const reference of selected) {
    const resolved = resolveOperatorReference(operators, reference);
    if (reference.id) {
      if (!resolved) {
        add('id', reference.id);
      }
    } else if (reference.name) {
      add('metadata.name', reference.name);
    }
    if (resolved) {
      visit(resolved);
    }
  }
  return [...missing]
    .sort(([left], [right]) => left.localeCompare(right))
    .slice(0, LOOKUP_PAGE_SIZE)
    .map(([key, reference]) => ({ key, ...reference }));
};

interface LookupCache {
  operators: AddOnOperator[];
  checked: Set<string>;
  partial?: { filter: string; items: AddOnOperator[] };
}

export const useOperatorSelectionMetadata = (
  visible: AddOnOperator[],
  selected: OperatorReferenceValue[],
  enabled: boolean,
) => {
  const [cache, setCache] = useState<LookupCache>(() => ({ operators: [], checked: new Set() }));
  const operators = [
    ...new Map(
      [...cache.operators, ...visible].map((operator) => [operator.id, operator]),
    ).values(),
  ];
  const references = enabled ? missingReferences(operators, visible, selected, cache.checked) : [];
  const ids = references.filter(({ field }) => field === 'id').map(({ value }) => value);
  const names = references
    .filter(({ field }) => field === 'metadata.name')
    .map(({ value }) => value);
  // Local names can occur in several scopes. Selection resolves the references against their scope.
  const filter = references.length
    ? cel<AddOnOperator>((builder) =>
        builder.or(
          ids.length ? builder.field('id').isIn(ids) : undefined,
          names.length ? builder.field('metadata.name').isIn(names) : undefined,
        ),
      )
    : undefined;
  const partial = filter && cache.partial?.filter === filter ? cache.partial : undefined;
  const { data, error, isPlaceholderData, refetch } = useListResource(
    AddOnOperators,
    { filter, limit: LOOKUP_PAGE_SIZE, offset: partial?.items.length ?? 0 },
    { enabled: Boolean(filter) },
  );

  const finishLookup = useEffectEvent((items: AddOnOperator[]) => {
    setCache((previous) => ({
      operators: [
        ...new Map(
          [...previous.operators, ...items].map((operator) => [operator.id, operator]),
        ).values(),
      ],
      checked: new Set([...previous.checked, ...references.map(({ key }) => key)]),
    }));
  });

  useEffect(() => {
    if (!filter || !data || isPlaceholderData || error) {
      return;
    }
    const items = [...(partial?.items ?? []), ...data.items];
    if (items.length < data.total && data.items.length > 0) {
      setCache((previous) => ({ ...previous, partial: { filter, items } }));
      return;
    }
    finishLookup(items);
  }, [data, error, filter, isPlaceholderData, partial]);

  return {
    operators,
    error: filter ? error : undefined,
    isLoading: Boolean(filter) && !error,
    refetch,
  };
};
