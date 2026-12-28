import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { ActionGroup, Alert, Button } from '@patternfly/react-core';
import { Formik, type FormikProps } from 'formik';
import * as Yup from 'yup';

import {
  type ExternalIP,
  ExternalIPState,
  ExternalIPs,
  NATGateways,
  type VirtualNetwork,
  VirtualNetworkState,
  VirtualNetworks,
} from '@osac/types';
import type { CelFilter } from '@osac/ui-components/api/cel';
import {
  useCreateResource,
  useGetResource,
  useInvalidateServiceQueries,
  useListAllResources,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import EligibleExternalIpSelectField, {
  externalIpOptionLabel,
} from '@osac/ui-components/components/ExternalIp/EligibleExternalIpSelectField';
import ExternalIpCreateModal from '@osac/ui-components/components/ExternalIp/ExternalIpCreateModal';
import {
  FieldValidationProvider,
  useFieldValidation,
} from '@osac/ui-components/components/Form/FieldValidationContext';
import NameField from '@osac/ui-components/components/Form/NameField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import {
  ResourceSelectField,
  type ResourceSelectValue,
  emptyResourceSelectValue,
} from '@osac/ui-components/components/Form/ResourceSelectField';
import {
  VIRTUAL_NETWORK_READY_LIST_FILTER,
  isDefaultNetworkingResource,
  natGatewaysOfNetworksFilter,
  unallocatedExternalIpFilter,
} from '@osac/ui-components/components/networking/networking';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import { NAT_GATEWAYS_LIST_PATH } from './nat-gateway-list-utils';
import { virtualNetworkDetailsPath } from './subnet-list-utils';
import { virtualNetworkOptionLabel } from './virtual-network-option-label';

const EXTERNAL_IP_FIELD_ID = 'nat-gateway-external-ip';

/** Poll a pending inline allocation until it settles. */
const PENDING_IP_REFETCH_MS = 2000;

interface NatGatewayCreateFormValues {
  virtualNetwork: ResourceSelectValue;
  metadata: { name: string };
  externalIp: ResourceSelectValue;
}

const NatGatewayCreateForm = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const invalidateService = useInvalidateServiceQueries();
  const [networkProject, setNetworkProject] = useState<string>();
  const [selectedIpProject, setSelectedIpProject] = useState<string>();
  const [createOpen, setCreateOpen] = useState(false);
  const [pendingExternalIp, setPendingExternalIp] = useState<ExternalIP>();

  // The same filter drives the picker field's own fetch, so the two queries
  // share one cache entry.
  const candidateFilter: CelFilter<ExternalIP> | undefined =
    networkProject !== undefined ? unallocatedExternalIpFilter(networkProject) : undefined;

  // The network candidates come from the network picker's own query; the
  // identical request here dedupes with it and yields the ids the scoped
  // gateway lookup below needs.
  const candidateNetworksQuery = useListResource(VirtualNetworks, {
    filter: VIRTUAL_NETWORK_READY_LIST_FILTER,
  });
  const candidateNetworkIds = useMemo(
    () =>
      (candidateNetworksQuery.data?.items ?? [])
        .map((network) => network.id)
        .filter((id): id is string => Boolean(id)),
    [candidateNetworksQuery.data?.items],
  );

  // One NAT gateway per network: every gateway of the candidate networks
  // counts, including one that is still being deleted. Network eligibility
  // can only be decided once this lookup is complete; with no candidate
  // networks there is nothing to decide.
  const natGatewaysQuery = useListAllResources(
    NATGateways,
    candidateNetworkIds.length > 0 ? natGatewaysOfNetworksFilter(candidateNetworkIds) : undefined,
    { enabled: candidateNetworkIds.length > 0 },
  );
  const gatewaysResolved =
    candidateNetworkIds.length === 0
      ? candidateNetworksQuery.isSuccess
      : natGatewaysQuery.isSuccess;
  const gatewayNetworkIds = useMemo(
    () =>
      new Set(
        (natGatewaysQuery.data?.items ?? [])
          .map((natGateway) => natGateway.spec?.virtualNetwork?.id)
          .filter((id): id is string => Boolean(id)),
      ),
    [natGatewaysQuery.data?.items],
  );

  const createNatGateway = useCreateResource(NATGateways, {
    onSuccess: async () => {
      await invalidateService(ExternalIPs);
    },
  });

  const watchedIpQuery = useGetResource(
    ExternalIPs,
    { id: pendingExternalIp?.id ?? '' },
    {
      enabled: Boolean(pendingExternalIp?.id),
      refetchInterval: (query) => {
        const state = (
          query.state.data as { object?: { status?: { state?: ExternalIPState } } } | undefined
        )?.object?.status?.state;
        return state === ExternalIPState.EXTERNAL_IP_STATE_PENDING ? PENDING_IP_REFETCH_MS : false;
      },
    },
  );
  const watchedIp = pendingExternalIp ? watchedIpQuery.data?.object : undefined;

  const validationSchema = useMemo(
    () =>
      Yup.object({
        virtualNetwork: Yup.mixed().test('required', t('Virtual network is required'), (value) =>
          Boolean((value as ResourceSelectValue | undefined)?.id),
        ),
        metadata: Yup.object({
          name: resourceNameSchema(t),
        }),
        externalIp: Yup.object({
          id: Yup.string().required(t('An external IP is required')),
        }),
      }),
    [t],
  );

  const focusExternalIpPicker = () => {
    document.querySelector<HTMLInputElement>(`#${EXTERNAL_IP_FIELD_ID} input`)?.focus();
  };

  const closeCreateModal = () => {
    setCreateOpen(false);
    focusExternalIpPicker();
  };

  const networkEligible = (network: VirtualNetwork): boolean =>
    // Never infer eligibility from an incomplete gateway lookup.
    gatewaysResolved &&
    network.status?.state === VirtualNetworkState.READY &&
    !isDefaultNetworkingResource(network) &&
    !gatewayNetworkIds.has(network.id);

  return (
    <Formik<NatGatewayCreateFormValues>
      initialValues={{
        virtualNetwork: emptyResourceSelectValue(),
        metadata: { name: '' },
        externalIp: emptyResourceSelectValue(),
      }}
      validationSchema={validationSchema}
      onSubmit={async (values, formik) => {
        const project = networkProject ?? '';
        try {
          await createNatGateway.mutateAsync({
            object: {
              metadata: { name: values.metadata.name, project },
              spec: {
                virtualNetwork: { id: values.virtualNetwork.id },
                externalIp: { id: values.externalIp.id },
              },
            },
          });
          navigate(virtualNetworkDetailsPath(values.virtualNetwork.id));
        } catch {
          // The mutation's error is rendered below; keep the entered values.
          formik.setSubmitting(false);
        }
      }}
    >
      {(formik) => (
        <NatGatewayCreateFormFields
          formik={formik}
          candidateFilter={candidateFilter}
          gatewaysResolved={gatewaysResolved}
          gatewaysError={natGatewaysQuery.error}
          networkEligible={networkEligible}
          networkProject={networkProject}
          setNetworkProject={setNetworkProject}
          selectedIpProject={selectedIpProject}
          setSelectedIpProject={setSelectedIpProject}
          pendingExternalIp={pendingExternalIp}
          setPendingExternalIp={setPendingExternalIp}
          watchedIp={watchedIp}
          watchedIpError={watchedIpQuery.error}
          createOpen={createOpen}
          setCreateOpen={setCreateOpen}
          createError={createNatGateway.error}
          closeCreateModal={closeCreateModal}
          focusExternalIpPicker={focusExternalIpPicker}
        />
      )}
    </Formik>
  );
};

