import { useMemo } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { type MessageInitShape } from '@bufbuild/protobuf';
import {
  ActionList,
  ActionListGroup,
  ActionListItem,
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  FormSection,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import {
  SecurityGroupSchema,
  SecurityGroups,
  type VirtualNetwork,
  VirtualNetworkState,
  VirtualNetworks,
} from '@osac/types';

import { useCreateResource, useGetResource, useListResource } from '../../api/use-resource';
import NameField from '../../components/Form/NameField';
import OsacForm from '../../components/Form/OsacForm';
import { SelectField } from '../../components/Form/SelectField';
import {
  VIRTUAL_NETWORK_READY_LIST_FILTER,
  resourceDisplayName,
} from '../../components/networking/networking';
import {
  SECURITY_GROUPS_LIST_PATH,
  securityGroupDetailsPath,
} from '../../components/networking/security-group-list-utils';
import { SecurityGroupRuleSections } from '../../components/networking/SecurityGroupRuleSections';
import {
  type SecurityGroupRulesFormValues,
  buildRulesValidationSchema,
  formValuesToRules,
} from '../../components/networking/securityGroupRuleUtils';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { resourceNameSchema } from '../../validation/resource-name';

interface SecurityGroupCreateFormValues extends SecurityGroupRulesFormValues {
  metadata: { name: string };
  virtualNetwork: string;
}

const buildValidationSchema = (t: TFunction) =>
  buildRulesValidationSchema(t).shape({
    metadata: Yup.object({ name: resourceNameSchema(t) }),
    virtualNetwork: Yup.string().required(t('Virtual network is required')),
  });

const virtualNetworkOptionLabel = (network: VirtualNetwork) =>
  `${resourceDisplayName(network.metadata, network.id)} (${network.spec?.ipv4Cidr ?? ''})`;

export const SecurityGroupCreatePage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const lockedVirtualNetworkId = searchParams.get('virtualNetwork') ?? '';

  const createSecurityGroup = useCreateResource(SecurityGroups);
  const {
    data: virtualNetworksResponse,
    isLoading: isLoadingVirtualNetworks,
    error: virtualNetworksError,
  } = useListResource(VirtualNetworks, { filter: VIRTUAL_NETWORK_READY_LIST_FILTER });

  // The locked network comes from a Get, not the list: pagination can leave it
  // out of the first page.
  const {
    data: lockedVirtualNetworkResponse,
    isLoading: isLoadingLockedVirtualNetwork,
    error: lockedVirtualNetworkError,
  } = useGetResource(
    VirtualNetworks,
    { id: lockedVirtualNetworkId },
    { enabled: Boolean(lockedVirtualNetworkId) },
  );

  const readyVirtualNetworks = virtualNetworksResponse?.items ?? [];
  const lockedVirtualNetwork = lockedVirtualNetworkResponse?.object;
  const lockedVirtualNetworkIsReady =
    Boolean(lockedVirtualNetworkId) &&
    lockedVirtualNetwork?.status?.state === VirtualNetworkState.READY;

  const isLoading =
    isLoadingVirtualNetworks || (Boolean(lockedVirtualNetworkId) && isLoadingLockedVirtualNetwork);
  const error = virtualNetworksError ?? lockedVirtualNetworkError;
  const lockedVirtualNetworkIsUnavailable =
    Boolean(lockedVirtualNetworkId) && !isLoading && !lockedVirtualNetworkIsReady;

  const validationSchema = useMemo(() => buildValidationSchema(t), [t]);
  const networkOptions = [
    ...(lockedVirtualNetworkIsReady &&
    lockedVirtualNetwork &&
    !readyVirtualNetworks.some((network) => network.id === lockedVirtualNetwork.id)
      ? [
          {
            value: lockedVirtualNetwork.id,
            label: virtualNetworkOptionLabel(lockedVirtualNetwork),
          },
        ]
      : []),
    ...readyVirtualNetworks.map((network) => ({
      value: network.id,
      label: virtualNetworkOptionLabel(network),
    })),
  ];

  const backTarget = lockedVirtualNetwork
    ? `/networking/virtual-networks/${encodeURIComponent(lockedVirtualNetwork.id)}`
    : SECURITY_GROUPS_LIST_PATH;

  const initialValues: SecurityGroupCreateFormValues = {
    metadata: { name: '' },
    virtualNetwork: lockedVirtualNetworkId,
    ingress: [],
    egress: [],
  };

  return (
    <ListPage
      title={t('Create security group')}
      description={t(
        'Workloads that use the group get these rules. You can change them later with Edit rules.',
      )}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(SECURITY_GROUPS_LIST_PATH)}>
              {t('Security groups')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Create security group')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <ListPageBody isLoading={isLoading} error={error}>
        {lockedVirtualNetworkIsUnavailable ? (
          <Stack hasGutter>
            <StackItem>
              <Alert variant="danger" isInline title={t('Virtual network is not ready')}>
                {t('Security groups can only be created in a ready virtual network.')}
              </Alert>
            </StackItem>
            <StackItem>
              <Button variant="link" onClick={() => navigate(backTarget)}>
                {t('Cancel')}
              </Button>
            </StackItem>
          </Stack>
        ) : (
          <Formik<SecurityGroupCreateFormValues>
            initialValues={initialValues}
            validationSchema={validationSchema}
            onSubmit={async (values) => {
              const network =
                readyVirtualNetworks.find((item) => item.id === values.virtualNetwork) ??
                (lockedVirtualNetwork?.id === values.virtualNetwork
                  ? lockedVirtualNetwork
                  : undefined);
              try {
                const response = await createSecurityGroup.mutateAsync({
                  object: {
                    metadata: {
                      name: values.metadata.name,
                      project: network?.metadata?.project,
                    },
                    spec: {
                      virtualNetwork: { id: values.virtualNetwork },
                      ingress: formValuesToRules(values.ingress),
                      egress: formValuesToRules(values.egress),
                    },
                  } satisfies MessageInitShape<typeof SecurityGroupSchema>,
                });
                if (!response.object?.id) {
                  throw new Error('Create response missing id');
                }
                navigate(securityGroupDetailsPath(response.object.id));
              } catch {
                // The mutation error is rendered above the form; keep the values.
              }
            }}
          >
            {({ submitForm, isSubmitting, isValid }) => (
              <Stack hasGutter>
                {!!createSecurityGroup.error && (
                  <StackItem>
                    <Alert variant="danger" isInline title={t('Failed to create security group')}>
                      {getErrorMessage(createSecurityGroup.error)}
                    </Alert>
                  </StackItem>
                )}

                <StackItem>
                  <OsacForm>
                    <FormSection title={t('General')} titleElement="h3">
                      <SelectField
                        name="virtualNetwork"
                        label={t('Virtual network')}
                        fieldId="security-group-virtual-network"
                        isRequired
                        isDisabled={lockedVirtualNetworkIsReady}
                        placeholder={t('Select a virtual network')}
                        helperText={t('Only ready virtual networks are listed.')}
                        options={networkOptions}
                      />
                      <NameField />
                    </FormSection>

                    <SecurityGroupRuleSections />
                  </OsacForm>
                </StackItem>

                <StackItem>
                  <ActionList>
                    <ActionListGroup>
                      <ActionListItem>
                        <Button
                          variant="primary"
                          onClick={() => void submitForm()}
                          isDisabled={isSubmitting || !isValid}
                          isLoading={isSubmitting}
                        >
                          {t('Create')}
                        </Button>
                      </ActionListItem>
                      <ActionListItem>
                        <Button
                          variant="link"
                          onClick={() => navigate(backTarget)}
                          isDisabled={isSubmitting}
                        >
                          {t('Cancel')}
                        </Button>
                      </ActionListItem>
                    </ActionListGroup>
                  </ActionList>
                </StackItem>
              </Stack>
            )}
          </Formik>
        )}
      </ListPageBody>
    </ListPage>
  );
};

export default SecurityGroupCreatePage;
