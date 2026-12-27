import { FormGroup, FormHelperText, HelperText, HelperTextItem, TextArea } from '@patternfly/react-core';
import { CountInput } from '../../../components/CountInput';
import type { ModelScalingFieldsValue } from '../fulfillmentModelCreate';

interface Props {
  value: ModelScalingFieldsValue;
  onChange: (value: ModelScalingFieldsValue) => void;
  showError: boolean;
}

export const ModelScalingFields = ({ value, onChange, showError }: Props) => (
  <>
    <FormGroup label="Minimum replicas" fieldId="model-min-replicas" isRequired>
      <CountInput
        id="model-min-replicas"
        label="Minimum replicas"
        min={1}
        max={99}
        value={value.minReplicas}
        onChange={(minReplicas) => onChange({ ...value, minReplicas })}
      />
    </FormGroup>
    <FormGroup label="Maximum replicas" fieldId="model-max-replicas" isRequired>
      <CountInput
        id="model-max-replicas"
        label="Maximum replicas"
        min={1}
        max={99}
        value={value.maxReplicas}
        onChange={(maxReplicas) => onChange({ ...value, maxReplicas })}
      />
      <FormHelperText>
        <HelperText>
          <HelperTextItem>Enter a range from 1 to 99 replicas.</HelperTextItem>
        </HelperText>
      </FormHelperText>
    </FormGroup>
    <FormGroup label="KEDA triggers" fieldId="model-keda-triggers" isRequired>
      <TextArea
        id="model-keda-triggers"
        aria-describedby="model-keda-triggers-help"
        value={value.triggers}
        onChange={(_event, triggers) => onChange({ ...value, triggers })}
        validated={showError ? 'error' : 'default'}
      />
      <FormHelperText>
        <HelperText id="model-keda-triggers-help">
          <HelperTextItem variant={showError ? 'error' : 'default'}>
            {showError
              ? 'Enter a valid replica range and at least one trigger with a type and string metadata.'
              : 'Enter a JSON array. Each trigger takes a type and a metadata object with string values.'}
          </HelperTextItem>
        </HelperText>
      </FormHelperText>
    </FormGroup>
  </>
);
