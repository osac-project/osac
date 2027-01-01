import { Code, ConnectError } from '@connectrpc/connect';
import {
  Alert,
  Button,
  Content,
  Flex,
  FlexItem,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import {
  AddOnOperatorInstallState,
  type AddOnOperatorReference,
  type AddOnOperatorStatus,
  AddOnOperators,
} from '@osac/types';

import { useGetResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import AddOnOperatorInstallStatusLabel from '../AddOnOperatorInstallStatusLabel';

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
      <Stack hasGutter>
        <StackItem>
          <Flex alignItems={{ default: 'alignItemsCenter' }} flexWrap={{ default: 'wrap' }}>
            <FlexItem>
              <Title headingLevel="h3" size="md">
                {name}
              </Title>
            </FlexItem>
            <FlexItem>
              <AddOnOperatorInstallStatusLabel state={status.state} />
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
    </article>
  );
};

export default ClusterAddOnOperatorStatus;
