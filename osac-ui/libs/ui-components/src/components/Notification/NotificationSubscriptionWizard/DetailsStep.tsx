import {
  Card,
  CardBody,
  Content,
  Flex,
  FormGroup,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import BoltIcon from '@patternfly/react-icons/dist/esm/icons/bolt-icon';

import TextField from '@osac/ui-components/components/Form/base/TextField';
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
        <FormGroup label={t('Channel')} fieldId="subscription-channel-webhook" isRequired>
          <Card id="subscription-channel-webhook" isCompact isSelected isDisabled>
            <CardBody>
              <Flex direction={{ default: 'column' }} gap={{ default: 'gapSm' }}>
                <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                  <BoltIcon aria-hidden />
                  <strong>{t('Webhook')}</strong>
                  <Label color="grey" isCompact>
                    {t('Selected')}
                  </Label>
                </Flex>
                <Content component="small">{t('POST JSON to your endpoint.')}</Content>
              </Flex>
            </CardBody>
          </Card>
        </FormGroup>
      </StackItem>
      <StackItem>
        <OsacForm>
          <TextField
            name="name"
            label={t('Name')}
            fieldId="subscription-name"
            isRequired
            helperText={t('Name must be a valid DNS label (RFC 1035).')}
          />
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
