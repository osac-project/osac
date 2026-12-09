import { FormGroup, FormSelect, FormSelectOption, TextInput } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { QuotaDimensionInfo } from './quotaDimensions';

interface QuotaDimensionFieldProps {
  dimension: string;
  customDimension: string;
  options: readonly QuotaDimensionInfo[];
  isDisabled?: boolean;
  isInvalid?: boolean;
  describedBy?: string;
  onDimensionChange: (value: string) => void;
  onCustomDimensionChange: (value: string) => void;
}

/**
 * Selects a known dimension, or accepts any backend dimension id. The backend
 * does not publish a closed enum, so GPU, storage-tier, and bare-metal
 * dimensions that the UI catalog does not know must still be enterable.
 */
const QuotaDimensionField = ({
  dimension,
  customDimension,
  options,
  isDisabled = false,
  isInvalid = false,
  describedBy,
  onDimensionChange,
  onCustomDimensionChange,
}: QuotaDimensionFieldProps) => {
  const { t } = useTranslation();

  return (
    <>
      <FormGroup label={t('Dimension')} fieldId="quota-dimension-select" isRequired>
        <FormSelect
          id="quota-dimension-select"
          value={dimension}
          isDisabled={isDisabled}
          onChange={(_event, value) => {
            onDimensionChange(value);
            onCustomDimensionChange('');
          }}
          aria-label={t('Quota dimension')}
          aria-invalid={isInvalid}
          aria-describedby={describedBy}
        >
          <FormSelectOption value="" label={t('Select a dimension')} isPlaceholder />
          {options.map((option) => (
            <FormSelectOption
              key={option.id}
              value={option.id}
              label={`${option.label} (${option.unit})`}
            />
          ))}
        </FormSelect>
      </FormGroup>
      <FormGroup label={t('Or enter a dimension ID')} fieldId="quota-custom-dimension">
        <TextInput
          id="quota-custom-dimension"
          value={customDimension}
          isDisabled={isDisabled}
          onChange={(_event, value) => {
            onCustomDimensionChange(value);
            if (value) {
              onDimensionChange('');
            }
          }}
          aria-label={t('Custom dimension ID')}
          aria-invalid={isInvalid}
          aria-describedby={describedBy}
          placeholder="compute.gpu.nvidia.com/gpu"
        />
      </FormGroup>
    </>
  );
};

export default QuotaDimensionField;
