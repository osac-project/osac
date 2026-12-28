import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { useSession } from '@osac/ui-components/hooks/use-session';

import { useTranslation } from '../../../../hooks/useTranslation';
import { getSecretType } from '../../utils';
import { type SecretValues } from '../values';

const SecretReviewStep = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { values } = useFormikContext<SecretValues>();

  const secretTypes = getSecretType(t);

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Review')}
        </Title>
      </StackItem>
      <StackItem>
        <DescriptionList isHorizontal isCompact aria-label={t('Review')}>
          {role === 'admin' && values.targetTenant.id && (
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Tenant')}</DescriptionListTerm>
              <DescriptionListDescription>
                {values.targetTenant.name || values.targetTenant.id}
              </DescriptionListDescription>
            </DescriptionListGroup>
          )}
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
            <DescriptionListDescription>
              {values.metadata.project || t('Default')}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
            <DescriptionListDescription>{values.metadata.name}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Type')}</DescriptionListTerm>
            <DescriptionListDescription>{secretTypes[values.type]}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Secret data')}</DescriptionListTerm>
            <DescriptionListDescription>{t('Set')}</DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      </StackItem>
    </Stack>
  );
};

export default SecretReviewStep;
