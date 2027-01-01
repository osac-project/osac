import {
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  ExpandableSection,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { CEL_EXAMPLE_TEMPLATES, celFieldReference } from './utils';

const CelCheatSheet = () => {
  const { t } = useTranslation();
  const [, , helpers] = useField<string>('advancedFilter');

  return (
    <ExpandableSection toggleText={t('CEL cheat sheet')}>
      <Stack hasGutter>
        <StackItem>
          <strong>{t('Examples')}</strong>
          <Stack hasGutter={false}>
            {CEL_EXAMPLE_TEMPLATES.map((template) => (
              <StackItem key={template}>
                <Button
                  variant="link"
                  isInline
                  onClick={() => void helpers.setValue(template, true)}
                >
                  <code>{template}</code>
                </Button>
              </StackItem>
            ))}
          </Stack>
        </StackItem>
        <Divider />
        <StackItem>
          <strong>{t('Fields you can match')}</strong>
          <DescriptionList isCompact>
            {celFieldReference(t).map((entry) => (
              <DescriptionListGroup key={entry.field}>
                <DescriptionListTerm>
                  <code>{entry.field}</code>
                </DescriptionListTerm>
                <DescriptionListDescription>{entry.description}</DescriptionListDescription>
              </DescriptionListGroup>
            ))}
          </DescriptionList>
        </StackItem>
      </Stack>
    </ExpandableSection>
  );
};

export default CelCheatSheet;
