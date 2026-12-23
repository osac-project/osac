import {
  Button,
  Card,
  CardBody,
  CardTitle,
  Checkbox,
  Content,
  Grid,
  GridItem,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import type { AddOnOperator } from '@osac/types';

import { operatorDisplayName, operatorVersionWarning } from './operatorSelection';
import { useTranslation } from '../../hooks/useTranslation';

interface AddOnOperatorOptionProps {
  operator: AddOnOperator;
  selected: boolean;
  required: boolean;
  disabledReason?: string;
  version?: string;
  readOnly?: boolean;
  serverErrorId?: string;
  onChangeVersion?: () => void;
  onToggle: (id: string) => void;
}

const AddOnOperatorOption = ({
  operator,
  selected,
  required,
  disabledReason,
  version,
  readOnly = false,
  serverErrorId,
  onChangeVersion,
  onToggle,
}: AddOnOperatorOptionProps) => {
  const { t } = useTranslation();
  const name = operatorDisplayName(operator);
  const reasonId = `operator-${operator.id}-reason`;
  const inclusionId = `operator-${operator.id}-inclusion`;
  const versionWarning = operatorVersionWarning(operator, version, t);
  const compatibility =
    operator.minOcpVersion && operator.maxOcpVersion
      ? t('OpenShift {{min}}–{{max}}', {
          min: operator.minOcpVersion,
          max: operator.maxOcpVersion,
        })
      : operator.minOcpVersion
        ? t('OpenShift {{min}} or later', { min: operator.minOcpVersion })
        : operator.maxOcpVersion
          ? t('OpenShift {{max}} or earlier', { max: operator.maxOcpVersion })
          : undefined;

  return (
    <Card component="article" isFullHeight>
      <CardTitle>
        <Stack>
          <StackItem>
            <Checkbox
              id={`operator-${operator.id}`}
              label={name}
              isChecked={selected}
              isDisabled={readOnly || Boolean(disabledReason)}
              isValid={!serverErrorId}
              aria-describedby={
                [
                  disabledReason || versionWarning ? reasonId : undefined,
                  readOnly && selected ? inclusionId : undefined,
                  serverErrorId,
                ]
                  .filter(Boolean)
                  .join(' ') || undefined
              }
              onChange={() => onToggle(operator.id)}
            />
          </StackItem>
          {compatibility ? (
            <StackItem>
              <small className="pf-v6-u-text-color-subtle">{compatibility}</small>
            </StackItem>
          ) : null}
        </Stack>
      </CardTitle>
      <CardBody>
        <Stack hasGutter>
          {operator.description ? (
            <StackItem>
              <Content component="p">{operator.description}</Content>
            </StackItem>
          ) : null}
          {operator.dependencies.length || operator.exclusions.length ? (
            <StackItem>
              <Grid hasGutter>
                {operator.dependencies.length ? (
                  <GridItem span={operator.exclusions.length ? 6 : 12}>
                    <strong>{t('Dependencies')}</strong>
                    <ul aria-label={t('Dependencies')}>
                      {operator.dependencies.map((dependency) => (
                        <li key={dependency.id || dependency.name}>
                          {dependency.name || dependency.id}
                        </li>
                      ))}
                    </ul>
                  </GridItem>
                ) : null}
                {operator.exclusions.length ? (
                  <GridItem span={operator.dependencies.length ? 6 : 12}>
                    <strong>{t('Exclusions')}</strong>
                    <ul aria-label={t('Exclusions')}>
                      {operator.exclusions.map((exclusion) => (
                        <li key={exclusion.id || exclusion.name}>
                          {exclusion.name || exclusion.id}
                        </li>
                      ))}
                    </ul>
                  </GridItem>
                ) : null}
              </Grid>
            </StackItem>
          ) : null}
          {versionWarning ? (
            <StackItem>
              <Label
                id={!disabledReason || disabledReason === versionWarning ? reasonId : undefined}
                status="warning"
                isCompact
              >
                {versionWarning}
              </Label>
              {onChangeVersion ? (
                <Button variant="link" isInline onClick={onChangeVersion}>
                  {t('Change cluster version')}
                </Button>
              ) : null}
            </StackItem>
          ) : null}
          {readOnly && selected ? (
            <StackItem>
              <Label id={inclusionId}>
                {required ? t('Required dependency') : t('Locked by catalog item')}
              </Label>
            </StackItem>
          ) : null}
          {required && !disabledReason && !readOnly ? (
            <StackItem>{t('Required by another selected operator')}</StackItem>
          ) : null}
          {disabledReason && disabledReason !== versionWarning ? (
            <StackItem id={reasonId}>{disabledReason}</StackItem>
          ) : null}
        </Stack>
      </CardBody>
    </Card>
  );
};

export default AddOnOperatorOption;
