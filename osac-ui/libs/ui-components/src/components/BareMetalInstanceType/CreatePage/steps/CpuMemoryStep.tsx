import { FormSection, Stack, StackItem, Title } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import BigIntField from '@osac/ui-components/components/Form/base/BigIntField';

import { useTranslation } from '../../../../hooks/useTranslation';
import IntegerField from '../../../Form/base/IntegerField';
import TextField from '../../../Form/base/TextField';
import OsacForm from '../../../Form/OsacForm';
import { SelectField } from '../../../Form/SelectField';
import { BARE_METAL_CPU_ARCHITECTURES } from '../bareMetalCpuArchitectures';
import type { BareMetalInstanceTypeFormValues } from '../values';

interface CpuMemoryStepProps {
  isEdit?: boolean;
}

const ARCHITECTURE_OPTIONS = BARE_METAL_CPU_ARCHITECTURES.map((value) => ({
  value,
  label: value,
}));

const CpuMemoryStep = ({ isEdit = false }: CpuMemoryStepProps) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<BareMetalInstanceTypeFormValues>();
  const storedArchitecture = values.spec.cpu.architecture;

  const architectureOptions =
    storedArchitecture &&
    !ARCHITECTURE_OPTIONS.some((option) => option.value === storedArchitecture)
      ? [{ value: storedArchitecture, label: storedArchitecture }, ...ARCHITECTURE_OPTIONS]
      : ARCHITECTURE_OPTIONS;

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('CPU & Memory')}
        </Title>
      </StackItem>
      <StackItem>
        <OsacForm>
          <FormSection title={t('CPU')}>
            <IntegerField
              name="spec.cpu.cores"
              label={t('Cores')}
              fieldId="baremetal-instance-type-cpu-cores"
              isRequired
            />
            <SelectField
              name="spec.cpu.architecture"
              label={t('Architecture')}
              fieldId="baremetal-instance-type-cpu-architecture"
              isRequired
              isDisabled={isEdit}
              placeholder={t('Select architecture')}
              options={architectureOptions}
            />
            <TextField
              name="spec.cpu.model"
              label={t('Model')}
              fieldId="baremetal-instance-type-cpu-model"
            />
            <IntegerField
              name="spec.cpu.threadsPerCore"
              label={t('Threads per core')}
              fieldId="baremetal-instance-type-cpu-threads-per-core"
              isRequired
            />
          </FormSection>
          <FormSection title={t('Memory')}>
            <BigIntField
              name="spec.memory.totalGb"
              label={t('Total (GB)')}
              fieldId="baremetal-instance-type-memory-total"
              isRequired
            />
            <TextField
              name="spec.memory.type"
              label={t('Type')}
              fieldId="baremetal-instance-type-memory-type"
              placeholder={t('e.g. DDR4, DDR5')}
            />
          </FormSection>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default CpuMemoryStep;
