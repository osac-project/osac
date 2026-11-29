import { Code, ConnectError } from '@connectrpc/connect';
import {
  Button,
  Card,
  CardBody,
  CardHeader,
  CardTitle,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
} from '@patternfly/react-core';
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
  const operator = data?.object;
  const detailsError =
    Boolean(error) && !(error instanceof ConnectError && error.code === Code.NotFound);
  const name = operator?.title || status.name || t('Unnamed operator');
  const compatibility =
    operator && [operator.minOcpVersion, operator.maxOcpVersion].filter(Boolean).join(' – ');

  return (
    <Card variant="secondary" aria-label={name}>
      <CardHeader>
        <Flex
          justifyContent={{ default: 'justifyContentSpaceBetween' }}
          alignItems={{ default: 'alignItemsCenter' }}
          flexWrap={{ default: 'wrap' }}
        >
          <FlexItem>
            <CardTitle component="h3">{name}</CardTitle>
          </FlexItem>
          <FlexItem>
            <ResourceStatusLabel
              status={statusKind(status.state)}
              text={operatorStateLabel(status.state, t)}
              noIcon={false}
            />
          </FlexItem>
        </Flex>
      </CardHeader>
      <CardBody>
        {status.message && <Content component="p">{status.message}</Content>}
        {operator?.description && <Content component="p">{operator.description}</Content>}
        {operator && (
          <DescriptionList isCompact>
            {compatibility && (
              <DescriptionListGroup>
                <DescriptionListTerm>{t('OpenShift compatibility')}</DescriptionListTerm>
                <DescriptionListDescription>{compatibility}</DescriptionListDescription>
              </DescriptionListGroup>
            )}
            {operator.dependencies.length > 0 && (
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Dependencies')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.dependencies
                    .map((dependency) => dependency.name || dependency.id)
                    .join(', ')}
                </DescriptionListDescription>
              </DescriptionListGroup>
            )}
            {operator.exclusions.length > 0 && (
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Exclusions')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.exclusions
                    .map((exclusion) => exclusion.name || exclusion.id)
                    .join(', ')}
                </DescriptionListDescription>
              </DescriptionListGroup>
            )}
          </DescriptionList>
        )}
        {reference?.id && isLoading && (
          <Content component="p">{t('Loading operator details…')}</Content>
        )}
        {detailsError && (
          <Content component="p" role="alert">
            {t('Could not load operator details.')}{' '}
            <Button variant="link" isInline onClick={() => void refetch()}>
              {t('Retry')}
            </Button>
          </Content>
        )}
      </CardBody>
    </Card>
  );
};

export default ClusterAddOnOperatorStatus;
