import { Alert, Button, Spinner } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import {
  operatorDisplayName,
  requiredDependencyIds,
  resolveOperatorReference,
  selectedReferencesWithDependencies,
} from '../../AddOnOperator/operatorSelection';
import type { OperatorReferenceValue } from '../../AddOnOperator/operatorSelection';
import { useOperatorSelectionMetadata } from '../../AddOnOperator/useOperatorSelectionMetadata';

interface Props {
  references: OperatorReferenceValue[];
}

const ClusterOperatorSummary = ({ references }: Props) => {
  const { t } = useTranslation();
  const { operators, isLoading, error, refetch } = useOperatorSelectionMetadata(
    [],
    references,
    references.length > 0,
  );
  const ids = references.map(
    (reference) => reference.id || resolveOperatorReference(operators, reference)?.id || '',
  );
  const requiredIds = requiredDependencyIds(operators, ids);
  const selected = selectedReferencesWithDependencies(operators, references, requiredIds);

  if (!selected.length) {
    return <span>{t('No operators selected')}</span>;
  }

  return (
    <>
      <span>
        {selected
          .map((reference) => {
            const operator = resolveOperatorReference(operators, reference);
            return operator ? operatorDisplayName(operator) : reference.name || reference.id;
          })
          .join(', ')}
      </span>
      {references.length > 0 && isLoading && !error ? (
        <Spinner size="sm" aria-label={t('Loading operator details…')} />
      ) : null}
      {error ? (
        <Alert variant="warning" isInline title={t('Could not load operator details')}>
          {getErrorMessage(error)}{' '}
          <Button variant="link" isInline onClick={() => void refetch()}>
            {t('Retry')}
          </Button>
        </Alert>
      ) : null}
    </>
  );
};

export default ClusterOperatorSummary;
