import { Card, CardBody, Content, Flex, Stack, StackItem } from '@patternfly/react-core';
import BoltIcon from '@patternfly/react-icons/dist/esm/icons/bolt-icon';

import TextField from '@osac/ui-components/components/Form/base/TextField';
import NameField from '@osac/ui-components/components/Form/NameField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const DetailsStep = () => {
  const { t } = useTranslation();

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">{t('Enter a name and a webhook destination for the rule.')}</Content>
      </StackItem>
      <StackItem>
        <Card id="subscription-channel-webhook" isCompact>
          <CardBody>
            <Flex direction={{ default: 'column' }} gap={{ default: 'gapSm' }}>
              <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                <BoltIcon aria-hidden />
                <strong>{t('Webhook')}</strong>
              </Flex>
              <Content component="small">{t('POST JSON to your endpoint.')}</Content>
            </Flex>
          </CardBody>
        </Card>
      </StackItem>
      <StackItem>
        <OsacForm>
          <NameField name="name" fieldId="subscription-name" />
          <TextField
            name="target"
            label={t('Webhook URL')}
            fieldId="subscription-target"
            isRequired
            helperText={t('An https endpoint that receives the webhook POST.')}
          />
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default DetailsStep;
