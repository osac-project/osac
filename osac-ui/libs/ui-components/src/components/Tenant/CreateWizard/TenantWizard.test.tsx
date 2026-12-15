import type { NavigateFunction, NavigateOptions } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type BillingAccount,
  BillingAccountState,
  type BillingAccountsListRequest,
  BillingProviderState,
  BillingProviderStatuses,
  type Tenant,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
  type TenantBillingAssignmentsCreateRequest,
  type TenantBillingAssignmentsCreateResponse,
  type TenantBillingAssignmentsListRequest,
  type TenantBillingAssignmentsUpdateRequest,
  type TenantBillingAssignmentsUpdateResponse,
  type TenantsCreateRequest,
  type TenantsCreateResponse,
  type TenantsUpdateRequest,
  type TenantsUpdateResponse,
} from '@osac/types/private';

import TenantWizard, { type TenantWizardStartStep } from './TenantWizard';
import type { MockTransportOverrides } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';
import { BILLING_ASSIGNMENT_CURRENT_LIST_FILTER } from '../../Billing/Assignments/billingAssignment';

const mockNavigate = vi.fn<(to: string, options?: NavigateOptions) => void>();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate as unknown as NavigateFunction,
  };
});

const tenant = {
  id: 'tenant-1',
  metadata: { name: 'acme-corp' },
  spec: { domains: ['acme.example.com'], externalBillingId: 'A00078421' },
} as Tenant;

const tenantWithoutDomains = {
  id: 'shared',
  metadata: { name: 'shared' },
  spec: {},
} as Tenant;

const tenantWithoutManualBillingId = {
  ...tenant,
  spec: { domains: ['acme.example.com'] },
} as Tenant;

const createdTenant = {
  id: 'tenant-new',
  metadata: { name: 'new-tenant' },
  spec: { domains: ['new.example.com'] },
} as Tenant;

const tenantCreateResponse = (): TenantsCreateResponse =>
  ({ object: createdTenant }) as unknown as TenantsCreateResponse;

const availableBillingStatus = {
  object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
};

const activeAccount = (id: string, displayName: string): BillingAccount =>
  ({
    id,
    status: { displayName, state: BillingAccountState.ACTIVE },
  }) as BillingAccount;

const assignmentResponse = (
  connectionState: TenantBillingAssignmentConnectionState,
  message = '',
): TenantBillingAssignmentsCreateResponse =>
  ({
    object: {
      id: 'assignment-new',
      metadata: { name: 'billing-tenant-new', tenant: 'tenant-new' },
      spec: { billingAccount: { id: 'account-1' } },
      status: { connectionState, message },
    },
  }) as unknown as TenantBillingAssignmentsCreateResponse;

const currentTenantAssignment = {
  id: 'assignment-tenant-1',
  metadata: { name: 'billing-tenant-1', tenant: 'tenant-1' },
  spec: { billingAccount: { id: 'account-1' } },
  status: {
    connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
    effectiveFromTimestamp: { seconds: 1735689600n, nanos: 0 },
  },
} as unknown as TenantBillingAssignment;

const makeUpdateMock = (value: Tenant) =>
  vi.fn(
    (_req: TenantsUpdateRequest): TenantsUpdateResponse =>
      ({ object: value }) as unknown as TenantsUpdateResponse,
  );

const renderWizard = (
  overrides?: MockTransportOverrides,
  startStep?: TenantWizardStartStep,
  resource: Tenant = tenant,
  queryClient?: QueryClient,
) =>
  renderWithProviders(<TenantWizard tenant={resource} startStep={startStep} />, {
    transportOverrides: overrides,
    queryClient,
  });

const renderCreateWizard = (overrides?: MockTransportOverrides, queryClient?: QueryClient) =>
  renderWithProviders(<TenantWizard />, { transportOverrides: overrides, queryClient });

