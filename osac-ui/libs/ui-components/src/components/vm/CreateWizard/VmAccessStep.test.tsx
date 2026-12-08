import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { act, screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { GuestOSFamily, SecretSchema, SecretType, Secrets } from '@osac/types';

import { createEmptyComputeInstanceValues } from './fields';
import VmAccessStep from './VmAccessStep';
import { wrapWithAuthInterceptor } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const linuxSecret = create(SecretSchema, {
  id: 'linux-id',
  metadata: { name: 'linux-init', project: 'project-a' },
  type: SecretType.USER_DATA,
});
const windowsSecret = create(SecretSchema, {
  id: 'windows-id',
  metadata: { name: 'windows-init', project: 'project-a' },
  type: SecretType.WINDOWS_USER_DATA,
});

describe('VM access user-data secrets', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, SecretType.WINDOWS_USER_DATA, 'Sysprep'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, SecretType.USER_DATA, 'Cloud-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, SecretType.USER_DATA, 'Cloud-init'],
    [undefined, SecretType.USER_DATA, 'Cloud-init'],
  ] as const)(
    'requests the project-scoped user-data type for family %s',
    async (family, expectedType, heading) => {
      const initialValues = createEmptyComputeInstanceValues();
      initialValues.metadata.project = 'project-a';
      initialValues.spec.guestOsFamily = family;
      initialValues.spec.userData.value.source = 'secret';
      let requestedFilter: string | undefined;
      const transport = wrapWithAuthInterceptor(
        createRouterTransport((router) => {
          router.service(Secrets, {
            list: ({ filter }) => {
              requestedFilter = filter;
              return { items: [] };
            },
          });
        }),
      );
      renderWithProviders(
        <Formik initialValues={initialValues} onSubmit={() => undefined}>
          <VmAccessStep />
        </Formik>,
        { transport },
      );
      await waitFor(() =>
        expect(requestedFilter).toBe(
          `this.metadata.project == "project-a" && this.type == ${expectedType}`,
        ),
      );
      expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument();
    },
  );

  it.each([false, true])(
    'does not offer previous-family secrets (delayed previous response=%s)',
    async (delayPreviousResponse) => {
      const initialValues = createEmptyComputeInstanceValues();
      initialValues.metadata.project = 'project-a';
      initialValues.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_LINUX;
      initialValues.spec.userData.value.source = 'secret';
      let resolveLinux: (value: { items: (typeof linuxSecret)[] }) => void = () => undefined;
      let linuxStarted = false;
      let resolveWindows: (value: { items: (typeof windowsSecret)[] }) => void = () => undefined;
      let windowsStarted = false;
      const transport = wrapWithAuthInterceptor(
        createRouterTransport((router) => {
          router.service(Secrets, {
            list: ({ filter }) => {
              if (filter?.endsWith(`this.type == ${SecretType.WINDOWS_USER_DATA}`)) {
                windowsStarted = true;
                return new Promise<{ items: (typeof windowsSecret)[] }>((resolve) => {
                  resolveWindows = resolve;
                });
              }
              linuxStarted = true;
              return new Promise<{ items: (typeof linuxSecret)[] }>((resolve) => {
                resolveLinux = resolve;
              });
            },
          });
        }),
      );
      const { user } = renderWithProviders(
        <Formik initialValues={initialValues} onSubmit={() => undefined}>
          {({ setFieldValue }) => (
            <>
              <button
                onClick={() =>
                  void setFieldValue('spec.guestOsFamily', GuestOSFamily.GUEST_OS_FAMILY_WINDOWS)
                }
              >
                Switch to Windows
              </button>
              <VmAccessStep />
            </>
          )}
        </Formik>,
        { transport },
      );
      await waitFor(() => expect(linuxStarted).toBe(true));
      if (!delayPreviousResponse) {
        await act(() => Promise.resolve(resolveLinux({ items: [linuxSecret] })));
        await user.click(await screen.findByRole('button', { name: 'Select a user data secret' }));
        expect(screen.getByRole('option', { name: 'linux-init' })).toBeInTheDocument();
        await user.click(screen.getByRole('button', { name: 'Select a user data secret' }));
      }
      await user.click(screen.getByRole('button', { name: 'Switch to Windows' }));
      await waitFor(() => expect(windowsStarted).toBe(true));
      expect(
        screen.getByRole('button', { name: /No secret available|Select a user data secret/ }),
      ).toBeDisabled();
      if (delayPreviousResponse) {
        await act(() => Promise.resolve(resolveLinux({ items: [linuxSecret] })));
      }
      expect(screen.queryByRole('button', { name: 'linux-init' })).not.toBeInTheDocument();
      await act(() => Promise.resolve(resolveWindows({ items: [windowsSecret] })));
      await user.click(await screen.findByRole('button', { name: 'Select a user data secret' }));
      expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
      expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
    },
  );
});
