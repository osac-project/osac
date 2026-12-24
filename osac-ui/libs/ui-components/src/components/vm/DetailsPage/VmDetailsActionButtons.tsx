import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button, Flex, FlexItem, Tooltip } from '@patternfly/react-core';
import ExternalLinkAltIcon from '@patternfly/react-icons/dist/esm/icons/external-link-alt-icon';
import PlayIcon from '@patternfly/react-icons/dist/esm/icons/play-icon';
import StopIcon from '@patternfly/react-icons/dist/esm/icons/stop-icon';
import SyncAltIcon from '@patternfly/react-icons/dist/esm/icons/sync-alt-icon';

import type { ComputeInstance } from '@osac/types';
import { ComputeInstanceState } from '@osac/types';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { useVmPowerAction } from '../useVmPowerAction';
import VmDeleteConfirmModal from '../VmDeleteConfirmModal';

interface VmDetailsActionButtonsProps {
  vm: ComputeInstance;
  onOpenConsole: VoidFunction;
}

const VmDetailsActionButtons = ({ vm, onOpenConsole }: VmDetailsActionButtonsProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const { runPowerAction } = useVmPowerAction();

  const state = vm.status?.state;
  const isStopped = state === ComputeInstanceState.STOPPED;
  const canStart = isStopped;
  const canStop = state === ComputeInstanceState.RUNNING || state === ComputeInstanceState.PAUSED;
  const canRestart =
    state === ComputeInstanceState.RUNNING ||
    state === ComputeInstanceState.PAUSED ||
    state === ComputeInstanceState.FAILED;
  const canOpenConsole = state === ComputeInstanceState.RUNNING;
  const canDelete = state !== ComputeInstanceState.DELETING;
  const restartDisabledReason = t(
    'Restart isn’t available while the VM is stopped. Use Start to power it on.',
  );

  const restartButton = (
    <Button
      variant="secondary"
      icon={<SyncAltIcon />}
      isDisabled={!canRestart && !isStopped}
      isAriaDisabled={isStopped}
      onClick={() => {
        if (canRestart) {
          runPowerAction(vm.id, vm.metadata?.name ?? vm.id, 'restart');
        }
      }}
    >
      {t('Restart')}
    </Button>
  );

  // Flex's spaceItems margins apply to direct children. Keep the Tooltip's
  // display-contents wrapper inside a FlexItem so it doesn't collapse the
  // spacing between Stop and Restart.
  const restartAction = isStopped ? (
    <Tooltip content={restartDisabledReason}>{restartButton}</Tooltip>
  ) : (
    restartButton
  );

  return (
    <>
      {deleteOpen && (
        <VmDeleteConfirmModal
          vm={vm}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => navigate('/vms')}
        />
      )}
      <Flex
        justifyContent={{ default: 'justifyContentFlexEnd' }}
        spaceItems={{ default: 'spaceItemsSm' }}
        flexWrap={{ default: 'wrap' }}
      >
        <Button
          variant="primary"
          icon={<ExternalLinkAltIcon />}
          isDisabled={!canOpenConsole}
          onClick={onOpenConsole}
        >
          Open console
        </Button>
        <Button
          variant="secondary"
          icon={<PlayIcon />}
          isDisabled={!canStart}
          onClick={() => {
            if (canStart) {
              runPowerAction(vm.id, vm.metadata?.name ?? vm.id, 'start');
            }
          }}
        >
          Start
        </Button>
        <Button
          variant="secondary"
          icon={<StopIcon />}
          isDisabled={!canStop}
          onClick={() => {
            if (canStop) {
              runPowerAction(vm.id, vm.metadata?.name ?? vm.id, 'stop');
            }
          }}
        >
          Stop
        </Button>
        <FlexItem>{restartAction}</FlexItem>
        <DeleteResourceButton
          showIcon
          canDelete={canDelete}
          onClick={() => {
            if (canDelete) {
              setDeleteOpen(true);
            }
          }}
        />
      </Flex>
    </>
  );
};

export default VmDetailsActionButtons;
