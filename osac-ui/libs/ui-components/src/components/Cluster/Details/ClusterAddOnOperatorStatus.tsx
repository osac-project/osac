import { Code, ConnectError } from '@connectrpc/connect';
import {
  Alert,
  Button,
  Content,
  Flex,
  FlexItem,
  Icon,
  Label,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import PuzzlePieceIcon from '@patternfly/react-icons/dist/esm/icons/puzzle-piece-icon';
import type { TFunction } from 'i18next';

import {
  AddOnOperatorInstallState,
  type AddOnOperatorReference,
  type AddOnOperatorStatus,
  AddOnOperators,
} from '@osac/types';

import { useGetResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceStatusLabel, type StatusKind } from '../../Resource/ResourceStatusLabel';

export const operatorStateLabel = (state: AddOnOperatorInstallState, t: TFunction): string => {
  switch (state) {
    case AddOnOperatorInstallState.PENDING:
      return t('Pending');
    case AddOnOperatorInstallState.INSTALLING:
      return t('Installing');
    case AddOnOperatorInstallState.INSTALLED:
      return t('Installed');
    case AddOnOperatorInstallState.FAILED:
      return t('Failed');
    default:
      return t('Unknown');
  }
};

const statusKind = (state: AddOnOperatorInstallState): StatusKind => {
  switch (state) {
    case AddOnOperatorInstallState.INSTALLED:
      return 'ready';
    case AddOnOperatorInstallState.FAILED:
      return 'failed';
    case AddOnOperatorInstallState.INSTALLING:
    case AddOnOperatorInstallState.PENDING:
      return 'progressing';
    default:
      return 'unspecified';
  }
};

interface ClusterAddOnOperatorStatusProps {
  status: AddOnOperatorStatus;
  reference?: AddOnOperatorReference;
}

const ClusterAddOnOperatorStatus = ({ status, reference }: ClusterAddOnOperatorStatusProps) => {
  const { t } = useTranslation();
  const { data, isLoading, error, refetch } = useGetResource(
    AddOnOperators,
    { id: reference?.id ?? '' },
    { enabled: Boolean(reference?.id) },
  );
  const operator = data?.object?.published === false ? undefined : data?.object;
  const detailsError =
    Boolean(error) && !(error instanceof ConnectError && error.code === Code.NotFound);
  const name = operator?.title || status.name || t('Unnamed operator');

  return (
    <article aria-label={name}>
      <Flex alignItems={{ default: 'alignItemsFlexStart' }}>
        <FlexItem>
          <Icon size="lg" aria-hidden className="cluster-details__operator-icon">
            <PuzzlePieceIcon />
          </Icon>
        </FlexItem>
        <FlexItem grow={{ default: 'grow' }} className="pf-v6-u-min-width">
          <Stack hasGutter>
            <StackItem>
              <Flex alignItems={{ default: 'alignItemsCenter' }} flexWrap={{ default: 'wrap' }}>
                <FlexItem>
                  <Title headingLevel="h3" size="md">
                    {name}
                  </Title>
                </FlexItem>
                <FlexItem>
                  <ResourceStatusLabel
                    status={statusKind(status.state)}
                    text={operatorStateLabel(status.state, t)}
                    noIcon={false}
                  />
                </FlexItem>
              </Flex>
            </StackItem>
            {status.message && (
              <StackItem>
                {status.state === AddOnOperatorInstallState.FAILED ? (
                  <Alert variant="danger" isInline title={t('Operator installation failed')}>
                    {status.message}
                  </Alert>
                ) : (
                  <Content component="p">{status.message}</Content>
                )}
              </StackItem>
            )}
            {operator?.description && (
              <StackItem>
                <Content component="p">{operator.description}</Content>
              </StackItem>
            )}
            {operator && operator.dependencies.length > 0 && (
              <StackItem>
                <Flex spaceItems={{ default: 'spaceItemsXs' }} flexWrap={{ default: 'wrap' }}>
                  <FlexItem>{t('Includes')}:</FlexItem>
                  {operator.dependencies.map((dependency) => (
                    <FlexItem key={dependency.id || dependency.name}>
                      <Label color="purple" isCompact>
                        {dependency.name || dependency.id}
                      </Label>
                    </FlexItem>
                  ))}
                </Flex>
              </StackItem>
            )}
            {reference?.id && isLoading && (
              <StackItem>
                <Content component="p">{t('Loading operator details…')}</Content>
              </StackItem>
            )}
            {detailsError && (
              <StackItem>
                <Content component="p" role="alert">
                  {t('Could not load operator details.')}{' '}
                  <Button variant="link" isInline onClick={() => void refetch()}>
                    {t('Retry')}
                  </Button>
                </Content>
              </StackItem>
            )}
          </Stack>
        </FlexItem>
      </Flex>
    </article>
  );
};

export default ClusterAddOnOperatorStatus;
