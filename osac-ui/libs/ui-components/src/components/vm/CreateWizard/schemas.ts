import type { TFunction } from 'i18next';
import * as yup from 'yup';

import { buildNetworkAttachmentSchemas } from '@osac/ui-components/validation/network-attachment';
import { intSchema } from '@osac/ui-components/validation/number';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';
import { userDataSchema } from '@osac/ui-components/validation/user-data';

import type { ComputeInstanceWizardValues } from './fields';

export type VmWizardStepId =
  | 'catalog'
  | 'general'
  | 'configuration'
  | 'storage'
  | 'networking'
  | 'access'
  | 'review';

const lockedField = (valueSchema: yup.AnySchema) =>
  yup.object({
    value: valueSchema,
    locked: yup.boolean(),
  });

const storageTierSchema = (t: TFunction) =>
  yup
    .object({
      id: yup.string(),
      name: yup.string(),
    })
    .test('storage-tier-id-or-name', t('Storage tier is required'), (value) => {
      const id = value?.id?.trim() ?? '';
      const name = value?.name?.trim() ?? '';
      return Boolean(id || name);
    });

const buildComputeInstanceFieldDefinitions = (t: TFunction) => {
  return {
    catalogItemReference: yup.object({
      name: yup.string().required(t('catalogProvision.validation.catalogItemRequired')),
      id: yup.string().required(t('catalogProvision.validation.catalogItemRequired')),
    }),
    metadataName: resourceNameSchema(t),
    metadataProject: yup.string().trim().required(t('Project is required')),
    specInstanceType: lockedField(
      yup.object({
        id: yup.string().required(t('Instance type is required')),
        name: yup.string(),
      }),
    ),
    specBootDisk: yup.object({
      sizeGib: lockedField(intSchema(t).required(t('This field is required'))),
      storageTier: lockedField(storageTierSchema(t)),
    }),
    specAdditionalDisks: lockedField(
      yup.array(
        yup.object({
          sizeGib: intSchema(t, 1, 16384).required(t('Disk size is required')),
          storageTier: storageTierSchema(t),
        }),
      ),
    ),
    specNetworking: (() => {
      const na = buildNetworkAttachmentSchemas(t);
      return yup.object({
        networkAttachment: lockedField(
          yup.object({
            useDefaultNetwork: yup.boolean().required(),
            virtualNetwork: na.optionalResourceSelect.when('useDefaultNetwork', {
              is: false,
              then: () => na.requiredVirtualNetwork,
            }),
            subnet: na.optionalResourceSelect.when('useDefaultNetwork', {
              is: false,
              then: () => na.requiredSubnet,
            }),
            securityGroups: na.securityGroupsSchema,
          }),
        ),
        autoExternalIpAttachment: lockedField(yup.boolean()),
      });
    })(),
  };
};

/**
 * Builds a Yup schema for one wizard step only.
 *
 * Formik always validates the full form values against `validationSchema`. If this
 * included every step's fields, blur and Next would fail on steps the user has not
 * reached yet (for example, empty networking while still on General). Returning
 * only the active step's fields keeps validation scoped to the current step.
 */
export const buildComputeInstanceStepSchema = (
  stepId: VmWizardStepId,
  t: TFunction,
): yup.AnyObjectSchema | undefined => {
  // Review has no editable fields; Create provisions without Formik validation.
  if (stepId === 'review') {
    return undefined;
  }

  const fields = buildComputeInstanceFieldDefinitions(t);

  switch (stepId) {
    case 'catalog':
      return yup.object({
        catalogItemReference: fields.catalogItemReference,
      });
    case 'general':
      return yup.object({
        metadata: yup.object({
          name: fields.metadataName,
          project: fields.metadataProject,
        }),
      });
    case 'configuration':
      return yup.object({
        spec: yup.object({
          diskImage: lockedField(
            yup.object({
              id: yup.string().required(t('Disk image is required')),
            }),
          ),
          instanceType: fields.specInstanceType,
        }),
      });
    case 'storage':
      return yup.object({
        spec: yup.object({
          bootDisk: fields.specBootDisk,
          additionalDisks: fields.specAdditionalDisks,
        }),
      });
    case 'networking':
      return yup.object({
        spec: yup.object({
          networking: fields.specNetworking,
        }),
      });
    case 'access':
      return yup.object({
        spec: yup.lazy((spec: ComputeInstanceWizardValues['spec'] | undefined) =>
          yup.object({
            sshKey: lockedField(yup.string()),
            userData: lockedField(
              yup.object({
                source: yup.string().oneOf(['inline', 'secret']).required(),
                inline: yup.string().when('source', {
                  is: 'inline',
                  then: () => userDataSchema(t, spec?.guestOsFamily),
                }),
                secret: yup.string(),
              }),
            ),
          }),
        ),
      });
    default:
      return undefined;
  }
};
