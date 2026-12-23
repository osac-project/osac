import type { TFunction } from 'i18next';
import { coerce, gt, lt } from 'semver';

import type { AddOnOperator, AddOnOperatorLocalReference } from '@osac/types';

export interface OperatorReferenceValue {
  id: string;
  name: string;
  project: string;
  tenant: string;
}

export const operatorDisplayName = (operator: AddOnOperator): string =>
  operator.title || operator.metadata?.name || operator.id;

export const operatorReference = (operator: AddOnOperator): OperatorReferenceValue => ({
  id: operator.id,
  name: operator.metadata?.name || '',
  project: operator.metadata?.project || '',
  tenant: operator.metadata?.tenant || '',
});

const sameScope = (left: AddOnOperator, right: AddOnOperator): boolean =>
  left.metadata?.tenant === right.metadata?.tenant &&
  left.metadata?.project === right.metadata?.project;

export const resolveOperatorReference = (
  operators: AddOnOperator[],
  reference: OperatorReferenceValue,
): AddOnOperator | undefined => {
  if (reference.id) {
    return operators.find((operator) => operator.id === reference.id);
  }
  const matches = operators.filter(
    (operator) =>
      operator.metadata?.name === reference.name &&
      (!reference.tenant || operator.metadata?.tenant === reference.tenant) &&
      (!reference.project || operator.metadata?.project === reference.project),
  );
  return matches.length === 1 ? matches[0] : undefined;
};

export const resolveOperatorDependency = (
  operators: AddOnOperator[],
  owner: AddOnOperator,
  reference: AddOnOperatorLocalReference,
): AddOnOperator | undefined => {
  if (reference.id) {
    return operators.find((operator) => operator.id === reference.id);
  }
  const matches = operators.filter(
    (operator) => sameScope(owner, operator) && reference.name === operator.metadata?.name,
  );
  return matches.length === 1 ? matches[0] : undefined;
};

const dependencyClosure = (
  operators: AddOnOperator[],
  operator: AddOnOperator,
): AddOnOperator[] => {
  const included = new Map<string, AddOnOperator>();
  const visit = (current: AddOnOperator) => {
    if (included.has(current.id)) {
      return;
    }
    included.set(current.id, current);
    current.dependencies.forEach((reference) => {
      const dependency = resolveOperatorDependency(operators, current, reference);
      if (dependency) {
        visit(dependency);
      }
    });
  };
  visit(operator);
  return [...included.values()];
};

export const requiredDependencyIds = (
  operators: AddOnOperator[],
  selectedIds: string[],
): Set<string> => {
  const required = new Set<string>();
  selectedIds.forEach((id) => {
    const operator = operators.find((candidate) => candidate.id === id);
    if (operator) {
      dependencyClosure(operators, operator).forEach((dependency) => {
        if (dependency.id !== id) {
          required.add(dependency.id);
        }
      });
    }
  });
  return required;
};

export const selectedReferencesWithDependencies = (
  operators: AddOnOperator[],
  selected: OperatorReferenceValue[],
  requiredIds: Set<string>,
): OperatorReferenceValue[] => {
  const selectedIds = new Set(
    selected.map(
      (reference) => reference.id || resolveOperatorReference(operators, reference)?.id || '',
    ),
  );
  return [
    ...selected,
    ...operators
      .filter((operator) => requiredIds.has(operator.id) && !selectedIds.has(operator.id))
      .map(operatorReference),
  ];
};

const incompatibleVersion = (operator: AddOnOperator, version?: string): boolean => {
  const selected = version && coerce(version, { includePrerelease: true });
  if (!selected) {
    return false;
  }
  const minimum =
    operator.minOcpVersion && coerce(operator.minOcpVersion, { includePrerelease: true });
  const maximum =
    operator.maxOcpVersion && coerce(operator.maxOcpVersion, { includePrerelease: true });
  return Boolean((minimum && lt(selected, minimum)) || (maximum && gt(selected, maximum)));
};

export const operatorVersionWarning = (
  operator: AddOnOperator,
  version: string | undefined,
  t: TFunction,
): string | undefined =>
  incompatibleVersion(operator, version)
    ? t('{{name}} is incompatible with OpenShift {{version}}', {
        name: operatorDisplayName(operator),
        version,
      })
    : undefined;

const excludes = (operator: AddOnOperator, other: AddOnOperator): boolean =>
  operator.exclusions.some(
    (reference) =>
      (reference.id && reference.id === other.id) ||
      (!reference.id && sameScope(operator, other) && reference.name === other.metadata?.name),
  );

export const operatorDisabledReason = (
  operators: AddOnOperator[],
  selectedIds: string[],
  id: string,
  version: string | undefined,
  t: TFunction,
): string | undefined => {
  const operator = operators.find((candidate) => candidate.id === id);
  if (!operator) {
    return t('Operator metadata is unavailable');
  }
  if (selectedIds.includes(id)) {
    if (
      requiredDependencyIds(
        operators,
        selectedIds.filter((selected) => selected !== id),
      ).has(id)
    ) {
      return t('Required by another selected operator');
    }
    return undefined;
  }

  const closure = dependencyClosure(operators, operator);
  for (const candidate of closure) {
    const unavailable = candidate.dependencies.find(
      (reference) => !resolveOperatorDependency(operators, candidate, reference),
    );
    if (unavailable) {
      return t('Required operator {{name}} is unavailable', {
        name: unavailable.name || unavailable.id,
      });
    }
    const versionWarning = operatorVersionWarning(candidate, version, t);
    if (versionWarning) {
      return versionWarning;
    }
    const internalConflict = closure.find(
      (other) =>
        other.id !== candidate.id && (excludes(candidate, other) || excludes(other, candidate)),
    );
    if (internalConflict) {
      return t('{{name}} cannot be used with {{other}}', {
        name: operatorDisplayName(candidate),
        other: operatorDisplayName(internalConflict),
      });
    }
    const conflict = operators.find(
      (selected) =>
        selectedIds.includes(selected.id) &&
        (excludes(candidate, selected) || excludes(selected, candidate)),
    );
    if (conflict) {
      return t('{{name}} cannot be used with {{other}}', {
        name: operatorDisplayName(candidate),
        other: operatorDisplayName(conflict),
      });
    }
  }
  return undefined;
};

export const toggleOperatorSelection = (
  operators: AddOnOperator[],
  selected: OperatorReferenceValue[],
  id: string,
): OperatorReferenceValue[] => {
  if (!id) {
    return selected;
  }
  const selectedIds = selected.map(
    (reference) => reference.id || resolveOperatorReference(operators, reference)?.id || '',
  );
  if (selectedIds.includes(id)) {
    if (requiredDependencyIds(operators, selectedIds).has(id)) {
      return selected;
    }
    return selected.filter((_, index) => selectedIds[index] !== id);
  }
  const operator = operators.find((candidate) => candidate.id === id);
  if (!operator) {
    return selected;
  }
  const next = [...selected];
  dependencyClosure(operators, operator).forEach((candidate) => {
    if (!selectedIds.includes(candidate.id)) {
      next.push(operatorReference(candidate));
    }
  });
  return next;
};
