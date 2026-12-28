import { useFormikContext } from 'formik';
import type { TFunction } from 'i18next';

import { SecretType } from '@osac/types';

import { useTranslation } from '../../../../hooks/useTranslation';
import { SelectField } from '../../../Form/SelectField';
import { type SecretValues, defaultDataForType } from '../values';

interface SecretTypeOption {
  title: string;
  description: string;
}

const SECRET_TYPES = [
  SecretType.OPAQUE,
  SecretType.KUBECONFIG,
  SecretType.PULL_SECRET,
  SecretType.SSH_PUBLIC_KEY,
  SecretType.USER_DATA,
  SecretType.VALUE,
  SecretType.WINDOWS_USER_DATA,
] as const;

const getSecretTypeOptions = (
  t: TFunction,
): Record<(typeof SECRET_TYPES)[number], SecretTypeOption> => ({
  [SecretType.PULL_SECRET]: {
    title: t('Image pull secret'),
    description: t('Registry credentials / .dockerconfigjson'),
  },
  [SecretType.KUBECONFIG]: {
    title: t('Kubeconfig'),
    description: t('Cluster access file (.kube/config)'),
  },
  [SecretType.OPAQUE]: {
    title: t('Opaque'),
    description: t('Arbitrary key/value pairs'),
  },
  [SecretType.VALUE]: {
    title: t('Single value'),
    description: t('One string (token, password, license key)'),
  },
  [SecretType.SSH_PUBLIC_KEY]: {
    title: t('SSH public key'),
    description: t('OpenSSH public key for VM access'),
  },
  [SecretType.WINDOWS_USER_DATA]: {
    title: t('Windows user data'),
    description: t('Unattend.xml answer file for Windows'),
  },
  [SecretType.USER_DATA]: {
    title: t('User data'),
    description: t('Cloud-init script or config at launch'),
  },
});

interface SecretTypeFieldProps {
  isEdit: boolean;
}

const SecretTypeField = ({ isEdit }: SecretTypeFieldProps) => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<SecretValues>();
  const options = getSecretTypeOptions(t);

  const handleSelectType = (value: string | number) => {
    const type = SECRET_TYPES.find((type) => type === value);
    if (isEdit || type === undefined || values.type === type) {
      return;
    }
    void setFieldValue('data', defaultDataForType(type));
  };

  return (
    <SelectField
      name="type"
      label={t('Secret type')}
      fieldId="secret-type"
      isRequired
      isDisabled={isEdit}
      placeholder={t('Select a secret type to continue.')}
      maxMenuHeight="20rem"
      options={SECRET_TYPES.map((type) => ({
        value: type,
        label: options[type].title,
        description: options[type].description,
      })).sort((a, b) => a.label.localeCompare(b.label))}
      onSelect={handleSelectType}
    />
  );
};

export default SecretTypeField;
