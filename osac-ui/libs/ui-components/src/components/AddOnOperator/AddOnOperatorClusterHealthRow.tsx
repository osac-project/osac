import { useId, useState } from 'react';
import { Content } from '@patternfly/react-core';
import { CollapseColumn, ExpandableRowContent, Tbody, Td, Tr } from '@patternfly/react-table';

import { AddOnOperatorInstallState, type Cluster } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import AddOnOperatorInstallStatusLabel from '@osac/ui-components/components/Cluster/AddOnOperatorInstallStatusLabel';
import ResourceNameField from '@osac/ui-components/components/Resource/ResourceNameField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface AddOnOperatorClusterHealthRowProps {
  cluster: Cluster;
  operator: AddOnOperator;
}

const AddOnOperatorClusterHealthRow = ({
  cluster,
  operator,
}: AddOnOperatorClusterHealthRowProps) => {
  const { t } = useTranslation();
  const failureId = useId();
  const [expanded, setExpanded] = useState(false);
  const name = cluster.metadata?.name || cluster.id;
  const operatorName = operator.metadata?.name;
  const references =
    cluster.spec?.addOnOperators?.items.filter((ref) => ref.name === operatorName) ?? [];
  const status =
    operatorName && references.length === 1 && references[0].id === operator.id
      ? cluster.status?.addOnOperators.find((item) => item.name === operatorName)
      : undefined;
  const state = status?.state ?? AddOnOperatorInstallState.UNSPECIFIED;
  const failed = state === AddOnOperatorInstallState.FAILED;
  const catalog = cluster.spec?.catalogItem;

  return (
    <Tbody isExpanded={failed && expanded}>
      <Tr isControlRow={failed} isContentExpanded={failed && expanded}>
        <Td className="pf-v6-c-table__toggle">
          {failed && (
            <CollapseColumn
              aria-label={t('Installation failure for {{cluster}}', { cluster: name })}
              aria-controls={failureId}
              isOpen={expanded}
              onToggle={() => setExpanded((open) => !open)}
            />
          )}
        </Td>
        <Td dataLabel={t('Cluster')}>
          <ResourceNameField
            resource={cluster}
            detailsUrl={`/clusters/${encodeURIComponent(cluster.id)}`}
          />
        </Td>
        <Td dataLabel={t('Tenant')}>{cluster.metadata?.tenant || '—'}</Td>
        <Td dataLabel={t('Catalog item')}>{catalog?.name || catalog?.id || '—'}</Td>
        <Td dataLabel={t('Status')}>
          <AddOnOperatorInstallStatusLabel state={state} />
        </Td>
        <Td dataLabel={t('Last update')}>{t('Not reported')}</Td>
      </Tr>
      {failed && (
        <Tr id={failureId} isExpanded={expanded} isHidden={!expanded}>
          <Td />
          <Td colSpan={5}>
            <ExpandableRowContent>
              <Content component="p" className="pf-v6-u-text-break-word">
                {status?.message || t('No failure reason reported.')}
              </Content>
            </ExpandableRowContent>
          </Td>
        </Tr>
      )}
    </Tbody>
  );
};

export default AddOnOperatorClusterHealthRow;
