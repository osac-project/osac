import {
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
  onToggle: (id: string) => void;
}

const AddOnOperatorOption = ({
  operator,
  selected,
  required,
  disabledReason,
  version,
  readOnly = false,
  onToggle,
}: AddOnOperatorOptionProps) => {
  const { t } = useTranslation();
  const name = operatorDisplayName(operator);
  const reasonId = `operator-${operator.id}-reason`;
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
            {readOnly ? (
              name
            ) : (
              <Checkbox
                id={`operator-${operator.id}`}
                label={name}
                isChecked={selected}
                isDisabled={Boolean(disabledReason)}
                aria-describedby={disabledReason || versionWarning ? reasonId : undefined}
                onChange={() => onToggle(operator.id)}
              />
            )}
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
            </StackItem>
          ) : null}
          {readOnly && selected ? (
            <StackItem>
              <Label>{t('Included')}</Label>
            </StackItem>
          ) : null}
          {required && !disabledReason ? (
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
