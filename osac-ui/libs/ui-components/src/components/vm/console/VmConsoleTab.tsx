import { useState } from 'react';
import { Bullseye, EmptyState, EmptyStateBody } from '@patternfly/react-core';

import type { ComputeInstance } from '@osac/types';

import VmConsoleView from './VmConsoleView';
import { useTranslation } from '../../../hooks/useTranslation';
import { CONSOLE_STACK_CLASS_NAME } from '../../Console/console-viewport';
import type { ConsoleTransport } from '../../Console/console.types';
import { isConsoleAvailable } from '../utils';

import './VmConsoleTab.css';

interface Props {
  vm: ComputeInstance;
}

const VmConsoleTab = ({ vm }: Props) => {
  const { t } = useTranslation();
  const canShowConsole = isConsoleAvailable(vm.status?.state);
  // Default to VNC; the choice is intentionally not persisted across visits.
  const [transport, setTransport] = useState<ConsoleTransport>('vnc');

  if (!canShowConsole) {
    return (
      <Bullseye className={CONSOLE_STACK_CLASS_NAME}>
        <EmptyState headingLevel="h2" titleText={t('Console unavailable')}>
          <EmptyStateBody>
            {t('The console is available when the virtual machine is running.')}
          </EmptyStateBody>
        </EmptyState>
      </Bullseye>
    );
  }

  return (
    <div className="vm-console-tab">
      {/* Keyed by transport so switching remounts VmConsoleView, reusing
          useConsoleSession's unmount cleanup to tear down the old session before the
          new one connects. */}
      <VmConsoleView
        key={transport}
        resourceId={vm.id}
        transport={transport}
        onTransportChange={setTransport}
      />
    </div>
  );
};

export default VmConsoleTab;
