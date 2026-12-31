import { FormGroupLabelHelp, Popover, Stack, StackItem } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const CelHelp = () => {
  const { t } = useTranslation();

  return (
    <Popover
      aria-label={t('CEL filter syntax')}
      headerContent={t('Matching with CEL')}
      bodyContent={
        <Stack hasGutter>
          <StackItem>
            {t(
              'Fields start with this.spec — for example this.spec.title, this.spec.description, this.spec.severity, or this.spec.kind.',
            )}
          </StackItem>
          <StackItem>
            {t(
              'Compare with ==, !=, <, <=, >, and >=; match sets with in; match text with contains("lit"). Combine with && and ||.',
            )}
          </StackItem>
          <StackItem>
            {t('Example: this.spec.severity == 3 && this.spec.title.contains("quota")')}
          </StackItem>
          <StackItem>
            {t(
              'The server compiles the expression when the subscription is saved and rejects invalid ones with its own error.',
            )}{' '}
            <a href="https://github.com/google/cel-spec" target="_blank" rel="noreferrer">
              {t('CEL specification')}
            </a>
          </StackItem>
        </Stack>
      }
      position="right"
    >
      <FormGroupLabelHelp aria-label={t('More information for custom expressions')} />
    </Popover>
  );
};

export default CelHelp;
