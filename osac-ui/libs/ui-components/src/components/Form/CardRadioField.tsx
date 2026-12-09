import {
  Card,
  CardBody,
  CardHeader,
  FormGroup,
  Grid,
  GridItem,
  Label,
  Split,
  SplitItem,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { getVisibleFieldError } from './fieldError';
import { useShowFieldValidationErrors } from './FieldValidationContext';
import { FormFieldHelper } from './FormFieldHelper';

export interface CardRadioFieldOption<T extends string = string> {
  value: T;
  title: string;
  description: string;
}

interface CardRadioFieldProps<T extends string = string> {
  name: string;
  label: string;
  selectedLabel: string;
  fieldId: string;
  options: CardRadioFieldOption<T>[];
  selectedValue?: T;
  isRequired?: boolean;
  isDisabled?: boolean;
  onSelect?: (value: T) => void;
}

const CardRadioField = <T extends string>({
  name,
  label,
  selectedLabel,
  fieldId,
  options,
  selectedValue,
  isRequired = false,
  isDisabled = false,
  onSelect,
}: CardRadioFieldProps<T>) => {
  const [field, meta, helpers] = useField<T>(name);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const currentValue = selectedValue ?? field.value;

  const handleSelect = (value: T) => {
    void helpers.setValue(value, true);
    onSelect?.(value);
  };

  return (
    <FormGroup label={label} fieldId={fieldId} isRequired={isRequired} role="radiogroup">
      <Grid hasGutter>
        {options.map((option) => {
          const choiceId = `${fieldId}-${option.value}`;
          const isSelected = currentValue === option.value;

          return (
            <GridItem key={option.value} md={6}>
              <Card isSelectable isSelected={isSelected} isDisabled={isDisabled} isFullHeight>
                <CardHeader
                  selectableActions={{
                    variant: 'single',
                    isHidden: true,
                    name,
                    selectableActionId: choiceId,
                    selectableActionAriaLabelledby: `${choiceId}-title`,
                    onChange: (_event, checked) => checked && handleSelect(option.value),
                    selectableActionProps: { onBlur: field.onBlur },
                  }}
                >
                  <Split hasGutter>
                    <SplitItem isFilled>
                      <strong id={`${choiceId}-title`}>{option.title}</strong>
                    </SplitItem>
                    {isSelected && (
                      <SplitItem>
                        <Label color="grey" isCompact>
                          {selectedLabel}
                        </Label>
                      </SplitItem>
                    )}
                  </Split>
                </CardHeader>
                <CardBody>{option.description}</CardBody>
              </Card>
            </GridItem>
          );
        })}
      </Grid>
      <FormFieldHelper error={error} fieldId={fieldId} />
    </FormGroup>
  );
};

export default CardRadioField;