const goToCreateBillingStep = async (user: UserEvent) => {
  await user.type(screen.getByRole('textbox', { name: 'Tenant name' }), 'new-tenant');
  await user.type(screen.getByRole('textbox', { name: 'Primary email domain' }), 'new.example.com');
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

const chooseAccount = async (user: UserEvent, displayName: string) => {
  const select = screen.getByRole('button', { name: 'Billing account' });
  await waitFor(() => expect(select).not.toHaveAttribute('aria-busy', 'true'));
  await user.click(select);
  await user.click(await screen.findByRole('option', { name: displayName }));
};

const changeBillingId = async (user: UserEvent, value: string) => {
  const input = screen.getByRole('textbox', { name: 'External billing ID' });
  await user.clear(input);
  if (value) {
    await user.type(input, value);
  }
};

describe('TenantWizard in edit mode', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('starts on the billing step when asked to', async () => {
    renderWizard(undefined, 'billing');

    expect(await screen.findByRole('textbox', { name: 'External billing ID' })).toHaveValue(
      'A00078421',
    );
  });

  it('lets the owner jump straight to billing and review without visiting earlier steps', async () => {
    const { user } = renderWizard();

    await screen.findByRole('textbox', { name: 'Primary email domain' });
    expect(screen.getByRole('button', { name: 'Billing' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Review' })).toBeEnabled();

    await user.click(screen.getByRole('button', { name: 'Billing' }));
    expect(await screen.findByRole('textbox', { name: 'External billing ID' })).toHaveValue(
      'A00078421',
    );

    await user.click(screen.getByRole('button', { name: 'Review' }));
    expect(
      screen.getByText('No changes yet. Update a step to see a before-and-after summary here.'),
    ).toBeInTheDocument();
  });

  it('returns to the invalid step and blocks saving when an earlier step is invalid', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard({ onTenantUpdate: onUpdate });

    const primaryDomain = await screen.findByRole('textbox', { name: 'Primary email domain' });
    await user.clear(primaryDomain);
    await user.type(primaryDomain, 'not a domain');
    await user.click(screen.getByRole('button', { name: 'Review' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('Fix the highlighted errors before continuing.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Primary email domain' })).toHaveValue(
      'not a domain',
    );
    expect(screen.getByText('Must be a valid domain (e.g. example.com)')).toBeInTheDocument();
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it('keeps the tenant name read-only', async () => {
    const { user } = renderWizard(undefined, 'billing');

    await screen.findByRole('button', { name: 'General' });
    await user.click(screen.getByRole('button', { name: 'General' }));

    expect(screen.getByRole('textbox', { name: 'Tenant name' })).toBeDisabled();
  });

  it('reviews the change before saving', async () => {
    const { user } = renderWizard(undefined, 'billing');

    await screen.findByRole('textbox', { name: 'External billing ID' });
    await changeBillingId(user, 'B0001');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('Review your changes before saving.')).toBeInTheDocument();
    expect(screen.getByText('A00078421')).toBeInTheDocument();
    expect(screen.getByText('B0001')).toBeInTheDocument();
    expect(screen.queryByText('Primary email domain')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();
  });

  it('saves the id with a mask limited to the changed field', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard({ onTenantUpdate: onUpdate }, 'billing');

    await screen.findByRole('textbox', { name: 'External billing ID' });
    await changeBillingId(user, 'B0001');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(onUpdate).toHaveBeenCalled();
    });
    const request: TenantsUpdateRequest = onUpdate.mock.calls[0][0];
    expect(request.object?.id).toBe('tenant-1');
    expect(request.object?.metadata).toBeUndefined();
    expect(request.object?.spec?.externalBillingId).toBe('B0001');
    expect(request.updateMask?.paths).toEqual(['spec.external_billing_id']);
  });

  it('clears the id by omitting it from the masked write', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard({ onTenantUpdate: onUpdate }, 'billing');

    await screen.findByRole('textbox', { name: 'External billing ID' });
    await changeBillingId(user, '');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(onUpdate).toHaveBeenCalled();
    });
    const request: TenantsUpdateRequest = onUpdate.mock.calls[0][0];
    expect(request.object?.spec?.externalBillingId).toBeUndefined();
    expect(request.updateMask?.paths).toEqual(['spec.external_billing_id']);
  });

  it('saves a tenant that has no email domain', async () => {
    const onUpdate = makeUpdateMock(tenantWithoutDomains);
    const { user } = renderWizard({ onTenantUpdate: onUpdate }, 'billing', tenantWithoutDomains);

    await screen.findByRole('textbox', { name: 'External billing ID' });
    await user.type(screen.getByRole('textbox', { name: 'External billing ID' }), 'A0001');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(onUpdate).toHaveBeenCalled();
    });
    const request: TenantsUpdateRequest = onUpdate.mock.calls[0][0];
    expect(request.object?.spec?.externalBillingId).toBe('A0001');
    expect(request.updateMask?.paths).toEqual(['spec.external_billing_id']);
    expect(mockNavigate).toHaveBeenCalledWith('/admin/tenants');
  });

  it('sends only the domains path when a domain changes', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard({ onTenantUpdate: onUpdate });

    await screen.findByRole('textbox', { name: 'Primary email domain' });
    const primaryDomain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(primaryDomain);
    await user.type(primaryDomain, 'acme-corp.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(onUpdate).toHaveBeenCalled();
    });
    const request: TenantsUpdateRequest = onUpdate.mock.calls[0][0];
    expect(request.object?.spec?.domains).toEqual(['acme-corp.example.com']);
    expect(request.updateMask?.paths).toEqual(['spec.domains']);
  });

  it('disables saving when nothing changed', async () => {
    const onUpdate = vi.fn();
    const { user } = renderWizard({ onTenantUpdate: onUpdate }, 'billing');

    await screen.findByRole('button', { name: 'Next' });
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      screen.getByText('No changes yet. Update a step to see a before-and-after summary here.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it('shows the save error from the API', async () => {
    const { user } = renderWizard(
      {
        onTenantUpdate: () => {
          throw new ConnectError('billing id is already in use', Code.InvalidArgument);
        },
      },
      'billing',
    );

    await screen.findByRole('textbox', { name: 'External billing ID' });
    await changeBillingId(user, 'B0001');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(screen.getByText('Unable to save tenant')).toBeInTheDocument();
    });
    expect(screen.getByText('billing id is already in use')).toBeInTheDocument();
  });
});