interface NatGatewayCreateFormFieldsProps {
  formik: FormikProps<NatGatewayCreateFormValues>;
  /** Candidate filter of the eligible-address picker; undefined until a
   * network is selected, which disables the picker's queries. */
  candidateFilter: CelFilter<ExternalIP> | undefined;
  gatewaysResolved: boolean;
  gatewaysError: unknown;
  networkEligible: (network: VirtualNetwork) => boolean;
  networkProject: string | undefined;
  setNetworkProject: (project: string | undefined) => void;
  selectedIpProject: string | undefined;
  setSelectedIpProject: (project: string | undefined) => void;
  pendingExternalIp: ExternalIP | undefined;
  setPendingExternalIp: (externalIp: ExternalIP | undefined) => void;
  watchedIp: ExternalIP | undefined;
  watchedIpError: unknown;
  createOpen: boolean;
  setCreateOpen: (open: boolean) => void;
  createError: Error | null;
  closeCreateModal: () => void;
  focusExternalIpPicker: () => void;
}

const NatGatewayCreateFormFields = ({
  formik,
  candidateFilter,
  gatewaysResolved,
  gatewaysError,
  networkEligible,
  networkProject,
  setNetworkProject,
  selectedIpProject,
  setSelectedIpProject,
  pendingExternalIp,
  setPendingExternalIp,
  watchedIp,
  watchedIpError,
  createOpen,
  setCreateOpen,
  createError,
  closeCreateModal,
  focusExternalIpPicker,
}: NatGatewayCreateFormFieldsProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { setShowErrors } = useFieldValidation();
  const networkId = formik.values.virtualNetwork.id;
  const externalIpId = formik.values.externalIp.id;

  // Clear the picked address and everything tracking it: the field value,
  // its project, and any pending inline-created address.
  const clearExternalIpSelection = useCallback(() => {
    void formik.setFieldValue('externalIp', emptyResourceSelectValue(), true);
    setSelectedIpProject(undefined);
    setPendingExternalIp(undefined);
  }, [formik, setSelectedIpProject, setPendingExternalIp]);

  useEffect(() => {
    if (!networkId) {
      setNetworkProject(undefined);
    }
  }, [networkId, setNetworkProject]);

  useEffect(() => {
    if (!externalIpId) {
      setSelectedIpProject(undefined);
    }
  }, [externalIpId, setSelectedIpProject]);

  // A picked address must belong to the selected network's project. During a
  // network switch the picker can briefly offer the previous project's
  // addresses, and the server does not reject the mismatch, so clear it here.
  useEffect(() => {
    if (networkProject === undefined || selectedIpProject === undefined) {
      return;
    }
    if (selectedIpProject !== networkProject) {
      clearExternalIpSelection();
    }
  }, [networkProject, selectedIpProject, clearExternalIpSelection]);

  // The freshly allocated address is an exception in the dropdown: it shows
  // as the selection while pending, without joining the offered options.
  const pendingActive = Boolean(pendingExternalIp) && externalIpId === pendingExternalIp?.id;
  const pendingState = pendingActive ? watchedIp?.status?.state : undefined;
  const submitBlockedByPending =
    pendingActive && pendingState !== ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED;

  const handleNetworkSelected = (_value: ResourceSelectValue, network?: VirtualNetwork) => {
    const project = network?.metadata?.project ?? '';
    setNetworkProject(network ? project : undefined);
    // Revalidate the selected IP when the network changes.
    if (selectedIpProject !== undefined && selectedIpProject !== project) {
      clearExternalIpSelection();
    }
  };

  const handleIpCreated = (externalIp: ExternalIP) => {
    setCreateOpen(false);
    setPendingExternalIp(externalIp);
    setSelectedIpProject(externalIp.metadata?.project);
    void formik.setFieldValue(
      'externalIp',
      { id: externalIp.id, name: externalIp.metadata?.name ?? '' },
      true,
    );
    focusExternalIpPicker();
  };

  return (
    <OsacForm>
      <ResourceSelectField<VirtualNetwork>
        name="virtualNetwork"
        label={t('Virtual network')}
        fieldId="nat-gateway-virtual-network"
        service={VirtualNetworks}
        request={{ filter: VIRTUAL_NETWORK_READY_LIST_FILTER }}
        filterItems={networkEligible}
        onSelectResource={handleNetworkSelected}
        isRequired
        isDisabled={!gatewaysResolved}
        description={t(
          'Ready virtual networks that are not a tenant default and have no NAT gateway.',
        )}
        placeholder={t('Select a virtual network')}
        formatOptionLabel={virtualNetworkOptionLabel}
        loadErrorTitle={t('Failed to load virtual networks')}
        emptyTitle={gatewaysResolved ? t('No eligible virtual networks available') : undefined}
        emptyDescription={t(
          'Every ready virtual network already has a NAT gateway, or none is ready.',
        )}
      />
      <NameField />
      <EligibleExternalIpSelectField
        name="externalIp"
        fieldId={EXTERNAL_IP_FIELD_ID}
        candidateFilter={candidateFilter}
        isRequired
        isDisabled={networkProject === undefined}
        emptyTitle={t('No unused external IP. Create one.')}
        createOption={{
          label: t('Create external IP'),
          onSelect: () => setCreateOpen(true),
        }}
        selectedItem={pendingExternalIp ? (watchedIp ?? pendingExternalIp) : undefined}
        formatOptionLabel={externalIpOptionLabel}
        onSelectResource={(_value, externalIp) =>
          setSelectedIpProject(externalIp?.metadata?.project)
        }
      />
      {gatewaysError ? (
        <Alert variant="danger" isInline title={t('Failed to load NAT gateways')}>
          {getErrorMessage(gatewaysError)}
        </Alert>
      ) : null}
      {pendingActive && pendingState === ExternalIPState.EXTERNAL_IP_STATE_PENDING ? (
        <Alert variant="info" isInline title={t('Allocating external IP address…')} />
      ) : null}
      {pendingActive && pendingState === ExternalIPState.EXTERNAL_IP_STATE_FAILED ? (
        <Alert variant="danger" isInline title={t('Failed to allocate external IP')}>
          {watchedIp?.status?.message || getErrorMessage(watchedIpError)}
        </Alert>
      ) : null}
      {createError ? (
        <Alert variant="danger" title={t('Failed to create NAT gateway')} isInline>
          {getErrorMessage(createError)}
        </Alert>
      ) : null}
      <ActionGroup>
        <Button
          variant="primary"
          isLoading={formik.isSubmitting}
          isDisabled={formik.isSubmitting || submitBlockedByPending}
          onClick={() => {
            setShowErrors(true);
            formik.handleSubmit();
          }}
        >
          {t('Create NAT gateway')}
        </Button>
        <Button
          variant="link"
          isDisabled={formik.isSubmitting}
          onClick={() => navigate(NAT_GATEWAYS_LIST_PATH)}
        >
          {t('Cancel')}
        </Button>
      </ActionGroup>
      {createOpen && networkProject !== undefined ? (
        <ExternalIpCreateModal
          project={networkProject}
          onCreated={handleIpCreated}
          onClose={closeCreateModal}
        />
      ) : null}
    </OsacForm>
  );
};

const NatGatewayCreateFormWithValidation = () => (
  <FieldValidationProvider>
    <NatGatewayCreateForm />
  </FieldValidationProvider>
);

export default NatGatewayCreateFormWithValidation;
