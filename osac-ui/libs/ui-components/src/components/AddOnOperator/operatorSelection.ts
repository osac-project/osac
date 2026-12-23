import type { TFunction } from 'i18next';
import { coerce, gt, lt } from 'semver';

import type { AddOnOperator } from '@osac/types';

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
    return undefined;
  }

  const versionWarning = operatorVersionWarning(operator, version, t);
  if (versionWarning) {
    return versionWarning;
  }
  const conflict = operators.find(
    (selected) =>
      selectedIds.includes(selected.id) &&
      (excludes(operator, selected) || excludes(selected, operator)),
  );
  if (conflict) {
    return t('{{name}} cannot be used with {{other}}', {
      name: operatorDisplayName(operator),
      other: operatorDisplayName(conflict),
    });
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
    return selected.filter((_, index) => selectedIds[index] !== id);
  }
  const operator = operators.find((candidate) => candidate.id === id);
  if (!operator) {
    return selected;
  }
  return [...selected, operatorReference(operator)];
};
