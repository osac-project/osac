import { useState } from 'react';
import {
  Alert,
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
  Spinner,
  Stack,
  StackItem,
  TextArea,
  TextInput,
} from '@patternfly/react-core';
import { EyeIcon } from '@patternfly/react-icons/dist/esm/icons/eye-icon';
import { EyeSlashIcon } from '@patternfly/react-icons/dist/esm/icons/eye-slash-icon';
import LockIcon from '@patternfly/react-icons/dist/esm/icons/lock-icon';

import { Secrets } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { useTranslation } from '../../../hooks/useTranslation';
import { decodeSecretValue } from '../../Secret/CreatePage/values';

interface TenantCredentialsCardProps {
  secretId?: string;
}

const TenantCredentialsCard = ({ secretId }: TenantCredentialsCardProps) => {
  const { t } = useTranslation();
  const [showValues, setShowValues] = useState(false);
  const { data, isLoading, error, isFetching, refetch } = useGetResource(
    Secrets,
    { id: secretId ?? '' },
    { enabled: Boolean(secretId) },
  );
  const secret = data?.object;

  const credentialValue = (key: 'username' | 'password', label: string) => {
    const value = secret?.data[key];
    if (!value) {
      return '—';
    }

    if (!showValues) {
      return (
        <TextInput
          aria-label={label}
          value="********"
          type="text"
          readOnlyVariant="default"
          customIcon={<LockIcon />}
        />
      );
    }

    const decodedValue = decodeSecretValue(value);
    return decodedValue === undefined ? (
      t('This value contains binary data and cannot be displayed as text.')
    ) : (
      <TextArea
        id={`tenant-credential-${key}`}
        aria-label={label}
        value={decodedValue}
        readOnly
        rows={3}
      />
    );
  };

  let content: React.ReactNode;

  if (!secretId) {
    content = <Content component="p">{t('No credentials are available yet.')}</Content>;
  } else if (isLoading) {
    content = <Spinner size="md" aria-label={t('Loading credentials')} />;
  } else if (error) {
    content = (
      <Alert
        variant="danger"
        isInline
        title={t('Unable to load credentials')}
        actionLinks={
          <Button
            variant="link"
            isInline
            isLoading={isFetching}
            isDisabled={isFetching}
            onClick={() => void refetch()}
          >
            {t('Retry')}
          </Button>
        }
      >
        {getErrorMessage(error)}
      </Alert>
    );
  } else {
    content = (
      <Stack hasGutter>
        <StackItem>
          <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
            <FlexItem>
              <Button
                variant="link"
                icon={showValues ? <EyeSlashIcon /> : <EyeIcon />}
                onClick={() => setShowValues((visible) => !visible)}
              >
                {showValues ? t('Hide values') : t('Reveal values')}
              </Button>
            </FlexItem>
          </Flex>
        </StackItem>
        <StackItem>
          <DescriptionList aria-label={t('Tenant credentials')}>
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Username')}</DescriptionListTerm>
              <DescriptionListDescription>
                {credentialValue('username', t('Username'))}
              </DescriptionListDescription>
            </DescriptionListGroup>
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Password')}</DescriptionListTerm>
              <DescriptionListDescription>
                {credentialValue('password', t('Password'))}
              </DescriptionListDescription>
            </DescriptionListGroup>
          </DescriptionList>
        </StackItem>
      </Stack>
    );
  }
  return (
    <Card isFullHeight>
      <CardHeader>
        <CardTitle>{t('Credentials')}</CardTitle>
      </CardHeader>
      <CardBody>{content}</CardBody>
    </Card>
  );
};

export default TenantCredentialsCard;