describe('TenantWizard billing registration', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('keeps billing and review locked until earlier steps are visited', async () => {
    renderCreateWizard();

    await screen.findByRole('textbox', { name: 'Tenant name' });
    expect(screen.getByRole('button', { name: 'Billing' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Review' })).toBeDisabled();
  });

  it('keeps the optional free-text step when billing is not configured without listing billing resources', async () => {
    const onBillingAccountsList = vi.fn();
    const onTenantBillingAssignmentsList = vi.fn();
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => ({
        object: { state: BillingProviderState.NOT_CONFIGURED },
      }),
      onBillingAccountsList,
      onTenantBillingAssignmentsList,
    });

    await goToCreateBillingStep(user);

    expect(screen.getByRole('textbox', { name: 'External billing ID' })).toBeInTheDocument();
    expect(
      screen.queryByText('Optional. Not checked against the platform.'),
    ).not.toBeInTheDocument();
    await waitFor(() => expect(onBillingAccountsList).not.toHaveBeenCalled());
    expect(onTenantBillingAssignmentsList).not.toHaveBeenCalled();
  });

  it('reviews and registers without billing when the configured provider choice is later', async () => {
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const onTenantBillingAssignmentCreate = vi.fn();
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate,
    });

    await goToCreateBillingStep(user);
    await user.click(screen.getByRole('radio', { name: /Set up billing later/ }));

    expect(screen.getByText('Optional. Not checked against the platform.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Billing provider' })).not.toBeInTheDocument();
    await changeBillingId(user, 'A00078421');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText(/Set up billing later/)).toBeInTheDocument();
    expect(screen.getByText('External billing ID')).toBeInTheDocument();
    expect(screen.getByText('A00078421')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    expect(onTenantCreate.mock.calls[0][0].object?.spec?.externalBillingId).toBe('A00078421');
    expect(onTenantBillingAssignmentCreate).not.toHaveBeenCalled();
  });

  it('shows the billing provider above the account list, preselected with its only option', async () => {
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    });

    await goToCreateBillingStep(user);
    const provider = screen.getByRole('button', { name: 'Billing provider' });
    const account = screen.getByRole('button', { name: 'Billing account' });
    expect(provider).toHaveTextContent('M360');
    expect(
      provider.compareDocumentPosition(account) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      screen.getByText('Link an existing M360 billing account to this tenant.'),
    ).toBeInTheDocument();

    await user.click(provider);
    expect(screen.getAllByRole('option')).toHaveLength(1);
    expect(screen.getByRole('option', { name: 'M360' })).toBeInTheDocument();
  });

  it('does not send a typed free-text ID when an account is linked', async () => {
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate: () =>
        assignmentResponse(TenantBillingAssignmentConnectionState.CONNECTED),
    });

    await goToCreateBillingStep(user);
    await user.click(screen.getByRole('radio', { name: /Set up billing later/ }));
    await changeBillingId(user, 'A00078421');
    await user.click(screen.getByRole('radio', { name: /Link a billing account now/ }));
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    expect(onTenantCreate.mock.calls[0][0].object?.spec?.externalBillingId).toBeUndefined();
  });

  it('creates the tenant first, then links the selected account and reviews only its display name', async () => {
    const callOrder: string[] = [];
    const onTenantCreate = vi.fn((_request: TenantsCreateRequest): TenantsCreateResponse => {
      callOrder.push('tenant');
      return tenantCreateResponse();
    });
    const onTenantBillingAssignmentCreate = vi.fn(
      (_request: TenantBillingAssignmentsCreateRequest) => {
        callOrder.push('assignment');
        return assignmentResponse(TenantBillingAssignmentConnectionState.CONNECTED);
      },
    );
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate,
    });

    await goToCreateBillingStep(user);
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('M360')).toBeInTheDocument();
    expect(screen.getByText('Sample account')).toBeInTheDocument();
    expect(screen.queryByText('External billing ID')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantBillingAssignmentCreate).toHaveBeenCalledOnce());
    expect(callOrder).toEqual(['tenant', 'assignment']);
    const createRequest = onTenantCreate.mock.calls[0][0];
    expect(createRequest.object?.spec?.externalBillingId).toBeUndefined();
    const assignmentRequest = onTenantBillingAssignmentCreate.mock.calls[0][0];
    expect(assignmentRequest.object?.metadata?.tenant).toBe('tenant-new');
    expect(assignmentRequest.object?.metadata?.name).toBe('billing-tenant-new');
    expect(assignmentRequest.object?.spec?.billingAccount?.id).toBe('account-1');
    expect(mockNavigate).toHaveBeenCalledWith('/admin/tenants/tenant-new');
  });

  it('revalidates the selected account after tenant creation and keeps the tenant if it became inactive', async () => {
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    let listCalls = 0;
    const onBillingAccountsList = vi.fn(() => {
      listCalls += 1;
      return {
        items: [
          listCalls === 1
            ? activeAccount('account-1', 'Sample account')
            : ({
                id: 'account-1',
                status: {
                  displayName: 'Sample account',
                  state: BillingAccountState.INACTIVE,
                },
              } as BillingAccount),
        ],
      };
    });
    const onTenantBillingAssignmentCreate = vi.fn();
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList,
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate,
    });

    await goToCreateBillingStep(user);
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    expect(onBillingAccountsList).toHaveBeenCalledTimes(2);
    expect(onTenantBillingAssignmentCreate).not.toHaveBeenCalled();
    const [, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(JSON.stringify(navigation)).toContain(
      'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
    );
  });

  it('keeps the tenant and navigates with a warning when assignment creation is pending', async () => {
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const onTenantBillingAssignmentCreate = vi.fn(() =>
      assignmentResponse(
        TenantBillingAssignmentConnectionState.PENDING,
        'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: private external id',
      ),
    );
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate,
    });

    await goToCreateBillingStep(user);
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantBillingAssignmentCreate).toHaveBeenCalledOnce());
    expect(onTenantCreate).toHaveBeenCalledOnce();
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-new');
    expect(JSON.stringify(navigation)).toContain(
      'The assignment needs provider-side verification. Follow the pending remediation on the Billing page.',
    );
    expect(JSON.stringify(navigation)).not.toContain('private external id');
  });

  it('keeps the tenant and shows the backend assignment error as returned', async () => {
    const rawProviderBody = 'The billing service rejected the assignment.';
    const assignmentError = new ConnectError(rawProviderBody, Code.AlreadyExists);
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
      onTenantCreate,
      onTenantBillingAssignmentCreate: () => {
        throw assignmentError;
      },
    });

    await goToCreateBillingStep(user);
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    const [, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(JSON.stringify(navigation)).toContain(rawProviderBody);
  });

  it('shows an account retrieval loading state only after entering the link-now step', async () => {
    const onBillingAccountsList = vi.fn(() => new Promise<never>(() => {}));
    const onTenantBillingAssignmentsList = vi.fn(() => new Promise<never>(() => {}));
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList,
      onTenantBillingAssignmentsList,
    });

    expect(onBillingAccountsList).not.toHaveBeenCalled();
    await goToCreateBillingStep(user);

    expect(await screen.findByText('Retrieving M360 billing accounts…')).toBeInTheDocument();
    expect(onBillingAccountsList).toHaveBeenCalledOnce();
    expect(onTenantBillingAssignmentsList).toHaveBeenCalledOnce();
  });

  it('shows a status loading state before it can determine the billing setup', async () => {
    const onBillingAccountsList = vi.fn();
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => new Promise<never>(() => {}),
      onBillingAccountsList,
    });

    await goToCreateBillingStep(user);

    expect(screen.getByText('Checking billing setup…')).toBeInTheDocument();
    expect(onBillingAccountsList).not.toHaveBeenCalled();
  });

  it('shows a fixed account-load error with retry and an empty-account explanation', async () => {
    const onBillingAccountsList = vi
      .fn()
      .mockImplementationOnce(() => {
        throw new ConnectError('private account response', Code.Unavailable);
      })
      .mockReturnValue({ items: [] });
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList,
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    });

    await goToCreateBillingStep(user);
    expect(
      await screen.findByText(
        'Could not load billing accounts. Try again, or choose Set up billing later.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText('private account response')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));

    expect(
      await screen.findByText(
        'No billing accounts are available. Create an account in the billing provider or choose Set up billing later.',
      ),
    ).toBeInTheDocument();
    expect(onBillingAccountsList).toHaveBeenCalledTimes(2);
  });

  it('shows only active accounts and marks an already-linked account as aria-disabled', async () => {
    const inactive = {
      id: 'account-inactive',
      status: {
        displayName: 'Inactive account',
        state: BillingAccountState.INACTIVE,
      },
    } as BillingAccount;
    const unknown = {
      id: 'account-unknown',
      status: {
        displayName: 'Unknown account',
        state: BillingAccountState.UNKNOWN,
      },
    } as BillingAccount;
    const linked = activeAccount('account-linked', 'Linked account');
    const available = activeAccount('account-available', 'Available account');
    const linkedAssignment = {
      id: 'assignment-existing',
      metadata: { tenant: 'tenant-existing' },
      spec: { billingAccount: { id: 'account-linked' } },
      status: {},
    } as TenantBillingAssignment;
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [inactive, unknown, linked, available] }),
      onTenantBillingAssignmentsList: () => ({ items: [linkedAssignment] }),
    });

    await goToCreateBillingStep(user);
    const select = screen.getByRole('button', { name: 'Billing account' });
    await waitFor(() => expect(select).not.toHaveAttribute('aria-busy', 'true'));
    await user.click(select);

    const menu = screen.getByRole('listbox');
    const menuContainer = menu.closest('.pf-v6-c-menu');
    expect(menuContainer).toHaveClass('pf-m-scrollable');
    expect(menuContainer?.querySelector('.pf-v6-c-menu__content')?.getAttribute('style')).toContain(
      'min(320px, 50vh)',
    );
    expect(screen.queryByRole('option', { name: /Inactive account/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /Unknown account/ })).not.toBeInTheDocument();
    const linkedOption = screen.getByRole('option', { name: /Linked account.*Already linked/ });
    expect(linkedOption).toHaveAttribute('aria-disabled', 'true');
    expect(linkedOption).not.toBeDisabled();
    expect(screen.getByRole('option', { name: 'Available account' })).not.toBeDisabled();
  });

  it('omits active accounts without a display name', async () => {
    const unnamed = {
      id: 'account-unnamed',
      status: { state: BillingAccountState.ACTIVE },
    } as BillingAccount;
    const whitespaceOnly = {
      id: 'account-whitespace-name',
      status: { displayName: '  \t ', state: BillingAccountState.ACTIVE },
    } as BillingAccount;
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({
        items: [unnamed, whitespaceOnly, activeAccount('account-1', 'Sample account')],
      }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    });

    await goToCreateBillingStep(user);
    const select = screen.getByRole('button', { name: 'Billing account' });
    await waitFor(() => expect(select).not.toHaveAttribute('aria-busy', 'true'));
    await user.click(select);

    expect(await screen.findByRole('option', { name: 'Sample account' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /account-unnamed/ })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('option', { name: /account-whitespace-name/ }),
    ).not.toBeInTheDocument();
    expect(screen.getAllByRole('option')).toHaveLength(1);
  });

  it('requires an account for link-now', async () => {
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    });

    await goToCreateBillingStep(user);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.getByRole('button', { name: 'Billing account' })).toHaveAttribute(
      'aria-invalid',
      'true',
    );
  });

  it('offers no manual refresh and says the billing list refreshes automatically', async () => {
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => availableBillingStatus,
      onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    });

    await goToCreateBillingStep(user);
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Billing account' })).not.toHaveAttribute(
        'aria-busy',
        'true',
      ),
    );

    expect(screen.queryByRole('button', { name: 'Refresh list' })).not.toBeInTheDocument();
    expect(screen.queryByText("Don't see the right account?")).not.toBeInTheDocument();
    expect(screen.getByText(/This list refreshes automatically\./)).toBeInTheDocument();

    await user.click(screen.getByRole('radio', { name: /Set up billing later/ }));
    expect(screen.queryByText(/This list refreshes automatically\./)).not.toBeInTheDocument();
  });

  it('offers only Set up billing later when the provider is unavailable', async () => {
    const unavailableAccounts = vi.fn();
    const unavailableAssignments = vi.fn();
    const unavailable = renderCreateWizard({
      onBillingProviderStatusGet: () => ({
        object: { state: BillingProviderState.UNAVAILABLE, providerKey: 'm360' },
      }),
      onBillingAccountsList: unavailableAccounts,
      onTenantBillingAssignmentsList: unavailableAssignments,
    });
    await goToCreateBillingStep(unavailable.user);

    expect(
      screen.getByText(
        'The billing provider is unavailable. You can register without billing and set it up later.',
      ),
    ).toBeInTheDocument();
    expect(screen.getAllByRole('radio')).toHaveLength(1);
    expect(screen.getByRole('textbox', { name: 'External billing ID' })).toBeInTheDocument();
    expect(screen.getByText('Optional. Not checked against the platform.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Billing provider' })).not.toBeInTheDocument();
    expect(unavailableAccounts).not.toHaveBeenCalled();
    expect(unavailableAssignments).not.toHaveBeenCalled();
  });

  it('allows registration without billing when provider status cannot be checked', async () => {
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const onBillingAccountsList = vi.fn();
    const onTenantBillingAssignmentsList = vi.fn();
    const { user } = renderCreateWizard({
      onBillingProviderStatusGet: () => {
        throw new ConnectError('private status error', Code.PermissionDenied);
      },
      onBillingAccountsList,
      onTenantBillingAssignmentsList,
      onTenantCreate,
    });

    await goToCreateBillingStep(user);
    expect(
      screen.getByText(
        'You do not have permission to check billing setup. You can register without billing and set it up later.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText('private status error')).not.toBeInTheDocument();
    await changeBillingId(user, 'A00078421');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.getByText('Set up billing later')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    expect(onTenantCreate.mock.calls[0][0].object?.spec?.externalBillingId).toBe('A00078421');
    expect(onBillingAccountsList).not.toHaveBeenCalled();
    expect(onTenantBillingAssignmentsList).not.toHaveBeenCalled();
  });

  it('reports the selected account instead of dropping it when billing becomes unavailable', async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
    const onTenantCreate = vi.fn(
      (_request: TenantsCreateRequest): TenantsCreateResponse => tenantCreateResponse(),
    );
    const onTenantBillingAssignmentCreate = vi.fn();
    const { user } = renderCreateWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [activeAccount('account-1', 'Sample account')] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantCreate,
        onTenantBillingAssignmentCreate,
      },
      queryClient,
    );

    await goToCreateBillingStep(user);
    await chooseAccount(user, 'Sample account');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    // The provider goes away while the owner reviews the registration.
    queryClient.setQueryData([BillingProviderStatuses.typeName, 'get', {}], {
      object: { state: BillingProviderState.UNAVAILABLE, providerKey: 'm360' },
    });
    expect(await screen.findByText('Set up billing later')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Register tenant' }));

    await waitFor(() => expect(onTenantCreate).toHaveBeenCalledOnce());
    expect(onTenantCreate.mock.calls[0][0].object?.spec?.externalBillingId).toBeUndefined();
    expect(onTenantBillingAssignmentCreate).not.toHaveBeenCalled();
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-new');
    expect(navigation).toMatchObject({
      state: {
        billingCreationWarning: {
          state: 'failed',
          operation: 'registered',
          message: 'The billing provider is unavailable. Try again later.',
        },
      },
    });
  });
});

describe('TenantWizard billing on edit', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  const assignedAccount = activeAccount('account-1', 'Current account');
  const replacementAccount = activeAccount('account-2', 'Replacement account');

  // Behaves like the service: applies the tenant filter and pages by limit/offset.
  const listAssignments = (
    request: TenantBillingAssignmentsListRequest,
    rows: TenantBillingAssignment[],
  ) => {
    const tenantMatch = request.filter?.match(/this\.metadata\.tenant == "([^"]+)"/);
    const matching = tenantMatch
      ? rows.filter((row) => row.metadata?.tenant === tenantMatch[1])
      : rows;
    const offset = request.offset ?? 0;
    const items = matching.slice(offset, offset + (request.limit || matching.length));
    return { items, size: items.length, total: matching.length };
  };

  it('offers only the current-assignment billing choice to assigned tenants', async () => {
    const externalId = 'provider-external-id-must-not-render';
    const assignmentFilters: Array<string | undefined> = [];
    const unrelatedAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-other-tenant',
      metadata: { name: 'billing-other-tenant', tenant: 'tenant-other' },
      spec: { billingAccount: { id: 'account-1' } },
    });
    const inactiveCurrentAccount = {
      ...assignedAccount,
      status: { ...assignedAccount.status, state: BillingAccountState.INACTIVE },
    } as BillingAccount;
    const onBillingAccountsList = vi.fn((_request: BillingAccountsListRequest) => ({
      items: [
        {
          ...inactiveCurrentAccount,
          status: { ...inactiveCurrentAccount.status, externalBillingAccountId: externalId },
        } as BillingAccount,
        replacementAccount,
      ],
    }));
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList,
        onTenantBillingAssignmentsList: (request) => {
          assignmentFilters.push(request.filter);
          return { items: [unrelatedAssignment, currentTenantAssignment] };
        },
      },
      'billing',
    );

    const accountSelect = await screen.findByRole('button', { name: 'Billing account' });
    await waitFor(() => expect(accountSelect).not.toHaveAttribute('aria-busy', 'true'));
    expect(accountSelect).toHaveTextContent('Select a billing account');
    expect(screen.getAllByRole('radio')).toHaveLength(1);
    expect(screen.getByRole('radio', { name: /Keep or change the billing account/ })).toBeChecked();
    expect(screen.queryByRole('radio', { name: /Set up billing later/ })).not.toBeInTheDocument();
    expect(
      screen.getByText('Keep the current account or replace it with a different one.'),
    ).toBeInTheDocument();
    expect(screen.queryByText(externalId)).not.toBeInTheDocument();
    expect(assignmentFilters).toEqual([
      BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
      BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
    ]);

    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    expect(screen.queryByRole('option', { name: /Current account/ })).not.toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'Replacement account' })).not.toBeDisabled();
    await user.keyboard('{Escape}');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.getByText('M360')).toBeInTheDocument();
    expect(screen.getByText('Current account')).toBeInTheDocument();
    expect(screen.queryByText(externalId)).not.toBeInTheDocument();
    expect(screen.queryByText('A00078421')).not.toBeInTheDocument();
  });

  it('does not offer Set up billing later when an assigned tenant has no accounts', async () => {
    renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
      },
      'billing',
    );

    expect(await screen.findByText('No billing accounts are available')).toBeInTheDocument();
    expect(
      screen.getByText(
        'No billing accounts are available. Create an account in the billing provider first.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/choose Set up billing later/)).not.toBeInTheDocument();
    expect(screen.queryByRole('radio', { name: /Set up billing later/ })).not.toBeInTheDocument();
  });

  it('rejects an account another tenant linked while the draft was open', async () => {
    const otherTenantAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-other-tenant',
      metadata: { name: 'billing-other-tenant', tenant: 'tenant-other' },
      spec: { billingAccount: { id: 'account-2' } },
    });
    const rows: TenantBillingAssignment[] = [];
    const onAssignmentCreate = vi.fn();
    const onAssignmentUpdate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: (request) => listAssignments(request, rows),
        onTenantBillingAssignmentCreate: onAssignmentCreate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'billing',
      tenantWithoutManualBillingId,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Replacement account');
    // The account moves to another tenant before this save.
    rows.push(otherTenantAssignment);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(JSON.stringify(mockNavigate.mock.calls.at(-1)?.[1])).toContain(
        'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
      ),
    );
    expect(onAssignmentCreate).not.toHaveBeenCalled();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
  });

  it('pages the whole current assignment list before rejecting a cross-tenant account', async () => {
    // One request per 100 rows, so the conflict only appears on the second page.
    const pageSize = 100;
    const rows: TenantBillingAssignment[] = Array.from({ length: pageSize }, (_, index) =>
      create(TenantBillingAssignmentSchema, {
        id: `assignment-filler-${index}`,
        metadata: { name: `billing-filler-${index}`, tenant: `tenant-filler-${index}` },
        spec: { billingAccount: { id: `account-filler-${index}` } },
      }),
    );
    const assignmentRequests: TenantBillingAssignmentsListRequest[] = [];
    const onAssignmentCreate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: (request) => {
          assignmentRequests.push(request);
          return listAssignments(request, rows);
        },
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
      tenantWithoutManualBillingId,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Replacement account');
    rows.push(
      create(TenantBillingAssignmentSchema, {
        id: 'assignment-other-tenant',
        metadata: { name: 'billing-other-tenant', tenant: 'tenant-other' },
        spec: { billingAccount: { id: 'account-2' } },
      }),
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(JSON.stringify(mockNavigate.mock.calls.at(-1)?.[1])).toContain(
        'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
      ),
    );
    expect(
      assignmentRequests.every(
        (request) => request.filter === BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
      ),
    ).toBe(true);
    expect(assignmentRequests.find((request) => request.offset === pageSize)).toMatchObject({
      filter: BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
      limit: pageSize,
    });
    expect(onAssignmentCreate).not.toHaveBeenCalled();
  });

  it('shows an assignment error when the current account list fails to load', async () => {
    renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => {
          throw new ConnectError('private billing account error', Code.Internal);
        },
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
      },
      'billing',
    );

    expect(
      await screen.findByText(
        'The current billing assignment could not be verified. Billing changes are unavailable.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText('private billing account error')).not.toBeInTheDocument();
  });

  it('saves tenant changes without a billing write when the assigned account stays the same', async () => {
    const onUpdate = makeUpdateMock(tenantWithoutManualBillingId);
    const onAssignmentCreate = vi.fn();
    const onAssignmentUpdate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'billing',
      tenantWithoutManualBillingId,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'acme-corp.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledOnce());
    expect(onAssignmentCreate).not.toHaveBeenCalled();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
    expect(onUpdate.mock.calls[0][0].updateMask?.paths).toEqual(['spec.domains']);
  });

  it('keeps the stored manual billing ID on a domain-only save of an assigned tenant', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const onAssignmentCreate = vi.fn();
    const onAssignmentUpdate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'general',
      tenant,
    );

    const domain = await screen.findByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'acme-corp.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.queryByText('Removed (the billing account supplies it)')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledOnce());
    expect(onUpdate.mock.calls[0][0].updateMask?.paths).toEqual(['spec.domains']);
    expect(onAssignmentCreate).not.toHaveBeenCalled();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
  });

  it('does not ask for a reassignment when the assignment moved in the background', async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
    const movedAssignment = {
      ...currentTenantAssignment,
      spec: { billingAccount: { id: 'account-2' } },
    } as TenantBillingAssignment;
    let listCalls = 0;
    const onTenantBillingAssignmentsList = vi.fn(() => {
      listCalls += 1;
      return { items: [listCalls === 1 ? currentTenantAssignment : movedAssignment] };
    });
    const onUpdate = makeUpdateMock(tenantWithoutManualBillingId);
    const onAssignmentUpdate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList,
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'general',
      tenantWithoutManualBillingId,
      queryClient,
    );

    const domain = await screen.findByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'acme-corp.example.com');

    // The app polls every 10 s; the lists move on while the draft stays.
    void queryClient.refetchQueries({ queryKey: [TenantBillingAssignments.typeName] });
    await waitFor(() => expect(onTenantBillingAssignmentsList).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        queryClient.getQueriesData({ queryKey: [TenantBillingAssignments.typeName] })[0]?.[1],
      ).toMatchObject({ items: [{ spec: { billingAccount: { id: 'account-2' } } }] }),
    );

    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await waitFor(() => expect(onUpdate).toHaveBeenCalledOnce());
    expect(onUpdate.mock.calls[0][0].updateMask?.paths).toEqual(['spec.domains']);
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
  });

  it('tells the user the stored manual billing ID is removed when the account changes', async () => {
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    await user.click(await screen.findByRole('option', { name: /^Replacement account/ }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('A00078421')).toBeInTheDocument();
    expect(screen.getByText('Removed (the billing account supplies it)')).toBeInTheDocument();
    expect(screen.getByText('Replacement account')).toBeInTheDocument();
  });

  it('shows confirmation before any write, cancels cleanly, then updates only after confirmation', async () => {
    const callOrder: string[] = [];
    const onUpdate = vi.fn((_request: TenantsUpdateRequest): TenantsUpdateResponse => {
      callOrder.push('tenant');
      return { object: tenantWithoutManualBillingId } as unknown as TenantsUpdateResponse;
    });
    const onAssignmentUpdate = vi.fn(
      (_request: TenantBillingAssignmentsUpdateRequest): TenantBillingAssignmentsUpdateResponse => {
        callOrder.push('assignment');
        return {
          object: {
            ...currentTenantAssignment,
            spec: { billingAccount: { id: 'account-2' } },
          },
        } as unknown as TenantBillingAssignmentsUpdateResponse;
      },
    );
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'billing',
      tenantWithoutManualBillingId,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    await user.click(await screen.findByRole('option', { name: /^Replacement account/ }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('The current billing interval closes and a new interval starts now.'),
    ).toBeInTheDocument();
    const reassignmentDialog = screen.getByRole('dialog');
    expect(within(reassignmentDialog).getByText('Current account')).toHaveClass(
      'pf-v6-u-text-color-subtle',
    );
    expect(within(reassignmentDialog).getByText('Replacement account').tagName).toBe('STRONG');
    expect(onUpdate).not.toHaveBeenCalled();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(onUpdate).not.toHaveBeenCalled();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();

    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.click(await screen.findByRole('button', { name: 'Confirm reassignment' }));
    await waitFor(() => expect(onAssignmentUpdate).toHaveBeenCalledOnce());
    expect(callOrder).toEqual(['assignment']);
    const request = onAssignmentUpdate.mock.calls[0][0];
    expect(request.object?.spec?.billingAccount?.id).toBe('account-2');
    expect(request.updateMask?.paths).toEqual(['spec.billing_account.id']);
  });

  it('updates tenant fields before sending a confirmed reassignment and shows the backend error', async () => {
    const callOrder: string[] = [];
    const onUpdate = vi.fn((_request: TenantsUpdateRequest): TenantsUpdateResponse => {
      callOrder.push('tenant');
      return { object: tenant } as unknown as TenantsUpdateResponse;
    });
    const failure = new ConnectError('Billing assignment update failed.', Code.AlreadyExists);
    const onAssignmentUpdate = vi.fn(() => {
      callOrder.push('assignment');
      throw failure;
    });
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    await user.click(await screen.findByRole('option', { name: /^Replacement account/ }));
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'updated.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.click(await screen.findByRole('button', { name: 'Confirm reassignment' }));

    await waitFor(() => expect(onAssignmentUpdate).toHaveBeenCalledOnce());
    expect(onUpdate).toHaveBeenCalledOnce();
    expect(callOrder).toEqual(['tenant', 'assignment']);
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-1');
    expect(navigation).toMatchObject({
      state: { billingCreationWarning: { state: 'failed', operation: 'reassigned' } },
    });
    expect(JSON.stringify(navigation)).toContain('Billing assignment update failed.');
  });

  it('reports a confirmed reassignment that did not run when billing becomes unavailable', async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
    const onUpdate = makeUpdateMock(tenant);
    const onAssignmentUpdate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount, replacementAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [currentTenantAssignment] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentUpdate: onAssignmentUpdate,
      },
      'billing',
      tenant,
      queryClient,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    await user.click(await screen.findByRole('option', { name: /^Replacement account/ }));
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'updated.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await screen.findByRole('button', { name: 'Confirm reassignment' });
    queryClient.setQueryData([BillingProviderStatuses.typeName, 'get', {}], {
      object: { state: BillingProviderState.UNAVAILABLE, providerKey: 'm360' },
    });
    expect(await screen.findByText('Billing setup could not be checked.')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Confirm reassignment' }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(onUpdate).toHaveBeenCalledOnce();
    expect(onAssignmentUpdate).not.toHaveBeenCalled();
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-1');
    expect(navigation).toMatchObject({
      state: {
        billingCreationWarning: {
          state: 'failed',
          operation: 'reassigned',
          message: 'The billing provider is unavailable. Try again later.',
        },
      },
    });
    expect(mockNavigate).not.toHaveBeenCalledWith('/admin/tenants');
    expect(JSON.stringify(navigation)).not.toContain('m360');
  });

  it('creates an assignment for an unassigned tenant after saving tenant changes', async () => {
    const callOrder: string[] = [];
    const onUpdate = vi.fn((_request: TenantsUpdateRequest): TenantsUpdateResponse => {
      callOrder.push('tenant');
      return { object: tenant } as unknown as TenantsUpdateResponse;
    });
    const onAssignmentCreate = vi.fn((_request: TenantBillingAssignmentsCreateRequest) => {
      callOrder.push('assignment');
      return assignmentResponse(TenantBillingAssignmentConnectionState.CONNECTED);
    });
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('button', { name: 'Billing account' }));
    await user.click(await screen.findByRole('option', { name: /^Current account/ }));
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'updated.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onAssignmentCreate).toHaveBeenCalledOnce());
    expect(callOrder).toEqual(['tenant', 'assignment']);
    expect(onAssignmentCreate.mock.calls[0][0].object?.metadata?.tenant).toBe('tenant-1');
    expect(onAssignmentCreate.mock.calls[0][0].object?.spec?.billingAccount?.id).toBe('account-1');
    expect(onUpdate.mock.calls[0][0].object?.spec?.externalBillingId).toBeUndefined();
  });

  it('clears a stored manual billing ID when linking an account', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const onAssignmentCreate = vi.fn(() =>
      assignmentResponse(TenantBillingAssignmentConnectionState.CONNECTED),
    );
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onAssignmentCreate).toHaveBeenCalledOnce());
    expect(onUpdate).toHaveBeenCalledOnce();
    const request = onUpdate.mock.calls[0][0];
    expect(request.object?.spec?.externalBillingId).toBeUndefined();
    expect(request.updateMask?.paths).toEqual(['spec.external_billing_id']);
  });

  it('does not clear a billing ID when linking an account if none is stored', async () => {
    const onUpdate = makeUpdateMock(tenantWithoutManualBillingId);
    const onAssignmentCreate = vi.fn(() =>
      assignmentResponse(TenantBillingAssignmentConnectionState.CONNECTED),
    );
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
      tenantWithoutManualBillingId,
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'updated.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onAssignmentCreate).toHaveBeenCalledOnce());
    expect(onUpdate).toHaveBeenCalledOnce();
    const request = onUpdate.mock.calls[0][0];
    expect(request.object?.spec?.externalBillingId).toBeUndefined();
    expect(request.updateMask?.paths).toEqual(['spec.domains']);
  });

  it('keeps the typed ID and never shows a provider external ID when an unassigned tenant chooses later', async () => {
    const externalId = 'provider-external-id-must-not-render';
    const accountWithHiddenId = {
      ...assignedAccount,
      status: { ...assignedAccount.status, externalBillingAccountId: externalId },
    } as BillingAccount;
    const onUpdate = makeUpdateMock(tenant);
    const onAssignmentCreate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [accountWithHiddenId] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await user.click(screen.getByRole('radio', { name: /Set up billing later/ }));
    await changeBillingId(user, 'new-tenant-id');
    expect(screen.queryByText(externalId)).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText(/Set up billing later/)).toBeInTheDocument();
    expect(screen.getByText('new-tenant-id')).toBeInTheDocument();
    expect(screen.queryByText(externalId)).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledOnce());
    expect(onUpdate.mock.calls[0][0].object?.spec?.externalBillingId).toBe('new-tenant-id');
    expect(onAssignmentCreate).not.toHaveBeenCalled();
  });

  it('uses the legacy ID field and makes no billing resource requests when billing is not configured', async () => {
    const onBillingAccountsList = vi.fn();
    const onAssignmentsList = vi.fn();
    renderWizard(
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.NOT_CONFIGURED },
        }),
        onBillingAccountsList,
        onTenantBillingAssignmentsList: onAssignmentsList,
      },
      'billing',
    );

    expect(await screen.findByRole('textbox', { name: 'External billing ID' })).toHaveValue(
      'A00078421',
    );
    expect(
      screen.queryByRole('radio', { name: /Link a billing account now/ }),
    ).not.toBeInTheDocument();
    expect(onBillingAccountsList).not.toHaveBeenCalled();
    expect(onAssignmentsList).not.toHaveBeenCalled();
  });

  it('shows the backend assignment error when creation fails after the tenant update', async () => {
    const rawError = 'Billing assignment creation failed.';
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          throw new ConnectError(rawError, Code.AlreadyExists);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Back' }));
    const domain = screen.getByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'updated.example.com');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(2));
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-1');
    expect(JSON.stringify(navigation)).toContain(rawError);
  });

  it('does not show the legacy ID while the provider status or assignment is still loading', async () => {
    const onAssignmentsList = vi.fn(
      () => new Promise<{ items: TenantBillingAssignment[] }>(() => {}),
    );
    renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onTenantBillingAssignmentsList: onAssignmentsList,
      },
      'billing',
    );

    expect(await screen.findByLabelText('Checking billing setup')).toBeInTheDocument();
    expect(screen.queryByRole('textbox', { name: 'External billing ID' })).not.toBeInTheDocument();
    await waitFor(() => expect(onAssignmentsList).toHaveBeenCalledOnce());
  });

  it('keeps the mounted form and its draft when billing data reloads after hydration', async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
    let assignmentCalls = 0;
    const onAssignmentsList = vi.fn(
      (): { items: TenantBillingAssignment[] } | Promise<{ items: TenantBillingAssignment[] }> => {
        assignmentCalls += 1;
        return assignmentCalls === 1
          ? { items: [currentTenantAssignment] }
          : new Promise<{ items: TenantBillingAssignment[] }>(() => {});
      },
    );
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: onAssignmentsList,
      },
      'general',
      tenant,
      queryClient,
    );

    const domain = await screen.findByRole('textbox', { name: 'Primary email domain' });
    await user.clear(domain);
    await user.type(domain, 'draft.example.com');

    // Force the post-mount billing reload that used to unmount the whole wizard.
    void queryClient.resetQueries({ queryKey: [TenantBillingAssignments.typeName] });

    await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled());
    await waitFor(() => expect(onAssignmentsList).toHaveBeenCalledTimes(2));
    // The reload happened after hydration, so the full-page spinner must stay away.
    expect(screen.queryByLabelText('Checking billing setup')).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Primary email domain' })).toHaveValue(
      'draft.example.com',
    );

    await user.click(screen.getByRole('button', { name: 'Billing' }));
    expect(await screen.findByText('Checking billing setup…')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();

    await user.click(screen.getByRole('button', { name: 'General' }));
    expect(await screen.findByRole('textbox', { name: 'Primary email domain' })).toHaveValue(
      'draft.example.com',
    );
  });

  it('restores the stored manual billing ID when the link fails', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          throw new ConnectError('provider refused', Code.Unavailable);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(2));
    expect(onUpdate.mock.calls[0][0].object?.spec?.externalBillingId).toBeUndefined();
    expect(onUpdate.mock.calls[0][0].updateMask?.paths).toEqual(['spec.external_billing_id']);
    expect(onUpdate.mock.calls[1][0].object?.spec?.externalBillingId).toBe('A00078421');
    expect(onUpdate.mock.calls[1][0].updateMask?.paths).toEqual(['spec.external_billing_id']);
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-1');
    expect(JSON.stringify(navigation)).toContain('provider refused');
  });

  it('does not restore the manual billing ID when the failed link left an assignment', async () => {
    let assignmentExists = false;
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({
          items: assignmentExists ? [currentTenantAssignment] : [],
        }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          // The provider committed the assignment before the response was lost.
          assignmentExists = true;
          throw new ConnectError('lost response', Code.Unavailable);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(onUpdate).toHaveBeenCalledOnce();
    expect(JSON.stringify(mockNavigate.mock.calls.at(-1)?.[1])).toContain('lost response');
  });

  it('does not restore the manual billing ID when the API accepted a pending assignment', async () => {
    const onUpdate = makeUpdateMock(tenant);
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () =>
          assignmentResponse(
            TenantBillingAssignmentConnectionState.PENDING,
            'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: private external id',
          ),
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    // The clear and the accepted assignment are the whole write: a 200 response never
    // triggers restoration.
    expect(onUpdate).toHaveBeenCalledOnce();
    expect(onUpdate.mock.calls[0][0].object?.spec?.externalBillingId).toBeUndefined();
    expect(screen.queryByText('Billing account not linked')).not.toBeInTheDocument();
    const [path, navigation] = mockNavigate.mock.calls.at(-1) ?? [];
    expect(path).toBe('/admin/tenants/tenant-1');
    expect(navigation?.state).toMatchObject({
      billingCreationWarning: {
        state: 'pending',
        operation: 'updated',
      },
    });
  });

  it('does not create an assignment when the billing ID clear fails', async () => {
    const onAssignmentCreate = vi.fn();
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: () => {
          throw new ConnectError('clear refused', Code.PermissionDenied);
        },
        onTenantBillingAssignmentCreate: onAssignmentCreate,
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('clear refused')).toBeInTheDocument();
    expect(onAssignmentCreate).not.toHaveBeenCalled();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('keeps the wizard with a blocking alert when the manual billing ID cannot be restored', async () => {
    const onUpdate = vi.fn((request: TenantsUpdateRequest): TenantsUpdateResponse => {
      if (request.object?.spec?.externalBillingId) {
        throw new ConnectError('restore refused', Code.PermissionDenied);
      }
      return { object: tenant } as unknown as TenantsUpdateResponse;
    });
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          throw new ConnectError('provider refused', Code.Unavailable);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Billing account not linked')).toBeInTheDocument();
    expect(screen.getByText(/could not be restored/)).toHaveTextContent('A00078421');
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('retries the restoration when the owner saves the same link after a failed restore', async () => {
    const onUpdate = vi.fn((request: TenantsUpdateRequest): TenantsUpdateResponse => {
      if (request.object?.spec?.externalBillingId) {
        throw new ConnectError('restore refused', Code.PermissionDenied);
      }
      return { object: tenant } as unknown as TenantsUpdateResponse;
    });
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          throw new ConnectError('provider refused', Code.Unavailable);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Billing account not linked')).toBeInTheDocument();
    expect(onUpdate).toHaveBeenCalledTimes(2);

    // The stored ID is already empty, so the retried link still owes the restoration.
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(3));
    const restore = onUpdate.mock.calls[2][0];
    expect(restore.object?.spec?.externalBillingId).toBe('A00078421');
    expect(restore.updateMask?.paths).toEqual(['spec.external_billing_id']);
    // The blocking alert stays instead of navigating with only the assignment warning.
    expect(screen.getByText(/could not be restored/)).toHaveTextContent('A00078421');
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('writes the stored manual billing ID again when the owner saves it after a failed restore', async () => {
    let restoreAttempts = 0;
    const onUpdate = vi.fn((request: TenantsUpdateRequest): TenantsUpdateResponse => {
      if (request.object?.spec?.externalBillingId) {
        restoreAttempts += 1;
        if (restoreAttempts === 1) {
          throw new ConnectError('restore refused', Code.PermissionDenied);
        }
      }
      return { object: tenant } as unknown as TenantsUpdateResponse;
    });
    const { user } = renderWizard(
      {
        onBillingProviderStatusGet: () => availableBillingStatus,
        onBillingAccountsList: () => ({ items: [assignedAccount] }),
        onTenantBillingAssignmentsList: () => ({ items: [] }),
        onTenantUpdate: onUpdate,
        onTenantBillingAssignmentCreate: () => {
          throw new ConnectError('provider refused', Code.Unavailable);
        },
      },
      'billing',
    );

    await screen.findByRole('button', { name: 'Billing account' });
    await chooseAccount(user, 'Current account');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    // The first save cleared the stored ID; the failed link could not restore it.
    expect(await screen.findByText('Billing account not linked')).toBeInTheDocument();
    expect(onUpdate).toHaveBeenCalledTimes(2);

    // Keeping the original ID and choosing to set up billing later must write it back.
    await user.click(screen.getByRole('button', { name: 'Back' }));
    await user.click(await screen.findByRole('radio', { name: /Set up billing later/ }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/admin/tenants'));
    expect(onUpdate).toHaveBeenCalledTimes(3);
    const retry = onUpdate.mock.calls[2][0];
    expect(retry.object?.spec?.externalBillingId).toBe('A00078421');
    expect(retry.updateMask?.paths).toEqual(['spec.external_billing_id']);
  });
});
